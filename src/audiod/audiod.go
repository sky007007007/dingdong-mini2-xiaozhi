package main

// audiod — persistent playback owner for dingdong mini2.
//
// Root cause being fixed: every time a playback PCM stream opens or closes
// on hw:0,0 the hardware/DL1 path emits a fixed low-frequency thump
// (~ +/-1150 in the speaker loopback reference, 16-bit scale).  That is the
// "电波跳动" pop heard at wake hand-off and whenever xiaozhi TTS stops.
// Measured: a single long-lived aplay stream has the thump only at its own
// open/close; audio inserted in the middle of the stream has clean edges.
//
// So audiod keeps one aplay child (48 kHz stereo S16 -> ALSA "default",
// which is plain plughw:0,0 now that softvol is gone) open forever, feeding
// it silence when idle.  Short-lived clients (TTS, music, ...) connect to
// /tmp/audiod.sock, send "V1 <ch> <rate>\n" + raw S16_LE PCM; audiod does
// mono->stereo, sample-rate conversion (linear), software volume (same dB
// curve as the old softvol, polled from alarm /status), fade in/out, and
// silence between streams.  No stream open/close -> no thump.
//
// Two playback lanes with priority (voice > music):
//   - ch=1 (TTS / voice prompts): voice lane, always wins the output.
//   - ch=2 (music): music lane, plays whenever no voice stream is active.
// A voice stream arriving while music plays freezes the music (its buffered
// PCM waits; back-pressure pauses the music source); when the voice stream
// ends, music resumes from the same spot.  This stops TTS and music from
// stealing the single lane from each other (heard as "混流": TTS cut in half
// / music and speech fighting), e.g. when a voice command starts music while
// the reply TTS is still talking.

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	sockPath    = "/tmp/audiod.sock"
	alsaConf    = "/data/opt/asound.conf"
	outRate     = 48000
	outCh       = 2
	chunkFrames = 480 // 10 ms
	volCache    = "/tmp/audiod.vol"
	logPath     = "/data/opt/audiod.log"

	voiceSlot = 0 // ch=1
	musicSlot = 1 // ch=2
	busyWindow = 500 * time.Millisecond
	stallLimit = 15 * time.Second
)

type client struct {
	conn     *net.UnixConn
	ch, rate int
	pcm      []int16 // stereo interleaved, converted on append
	rpos     float64 // read position (frames) in pcm
	eof      bool
	dead     bool // detached from its slot (preempted/dropped); readLoop must stop
	lastData time.Time
	carry    byte
	hasCarry bool

	// owned by the writer loop (no lock): fade envelope of this stream
	env    float64
	envTgt float64
}

var (
	mu    sync.Mutex
	slots [2]*client

	targetVol int64 = 35
)

func logf(format string, a ...interface{}) {
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, a...))
}

// gainFor: exact old softvol curve (min_dB -60, max_dB 0, resolution 101):
// dB = (vol-100)*0.6.  Measured against the softvol chain on device:
// vol=70 -> -18 dB matched 1:1 after removing an earlier -3.2 dB fudge.
func gainFor(vol int) float64 {
	if vol <= 0 {
		return 0
	}
	if vol >= 100 {
		return 1.0
	}
	return math.Pow(10, float64(vol-100)*0.6/20.0)
}

func loadCachedVolume() int {
	b, err := os.ReadFile(volCache)
	if err != nil {
		return 35
	}
	v, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || v < 0 || v > 100 {
		return 35
	}
	return v
}

func saveCachedVolume(v int) {
	_ = os.WriteFile(volCache, []byte(strconv.Itoa(v)), 0644)
}

// fetchVolume: minimal HTTP/1.0 GET to the alarm status endpoint; find first
// "volume":<int>.  Avoids net/http to keep the binary small.
func fetchVolume() (int, bool) {
	c, err := net.DialTimeout("tcp", "127.0.0.1:8080", 300*time.Millisecond)
	if err != nil {
		return 0, false
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(500 * time.Millisecond))
	_, err = io.WriteString(c, "GET /status HTTP/1.0\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")
	if err != nil {
		return 0, false
	}
	body, err := io.ReadAll(io.LimitReader(c, 1<<20))
	if err != nil && len(body) == 0 {
		return 0, false
	}
	key := []byte("\"volume\":")
	i := bytes.Index(body, key)
	if i < 0 {
		return 0, false
	}
	j := i + len(key)
	for j < len(body) && (body[j] == ' ') {
		j++
	}
	k := j
	for k < len(body) && body[k] >= '0' && body[k] <= '9' {
		k++
	}
	v, err := strconv.Atoi(string(body[j:k]))
	if err != nil || v < 0 || v > 100 {
		return 0, false
	}
	return v, true
}

func pollVolume() {
	last := loadCachedVolume()
	atomic.StoreInt64(&targetVol, int64(last))
	t := time.NewTicker(180 * time.Millisecond)
	for range t.C {
		if v, ok := fetchVolume(); ok {
			atomic.StoreInt64(&targetVol, int64(v))
			if v != last {
				last = v
				saveCachedVolume(v)
			}
		}
	}
}

