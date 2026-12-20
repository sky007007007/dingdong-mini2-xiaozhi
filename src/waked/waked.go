// waked - lightweight local wake-word daemon (pure Go, static)
//
// Pipeline: arecord hw:0,1 8ch (6 mic + 2 speaker loopback ref)
//   -> NLMS echo cancellation on the ref channels (aec.go)
//   -> 16k mono s16le -> frames (25ms/10ms hop) -> MFCC(12)
//   -> energy segmentation -> CMN -> DTW against templates -> hit => GET /ai
//
// Subcommands:
//   waked run    [tmpl=/data/opt/wake.tmpl] [thr=0.60]   daemon
//   waked enroll <wav|raw> <tmpl>                        append a template
//   waked test   <wav|raw> <tmpl> [thr]                  print segment scores
package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	sampleRate = 16000
	winLen     = 400 // 25ms
	hop        = 160 // 10ms
	nfft       = 512
	nMel       = 26
	nMFCC      = 12 // c1..c12
	dim        = nMFCC
	tmplMagic  = "WKT1"
)

var (
	logPath   = "/data/opt/waked.log"
	greetMP3  = "/data/opt/wake_greet.mp3"
	greetPCM  = "/data/opt/wake_greet.pcm"
	apiBase   = "http://127.0.0.1:8080"
	httpCli   = &http.Client{Timeout: 1500 * time.Millisecond}

	// music paused by waked for a wake: resume after xiaozhi's session ends
	pausedByWake int32
	sessionSeen  int32
	pausedAtMs   int64

	// alarm.log byte offset captured when we paused music for a wake; used to
	// tell whether xiaozhi's session was ended by the server (user said
	// "退下吧" -> "服务端关闭连接") instead of a normal turn end.
	alarmLogPath    = "/data/opt/alarm.log"
	alarmOffAtPause int64

	// mcpgo 播放模式心跳：/tmp/led_music 的 mtime 新鲜 = 外部点歌正在播，
	// 与 alarm 自带音乐一样按 music 门限判定唤醒，避免音乐声误唤醒小智。
	mcpMusicFlag  = "/tmp/led_music"
	mcpMusicFresh = 1500 * time.Millisecond

	// physical-key wake support: keyd calls /pause before /ai so that we
	// release the mic before xiaozhi opens its own arecord.
	pauseUntilMs int64 // unix millis; while now < this, don't capture
	micMu        sync.Mutex
	micProc      *os.Process
	micDone      chan struct{}
)

func releaseMic() {
	micMu.Lock()
	pr := micProc
	done := micDone
	micMu.Unlock()
	if pr != nil {
		_ = pr.Kill()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(700 * time.Millisecond):
		}
	}
}

// startCtlServer exposes /pause on loopback for keyd (O key / Mic key wake).
func startCtlServer() {
	mux := http.NewServeMux()
	mux.HandleFunc("/pause", func(w http.ResponseWriter, r *http.Request) {
		ms := 3000
		if v := r.URL.Query().Get("ms"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				ms = n
			}
		}
		atomic.StoreInt64(&pauseUntilMs, time.Now().UnixMilli()+int64(ms))
		releaseMic()
		_, _ = io.WriteString(w, "paused\n")
	})
	// /handoff: called by keyd (O key / Mic key wake) after /pause released the
	// mic. Runs the same pause-for-wake bookkeeping as a spoken wake hit, then
	// starts /ai. /simwake[?noai=1] is the same handler for tests; noai=1
	// skips /ai so the idle-timeout resume path can be exercised.
	simHandler := func(w http.ResponseWriter, r *http.Request) {
		stStop, stPaused, okSt := playerState()
		if okSt && !stStop && !stPaused {
			off := alarmLogSize()
			apiGet("/pause")
			time.Sleep(120 * time.Millisecond)
			atomic.StoreInt64(&pausedAtMs, time.Now().UnixMilli())
			atomic.StoreInt64(&alarmOffAtPause, off)
			atomic.StoreInt32(&pausedByWake, 1)
			atomic.StoreInt32(&sessionSeen, 0)
			logmsg("music paused for wake (sim, alarm.log off=%d)", off)
		} else {
			logmsg("simwake: no playing music (stop=%v paused=%v ok=%v)", stStop, stPaused, okSt)
		}
		if r.URL.Query().Get("noai") != "1" {
			apiGet("/ai")
		}
		_, _ = io.WriteString(w, "ok\n")
	}
	mux.HandleFunc("/handoff", simHandler)
	mux.HandleFunc("/simwake", simHandler)
	go func() {
		_ = http.ListenAndServe("127.0.0.1:18098", mux)
	}()
}

// touchWakeLed: mark /tmp/led_wake so ledd flashes yellow right away on a
// wake hit (instant feedback while xiaozhi is still connecting).
func touchWakeLed() {
	now := time.Now()
	if f, err := os.OpenFile("/tmp/led_wake", os.O_CREATE|os.O_WRONLY, 0666); err == nil {
		f.Close()
	}
	_ = os.Chtimes("/tmp/led_wake", now, now)
}

