// music.go - 音乐点歌工具集（本地解码 + aplay 播放）
// 与车来了工具合并进同一 mcpgo 单体。声音直接从音箱喇叭出，不依赖云端 resources/read。
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hajimehoshi/go-mp3"
)

const (
	kuwoSearchURL  = "https://search.kuwo.cn/r.s"
	kuwoConvertURL = "https://antiserver.kuwo.cn/anti.s"
	musicUA     = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/132 Safari/537.36"
	aplayBin    = "/data/opt/aplay" // softvol 包装脚本；Windows 本机测试时回退 raw aplay
	xzStatusURL = "http://127.0.0.1:8080/xiaozhi" // alarm 自带小智的状态接口
	alarmLogPath = "/data/opt/alarm.log" // alarm 的 GIN 访问日志：/ai /aistop 都会留痕
	// 播放模式：mcpgo 播放期间持续刷新该文件 mtime，ledd 据此亮音乐灯效，
	// waked 据此切到 music 门限，避免音乐声误唤醒小智。
	ledMusicFlag = "/tmp/led_music"
	// 通知 alarm 本轮对话收场（小智退出监听，进入播放模式）。
	alarmPlaybackStartURL = "http://127.0.0.1:8080/playbackstart"
)

// xzSignal 查询 alarm 内置小智的状态信号。
// alarm 暴露了 /ai(唤醒对话) 与 /aistop(闭嘴) 两个 URL，用户/App 触发任意一个时
// 都会更新 status.updatedAt，并把 state 切到 listening(/ai) 或 idle(/aistop)。
// 音乐播放期间只要 updatedAt 变化，就说明发生了对话触发 —— 立即停止音乐。
// 这绕开了云端 MCP 工具调用（云端常把"停"当 barge-in 吞掉，根本不调 stop_music）。
var xzClient = &http.Client{Timeout: 600 * time.Millisecond}

type xzState struct {
	updatedAt int64
	state     string
	running   bool
}

func readXZ() (xzState, bool) {
	resp, err := xzClient.Get(xzStatusURL)
	if err != nil {
		return xzState{}, false
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return xzState{}, false
	}
	var st struct {
		Status struct {
			State     string `json:"state"`
			Running   bool   `json:"running"`
			UpdatedAt int64  `json:"updatedAt"`
		} `json:"status"`
	}
	if json.Unmarshal(b, &st) != nil {
		return xzState{}, false
	}
	return xzState{updatedAt: st.Status.UpdatedAt, state: st.Status.State, running: st.Status.Running}, true
}

// xzTriggered 判断相对播放开始时的基线，用户是否触发了 /ai 或 /aistop。
// baseline 为播放开始时读到的 updatedAt；一旦它变化（且 state 进入 listening，
// 或 running 翻转），即认为发生了对话交互。
func xzTriggered(base xzState, cur xzState) (bool, string) {
	if cur.updatedAt != base.updatedAt {
		return true, fmt.Sprintf("updatedAt %d->%d state=%s", base.updatedAt, cur.updatedAt, cur.state)
	}
	if cur.state == "listening" {
		return true, "state=listening"
	}
	return false, ""
}

// alarmGinTrigger 通过 alarm.log 的 GIN 访问日志捕捉 A 键(/ai) 与 B 键(/aistop) 请求。
// 实测 /aistop 不更新小智 status.updatedAt（小智本就 idle），状态轮询抓不到 B 键；
// 但 GIN 一定记录 `GET "/ai"` / `GET "/aistop"`，这是本地唯一可靠信号。
// 返回："pause"=A键唤醒对话(音乐暂停,保留歌单)；"stop"=B键闭嘴(彻底停止,清空歌单)；""=无触发。
// 同一日志块里若两种都出现，以 stop 优先（"不要再放歌"的意图最强）。
// off 为播放开始时记录的日志字节偏移，每次仅读新增部分，避免全文件扫描。
func alarmLogOffset() int64 {
	if fi, err := os.Stat(alarmLogPath); err == nil {
		return fi.Size()
	}
	return 0
}

func alarmGinTrigger(off *int64) string {
	fi, err := os.Stat(alarmLogPath)
	if err != nil {
		return ""
	}
	if fi.Size() < *off {
		*off = 0 // 日志被轮转/清空，从头扫
	}
	if fi.Size() <= *off {
		return ""
	}
	f, err := os.Open(alarmLogPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	n := fi.Size() - *off
	if n > 1<<20 {
		n = 1 << 20 // 单次最多读 1MB
	}
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, *off); err != nil && err != io.EOF {
		return ""
	}
	*off = fi.Size()
	s := string(buf)
	if strings.Contains(s, `"/aistop"`) {
		return "stop"
	}
	if strings.Contains(s, `"/ai"`) {
		return "pause"
	}
	return ""
}

type song struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Artist   string `json:"artist"`
	Source   string `json:"source"`
	Duration int    `json:"duration"`
	PlayURL  string `json:"url,omitempty"`
}

// ---------- 播放状态（进程管理） ----------
var (
	playMu      sync.Mutex
	playCmd     *exec.Cmd
	playlist    []song
	playIndex   = -1
	playGen     int64 // 每次停止/播放自增，用于取消旧播放协程
	reqSeq      int64 // 每次显式点歌/停止自增（/ai 暂停不算），用于取消下载中的旧请求
	paused    bool  // A键唤醒对话后进入暂停态：歌单保留，对话结束后恢复
	pausedGen int64 // 暂停时的播放代际
	// 点歌时小智正在对话：不下载不播放，记住歌曲信息，对话结束后重新解析 URL 流式播放
	pendingSong  song
	pendingLabel string
	pendingReq   int64
	pendingOK    bool
	activeBody   io.Closer // 当前流式 HTTP 响应体，暂停/停止时立即关闭以中断网络等待
)

