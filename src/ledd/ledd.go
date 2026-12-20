// ledd (Go) — LED ring daemon for dingdong mini2, feature-equivalent to the
// C version (tools/daemons/ledd.c) plus a wake-yellow flash:
//
//   - ring off after Wi-Fi connects
//   - /tmp/led_wake touched by waked/keyd on a wake hit -> yellow flash ~1.3 s
//     (immediate "I heard you" feedback before xiaozhi connects)
//   - xiaozhi connecting -> yellow blink, listening -> blue comet,
//     thinking -> purple comet, speaking -> green breathe
//   - music -> orange comet, alarm -> red breathe
//
// Kernel LED protocol (/dev/leds_control):
//   12-byte header [delay(10ms), repeat(0=forever), nframes, mode(1=stop)]
//   followed by nframes * 36 bytes (12 LEDs x RGB, hardware order BGR).
// Enable gpio: /sys/bus/i2c/devices/1-003f/leds_en (1=on, 0=off).
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	ledsEn   = "/sys/bus/i2c/devices/1-003f/leds_en"
	ledDev   = "/dev/leds_control"
	apiBase  = "http://127.0.0.1:8080"
	logPath  = "/data/opt/ledd.log"
	wakeFlag = "/tmp/led_wake"
	wakeMs   = 1300
	stopFlag = "/tmp/led_stop" // touched by keyd moon key (and /aistop) -> red flash
	stopMs   = 750
	redHold  = 750 // red double-flash after xiaozhi conversation ends
	// mcpgo (external music tool) keeps this file's mtime fresh while streaming:
	// music mode = orange comet overrides xiaozhi states, no red flash on exit.
	musicFlag   = "/tmp/led_music"
	musicFreshMs = 1500
)

var cli = &http.Client{Timeout: 800 * time.Millisecond}