// ---------- logging ----------

func logmsg(format string, args ...interface{}) {
	if st, err := os.Stat(logPath); err == nil && st.Size() > 65536 {
		_ = os.Rename(logPath, logPath+".old")
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	ts := time.Now().Format("2006-01-02 15:04:05")
	fmt.Fprintf(f, "[%s] %s\n", ts, fmt.Sprintf(format, args...))
}

// ---------- MFCC ----------

type extractor struct {
	window []float64
	mel    [][]float64 // nMel x (nfft/2+1)
	dct    [][]float64 // nMFCC x nMel
}

func newExtractor() *extractor {
	e := &extractor{}
	e.window = make([]float64, winLen)
	for i := 0; i < winLen; i++ {
		e.window[i] = 0.54 - 0.46*math.Cos(2*math.Pi*float64(i)/float64(winLen-1))
	}
	hzToMel := func(hz float64) float64 { return 2595 * math.Log10(1+hz/700) }
	melToHz := func(m float64) float64 { return 700 * (math.Pow(10, m/2595) - 1) }
	lo, hi := hzToMel(60), hzToMel(float64(sampleRate)/2)
	pts := make([]float64, nMel+2)
	for i := range pts {
		pts[i] = melToHz(lo + (hi-lo)*float64(i)/float64(nMel+1))
	}
	nbins := nfft/2 + 1
	e.mel = make([][]float64, nMel)
	for m := 0; m < nMel; m++ {
		e.mel[m] = make([]float64, nbins)
		f0, f1, f2 := pts[m], pts[m+1], pts[m+2]
		for k := 0; k < nbins; k++ {
			f := float64(k) * sampleRate / nfft
			var w float64
			if f >= f0 && f <= f1 {
				w = (f - f0) / (f1 - f0)
			} else if f > f1 && f <= f2 {
				w = (f2 - f) / (f2 - f1)
			}
			e.mel[m][k] = w
		}
	}
	e.dct = make([][]float64, nMFCC)
	for k := 0; k < nMFCC; k++ {
		e.dct[k] = make([]float64, nMel)
		for m := 0; m < nMel; m++ {
			e.dct[k][m] = math.Cos(math.Pi * float64(k+1) * (float64(m) + 0.5) / float64(nMel))
		}
	}
	return e
}

func fft(re, im []float64) {
	n := len(re)
	j := 0
	for i := 1; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			re[i], re[j] = re[j], re[i]
			im[i], im[j] = im[j], im[i]
		}
	}
	for length := 2; length <= n; length <<= 1 {
		ang := -2 * math.Pi / float64(length)
		wr, wi := math.Cos(ang), math.Sin(ang)
		half := length / 2
		for i := 0; i < n; i += length {
			cr, ci := 1.0, 0.0
			for k := 0; k < half; k++ {
				ur, ui := re[i+k], im[i+k]
				vr := re[i+k+half]*cr - im[i+k+half]*ci
				vi := re[i+k+half]*ci + im[i+k+half]*cr
				re[i+k], im[i+k] = ur+vr, ui+vi
				re[i+k+half], im[i+k+half] = ur-vr, ui-vi
				cr, ci = cr*wr-ci*wi, cr*wi+ci*wr
			}
		}
	}
}

var (
	reBuf = make([]float64, nfft)
	imBuf = make([]float64, nfft)
	pwBuf = make([]float64, nfft/2+1)
)

// frame computes MFCC (dim 12) + energy dB for a 400-sample window.
func (e *extractor) frame(x []int16) ([]float64, float64) {
	var sumSq float64
	prev := float64(x[0])
	for i := 0; i < winLen; i++ {
		v := float64(x[i])
		sumSq += v * v
		d := v
		if i > 0 {
			d = v - 0.97*prev
		}
		prev = v
		reBuf[i] = d * e.window[i]
		imBuf[i] = 0
	}
	for i := winLen; i < nfft; i++ {
		reBuf[i] = 0
		imBuf[i] = 0
	}
	rms := math.Sqrt(sumSq/float64(winLen)) / 32768.0
	db := 20 * math.Log10(rms+1e-9)

	fft(reBuf, imBuf)
	for k := 0; k <= nfft/2; k++ {
		pwBuf[k] = reBuf[k]*reBuf[k] + imBuf[k]*imBuf[k]
	}
	melE := make([]float64, nMel)
	for m := 0; m < nMel; m++ {
		var s float64
		for k := 0; k <= nfft/2; k++ {
			s += e.mel[m][k] * pwBuf[k]
		}
		melE[m] = math.Log(s + 1e-10)
	}
	out := make([]float64, nMFCC)
	for k := 0; k < nMFCC; k++ {
		var s float64
		for m := 0; m < nMel; m++ {
			s += e.dct[k][m] * melE[m]
		}
		out[k] = s
	}
	return out, db
}