func stopCurrent() {
	playMu.Lock()
	playGen++
	reqSeq++ // 显式停止/新点歌：取消仍在下载中的旧播放请求
	paused = false // 显式停止时取消暂停态，不再自动恢复
	pendingOK = false
	if activeBody != nil {
		_ = activeBody.Close()
		activeBody = nil
	}
	if playCmd != nil && playCmd.Process != nil {
		_ = playCmd.Process.Kill()
		_ = playCmd.Wait()
		playCmd = nil
	}
	playMu.Unlock()
	touchLedMusic(false)
}

// startResumeWaiter 在 A 键暂停后启动一个后台协程。
// 它等待小智对话结束：state 从 listening/thinking/speaking 回到 idle 且 running=false，
// 再等一小段静默确认用户不再接着说，然后从暂停位置继续播放歌单的下一首。
// 期间若 B 键 stop 或新点歌导致 playGen 变化，则自动放弃恢复。
func startResumeWaiter(gen int64) {
	go func() {
		// 先等对话真正开始过（listening/speaking），避免刚暂停就误判"已结束"。
		sawDialog := false
		idleSince := time.Time{}
		deadline := time.Now().Add(3 * time.Minute) // 最长等 3 分钟，避免永久悬挂
		for time.Now().Before(deadline) {
			playMu.Lock()
			genChanged := gen != playGen || !paused
			playMu.Unlock()
			if genChanged {
				log.Printf("[music] 恢复等待取消(gen 变化或已显式停止)")
				return
			}
			cur, ok := readXZ()
			if ok {
				if cur.state == "listening" || cur.state == "thinking" || cur.state == "speaking" || cur.running {
					sawDialog = true
					idleSince = time.Time{}
				} else if sawDialog {
					if idleSince.IsZero() {
						idleSince = time.Now()
					} else if time.Since(idleSince) > 1500*time.Millisecond {
						// 对话已结束并静默 1.5s -> 恢复播放下一首
						playMu.Lock()
						if gen != playGen || !paused {
							playMu.Unlock()
							return
						}
						paused = false
						playGen++
						newGen := playGen
						// 点歌时正对话而挂起的歌曲：对话结束后优先播放它（重新解析 URL，酷我直链有时效）
						if pendingOK && pendingReq == reqSeq {
							ps, lbl := pendingSong, pendingLabel
							pendingOK = false
							playMu.Unlock()
							log.Printf("[music] 对话结束 -> 播放挂起的歌曲: %s", lbl)
							u, err := resolveURL(ps)
							if err != nil {
								log.Printf("[music] 挂起歌曲解析失败: %v", err)
								return
							}
							if err := streamPlayFromHTTP(ps, u, lbl, newGen, true); err != nil {
								log.Printf("[music] 挂起歌曲播放失败: %v", err)
							}
							return
						}
						next := playIndex + 1
						if next >= len(playlist) {
							next = 0
						}
						var s song
						hasSong := len(playlist) > 0
						if hasSong {
							playIndex = next
							s = playlist[next]
						}
						playMu.Unlock()
						if !hasSong {
							log.Printf("[music] 对话结束，但歌单已空，不恢复")
							return
						}
						log.Printf("[music] 对话结束 -> 恢复播放下一首: %s - %s", s.Name, s.Artist)
						u, err := resolveURL(s)
						if err != nil {
							log.Printf("[music] 恢复播放解析失败: %v", err)
							return
						}
						_ = downloadAndPlay(s, u, s.Name+" - "+s.Artist, newGen)
						return
					}
				}
			}
			time.Sleep(400 * time.Millisecond)
		}
		log.Printf("[music] 恢复等待超时，放弃自动恢复")
	}()
}

// ---------- 常驻按键监听（不依赖是否正在播放音乐） ----------
// 关键：alarm 自带的网易云音乐逻辑与 mcpgo 是两个独立进程。用户听的歌可能是 alarm 播的
// （mcpgo 此时根本没在播放），若把按键检测放在播放循环里就永远抓不到。
// 故进程启动即开一个常驻协程轮询 alarm.log 的 GIN 访问日志，命中 /ai=/aistop 时
// 同时停 mcpgo 音乐和 alarm 自带音乐（调 alarm 的 /stop）。

// stopAlarmMusic 调 alarm 的 HTTP /stop 停掉它自带的网易云音乐，让出喇叭。
func stopAlarmMusic() {
	client := &http.Client{Timeout: 800 * time.Millisecond}
	resp, err := client.Get("http://127.0.0.1:8080/stop")
	if err != nil {
		log.Printf("[music] 调 alarm /stop 失败: %v", err)
		return
	}
	_ = resp.Body.Close()
	log.Printf("[music] 已调 alarm /stop 停其自带音乐 (status=%d)", resp.StatusCode)
}