func slotOf(ch int) int {
	if ch == 1 {
		return voiceSlot
	}
	return musicSlot
}

func (c *client) readLoop(br *bufio.Reader) {
	tmp := make([]byte, 4096)
	for {
		// backpressure: keep at most ~200 ms of audio buffered (so a frozen
		// music stream pauses its producer instead of growing without bound)
		for {
			mu.Lock()
			if c.dead {
				mu.Unlock()
				return
			}
			avail := len(c.pcm)/2 - int(c.rpos)
			lim := c.rate*200/1000 + 2400
			mu.Unlock()
			if avail <= lim {
				break
			}
			time.Sleep(8 * time.Millisecond)
		}
		n, err := br.Read(tmp)
		if n > 0 {
			c.appendRaw(tmp[:n])
		}
		if err != nil {
			mu.Lock()
			c.eof = true
			mu.Unlock()
			return
		}
	}
}

func (c *client) appendRaw(b []byte) {
	mu.Lock()
	defer mu.Unlock()
	if c.dead {
		return
	}
	if c.hasCarry {
		b = append([]byte{c.carry}, b...)
		c.hasCarry = false
	}
	n := len(b) &^ 1
	if n != len(b) {
		c.carry = b[n]
		c.hasCarry = true
	}
	if c.ch == 1 {
		for i := 0; i+1 < n; i += 2 {
			s := int16(uint16(b[i]) | uint16(b[i+1])<<8)
			c.pcm = append(c.pcm, s, s)
		}
	} else {
		for i := 0; i+3 < n; i += 4 {
			l := int16(uint16(b[i]) | uint16(b[i+1])<<8)
			r := int16(uint16(b[i+2]) | uint16(b[i+3])<<8)
			c.pcm = append(c.pcm, l, r)
		}
	}
	c.lastData = time.Now()
}

func handleConn(conn net.Conn) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		conn.Close()
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil {
		conn.Close()
		return
	}
	var ch, rate int
	if _, err := fmt.Sscanf(line, "V1 %d %d", &ch, &rate); err != nil || (ch != 1 && ch != 2) || rate < 8000 || rate > 192000 {
		conn.Close()
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	slot := slotOf(ch)
	// New streams always win: preempt whatever still sits in the lane instead
	// of rejecting (emulating ALSA busy).  Rejecting caused xiaozhi TTS to
	// spin on broken pipes whenever a stale process (e.g. an old music source
	// that landed in the voice lane) kept the slot warm.
	mu.Lock()
	old := slots[slot]
	c := &client{conn: uc, ch: ch, rate: rate, lastData: time.Now(), env: 0, envTgt: 1}
	slots[slot] = c
	if old != nil {
		old.dead = true
	}
	mu.Unlock()
	if old != nil {
		_ = old.conn.Close()
		logf("preempt client ch=%d rate=%d -> new ch=%d rate=%d", old.ch, old.rate, ch, rate)
	}
	logf("client start ch=%d rate=%d", ch, rate)
	go c.readLoop(br)
}

func acceptLoop(ln *net.UnixListener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		go handleConn(conn)
	}
}

// writerLoop owns the persistent aplay child and feeds it output chunks.
func writerLoop(pcmCh chan []byte) {
	for {
		cmd := exec.Command("/usr/bin/aplay", "-q", "-D", "default", "-t", "raw",
			"-f", "S16_LE", "-c", "2", "-r", "48000", "-B", "100000", "-F", "25000")
		cmd.Env = append(os.Environ(), "ALSA_CONFIG_PATH="+alsaConf)
		cmd.Stderr = os.Stderr
		stdin, err := cmd.StdinPipe()
		if err != nil {
			time.Sleep(500 * time.Millisecond)
			continue
		}
		if err := cmd.Start(); err != nil {
			logf("aplay start: %v", err)
			time.Sleep(500 * time.Millisecond)
			continue
		}
		if pf, ok := stdin.(*os.File); ok {
			// F_SETPIPE_SZ = 1031: small pipe => low latency, fast release
			_, _, _ = syscall.Syscall(syscall.SYS_FCNTL, pf.Fd(), 1031, 4096)
		}
		logf("aplay started pid=%d", cmd.Process.Pid)
		for chunk := range pcmCh {
			if _, err := stdin.Write(chunk); err != nil {
				break
			}
		}
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		logf("aplay exited, restarting")
		time.Sleep(200 * time.Millisecond)
	}
}