func logmsg(format string, a ...interface{}) {
	if st, err := os.Stat(logPath); err == nil && st.Size() > 65536 {
		_ = os.Rename(logPath, logPath+".old")
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "[%s] %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, a...))
}

func setEn(v int) {
	c := byte('0')
	if v != 0 {
		c = '1'
	}
	// raw syscall: the sysfs/LED kernel handlers may return 0 bytes written
	// on success, which Go's os.File.Write treats as an error.
	fd, err := syscall.Open(ledsEn, syscall.O_WRONLY, 0)
	if err != nil {
		return
	}
	_, _ = syscall.Write(fd, []byte{c})
	_ = syscall.Close(fd)
}

func sendFrames(delay, repeat, nframes, mode int, data []byte) error {
	ln := 12 + nframes*36
	if ln > 0x2000 || delay <= 0 || nframes > 0xff {
		return fmt.Errorf("bad frame")
	}
	buf := make([]byte, ln)
	buf[0] = byte(delay)
	buf[1] = byte(repeat)
	buf[2] = byte(nframes)
	buf[3] = byte(mode)
	if nframes > 0 && data != nil {
		copy(buf[12:], data[:nframes*36])
	}
	// raw syscall: the LED kernel driver's write() handler returns 0 on
	// success (not len(buf)); C's send_frames only checks w < 0. Go's
	// os.File.Write reports that as "unexpected EOF".
	fd, err := syscall.Open(ledDev, syscall.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = syscall.Write(fd, buf)
	_ = syscall.Close(fd)
	return err
}

func ledsOff() {
	z := make([]byte, 36)
	_ = sendFrames(35, 1, 1, 0, z) // one-shot black frame
	_ = sendFrames(1, 0, 0, 1, nil) // stop timer
	setEn(0)
}

const (
	stOff = iota
	stWake
	stStop
	stMusic
	stAlarm
	stXzListen
	stXzThink
	stXzSpeak
	stXzConnect
)

func stateName(s int) string {
	switch s {
	case stWake:
		return "wake-yellow"
	case stStop:
		return "stop-red"
	case stMusic:
		return "music"
	case stAlarm:
		return "alarm"
	case stXzListen:
		return "xz-listening"
	case stXzThink:
		return "xz-thinking"
	case stXzSpeak:
		return "xz-speaking"
	case stXzConnect:
		return "xz-connecting"
	default:
		return "off"
	}
}

func getJSON(path string, dst interface{}) error {
	resp, err := cli.Get(apiBase + path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(dst)
}

func wakeRecent() bool {
	st, err := os.Stat(wakeFlag)
	if err != nil {
		return false
	}
	age := time.Since(st.ModTime())
	return age >= 0 && age < wakeMs*time.Millisecond
}

func stopRecent() bool {
	st, err := os.Stat(stopFlag)
	if err != nil {
		return false
	}
	age := time.Since(st.ModTime())
	return age >= 0 && age < stopMs*time.Millisecond
}

// musicRecent reports whether mcpgo is streaming music right now (heartbeat file fresh).
func musicRecent() bool {
	st, err := os.Stat(musicFlag)
	if err != nil {
		return false
	}
	age := time.Since(st.ModTime())
	return age >= 0 && age < musicFreshMs*time.Millisecond
}

// detectState returns the LED state plus whether a xiaozhi session is active
// (connecting/listening/thinking/speaking) and whether /xiaozhi answered.
// Priority: alarm > music mode (alarm player or mcpgo heartbeat) > xiaozhi state.
func detectState() (int, bool, bool) {
	state := stOff
	alarm := false
	music := musicRecent()
	var s struct {
		IsAlarm  *bool `json:"isAlarm"`
		IsStop   *bool `json:"isStop"`
		IsPaused *bool `json:"isPaused"`
	}
	if getJSON("/status", &s) == nil {
		alarm = s.IsAlarm != nil && *s.IsAlarm
		playing := s.IsStop != nil && !*s.IsStop && s.IsPaused != nil && !*s.IsPaused
		if alarm {
			state = stAlarm
		} else if playing || music {
			state = stMusic
		}
	} else if music {
		state = stMusic
	}
	xzActive, xzOK := false, false
	var x struct {
		Status struct {
			State string `json:"state"`
		} `json:"status"`
	}
	if getJSON("/xiaozhi", &x) == nil {
		xzOK = true
		xs := stOff
		switch x.Status.State {
		case "", "idle":
		case "listening":
			xs = stXzListen
			xzActive = true
		case "thinking":
			xs = stXzThink
			xzActive = true
		case "speaking":
			xs = stXzSpeak
			xzActive = true
		default:
			xs = stXzConnect
			xzActive = true
		}
		// 播放模式（mcpgo 正在放）亮音乐灯，不被小智说话/收场过程盖掉；闹钟仍最优先
		if xs != stOff && !(music && !alarm) {
			state = xs
		}
	}
	return state, xzActive, xzOK
}

func comet(nframes, r, g, b, tail, dir int) []byte {
	lv := []int{255, 150, 88, 48, 24, 10}
	if tail > 5 {
		tail = 5
	}
	fr := make([]byte, nframes*36)
	for f := 0; f < nframes; f++ {
		px := fr[f*36:]
		head := f % 12
		if dir <= 0 {
			head = (12 - (f % 12)) % 12
		}
		for t := 0; t <= tail; t++ {
			idx := ((head-t*dir)%12 + 12) % 12
			k := lv[t]
			px[idx*3+0] = byte(b * k / 255) // hardware order BGR
			px[idx*3+1] = byte(g * k / 255)
			px[idx*3+2] = byte(r * k / 255)
		}
	}
	return fr
}

func breathe(nframes, r, g, b, minp, maxp int) []byte {
	fr := make([]byte, nframes*36)
	half := nframes / 2
	for f := 0; f < nframes; f++ {
		k := f
		if f >= half {
			k = nframes - 1 - f
		}
		lev := maxp
		if half > 0 {
			lev = minp + (maxp-minp)*k/half
		}
		px := fr[f*36:]
		for i := 0; i < 12; i++ {
			px[i*3+0] = byte(b * lev / 255)
			px[i*3+1] = byte(g * lev / 255)
			px[i*3+2] = byte(r * lev / 255)
		}
	}
	return fr
}

func blink(nframes, r, g, b, on, off int) []byte {
	fr := make([]byte, nframes*36)
	for f := 0; f < nframes; f++ {
		lev := off
		if f < nframes/2 {
			lev = on
		}
		px := fr[f*36:]
		for i := 0; i < 12; i++ {
			px[i*3+0] = byte(b * lev / 255)
			px[i*3+1] = byte(g * lev / 255)
			px[i*3+2] = byte(r * lev / 255)
		}
	}
	return fr
}

// strobe: alternating on/off frames (fast red flashes for stop / end of talk)
func strobe(nframes, r, g, b int) []byte {
	fr := make([]byte, nframes*36)
	for f := 0; f < nframes; f++ {
		lev := 0
		if f%2 == 0 {
			lev = 255
		}
		px := fr[f*36:]
		for i := 0; i < 12; i++ {
			px[i*3+0] = byte(b * lev / 255)
			px[i*3+1] = byte(g * lev / 255)
			px[i*3+2] = byte(r * lev / 255)
		}
	}
	return fr
}

func applyState(state int) error {
	if state == stOff {
		ledsOff()
		return nil
	}
	var fr []byte
	var n, delay int
	switch state {
	case stWake, stXzConnect:
		// yellow fast blink: "heard you, connecting" (wake response)
		n = 6
		delay = 7
		fr = blink(n, 255, 200, 0, 255, 50)
	case stStop:
		// red double-flash: on/off/on/off, 2 flashes (~0.6s once)
		n = 4
		delay = 15
		fr = strobe(n, 255, 25, 15)
	case stMusic:
		n = 12
		delay = 9
		fr = comet(n, 255, 150, 30, 5, 1)
	case stAlarm:
		n = 12
		delay = 5
		fr = breathe(n, 255, 30, 20, 30, 255)
	case stXzListen:
		n = 12
		delay = 9
		fr = comet(n, 0, 190, 255, 5, 1)
	case stXzThink:
		n = 12
		delay = 5
		fr = comet(n, 150, 60, 255, 5, -1)
	case stXzSpeak:
		n = 16
		delay = 8
		fr = breathe(n, 40, 230, 120, 25, 255)
	}
	if fr == nil {
		return fmt.Errorf("bad state %d", state)
	}
	setEn(1)
	rep := 0 // loop forever for steady states
	if state == stStop {
		rep = 1 // play the double-flash exactly once
	}
	return sendFrames(delay, rep, n, 0, fr)
}

func ifaceHasIP(name string) bool {
	it, err := net.InterfaceByName(name)
	if err != nil {
		return false
	}
	addrs, err := it.Addrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && !ipn.IP.IsLinkLocalUnicast() {
			return true
		}
	}
	return false
}

func main() {
	signal.Ignore(syscall.SIGPIPE)
	var stop int32
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sig
		atomic.StoreInt32(&stop, 1)
	}()

	// Start from dark: kills the kernel driver boot animation.
	ledsOff()
	// Ring off once Wi-Fi is connected; wait for wlan0 IP explicitly (max 30s).
	for i := 0; i < 60 && atomic.LoadInt32(&stop) == 0; i++ {
		if ifaceHasIP("wlan0") {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	ledsOff()

	applied := -1
	logmsg("started, wlan0 ip=%v", ifaceHasIP("wlan0"))
	prevActive, prevOK := false, false
	var redUntil time.Time
	for atomic.LoadInt32(&stop) == 0 {
		var st int
		if wakeRecent() {
			st = stWake
		} else {
			var active, ok bool
			st, active, ok = detectState()
			if ok {
				if prevOK && prevActive && !active {
					if musicRecent() {
						logmsg("conversation ended -> music mode (no red flash)")
					} else {
						redUntil = time.Now().Add(redHold * time.Millisecond)
						logmsg("conversation ended -> red flash")
					}
				}
				prevActive, prevOK = active, true
			}
			if stopRecent() || time.Now().Before(redUntil) {
				st = stStop
			}
		}
		if st != applied {
			if err := applyState(st); err == nil {
				applied = st
				logmsg("state -> %s", stateName(st))
			} else {
				logmsg("apply %s FAILED: %v", stateName(st), err)
				time.Sleep(500 * time.Millisecond)
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	ledsOff()
}