// handleKeyStop (B键 /aistop): 停 mcpgo 音乐 + 清空歌单 + 停 alarm 音乐，不恢复。
func handleKeyStop() {
	log.Printf("[music] B键(/aistop 闭嘴) -> 停止音乐(清空歌单)")
	stopCurrent() // 内部会 playGen++ 并 paused=false，使播放写循环中断
	playMu.Lock()
	playlist = nil
	playIndex = -1
	playMu.Unlock()
	stopAlarmMusic()
}

// handleKeyPause (A键 /ai): 停 mcpgo 音乐 + 保留歌单 + 停 alarm 音乐让出喇叭，对话后恢复。
func handleKeyPause() {
	log.Printf("[music] A键(/ai 唤醒对话) -> 暂停音乐(保留歌单)")
	playMu.Lock()
	playGen++
	paused = true
	pausedGen = playGen
	if activeBody != nil {
		_ = activeBody.Close()
		activeBody = nil
	}
	if playCmd != nil && playCmd.Process != nil {
		_ = playCmd.Process.Kill()
		_ = playCmd.Wait()
		playCmd = nil
	}
	startResumeWaiter(pausedGen)
	playMu.Unlock()
	touchLedMusic(false)
	stopAlarmMusic()
}

// startKeyWatcher 进程启动时调用一次，常驻轮询 alarm.log 新增的 /ai /aistop。
// off 从当前日志末尾开始，不重放启动前的历史按键。
func startKeyWatcher() {
	off := alarmLogOffset()
	go func() {
		lastAction := time.Time{}
		for {
			action := alarmGinTrigger(&off)
			if action != "" && time.Since(lastAction) > 1200*time.Millisecond {
				lastAction = time.Now()
				switch action {
				case "stop":
					handleKeyStop()
				case "pause":
					handleKeyPause()
				}
			}
			time.Sleep(300 * time.Millisecond)
		}
	}()
	log.Printf("[music] key watcher started (off=%d)", off)
}

// aplayPath 返回本机可用的 aplay 命令
func aplayPath() string {
	if _, err := os.Stat(aplayBin); err == nil {
		return aplayBin
	}
	if p, err := exec.LookPath("aplay"); err == nil {
		return p
	}
	return "aplay"
}

// writeAplay 把 PCM 写入一个已启动的 aplay stdin（raw S16_LE 44.1k 立体声）。
// 注意必须 -c 2：/data/opt/aplay(volplay) 用声道数区分 audiod 通道，
// -c 1 会被当成语音通道(voice lane)抢占小智 TTS，导致播歌时小智说话卡死；
// -c 2 走音乐通道，小智播报时音乐自动让位、播报完继续，互不打断。
// 调用方负责 cmd.Start()、stdin.Close() 与 cmd.Wait()。
func writeAplay(stdin io.WriteCloser, pcm []byte) error {
	_, err := stdin.Write(pcm)
	return err
}

// startAplay 启动 aplay 子进程并返回其 stdin 管道
func startAplay() (*exec.Cmd, io.WriteCloser, error) {
	cmd := exec.Command(aplayPath(), "-t", "raw", "-f", "S16_LE", "-r", "44100", "-c", "2", "-q")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	return cmd, stdin, nil
}

// streamPlayFromFile 从本地 MP3 文件流式解码播放（-playone 诊断用；点歌已改 HTTP 边下边播）。
func streamPlayFromFile(mp3Path string, gen int64, label string, async bool) error {
	do := func() error {
		defer os.Remove(mp3Path) // 播完或失败都清理临时文件（/data 空间有限）
		f, err := os.Open(mp3Path)
		if err != nil {
			return fmt.Errorf("打开音频失败: %w", err)
		}
		return playDecodedStream(f, gen, label)
	}
	if async {
		go func() {
			if gen != playGen {
				return
			}
			if err := do(); err != nil {
				log.Println("[music] playback error:", err)
			}
		}()
		return nil
	}
	return do()
}

// ---------- 流式播放（HTTP 边下边播，不落盘） ----------
var (
	musicHTTP = &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			ResponseHeaderTimeout: 20 * time.Second,
			IdleConnTimeout:       30 * time.Second,
		},
	}
	errPreviewClip = errors.New("试听片段")
)

// openMusicStream 发起 GET 并预判是否为酷我试听片段（用 Content-Length 粗估时长）。
// 不设整体 Timeout：长音频（相声可达 1 小时）边下边播需要远超 180s 的连接时长。
func openMusicStream(u string, songDur int) (io.ReadCloser, error) {
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", musicUA)
	resp, err := musicHTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("下载失败: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body.Close()
		return nil, fmt.Errorf("下载 HTTP %d", resp.StatusCode)
	}
	// 试听预判：酷我部分版权音频（如喜马拉雅相声）只给 11 秒片段（约 181KB @128k）。
	// 按 128kbps 估算时长(s)≈Content-Length*8/128000；64kbps 老歌会低估一半，阈值取 0.35 防误伤。
	if songDur >= 120 && resp.ContentLength > 0 {
		est := float64(resp.ContentLength) * 8 / 128000
		if est < float64(songDur)*0.35 {
			resp.Body.Close()
			return nil, fmt.Errorf("%w: 估算 %.0fs / 标称 %ds", errPreviewClip, est, songDur)
		}
	}
	return resp.Body, nil
}

// touchLedMusic 更新/删除播放模式标记（mtime 新鲜 = 正在播放音乐）。
func touchLedMusic(on bool) {
	if !on {
		_ = os.Remove(ledMusicFlag)
		return
	}
	now := time.Now()
	if err := os.Chtimes(ledMusicFlag, now, now); err != nil {
		_ = os.WriteFile(ledMusicFlag, []byte("1"), 0644)
	}
}