func run() {
	// truncate log if it grows too big
	if st, err := os.Stat(logPath); err == nil && st.Size() > 128*1024 {
		_ = os.WriteFile(logPath, nil, 0644)
	}
	_ = os.Remove(sockPath)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		logf("listen: %v", err)
		os.Exit(1)
	}
	_ = os.Chmod(sockPath, 0666)
	logf("audiod started pid=%d", os.Getpid())
	go pollVolume()
	go acceptLoop(ln)

	pcmCh := make(chan []byte, 2)
	go writerLoop(pcmCh)

	fadeStep := 1.0 / float64(outRate*8/1000)   // 8 ms fade in/out per stream
	rampSamples := float64(outRate * 35 / 1000) // 35 ms volume ramp

	curGain := gainFor(int(atomic.LoadInt64(&targetVol)))
	buf := make([]int16, chunkFrames*outCh)
	out := make([]byte, chunkFrames*outCh*2)

	for {
		mu.Lock()
		v := slots[voiceSlot]
		m := slots[musicSlot]
		// 音乐被语音冻结期间，其生产者被背压阻塞（按设计不读 socket），
		// lastData 不更新；若语音持续超过 stallLimit，解冻后会被误判 stalled 丢弃。
		// 冻结期间续上活跃时间，给解冻后的续传留出 stallLimit 宽限。
		if v != nil && m != nil {
			m.lastData = time.Now()
		}
		mu.Unlock()

		// voice lane always wins while a voice stream exists; music waits.
		c := v
		if c == nil {
			c = m
		}

		tg := gainFor(int(atomic.LoadInt64(&targetVol)))
		step := (tg - curGain) / rampSamples

		if c == nil {
			// snap gain while idle so a new client never starts with the
			// previous client's gain (old code kept it -> loud blip at start)
			curGain = tg
			for i := range buf {
				buf[i] = 0
			}
		} else {
			mu.Lock()
			pcm := c.pcm
			rate := c.rate
			eof := c.eof
			lastData := c.lastData
			mu.Unlock()
			total := len(pcm) / 2

			// safety valve: a stream that went silent without EOF must not
			// block the other lane forever
			if !eof && time.Since(lastData) > stallLimit {
				mu.Lock()
				slot := slotOf(c.ch)
				if slots[slot] == c {
					slots[slot] = nil
					c.dead = true
				}
				mu.Unlock()
				_ = c.conn.Close()
				logf("client stalled, dropped ch=%d rate=%d", c.ch, c.rate)
				curGain = tg
				for i := range buf {
					buf[i] = 0
				}
			} else {
				adv := float64(rate) / float64(outRate)
				rpos := c.rpos
				for f := 0; f < chunkFrames; f++ {
					// per-stream envelope
					if c.env < c.envTgt {
						c.env += fadeStep
						if c.env > c.envTgt {
							c.env = c.envTgt
						}
					} else if c.env > c.envTgt {
						c.env -= fadeStep
						if c.env < c.envTgt {
							c.env = c.envTgt
						}
					}
					curGain += step
					g := curGain * c.env
					if total == 0 {
						buf[f*2], buf[f*2+1] = 0, 0
						continue
					}
					i0 := int(rpos)
					if i0 < 0 {
						i0 = 0
					}
					var l, r float64
					advance := true
					if i0 >= total {
						if eof {
							// hold the last sample during fade-out
							j := total - 1
							l, r = float64(pcm[j*2]), float64(pcm[j*2+1])
						} else {
							// starved while the stream is still open: keep
							// silent and hold rpos until more PCM arrives
							l, r = 0, 0
							advance = false
						}
					} else {
						frac := rpos - float64(i0)
						j := i0 + 1
						if j >= total {
							if eof {
								j = i0
								frac = 0
							} else {
								j = i0
							}
						}
						l = float64(pcm[i0*2])*(1-frac) + float64(pcm[j*2])*frac
						r = float64(pcm[i0*2+1])*(1-frac) + float64(pcm[j*2+1])*frac
					}
					lv := int(math.Round(l * g))
					rv := int(math.Round(r * g))
					if lv > 32767 {
						lv = 32767
					} else if lv < -32768 {
						lv = -32768
					}
					if rv > 32767 {
						rv = 32767
					} else if rv < -32768 {
						rv = -32768
					}
					buf[f*2], buf[f*2+1] = int16(lv), int16(rv)
					if advance {
						rpos += adv
					}
				}

				// stream reached its end: fade out, then release the lane
				if eof && int(rpos) >= total-1 {
					c.envTgt = 0
				}

				mu.Lock()
				c.rpos = rpos
				total2 := len(c.pcm) / 2
				head := int(rpos) - 2
				// never compact past the end (rpos can overshoot by < 1 frame)
				if head > 24000 && head < total2-1 {
					keep := make([]int16, len(c.pcm)-head*2)
					copy(keep, c.pcm[head*2:])
					c.pcm = keep
					c.rpos -= float64(head)
				}
				released := false
				if c.eof && c.envTgt == 0 && c.env <= 0 && int(c.rpos) >= len(c.pcm)/2-1 {
					slot := slotOf(c.ch)
					if slots[slot] == c {
						slots[slot] = nil
						c.dead = true
						released = true
					}
				}
				mu.Unlock()
				if released {
					_ = c.conn.Close()
					logf("client done ch=%d rate=%d", c.ch, c.rate)
				}
			}
		}

		// pack to little-endian bytes
		for i, s := range buf {
			out[i*2] = byte(uint16(s))
			out[i*2+1] = byte(uint16(s) >> 8)
		}
		pcmCh <- out
		out = make([]byte, chunkFrames*outCh*2)
	}
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "stop" {
		os.Remove(sockPath)
		return
	}
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sig
		os.Remove(sockPath)
		os.Exit(0)
	}()
	run()
}
