package main

// volplay — drop-in replacement for /data/opt/aplay on dingdong mini2.
//
// Now a thin client for audiod (/tmp/audiod.sock): parses the aplay args the
// alarm uses, swallows the synthetic wake chime ("电波跳动" beep at hand-off),
// and streams raw S16_LE PCM to audiod, which owns the single persistent
// playback stream (no stream open/close -> no hardware thump), converts
// format/rate, and applies software volume.
//
// If audiod is not reachable (and cannot be started) it falls back to
// spawning /usr/bin/aplay directly so audio still works.

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	sockPath  = "/tmp/audiod.sock"
	realAplay = "/usr/bin/aplay"
	alsaConf  = "/data/opt/asound.conf"
	audiodBin = "/data/opt/audiod"
)

type opts struct {
	ch, rate    int
	file        string
	passthrough bool
	hasBF       bool
	args        []string // flags only (positional input file removed)
}

func parseArgs(args []string) opts {
	o := opts{}
	ok := true
	add := func(a ...string) { o.args = append(o.args, a...) }
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "-q":
			add(a)
		case "-D":
			if i+1 >= len(args) {
				ok = false
			} else {
				add(a, args[i+1])
				i++
			}
		case "-t":
			if i+1 >= len(args) || args[i+1] != "raw" {
				ok = false
			} else {
				add(a, args[i+1])
				i++
			}
		case "-f":
			if i+1 >= len(args) || args[i+1] != "S16_LE" {
				ok = false
			} else {
				add(a, args[i+1])
				i++
			}
		case "-c", "-r":
			if i+1 >= len(args) {
				ok = false
				break
			}
			v, err := strconv.Atoi(args[i+1])
			if err != nil || v <= 0 {
				ok = false
				break
			}
			add(a, args[i+1])
			if a == "-c" {
				o.ch = v
			} else {
				o.rate = v
			}
			i++
		case "-B", "-F":
			o.hasBF = true
			if i+1 >= len(args) {
				ok = false
			} else {
				add(a, args[i+1])
				i++
			}
		case "-d":
			if i+1 >= len(args) {
				ok = false
			} else {
				add(a, args[i+1])
				i++
			}
		default:
			if strings.HasPrefix(a, "-") {
				ok = false
			} else if o.file == "" {
				o.file = a
			} else {
				ok = false
			}
		}
	}
	if o.ch == 0 || o.rate == 0 || !ok {
		o.passthrough = true
	}
	return o
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		if c := ee.ExitCode(); c >= 0 {
			return c
		}
		return 1
	}
	return 1
}

// fallback: behave like the old wrapper (direct aplay, no volume control).
func fallback(o opts, src io.Reader) {
	cargs := append([]string{}, o.args...)
	if !o.hasBF {
		cargs = append(cargs, "-B", "100000", "-F", "25000")
	}
	cmd := exec.Command(realAplay, cargs...)
	cmd.Env = append(os.Environ(), "ALSA_CONFIG_PATH="+alsaConf)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if o.file == "" {
		cmd.Stdin = src
	}
	if err := cmd.Run(); err != nil {
		os.Exit(exitCode(err))
	}
	os.Exit(0)
}

func dialAudiod() (net.Conn, bool) {
	for attempt := 0; attempt < 4; attempt++ {
		c, err := net.DialTimeout("unix", sockPath, 250*time.Millisecond)
		if err == nil {
			return c, true
		}
		if attempt == 0 {
			// try to start the daemon ourselves (detached)
			cmd := exec.Command(audiodBin)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			if err := cmd.Start(); err == nil {
				_ = cmd.Process.Release()
			}
			time.Sleep(120 * time.Millisecond)
		} else {
			time.Sleep(100 * time.Millisecond)
		}
	}
	return nil, false
}

func main() {
	rawArgs := os.Args[1:]
	o := parseArgs(rawArgs)
	if o.passthrough {
		cmd := exec.Command(realAplay, rawArgs...)
		cmd.Env = append(os.Environ(), "ALSA_CONFIG_PATH="+alsaConf)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		os.Exit(exitCode(cmd.Run()))
	}

	var src io.Reader
	if o.file != "" {
		f, err := os.Open(o.file)
		if err != nil {
			fallback(o, os.Stdin)
			return
		}
		defer f.Close()
		src = f
	} else {
		src = os.Stdin
	}

	// Wake chime probe: the alarm plays it as 16k mono raw on stdin and it
	// lasts ~0.13 s.  Buffer the first 0.5 s; if the stream ends inside the
	// probe it is the chime -> swallow silently (no beep, no stream open).
	if o.file == "" && o.ch == 1 && o.rate == 16000 {
		probe := make([]byte, 16000) // 0.5 s
		n := 0
		for n < len(probe) {
			r, err := src.Read(probe[n:])
			n += r
			if err != nil {
				break
			}
		}
		if n < len(probe) {
			return // short stream = wake chime: drop it
		}
		src = io.MultiReader(bytes.NewReader(probe[:n]), src)
	}

	conn, ok := dialAudiod()
	if !ok {
		fallback(o, src)
		return
	}
	uc, _ := conn.(*net.UnixConn)

	sig := make(chan os.Signal, 2)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		<-sig
		conn.Close()
		os.Exit(0)
	}()

	if _, err := fmt.Fprintf(conn, "V1 %d %d\n", o.ch, o.rate); err != nil {
		conn.Close()
		fallback(o, src)
		return
	}
	buf := make([]byte, 8192)
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			if _, werr := conn.Write(buf[:n]); werr != nil {
				conn.Close()
				os.Exit(1)
			}
		}
		if rerr != nil {
			break
		}
	}
	// Input ended: half-close and wait for audiod to finish playing out the
	// buffered tail (mirrors aplay's drain-then-exit behaviour).
	if uc != nil {
		_ = uc.CloseWrite()
	}
	_, _ = io.Copy(io.Discard, conn)
	conn.Close()
}