// notifyPlaybackStart 告诉 alarm 小智本轮对话收场（正在说等这句说完，正在听立刻停）。
// alarm 收到后走 OnPlaybackStart -> 结束本轮 ws 会话，小智退出监听，进入播放模式。
func notifyPlaybackStart() {
	go func() {
		cli := &http.Client{Timeout: 800 * time.Millisecond}
		resp, err := cli.Get(alarmPlaybackStartURL)
		if err != nil {
			log.Printf("[music] 通知 alarm 收场失败: %v", err)
			return
		}
		_ = resp.Body.Close()
		log.Printf("[music] 已通知 alarm 开始播放 -> 结束本轮对话 (status=%d)", resp.StatusCode)
	}()
}

// streamPlayFromHTTP 边下载边流式解码播放（不保存到 /tmp，省 120MB tmpfs 内存盘）。
// async=false 时同步播到结束（-playone 用）。
func streamPlayFromHTTP(s song, u, label string, gen int64, async bool) error {
	body, err := openMusicStream(u, s.Duration)
	if err != nil {
		return err
	}
	if !async {
		return playDecodedStream(body, gen, label)
	}
	go func() {
		if err := playDecodedStream(body, gen, label); err != nil {
			log.Println("[music] playback error:", err)
		}
	}()
	return nil
}

// playDecodedStream 把 MP3 流（文件或 HTTP 响应体）边解码边写入 aplay，内存恒定（8KB 块）。
// go-mp3 对非 Seeker 的 io.Reader 直接顺序解码，不需要整文件，天然支持边下边播。
func playDecodedStream(rc io.ReadCloser, gen int64, label string) error {
	defer func() {
		playMu.Lock()
		if activeBody == rc {
			activeBody = nil
		}
		playMu.Unlock()
		_ = rc.Close()
	}()
	// 已停止/被新点歌抢先：不再开播
	playMu.Lock()
	stale := gen != playGen
	playMu.Unlock()
	if stale {
		return nil
	}
	dec, err := mp3.NewDecoder(rc)
	if err != nil {
		return fmt.Errorf("MP3 解码失败: %w", err)
	}
	sr := dec.SampleRate()
	if sr != 44100 {
		log.Printf("[music] 采样率 %d (非44100，按44100播放可能失真)", sr)
	}
	cmd, stdin, err := startAplay()
	if err != nil {
		return fmt.Errorf("aplay 启动失败: %w", err)
	}
	playMu.Lock()
	if gen != playGen { // aplay 启动期间被停止
		playMu.Unlock()
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil
	}
	playCmd = cmd
	activeBody = rc
	playMu.Unlock()

	log.Printf("[music] playing %s", label)
	// 进入播放模式：亮音乐灯效（/tmp/led_music 心跳），并通知 alarm 让小智退出本轮监听。
	touchLedMusic(true)
	notifyPlaybackStart()
	ledDone := make(chan struct{})
	go func() {
		t := time.NewTicker(350 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ledDone:
				return
			case <-t.C:
				playMu.Lock()
				cur := gen == playGen && playCmd == cmd
				playMu.Unlock()
				if !cur {
					return
				}
				touchLedMusic(true)
			}
		}
	}()
	defer func() {
		close(ledDone)
		playMu.Lock()
		cur := gen == playGen
		playMu.Unlock()
		if cur {
			touchLedMusic(false)
		}
	}()
	// 边解码边写，缓冲仅 8KB×2，内存恒定。
	// 直接输出解码器的立体声 S16（4 字节/帧），不降混，保持原声并走音乐通道。
	src := make([]byte, 8192)
	var carry []byte // 跨块残帧（最多 3 字节），保证写入按 4 字节帧对齐
	total := 0
	stopAplay := func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		playMu.Lock()
		if playCmd == cmd {
			playCmd = nil
		}
		playMu.Unlock()
	}
	for {
		// 按键打断由常驻协程 startKeyWatcher 统一处理（它调 stopCurrent/pauseCurrent 使 gen 变化）。
		// 这里只负责响应 gen 变化：立即中断写循环，避免 kill 后还在写。
		playMu.Lock()
		stopped := gen != playGen
		playMu.Unlock()
		if stopped {
			stopAplay()
			return nil
		}
		n, rerr := dec.Read(src)
		if n > 0 {
			chunk := src[:n]
			if len(carry) > 0 {
				chunk = append(carry, chunk...)
				carry = nil
			}
			aligned := len(chunk) / 4 * 4
			if aligned > 0 {
				if _, werr := stdin.Write(chunk[:aligned]); werr != nil {
					stopAplay()
					playMu.Lock()
					stopped = gen != playGen
					playMu.Unlock()
					if stopped {
						return nil
					}
					return fmt.Errorf("aplay 写入失败: %w", werr)
				}
				total += aligned
			}
			if aligned < len(chunk) {
				carry = append([]byte(nil), chunk[aligned:]...)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			stopAplay()
			playMu.Lock()
			stopped = gen != playGen
			playMu.Unlock()
			if stopped {
				return nil // 停止/暂停时关闭响应体导致的中断，属正常
			}
			return fmt.Errorf("解码读取失败: %w", rerr)
		}
	}
	_ = stdin.Close()
	werr := cmd.Wait()
	playMu.Lock()
	if playCmd == cmd {
		playCmd = nil
	}
	stopped := gen != playGen
	playMu.Unlock()
	log.Printf("[music] finished %s (%d pcm bytes)", label, total)
	if werr != nil && !stopped {
		return fmt.Errorf("aplay 退出异常: %w", werr)
	}
	return nil
}