// cmn: cepstral mean normalization per dim over the segment.
func cmn(seg [][]float64) [][]float64 {
	n := len(seg)
	out := make([][]float64, n)
	for i := range out {
		out[i] = make([]float64, dim)
	}
	mean := make([]float64, dim)
	for i := 0; i < n; i++ {
		for d := 0; d < dim; d++ {
			mean[d] += seg[i][d]
		}
	}
	for d := 0; d < dim; d++ {
		mean[d] /= float64(n)
	}
	for i := 0; i < n; i++ {
		for d := 0; d < dim; d++ {
			out[i][d] = seg[i][d] - mean[d]
		}
	}
	return out
}

func euclid(a, b []float64) float64 {
	var s float64
	for d := 0; d < dim; d++ {
		x := a[d] - b[d]
		s += x * x
	}
	return math.Sqrt(s)
}

// subseqDist = slope-constrained subsequence DTW distance: the template may
// start anywhere inside seg (free begin), with steps (1,1),(1,2),(2,1) to stop
// degenerate warping. Returns min_i D[i][m]/m (mean cost per template frame).
func subseqDist(seg, t [][]float64) float64 {
	n, m := len(seg), len(t)
	if n == 0 || m == 0 {
		return math.Inf(1)
	}
	inf := math.Inf(1)
	p2 := make([]float64, m+1)
	p1 := make([]float64, m+1)
	cu := make([]float64, m+1)
	for j := range p2 {
		p2[j] = inf
		p1[j] = inf
	}
	p1[0] = 0 // row 0: free begin
	bestEnd := inf
	for i := 1; i <= n; i++ {
		cu[0] = 0
		for j := 1; j <= m; j++ {
			c := euclid(seg[i-1], t[j-1])
			best := p1[j-1] // (1,1)
			if j >= 2 {     // (1,2): one seg frame covers two template frames
				if v := p1[j-2] + euclid(seg[i-1], t[j-2]); v < best {
					best = v
				}
			}
			if i >= 2 && p2[j-1] < best { // (2,1)
				best = p2[j-1]
			}
			cu[j] = c + best
		}
		if cu[m] < bestEnd {
			bestEnd = cu[m]
		}
		p2, p1, cu = p1, cu, p2
	}
	if math.IsInf(bestEnd, 1) {
		return bestEnd
	}
	return bestEnd / float64(m)
}

// ---------- audio loading (wav / raw) ----------

func readInt16(data []byte) []int16 {
	out := make([]int16, len(data)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(data[i*2:]))
	}
	return out
}

func loadAudio(path string) ([]int16, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(strings.ToLower(path), ".raw") {
		return readInt16(data), nil
	}
	if len(data) < 44 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, fmt.Errorf("not a wav: %s", path)
	}
	var rate, channels, bits int
	var pcm []byte
	pos := 12
	for pos+8 <= len(data) {
		id := string(data[pos : pos+4])
		sz := int(binary.LittleEndian.Uint32(data[pos+4:]))
		body := data[pos+8:]
		if sz > len(body) {
			sz = len(body)
		}
		switch id {
		case "fmt ":
			rate = int(binary.LittleEndian.Uint32(body[4:]))
			channels = int(binary.LittleEndian.Uint16(body[2:]))
			bits = int(binary.LittleEndian.Uint16(body[14:]))
		case "data":
			pcm = body[:sz]
		}
		pos += 8 + sz + (sz & 1)
	}
	if len(pcm) == 0 || bits != 16 || channels < 1 {
		return nil, fmt.Errorf("unsupported wav (rate=%d ch=%d bits=%d)", rate, channels, bits)
	}
	s := readInt16(pcm)
	if channels > 1 {
		m := make([]int16, len(s)/channels)
		for i := range m {
			m[i] = s[i*channels]
		}
		s = m
	}
	if rate != sampleRate && rate > 0 {
		n := int(float64(len(s)) * sampleRate / float64(rate))
		out := make([]int16, n)
		for i := 0; i < n; i++ {
			f := float64(i) * float64(rate) / sampleRate
			i0 := int(f)
			if i0 >= len(s)-1 {
				out[i] = s[len(s)-1]
				continue
			}
			t := f - float64(i0)
			out[i] = int16(float64(s[i0])*(1-t) + float64(s[i0+1])*t)
		}
		s = out
	}
	return s, nil
}

// ---------- templates ----------

type tmplFile struct {
	items [][][]float64 // each: frames x dim
}

func loadTemplates(path string) (*tmplFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) < 8 || string(data[0:4]) != tmplMagic {
		return nil, fmt.Errorf("bad template file")
	}
	cnt := int(binary.LittleEndian.Uint16(data[4:6]))
	pos := 6
	tf := &tmplFile{}
	for i := 0; i < cnt; i++ {
		if pos+3 > len(data) {
			break
		}
		nf := int(binary.LittleEndian.Uint16(data[pos:]))
		dd := int(data[pos+2])
		pos += 3
		if dd != dim {
			return nil, fmt.Errorf("dim mismatch")
		}
		nframes := make([][]float64, nf)
		for f := 0; f < nf; f++ {
			nframes[f] = make([]float64, dim)
			for d := 0; d < dim; d++ {
				bits := binary.LittleEndian.Uint32(data[pos:])
				nframes[f][d] = float64(math.Float32frombits(bits))
				pos += 4
			}
		}
		tf.items = append(tf.items, nframes)
	}
	return tf, nil
}

