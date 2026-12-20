// logfilter (Go port) - drop high-frequency GIN access-log lines for the
// polled endpoints (/status, /xiaozhi) from alarm's stdout/stderr before
// writing to alarm.log. All other lines pass through flushed line-by-line.
package main

import (
	"bufio"
	"io"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

// 用户语音说"退下"时，云端小智偶尔只回一句告别（如"我这就退下啦，拜拜"）
// 却不关闭 WebSocket，本地停在 listening 继续监听。logfilter 逐行看 alarm 输出：
// 见到用户说退下 → 置 pending；若之后出现"服务端关闭连接/-> idle"说明云端正常收了；
// 若反而出现"-> listening"（播报结束回到聆听）或 10 秒兜底，就本地调 /aistop 结束会话。
var (
	dismissActive int32
	dismissGen    int64
)

var dismissWords = []string{"退下", "退一下", "退出", "退了吧", "拜拜", "再见"}

func isDismissLine(line string) bool {
	if !strings.Contains(line, "ECHO 你") {
		return false
	}
	for _, k := range dismissWords {
		if strings.Contains(line, k) {
			return true
		}
	}
	return false
}

func armDismiss() {
	atomic.StoreInt32(&dismissActive, 1)
	g := atomic.AddInt64(&dismissGen, 1)
	go func() {
		time.Sleep(10 * time.Second)
		if atomic.LoadInt32(&dismissActive) == 1 && atomic.LoadInt64(&dismissGen) == g {
			atomic.StoreInt32(&dismissActive, 0)
			aiStop()
		}
	}()
}

func disarmDismiss() {
	atomic.StoreInt32(&dismissActive, 0)
}

func aiStop() {
	c, err := net.DialTimeout("tcp", "127.0.0.1:8080", 400*time.Millisecond)
	if err != nil {
		return
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(800 * time.Millisecond))
	_, _ = io.WriteString(c, "GET /aistop HTTP/1.0\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")
	_, _ = io.Copy(io.Discard, io.LimitReader(c, 4096))
}

// stopMusic: whenever anyone calls /aistop (xiaozhi stop), also stop the web
// music player (/stop).  Triggered from the GIN line alarm prints after the
// /aistop handler returns.
func stopMusic() {
	c, err := net.DialTimeout("tcp", "127.0.0.1:8080", 300*time.Millisecond)
	if err != nil {
		return
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(500 * time.Millisecond))
	_, _ = io.WriteString(c, "GET /stop HTTP/1.0\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")
	_, _ = io.Copy(io.Discard, io.LimitReader(c, 4096))
}

func main() {
	r := bufio.NewReaderSize(os.Stdin, 64*1024)
	w := bufio.NewWriter(os.Stdout)
	for {
		line, err := r.ReadString('\n')
		if len(line) > 0 {
			if !(strings.Contains(line, "[GIN]") && strings.Contains(line, "GET") &&
				(strings.Contains(line, "\"/status\"") || strings.Contains(line, "\"/xiaozhi\""))) {
				w.WriteString(line)
				w.Flush()
			}
			if strings.Contains(line, "[GIN]") && strings.Contains(line, "\"/aistop\"") {
				go stopMusic()
			}
			if isDismissLine(line) {
				armDismiss()
			} else if strings.Contains(line, "服务端关闭连接") || (strings.Contains(line, "小智： 状态") && strings.Contains(line, "-> idle")) {
				disarmDismiss()
			} else if atomic.LoadInt32(&dismissActive) == 1 {
				if strings.Contains(line, "小智： 状态") && strings.Contains(line, "-> listening") {
					disarmDismiss()
					w.WriteString("logfilter: 云端未关闭会话，本地强制结束退下\n")
					w.Flush()
					go aiStop()
				}
			}
		}
		if err != nil {
			if err != io.EOF {
				os.Exit(0)
			}
			return
		}
	}
}