// playPCM 播放小段 PCM（试音用，数据本就在内存）
func playPCM(pcm []byte, gen int64, label string) {
	go func() {
		playMu.Lock()
		if gen != playGen {
			playMu.Unlock()
			return
		}
		cmd, stdin, err := startAplay()
		if err != nil {
			playMu.Unlock()
			log.Println("[music] aplay start err:", err)
			return
		}
		playCmd = cmd
		playMu.Unlock()
		log.Printf("[music] playing %s (%d bytes)", label, len(pcm))
		werr := writeAplay(stdin, pcm)
		_ = stdin.Close()
		err = cmd.Wait()
		playMu.Lock()
		if playCmd == cmd {
			playCmd = nil
		}
		playMu.Unlock()
		if err != nil && gen == playGen {
			log.Println("[music] aplay exited:", err)
		} else {
			log.Printf("[music] finished %s", label)
		}
		if werr != nil {
			log.Println("[music] aplay write err:", werr)
		}
	}()
}

// ---------- 音源：酷我 ----------
var (
	reKuwoRID    = regexp.MustCompile(`'MUSICRID':'MUSIC_(\d+)'`)
	reKuwoName   = regexp.MustCompile(`'NAME':'([^']*)'`)
	reKuwoArtist = regexp.MustCompile(`'ARTIST':'([^']*)'`)
	reKuwoDur    = regexp.MustCompile(`'DURATION':'([^']*)'`)
)

// kuwoSearch 返回酷我搜索结果。酷我返回 python dict 字面量，按 MUSICRID 切条后正则取字段。
func kuwoSearch(query string, limit int) ([]song, error) {
	params := url.Values{}
	params.Set("all", query)
	params.Set("ft", "music")
	params.Set("itemset", "web_2013")
	params.Set("client", "kt")
	params.Set("pn", "0")
	params.Set("rn", strconv.Itoa(limit))
	params.Set("rformat", "json")
	params.Set("encoding", "utf8")
	body, err := httpGetRawTO(kuwoSearchURL+"?"+params.Encode(), map[string]string{"User-Agent": musicUA}, 12*time.Second)
	if err != nil {
		return nil, err
	}
	// 酷我返回 python dict 字面量。四个字段各取所有出现，按顺序一一对应。
	ids := reKuwoRID.FindAllStringSubmatch(body, -1)
	names := reKuwoName.FindAllStringSubmatch(body, -1)
	artists := reKuwoArtist.FindAllStringSubmatch(body, -1)
	durs := reKuwoDur.FindAllStringSubmatch(body, -1)
	n := len(ids)
	if len(names) < n {
		n = len(names)
	}
	if len(artists) < n {
		n = len(artists)
	}
	out := make([]song, 0, n)
	for i := 0; i < n && len(out) < limit; i++ {
		id := ids[i][1]
		if id == "" {
			continue
		}
		name := cleanMusicText(names[i][1])
		if name == "" {
			name = "未知歌曲"
		}
		artist := cleanMusicText(artists[i][1])
		if artist == "" {
			artist = "未知歌手"
		}
		dur := 0
		if i < len(durs) {
			dur, _ = strconv.Atoi(durs[i][1])
		}
		out = append(out, song{ID: id, Name: name, Artist: artist, Source: "kuwo", Duration: dur})
	}
	return out, nil
}

func kuwoURL(songID string) (string, error) {
	params := url.Values{}
	params.Set("type", "convert_url")
	params.Set("rid", songID)
	params.Set("format", "mp3")
	params.Set("response", "url")
	body, err := httpGetRawTO(kuwoConvertURL+"?"+params.Encode(), map[string]string{"User-Agent": musicUA}, 12*time.Second)
	if err != nil {
		return "", err
	}
	u := strings.TrimSpace(body)
	if strings.HasPrefix(u, "http") {
		return u, nil
	}
	return "", fmt.Errorf("无法解析播放地址: %q", truncStr(u, 80))
}

// neteaseSearch 网易云兜底（JSON 接口，音箱侧可用性略低）
func neteaseSearch(query string, limit int) ([]song, error) {
	params := url.Values{}
	params.Set("s", query)
	params.Set("type", "1")
	params.Set("offset", "0")
	params.Set("limit", strconv.Itoa(limit))
	body, err := httpGetRawTO("https://music.163.com/api/search/get?"+params.Encode(),
		map[string]string{"User-Agent": musicUA, "Referer": "https://music.163.com/"}, 12*time.Second)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Result struct {
			Songs []struct {
				ID      int64  `json:"id"`
				Name    string `json:"name"`
				Artists []struct {
					Name string `json:"name"`
				} `json:"artists"`
				Duration int64 `json:"duration"`
			} `json:"songs"`
		} `json:"result"`
	}
	if err := jsonUnmarshal([]byte(body), &doc); err != nil {
		return nil, err
	}
	out := make([]song, 0, len(doc.Result.Songs))
	for _, s := range doc.Result.Songs {
		artist := "未知歌手"
		if len(s.Artists) > 0 && s.Artists[0].Name != "" {
			artist = cleanMusicText(s.Artists[0].Name)
		}
		out = append(out, song{
			ID: strconv.FormatInt(s.ID, 10), Name: cleanMusicText(s.Name), Artist: artist,
			Source: "netease", Duration: int(s.Duration / 1000),
		})
	}
	return out, nil
}