func saveTemplates(path string, tf *tmplFile) error {
	var b bytes.Buffer
	b.WriteString(tmplMagic)
	_ = binary.Write(&b, binary.LittleEndian, uint16(len(tf.items)))
	for _, t := range tf.items {
		_ = binary.Write(&b, binary.LittleEndian, uint16(len(t)))
		b.WriteByte(byte(dim))
		for _, fr := range t {
			for d := 0; d < dim; d++ {
				_ = binary.Write(&b, binary.LittleEndian, math.Float32bits(float32(fr[d])))
			}
		}
	}
	return os.WriteFile(path, b.Bytes(), 0644)
}

func bestScore(tf *tmplFile, seg [][]float64) (float64, int) {
	best := math.Inf(1)
	bi := -1
	for i, t := range tf.items {
		d := subseqDist(seg, t)
		if d < best {
			best = d
			bi = i
		}
	}
	return best, bi
}

// ---------- enrollment helpers ----------

func framesOf(e *extractor, s []int16) ([][]float64, []float64) {
	n := 0
	if len(s) >= winLen {
		n = 1 + (len(s)-winLen)/hop
	}
	mf := make([][]float64, n)
	db := make([]float64, n)
	for i := 0; i < n; i++ {
		mf[i], db[i] = e.frame(s[i*hop : i*hop+winLen])
	}
	return mf, db
}

// extractSegs returns all scorable speech segments of a recording.
func extractSegs(e *extractor, s []int16) [][][]float64 {
	mf, db := framesOf(e, s)
	sg := &segmenter{}
	var segs [][][]float64
	for i := range mf {
		if seg, done := sg.push(mf[i], db[i]); done {
			segs = append(segs, seg)
		}
	}
	return segs
}

func cmdEnroll(args []string) {
	if len(args) < 2 {
		fmt.Println("usage: waked enroll <wav|raw> <tmpl> [minF=40] [maxF=150]")
		os.Exit(2)
	}
	minF, maxF := 40, 150
	if len(args) > 2 {
		if v, err := strconv.Atoi(args[2]); err == nil {
			minF = v
		}
	}
	if len(args) > 3 {
		if v, err := strconv.Atoi(args[3]); err == nil {
			maxF = v
		}
	}
	e := newExtractor()
	s, err := loadAudio(args[0])
	if err != nil {
		fmt.Println("load:", err)
		os.Exit(1)
	}
	segs := extractSegs(e, s)
	if len(segs) == 0 {
		fmt.Println("no speech segments found")
		os.Exit(1)
	}
	tf, _ := loadTemplatesSafe(args[1])
	added := 0
	for _, seg := range segs {
		if len(seg) < minF || len(seg) > maxF {
			fmt.Printf("skip seg %d frames (%.2fs, out of %d..%d)\n", len(seg), float64(len(seg))*hop/sampleRate, minF, maxF)
			continue
		}
		tf.items = append(tf.items, cmn(seg))
		added++
		fmt.Printf("enrolled: %d frames (%.2fs)\n", len(seg), float64(len(seg))*hop/sampleRate)
	}
	if added == 0 {
		fmt.Println("nothing enrolled")
		os.Exit(1)
	}
	if err := saveTemplates(args[1], tf); err != nil {
		fmt.Println("save:", err)
		os.Exit(1)
	}
	fmt.Printf("templates now=%d\n", len(tf.items))
}

func loadTemplatesSafe(p string) (*tmplFile, error) {
	tf, err := loadTemplates(p)
	if err != nil {
		return &tmplFile{}, err
	}
	return tf, nil
}

// cmdEnrollSeg enrolls an explicit time window (seconds) of a recording,
// auto-trimmed to its loud region (frames below peak-25 dB at the edges).
func cmdEnrollSeg(args []string) {
	if len(args) < 4 {
		fmt.Println("usage: waked enrollseg <wav|raw> <tmpl> <fromSec> <toSec>")
		os.Exit(2)
	}
	from, _ := strconv.ParseFloat(args[2], 64)
	to, _ := strconv.ParseFloat(args[3], 64)
	e := newExtractor()
	s, err := loadAudio(args[0])
	if err != nil {
		fmt.Println("load:", err)
		os.Exit(1)
	}
	mf, db := framesOf(e, s)
	a, b := int(from*100), int(to*100)
	if a < 0 {
		a = 0
	}
	if b > len(mf) {
		b = len(mf)
	}
	if b-a < 20 {
		fmt.Printf("window too short: frames %d..%d\n", a, b)
		os.Exit(1)
	}
	pk := math.Inf(-1)
	for i := a; i < b; i++ {
		if db[i] > pk {
			pk = db[i]
		}
	}
	for a < b && db[a] < pk-25 {
		a++
	}
	for b > a && db[b-1] < pk-25 {
		b--
	}
	if b-a < 30 {
		fmt.Printf("active region too short (%d frames, peak=%.1f)\n", b-a, pk)
		os.Exit(1)
	}
	seg := cmn(mf[a:b])
	tf, _ := loadTemplatesSafe(args[1])
	tf.items = append(tf.items, seg)
	if err := saveTemplates(args[1], tf); err != nil {
		fmt.Println("save:", err)
		os.Exit(1)
	}
	fmt.Printf("enrolled %.2f-%.2fs -> %d frames (peak=%.1f dB), templates now=%d\n",
		float64(a)*hop/sampleRate, float64(b)*hop/sampleRate, b-a, pk, len(tf.items))
}

