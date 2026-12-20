// keyd (Go port) - DingDong mini2 physical button daemon
// Reads /dev/input/event* (evdev) and drives alarm HTTP API on 127.0.0.1:8080.
//
// Button map (this build - independent wake/stop keys):
//   Vol+   (event0 code 115 KEY_VOLUMEUP)  -> /volp
//   Vol-   (event0 code 113 KEY_MUTE)      -> /volm   (mtk-kpd reports MUTE for Vol-)
//   Vol-   (code 114 KEY_VOLUMEDOWN)       -> /volm   (compat)
//   O key  (event1 code 237 Bluetooth)     -> /ai     (WAKE only)
//   Moon   (event1 code 249 powerkey)      -> /aistop + /stop (STOP talk & music)
//   Mic    (code 248 KEY_MICMUTE)          -> /ai     (compat wake)
//
// All events/actions logged to /data/opt/keyd.log (rotates at 64KB).
package main

import (
	"encoding/binary"
	"fmt"
	"net/http"
	"os"
	"sync"
	"time"
)

const (
	apiBase   = "http://127.0.0.1:8080"
	logFile   = "/data/opt/keyd.log"
	eventSize = 24 // sizeof(struct input_event) on arm64: timeval(16)+type(2)+code(2)+value(4)
)

var (
	logMu   sync.Mutex
	dedupMu sync.Mutex
	lastMS  = make(map[uint16]int64)
	client  = &http.Client{Timeout: 1 * time.Second}
)

func logmsg(format string, args ...interface{}) {
	logMu.Lock()
	defer logMu.Unlock()
	if st, err := os.Stat(logFile); err == nil && st.Size() > 65536 {
		_ = os.Rename(logFile, logFile+".old")
	}
	f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	ts := time.Now().Format("2006-01-02 15:04:05")
	fmt.Fprintf(f, "[%s] %s\n", ts, fmt.Sprintf(format, args...))
}

func apiGet(path string) {
	resp, err := client.Get(apiBase + path)
	if err != nil {
		logmsg("apiGet %s ERROR: %v", path, err)
		return
	}
	defer resp.Body.Close()
}

// pauseWaked tells the wake-word daemon to release the microphone before we
// ask xiaozhi to start listening (otherwise xiaozhi's arecord hits EBUSY).
// touchWakeLed marks /tmp/led_wake so ledd flashes yellow at once when a
// physical wake key is pressed.
func touchWakeLed() {
	now := time.Now()
	if f, err := os.OpenFile("/tmp/led_wake", os.O_CREATE|os.O_WRONLY, 0666); err == nil {
		f.Close()
	}
	_ = os.Chtimes("/tmp/led_wake", now, now)
}

// touchStopLed marks /tmp/led_stop so ledd strobes red when the conversation
// is dismissed (moon key).
func touchStopLed() {
	now := time.Now()
	if f, err := os.OpenFile("/tmp/led_stop", os.O_CREATE|os.O_WRONLY, 0666); err == nil {
		f.Close()
	}
	_ = os.Chtimes("/tmp/led_stop", now, now)
}

func pauseWaked() {
	c := &http.Client{Timeout: 900 * time.Millisecond}
	resp, err := c.Get("http://127.0.0.1:18098/pause?ms=4000")
	if err != nil {
		logmsg("pauseWaked ERROR: %v", err)
		return
	}
	resp.Body.Close()
}

// wakeHandoff asks waked to pause any playing music, record that it did, and
// start xiaozhi (/ai). Using the same path as a spoken wake word means the
// music resumes after a normal session but stays paused when xiaozhi is
// dismissed by the server ("退下吧").
func wakeHandoff() {
	c := &http.Client{Timeout: 2500 * time.Millisecond}
	resp, err := c.Get("http://127.0.0.1:18098/handoff")
	if err != nil {
		logmsg("wakeHandoff ERROR: %v -> /ai fallback", err)
		apiGet("/ai")
		return
	}
	resp.Body.Close()
}

func handleKey(code uint16, dev string) {
	why := fmt.Sprintf("%s key %d", dev, code)
	switch code {
	case 115: // KEY_VOLUMEUP
		logmsg("%s -> /volp (volume up)", why)
		apiGet("/volp")
	case 113, 114: // KEY_MUTE / KEY_VOLUMEDOWN
		logmsg("%s -> /volm (volume down)", why)
		apiGet("/volm")
	case 237: // O (circle) button -> WAKE only
		logmsg("%s -> pause waked + handoff (WAKE)", why)
		touchWakeLed()
		pauseWaked()
		wakeHandoff()
	case 249: // moon button -> STOP all: xiaozhi talk + music/web song
		logmsg("%s -> /aistop + /stop (STOP all, red flash)", why)
		touchStopLed()
		apiGet("/aistop")
		apiGet("/stop")
	case 248: // KEY_MICMUTE compat -> WAKE
		logmsg("%s -> pause waked + handoff (WAKE, micmute compat)", why)
		touchWakeLed()
		pauseWaked()
		wakeHandoff()
	default:
		logmsg("%s (unmapped)", why)
	}
}

func listenDevice(path, dev string) {
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return
	}
	defer f.Close()

	buf := make([]byte, eventSize*16)
	for {
		n, err := f.Read(buf)
		if err != nil || n < eventSize {
			if err != nil {
				time.Sleep(100 * time.Millisecond)
			}
			continue
		}
		for off := 0; off+eventSize <= n; off += eventSize {
			typ := binary.LittleEndian.Uint16(buf[off+16:])
			code := binary.LittleEndian.Uint16(buf[off+18:])
			val := int32(binary.LittleEndian.Uint32(buf[off+20:]))
			if typ != 1 { // EV_KEY
				continue
			}
			if val == 0 { // release
				continue
			}
			if val == 2 { // autorepeat
				continue
			}
			now := time.Now().UnixMilli()
			dedupMu.Lock()
			if now-lastMS[code] < 100 { // cross-device dedup
				dedupMu.Unlock()
				continue
			}
			lastMS[code] = now
			dedupMu.Unlock()
			logmsg("%s EV_KEY code=%d value=%d", dev, code, val)
			handleKey(code, dev)
		}
	}
}

func main() {
	n := 0
	for i := 0; i < 8; i++ {
		path := fmt.Sprintf("/dev/input/event%d", i)
		if _, err := os.Stat(path); err != nil {
			continue
		}
		go listenDevice(path, fmt.Sprintf("event%d", i))
		n++
	}
	if n == 0 {
		logmsg("no input devices found")
		return
	}
	logmsg("started (Go), %d input devices; O=WAKE /ai, Moon=STOP /aistop+/stop", n)
	select {} // run forever
}