// 搜索分发：source=all 时依次尝试 kuwo/netease，返回第一个非空
func searchSongs(query, source string, limit int) ([]song, error) {
	if limit <= 0 {
		limit = 8
	}
	order := []string{"kuwo", "netease"}
	if source == "kuwo" || source == "netease" {
		order = []string{source}
	}
	for _, src := range order {
		var rows []song
		var err error
		if src == "kuwo" {
			rows, err = kuwoSearch(query, limit)
		} else {
			rows, err = neteaseSearch(query, limit)
		}
		if err == nil && len(rows) > 0 {
			return rows, nil
		}
		log.Printf("[music] %s 搜索失败或为空: %v", src, err)
	}
	return nil, fmt.Errorf("没有找到「%s」相关的歌曲", query)
}

func resolveURL(s song) (string, error) {
	if s.Source == "netease" {
		return "", fmt.Errorf("网易云直链解析器未在音箱端启用，请改用酷我音源")
	}
	return kuwoURL(s.ID)
}

// cleanMusicText 清理 \uXXXX 转义与 HTML 实体，不动正常中文
var reUnicodeEsc = regexp.MustCompile(`\\u([0-9a-fA-F]{4})`)

func cleanMusicText(s string) string {
	s = strings.ReplaceAll(s, "&nbsp;", " ")
	s = strings.ReplaceAll(s, "\\u0026", "&")
	s = strings.ReplaceAll(s, "\\&", "&")
	s = reUnicodeEsc.ReplaceAllStringFunc(s, func(m string) string {
		v, _ := strconv.ParseUint(m[2:], 16, 32)
		return string(rune(v))
	})
	return strings.TrimSpace(s)
}