// segmentAll scores every detected segment of a recording (for testing).
func segmentAll(e *extractor, s []int16, tf *tmplFile) []string {
	mf, db := framesOf(e, s)
	sg := &segmenter{}
	var out []string
	for i := range mf {
		if seg, done := sg.push(mf[i], db[i]); done {
			c := cmn(seg)
			best, bi := bestScore(tf, c)
			var all string
			for ti, t := range tf.items {
				all += fmt.Sprintf(" t%d=%.2f", ti, subseqDist(c, t))
			}
			st := float64(sg.start*hop) / sampleRate
			en := float64((sg.start+len(seg))*hop) / sampleRate
			out = append(out, fmt.Sprintf("seg %5.2f-%5.2fs %d frames (%.2fs) best=%.3f tmpl=%d |%s",
				st, en, len(seg), float64(len(seg))*hop/sampleRate, best, bi, all))
		}
	}
	return out
}

// ---------- daemon ----------

func xiaozhiIdle() bool {
	resp, err := httpCli.Get(apiBase + "/xiaozhi")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var v struct {
		Status struct {
			State string `json:"state"`
		} `json:"status"`
	}
	if json.Unmarshal(body, &v) != nil {
		return false
	}
	return v.Status.State == "idle"
}

func apiGet(path string) {
	resp, err := httpCli.Get(apiBase + path)
	if err != nil {
		logmsg("apiGet %s ERROR: %v", path, err)
		return
	}
	resp.Body.Close()
}

// startGreetServer serves the greeting mp3 on loopback so the alarm player can
// fetch it via /play?url=...
func startGreetServer() {
	mux := http.NewServeMux()
	mux.HandleFunc("/greet.mp3", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, greetMP3)
	})
	go func() {
		_ = http.ListenAndServe("127.0.0.1:18099", mux)
	}()
}

// playerIsStop reads alarm /status -> isStop.
func playerIsStop() (bool, bool) {
	var v struct {
		IsStop *bool `json:"isStop"`
	}
	if !readStatusJSON(&v) || v.IsStop == nil {
		return false, false
	}
	return *v.IsStop, true
}

// readStatusJSON decodes alarm /status (40KB+ with playList) by streaming;
// reading a fixed prefix truncates the JSON and fails.
func readStatusJSON(dst interface{}) bool {
	resp, err := httpCli.Get(apiBase + "/status")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(dst) == nil
}

// musicPlaying reports whether music is actively playing: alarm player
// (isStop=false and not paused) or mcpgo external player (/tmp/led_music fresh).
// Used to switch to "music mode" where the match threshold is relaxed and a
// voice-over-music energy gate applies.
func musicPlaying() bool {
	if st, err := os.Stat(mcpMusicFlag); err == nil {
		if age := time.Since(st.ModTime()); age >= 0 && age < mcpMusicFresh {
			return true
		}
	}
	var v struct {
		IsStop   *bool `json:"isStop"`
		IsPaused *bool `json:"isPaused"`
	}
	if !readStatusJSON(&v) || v.IsStop == nil {
		return false
	}
	if *v.IsStop {
		return false
	}
	if v.IsPaused != nil && *v.IsPaused {
		return false
	}
	return true
}

// playerState reads isStop/isPaused from alarm /status.
func playerState() (isStop, isPaused bool, ok bool) {
	var v struct {
		IsStop   *bool `json:"isStop"`
		IsPaused *bool `json:"isPaused"`
	}
	if !readStatusJSON(&v) || v.IsStop == nil || v.IsPaused == nil {
		return false, false, false
	}
	return *v.IsStop, *v.IsPaused, true
}

// playGreetingDirect plays the greeting PCM directly with aplay. Unlike
// /play?url=... it leaves the alarm playlist/queue untouched, so a paused song
// stays paused and resumable after the xiaozhi session.
func playGreetingDirect() {
	if _, err := os.Stat(greetPCM); err != nil {
		return
	}
	cmd := exec.Command("/data/opt/aplay", "-q", "-D", "default", "-t", "raw",
		"-f", "S16_LE", "-c", "1", "-r", "16000", greetPCM)
	cmd.Env = append(os.Environ(), "ALSA_CONFIG_PATH=/data/opt/asound.conf")
	if err := cmd.Start(); err != nil {
		logmsg("greet direct: %v", err)
		return
	}
	timer := time.AfterFunc(4*time.Second, func() { _ = cmd.Process.Kill() })
	_ = cmd.Wait()
	timer.Stop()
}