func truncStr(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// mp3FileDuration 读取 MP3 实际时长（秒）。go-mp3 解码输出固定 16bit 双声道 (4 字节/帧)。
func mp3FileDuration(path string) (float64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	dec, err := mp3.NewDecoder(f)
	if err != nil {
		return 0, false
	}
	sr := dec.SampleRate()
	l := dec.Length()
	if sr <= 0 || l <= 0 {
		return 0, false
	}
	return float64(l) / float64(4*sr), true
}

// downloadToFile 下载 MP3 到磁盘临时文件（流式写盘，不占大内存）
func downloadToFile(u string) (string, error) {
	client := &http.Client{Timeout: 180 * time.Second}
	req, _ := http.NewRequest("GET", u, nil)
	req.Header.Set("User-Agent", musicUA)
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("下载失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("下载 HTTP %d", resp.StatusCode)
	}
	f, err := os.CreateTemp("", "song-*.mp3")
	if err != nil {
		return "", fmt.Errorf("创建临时文件失败: %w", err)
	}
	path := f.Name()
	n, err := io.Copy(f, resp.Body) // 32KB 缓冲流式写盘，内存恒定
	_ = f.Close()
	if err != nil {
		os.Remove(path)
		return "", fmt.Errorf("下载写盘失败: %w", err)
	}
	if n < 1000 {
		os.Remove(path)
		return "", fmt.Errorf("下载数据过少 (%d bytes)", n)
	}
	log.Printf("[music] downloaded %d bytes -> %s", n, path)
	return path, nil
}

// downloadAndPlay 打开 HTTP 音频流并异步边下边播（不落盘）。
// gen 由调用方锁定传入，播放启动后若 gen 变化（停止/新歌）会立即中断。
func downloadAndPlay(s song, u, label string, gen int64) error {
	return streamPlayFromHTTP(s, u, label, gen, true)
}

// PlayQuerySync 同步播放一首歌（供 -playone 诊断用）：搜索→直链→下载→流式解码→同步播放到结束
func PlayQuerySync(query string) error {
	rows, err := searchSongs(query, "kuwo", 5)
	if err != nil {
		return err
	}
	log.Printf("[playone] search got %d songs", len(rows))
	for i, s := range rows {
		log.Printf("[playone]   %d. %s - %s (%s)", i+1, s.Name, s.Artist, s.ID)
	}
	// 优先挑歌名/歌手与 query 最匹配的（如"周杰伦 青花瓷"要周杰伦版而非 DJ 版）
	best := 0
	for i, s := range rows {
		if strings.Contains(s.Artist, "周杰伦") || (strings.Contains(query, s.Artist) && strings.Contains(query, s.Name)) {
			best = i
			break
		}
	}
	var lastErr error
	for attempt := 0; attempt < len(rows); attempt++ {
		idx := (best + attempt) % len(rows)
		s := rows[idx]
		u, err := resolveURL(s)
		if err != nil {
			lastErr = err
			continue
		}
		label := s.Name + " - " + s.Artist
		log.Printf("[playone] streaming %s (dur=%ds)", label, s.Duration)
		err = streamPlayFromHTTP(s, u, label, playGen, false)
		if err != nil {
			if errors.Is(err, errPreviewClip) {
				log.Printf("[playone] 跳过试听片段 %s（%v）", label, err)
			}
			lastErr = err
			continue
		}
		log.Printf("[playone] finished %s", label)
		return nil
	}
	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("没有可播放的歌曲")
}

// ---------- 工具构造 ----------
func musicTools() []toolDef {
	return []toolDef{
		{
			name: "play_song",
			description: "当用户要求播放某首歌、某个歌手的音乐，或想听相声、小品、评书、戏曲等有声内容时使用此工具。" +
				"自动联网搜索并边下载边流式解码播放，声音直接从音箱喇叭出来。" +
				"用户说'播放周杰伦的青花瓷''来首歌''我要听七里香''放点音乐''播放郭德纲的相声''放个小品''来段评书'时调用。" +
				"只需传 query（歌名/歌手/段子名/关键词），不要编造歌曲链接，也不要用固件自带播放器命令。",
			schema: schema([]string{"query"}, map[string]interface{}{
				"query":  prop("string", "歌名或歌手，如'周杰伦 青花瓷'"),
				"source": propEnum("string", []string{"kuwo", "netease", "all"}, "音源：kuwo(默认,最稳)/netease/all"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				query := strings.TrimSpace(argStr(args, "query"))
				if query == "" {
					return "", fmt.Errorf("请告诉我要播放什么歌")
				}
				source := argStr(args, "source")
				if source == "" {
					source = "kuwo"
				}
				rows, err := searchSongs(query, source, 8)
				if err != nil {
					return "", err
				}
				stopCurrent()
				playMu.Lock()
				myReq := reqSeq // 显式停止/新点歌才会变；/ai 暂停不取消本次下载
				playlist = rows
				playIndex = 0
				paused = false // 新点歌不复用旧的暂停恢复
				playMu.Unlock()

				var lastErr error
				for i, s := range rows {
					playMu.Lock()
					canceled := myReq != reqSeq
					playMu.Unlock()
					if canceled {
						return "", fmt.Errorf("播放已取消")
					}
					u, err := resolveURL(s)
					if err != nil {
						lastErr = err
						continue
					}
					// 直接打开 HTTP 流（边下边播）。openMusicStream 用 Content-Length 预判试听：
					// 酷我部分版权音频（如喜马拉雅相声）只给十几秒试听片段 → 跳过换下一个候选。
					body, err := openMusicStream(u, s.Duration)
					if err != nil {
						if errors.Is(err, errPreviewClip) {
							log.Printf("[music] 跳过试听片段 %s - %s（%v）", s.Name, s.Artist, err)
							lastErr = fmt.Errorf("只找到试听片段")
						} else {
							lastErr = err
						}
						continue
					}
					label := s.Name + " - " + s.Artist
					playMu.Lock()
					if myReq != reqSeq { // 打开流期间被显式停止/新点歌
						playMu.Unlock()
						_ = body.Close()
						log.Printf("[music] 流已打开但请求已被取消: %s", label)
						return "", fmt.Errorf("播放已取消")
					}
					playIndex = i
					if paused {
						// 点歌时小智正在对话（/ai）：不播，记住歌曲，对话结束由恢复协程重新解析并播放
						pendingSong, pendingLabel, pendingReq, pendingOK = s, label, myReq, true
						playMu.Unlock()
						_ = body.Close()
						log.Printf("[music] 对话进行中 -> 挂起待播: %s", label)
						return fmt.Sprintf("好的，正在为你播放：%s（音源：%s）。", label, sourceLabel(s.Source)), nil
					}
					playGen++
					gen := playGen
					playMu.Unlock()
					go func(body io.ReadCloser, gen int64, label string) {
						if err := playDecodedStream(body, gen, label); err != nil {
							log.Println("[music] playback error:", err)
						}
					}(body, gen, label)
					return fmt.Sprintf("好的，正在为你播放：%s（音源：%s）。想换歌说'下一首'，想停就说'关掉音乐'或'别放了'。", label, sourceLabel(s.Source)), nil
				}
				if lastErr != nil {
					return "", fmt.Errorf("没有可播放的版本：%w", lastErr)
				}
				return "", fmt.Errorf("没有可播放的歌曲")
			},
		},
		{
			name:        "search_song",
			description: "仅搜索歌曲/相声/小品等音频列表，不播放。当用户想先看看有哪些歌、要点歌但还没决定、或问'有什么歌'时使用。返回歌名/歌手，用户选定后再用 play_song。",
			schema: schema([]string{"query"}, map[string]interface{}{
				"query":  prop("string", "歌名或歌手关键词"),
				"source": propEnum("string", []string{"kuwo", "netease", "all"}, "音源：kuwo/netease/all"),
				"limit":  prop("integer", "返回条数，默认 8"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				query := strings.TrimSpace(argStr(args, "query"))
				if query == "" {
					return "", fmt.Errorf("请告诉我搜索关键词")
				}
				source := argStr(args, "source")
				if source == "" {
					source = "kuwo"
				}
				limit := 8
				if v := argStr(args, "limit"); v != "" {
					if n, e := strconv.Atoi(v); e == nil && n > 0 {
						limit = n
					}
				}
				rows, err := searchSongs(query, source, limit)
				if err != nil {
					return "", err
				}
				lines := []string{fmt.Sprintf("找到 %d 首：", len(rows))}
				for i, s := range rows {
					lines = append(lines, fmt.Sprintf("%d. %s - %s [%s]", i+1, s.Name, s.Artist, sourceLabel(s.Source)))
				}
				return strings.Join(lines, "\n"), nil
			},
		},
		{
			name:        "get_play_url",
			description: "只解析歌曲的播放直链地址，不触发播放。当只需要链接、或调试播放问题时使用。",
			schema: schema([]string{"query"}, map[string]interface{}{
				"query":  prop("string", "歌名或歌手"),
				"source": propEnum("string", []string{"kuwo", "netease"}, "音源：kuwo/netease，默认 kuwo"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				query := strings.TrimSpace(argStr(args, "query"))
				if query == "" {
					return "", fmt.Errorf("请告诉我歌名")
				}
				source := argStr(args, "source")
				if source == "" {
					source = "kuwo"
				}
				rows, err := searchSongs(query, source, 3)
				if err != nil {
					return "", err
				}
				u, err := resolveURL(rows[0])
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("%s - %s\n%s", rows[0].Name, rows[0].Artist, u), nil
			},
		},
		{
			name:        "next_song",
			description: "播放当前歌单的下一首。用户说'下一首''换一首'时使用。",
			schema:      schema(nil, map[string]interface{}{}),
			handler: func(args map[string]interface{}) (string, error) {
				if len(playlist) == 0 {
					return "", fmt.Errorf("当前没有歌单，请先说'播放某首歌'")
				}
				next := playIndex + 1
				if next >= len(playlist) {
					next = 0
				}
				stopCurrent()
				playMu.Lock()
				gen := playGen
				playMu.Unlock()
				s := playlist[next]
				u, err := resolveURL(s)
				if err != nil {
					// 该首解析失败，顺延
					return "", fmt.Errorf("下一首「%s」解析失败：%w", s.Name, err)
				}
				label := s.Name + " - " + s.Artist
				if err := downloadAndPlay(s, u, label, gen); err != nil {
					return "", err
				}
				playIndex = next
				return fmt.Sprintf("好的，下一首：%s", label), nil
			},
		},
		{
			name: "stop_music",
			description: "停止/暂停当前正在播放的音乐，让喇叭安静下来。" +
				"只要用户表达想让音乐停下来就必须调用本工具，例如：'停止''停''停下''别放了''别唱了''关掉音乐''关闭音乐''把音乐关了''不要音乐了''暂停音乐''静音'。" +
				"注意：用户说'停/停止'时往往是指停止音乐而非仅停止你说话——务必先调用本工具停掉音乐，不要只做口头回应或只停止说话。",
			schema: schema(nil, map[string]interface{}{}),
			handler: func(args map[string]interface{}) (string, error) {
				playMu.Lock()
				active := playCmd != nil && playCmd.Process != nil
				playMu.Unlock()
				stopCurrent()
				log.Printf("[music] stop_music called, active=%v", active)
				return "好的，已停止播放音乐。", nil
			},
		},
		{
			name:        "list_sources",
			description: "列出当前可用的音乐音源。用户问'有哪些音源''支持哪些平台'时使用。",
			schema:      schema(nil, map[string]interface{}{}),
			handler: func(args map[string]interface{}) (string, error) {
				return "当前可用音源：酷我音乐（kuwo，最稳定）；网易云音乐（netease，仅搜索，直链在音箱端未启用）。默认使用 kuwo。", nil
			},
		},
		{
			name:        "selftest_audio",
			description: "播放一段 3 秒测试音。仅在用户说'试音''测试音乐播放'时使用，用于验证音箱能否出声。不需要外部音源。",
			schema:      schema(nil, map[string]interface{}{}),
			handler: func(args map[string]interface{}) (string, error) {
				// 生成 3 秒 440Hz 16-bit 立体声 PCM（L=R，-c 2 走音乐通道）
				const rate, durSec = 44100, 3
				buf := make([]byte, rate*4*durSec)
				for i := 0; i < rate*durSec; i++ {
					v := int16(12000 * sin440(i, rate))
					buf[4*i] = byte(v)
					buf[4*i+1] = byte(v >> 8)
					buf[4*i+2] = byte(v)
					buf[4*i+3] = byte(v >> 8)
				}
				stopCurrent()
				playPCM(buf, playGen, "测试音 440Hz")
				return "正在播放 3 秒测试音，如果音箱出声说明音频链路正常。", nil
			},
		},
	}
}

func sourceLabel(s string) string {
	if s == "netease" {
		return "网易云音乐"
	}
	return "酷我音乐"
}

func sin440(i, rate int) float64 {
	return math.Sin(2 * math.Pi * 440 * float64(i) / float64(rate))
}

// SelftestSync 同步播放测试音（供 -playtest 诊断用），返回 aplay 结果
func SelftestSync() error {
	const rate, durSec = 44100, 2
	buf := make([]byte, rate*4*durSec)
	for i := 0; i < rate*durSec; i++ {
		v := int16(10000 * sin440(i, rate))
		buf[4*i] = byte(v)
		buf[4*i+1] = byte(v >> 8)
		buf[4*i+2] = byte(v)
		buf[4*i+3] = byte(v >> 8)
	}
	cmd := exec.Command(aplayPath(), "-t", "raw", "-f", "S16_LE", "-r", "44100", "-c", "2", "-q")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	_, werr := stdin.Write(buf)
	_ = stdin.Close()
	if werr != nil {
		return werr
	}
	return cmd.Wait()
}

// jsonUnmarshal 复用标准库（此处独立封装便于 music.go 单文件测试）
func jsonUnmarshal(b []byte, v interface{}) error {
	return json.Unmarshal(b, v)
}