// alarmLogSize returns the current alarm.log size (-1 if unavailable).
func alarmLogSize() int64 {
	if st, err := os.Stat(alarmLogPath); err == nil {
		return st.Size()
	}
	return -1
}

// alarmLogHasServerClose reports whether alarm.log gained a
// "服务端关闭连接" line after byte offset off. That line marks a session the
// xiaozhi server closed itself (e.g. the user said "退下吧" / "先退下啦"),
// as opposed to a normal turn end where the state just goes back to idle.
// In that case the music paused for the wake must stay silent.
func alarmLogHasServerClose(off int64) bool {
	if off < 0 {
		return false
	}
	f, err := os.Open(alarmLogPath)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() <= off {
		return false
	}
	if st.Size()-off > 256<<10 {
		off = st.Size() - 256<<10
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return false
	}
	b, err := io.ReadAll(io.LimitReader(f, 256<<10))
	if err != nil {
		return false
	}
	return strings.Contains(string(b), "服务端关闭连接")
}

// resumeMusicAfterWake resumes the song paused for a wake once xiaozhi has
// finished and released the audio device. Skips if the user changed or
// stopped playback during the conversation, or if xiaozhi was dismissed by
// the server (user said "退下吧").
func resumeMusicAfterWake() {
	atomic.StoreInt32(&pausedByWake, 0)
	atomic.StoreInt32(&sessionSeen, 0)
	off := atomic.SwapInt64(&alarmOffAtPause, -1)
	// let xiaozhi fully finish + release the audio device (no clipped tail)
	time.Sleep(1400 * time.Millisecond)
	if !xiaozhiIdle() {
		// a new session started meanwhile; leave playback alone
		return
	}
	if alarmLogHasServerClose(off) {
		logmsg("music not resumed: xiaozhi dismissed by server (退下/服务端关闭连接)")
		return
	}
	for i := 0; i < 4; i++ {
		st, pa, ok := playerState()
		if !ok {
			return
		}
		if st {
			logmsg("music not resumed: playlist stopped")
			return
		}
		if !pa {
			logmsg("music not resumed: already playing")
			return
		}
		// fade in from a low volume to the saved level: avoids the sudden
		// full-volume blast / aplay restart click after xiaozhi exits.
		target := nowVolume()
		low := target * 25 / 100
		if low < 5 {
			low = 5
		}
		if target > low {
			apiGet(fmt.Sprintf("/vol?vol=%d", low))
			time.Sleep(120 * time.Millisecond)
		}
		apiGet("/resume")
		if target > low {
			for k := 1; k <= 4; k++ {
				time.Sleep(120 * time.Millisecond)
				v := low + (target-low)*k/4
				apiGet(fmt.Sprintf("/vol?vol=%d", v))
			}
		}
		time.Sleep(300 * time.Millisecond)
		if st2, pa2, ok2 := playerState(); ok2 && !pa2 && !st2 {
			if target > low {
				apiGet(fmt.Sprintf("/vol?vol=%d", target))
			}
			logmsg("music resumed after session (fade-in to vol=%d)", target)
			return
		}
	}
	logmsg("music resume FAILED")
}

// nowVolume reads the current playback volume (1..100) from alarm /status.
func nowVolume() int {
	var v struct {
		Volume *int `json:"volume"`
	}
	if !readStatusJSON(&v) || v.Volume == nil || *v.Volume <= 0 {
		return 0
	}
	return *v.Volume
}

// playGreeting plays the pre-rendered greeting through the alarm music player
// (/play?url=http://127.0.0.1:18099/greet.mp3) and waits until it finishes.
func playGreeting() {
	if _, err := os.Stat(greetMP3); err != nil {
		return
	}
	resp, err := httpCli.Get(apiBase + "/play?url=http%3A%2F%2F127.0.0.1%3A18099%2Fgreet.mp3")
	if err != nil {
		logmsg("greet play: %v", err)
		return
	}
	resp.Body.Close()
	started := false
	for i := 0; i < 20; i++ {
		time.Sleep(100 * time.Millisecond)
		if st, ok := playerIsStop(); ok && !st {
			started = true
			break
		}
	}
	if started {
		for i := 0; i < 60; i++ {
			time.Sleep(100 * time.Millisecond)
			if st, ok := playerIsStop(); ok && st {
				break
			}
		}
	} else {
		time.Sleep(1500 * time.Millisecond)
	}
}

type segmenter struct {
	pos     int
	warm    []float64
	floor   float64
	init    bool
	started bool
	start   int
	seg     [][]float64
	below   int
	peak    float64
	outPeak float64
}

const (
	segMaxLen = 400 // 4s
	segMinLen = 30
)

// push feeds one frame; returns (seg, true) when a scorable segment ends.
// First 0.3s of the stream (arecord startup transient) is skipped; the next
// 0.6s is used to estimate the noise floor (25th pct).
func (sg *segmenter) push(mf []float64, db float64) ([][]float64, bool) {
	pos := sg.pos
	sg.pos++
	if !sg.init {
		if pos >= 30 {
			sg.warm = append(sg.warm, db)
			if len(sg.warm) >= 60 {
				s := append([]float64(nil), sg.warm...)
				sort.Float64s(s)
				sg.floor = s[len(s)/4]
				sg.init = true
			}
		}
		return nil, false
	}
	if db < sg.floor {
		sg.floor = sg.floor*0.8 + db*0.2
	} else {
		sg.floor = sg.floor*0.998 + db*0.002
	}
	th := sg.floor + 9
	if !sg.started && db > th {
		sg.started = true
		sg.seg = nil
		sg.below = 0
		sg.start = pos
		sg.peak = db
	}
	if !sg.started {
		return nil, false
	}
	sg.seg = append(sg.seg, mf)
	if db > sg.peak {
		sg.peak = db
	}
	if db < th-2 {
		sg.below++
	} else {
		sg.below = 0
	}
	if sg.below >= 20 || len(sg.seg) >= segMaxLen {
		if sg.below >= 20 && len(sg.seg) > sg.below+4 {
			sg.seg = sg.seg[:len(sg.seg)-sg.below+4]
		}
		seg := sg.seg
		sg.started = false
		sg.seg = nil
		sg.below = 0
		if len(seg) >= segMinLen {
			sg.outPeak = sg.peak
			return seg, true
		}
	}
	return nil, false
}

func runDaemon(args []string) {
	tmplPath := "/data/opt/wake.tmpl"
	thr := 17.0
	if len(args) > 0 {
		tmplPath = args[0]
	}
	if len(args) > 1 {
		if v, err := strconv.ParseFloat(args[1], 64); err == nil {
			thr = v
		}
	}
	tf, err := loadTemplates(tmplPath)
	for {
		if err != nil {
			logmsg("load templates %s: %v", tmplPath, err)
			time.Sleep(3 * time.Second)
			tf, err = loadTemplates(tmplPath)
			continue
		}
		break
	}
	startGreetServer()
	startCtlServer()
	logmsg("started, %d templates, thr=%.2f", len(tf.items), thr)

	for {
		if time.Now().UnixMilli() < atomic.LoadInt64(&pauseUntilMs) {
			time.Sleep(150 * time.Millisecond)
			continue
		}
		if !xiaozhiIdle() {
			if atomic.LoadInt32(&pausedByWake) == 1 {
				atomic.StoreInt32(&sessionSeen, 1)
			}
			time.Sleep(300 * time.Millisecond)
			continue
		}
		if atomic.LoadInt32(&pausedByWake) == 1 &&
			(atomic.LoadInt32(&sessionSeen) == 1 ||
				time.Now().UnixMilli()-atomic.LoadInt64(&pausedAtMs) > 9000) {
			resumeMusicAfterWake()
		}
		triggered := captureOnce(tf, thr)
		if triggered {
			// give xiaozhi time to leave idle
			time.Sleep(600 * time.Millisecond)
			continue
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func captureOnce(tf *tmplFile, thr float64) bool {
	// 直接采 hw:0,1 八通道原始数据（8ch S32_LE/16k）：
	//   ch0..5 = 6 路麦克风，ch6/ch7 = 扬声器左右声道回环参考。
	// 用回环做 NLMS 回声消除（aec.go），否则放歌时音乐声会把唤醒词淹没。
	cmd := exec.Command("/usr/bin/arecord", "-D", "hw:0,1", "-f", "S32_LE",
		"-c", "8", "-r", "16000", "-t", "raw", "-q")
	cmd.Env = append(os.Environ(), "ALSA_CONFIG_PATH=/data/opt/asound.conf")
	out, err := cmd.StdoutPipe()
	if err != nil {
		logmsg("arecord pipe: %v", err)
		return false
	}
	if err := cmd.Start(); err != nil {
		logmsg("arecord start: %v", err)
		return false
	}
	micMu.Lock()
	micProc = cmd.Process
	micDone = make(chan struct{})
	micMu.Unlock()
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		micMu.Lock()
		micProc = nil
		ch := micDone
		micDone = nil
		micMu.Unlock()
		if ch != nil {
			close(ch)
		}
	}()

	e := newExtractor()
	sg := &segmenter{}
	const frameBytes = 8 * 4 // 8ch × int32
	raw := make([]byte, frameBytes*1200)
	pending := make([]byte, 0, frameBytes*2400)
	micF := make([]float64, 0, 1200)
	refLF := make([]float64, 0, 1200)
	refRF := make([]float64, 0, 1200)
	clean := make([]int16, 0, 1200)
	ae := newNLMSAEC(256, 0.20)
	smp := make([]int16, 0, winLen+hop*4)
	lastPoll := time.Now()
	var ring []float64 // recent frame dB values (max 400 = 4s)
	music := musicPlaying()
	thrMusic := thr + 2.5 // relaxed threshold while own music is playing
	for {
		n, rerr := out.Read(raw)
		if n > 0 {
			pending = append(pending, raw[:n]...)
			micF = micF[:0]
			refLF = refLF[:0]
			refRF = refRF[:0]
			off := 0
			for ; off+frameBytes <= len(pending); off += frameBytes {
				f := pending[off : off+frameBytes]
				var sum int64
				for c := 0; c < 6; c++ {
					sum += int64(int32(binary.LittleEndian.Uint32(f[c*4:])))
				}
				micF = append(micF, float64(sum)/65536.0)
				refLF = append(refLF, float64(int32(binary.LittleEndian.Uint32(f[24:])))/65536.0)
				refRF = append(refRF, float64(int32(binary.LittleEndian.Uint32(f[28:])))/65536.0)
			}
			if off > 0 {
				left := copy(pending, pending[off:])
				pending = pending[:left]
			}
			if len(micF) > 0 {
				clean = ae.processBlock(micF, refLF, refRF, clean[:0])
				smp = append(smp, clean...)
			}
			for len(smp) >= winLen {
				mf, db := e.frame(smp[:winLen])
				ring = append(ring, db)
				if len(ring) > 400 {
					ring = ring[len(ring)-400:]
				}
				if seg, done := sg.push(mf, db); done {
					best, bi := bestScore(tf, cmn(seg))
					useThr := thr
					gateOK := true
					base := 0.0
					if music {
						useThr = thrMusic
						// baseline = median of music-only frames before the segment
						if len(ring) > len(seg)+50 {
							bs := append([]float64(nil), ring[:len(ring)-len(seg)]...)
							sort.Float64s(bs)
							base = bs[len(bs)/2]
							// 回声已由 AEC 压低（音乐残留远低于人声），
							// 仍留 8dB 门限挡住残余音乐抖动导致的误判
							gateOK = sg.outPeak >= base+8
						}
					}
					if best < useThr && gateOK {
						touchWakeLed()
						if music {
							logmsg("WAKE(music) score=%.3f tmpl=%d len=%d peak=%.1f base=%.1f -> /ai", best, bi, len(seg), sg.outPeak, base)
						} else {
							logmsg("WAKE score=%.3f tmpl=%d len=%d -> /ai", best, bi, len(seg))
						}
						// release the mic first: xiaozhi opens its own arecord
						_ = cmd.Process.Kill()
						_, _ = cmd.Process.Wait()
						// direct handoff: no greeting, let xiaozhi take over at once.
						// if our own music is playing, pause it (keeps playlist +
						// position) and resume after xiaozhi's session ends.
						stStop, stPaused, okSt := playerState()
						if okSt && !stStop && !stPaused {
							off := alarmLogSize()
							apiGet("/pause")
							time.Sleep(120 * time.Millisecond)
							atomic.StoreInt64(&pausedAtMs, time.Now().UnixMilli())
							atomic.StoreInt64(&alarmOffAtPause, off)
							atomic.StoreInt32(&pausedByWake, 1)
							atomic.StoreInt32(&sessionSeen, 0)
							logmsg("music paused for wake (alarm.log off=%d)", off)
						}
						apiGet("/ai")
						// wait until xiaozhi leaves idle before resuming capture
						for i := 0; i < 30; i++ {
							if !xiaozhiIdle() {
								break
							}
							time.Sleep(100 * time.Millisecond)
						}
						return true
					}
					if music {
						logmsg("listen(music) score=%.3f tmpl=%d len=%d peak=%.1f base=%.1f (no)", best, bi, len(seg), sg.outPeak, base)
					} else {
						logmsg("listen score=%.3f tmpl=%d len=%d (no)", best, bi, len(seg))
					}
				}
				smp = smp[hop:]
			}
		}
		if rerr != nil {
			if rerr != io.EOF {
				logmsg("arecord read: %v", rerr)
			}
			return false
		}
		if time.Since(lastPoll) > 300*time.Millisecond {
			lastPoll = time.Now()
			if time.Now().UnixMilli() < atomic.LoadInt64(&pauseUntilMs) {
				return false
			}
			if !xiaozhiIdle() {
				return false
			}
			music = musicPlaying()
		}
	}
}

func main() {
	if len(os.Args) < 2 {
		fmt.Println("usage: waked <run|enroll|enrollseg|test> ...")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "run":
		runDaemon(os.Args[2:])
	case "enroll":
		cmdEnroll(os.Args[2:])
	case "enrollseg":
		cmdEnrollSeg(os.Args[2:])
	case "test":
		if len(os.Args) < 4 {
			fmt.Println("usage: waked test <wav|raw> <tmpl>")
			os.Exit(2)
		}
		e := newExtractor()
		s, err := loadAudio(os.Args[2])
		if err != nil {
			fmt.Println("load:", err)
			os.Exit(1)
		}
		tf, err := loadTemplates(os.Args[3])
		if err != nil {
			fmt.Println("tmpl:", err)
			os.Exit(1)
		}
		for _, line := range segmentAll(e, s, tf) {
			fmt.Println(line)
		}
	default:
		fmt.Println("unknown subcommand")
		os.Exit(2)
	}
}
