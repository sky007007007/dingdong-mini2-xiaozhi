//go:build linux && !app

package xiaozhi

import (
	"encoding/json"
	"errors"
	"strings"

	"workdayAlarmClock/command"
	"workdayAlarmClock/xiaozhi/core"
)

// 工具名与 Android 端保持一致（`module.action` 风格）
const (
	toolPlayer = "self.player.command"
	toolStatus = "self.get_device_status"
)

// toolPlayerDesc 给模型看的命令清单。固件内置点歌/搜歌已停用（音乐统一走外部音乐工具），
// 这里只保留音量、闹钟和小智开关，避免云端再让固件自己播网易云歌单。
const toolPlayerDesc = `控制本机的音量、闹钟和小智开关，只能原样发送下面这些命令：
音量加：volp
音量减：volm
设置音量：vol {1-100}
唤醒或打断小智：ai
停止小智：aistop
查询闹钟：alarmlist（返回一行json，格式 {"alarms":[{"time":"0730","types":["1","6"]}]}）
添加闹钟：alarmadd {HHmm} {类型,类型}
删除闹钟：alarmdel {HHmm} {类型,类型}（只删掉对得上的类型）
闹钟时间用24小时制4位数字，例如0730
闹钟类型用半角逗号分隔：1法定工作日 2法定休息日 3仅一次 4每天 5周日 6周一 7周二 8周三 9周四 10周五 11周六，4位数字表示某月某日如0101
删除前先用alarmlist查一下，类型要和已有闹钟对得上才删
注意：本工具不能播放、搜索、暂停、切换或停止歌曲（固件内置音乐已停用）；用户要点歌、放音乐、换歌、关音乐时，必须使用 play_song、next_song、stop_music 等音乐工具。`

// toolStatusDesc 设备状态工具的说明。
const toolStatusDesc = `查询本机的实时状态，用户问电量、有没有在充电、音量多大、IP地址是多少、屏幕亮没亮、还剩多少存储和内存、CPU忙不忙/几核/最高主频、现在几点几分几号星期几时都用它。
不需要参数，返回一行json，例如 {"battery":87,"charging":true,"volume":40,"screen":"on","brightness":3,"ip":"192.168.1.23","storageFreeMB":1024,"memFreeMB":210,"cpuCores":4,"cpuLoadPercent":37,"cpuMaxFreqMHz":1200,"time":"2026-11-17 03:04 周二","playing":false,"version":"1.4.2"}
cpuLoadPercent 是最近一秒的CPU占用百分比（0~100），cpuCores 是核心数，cpuMaxFreqMHz 是最高主频（MHz），version是当前App版本号
电量、CPU 相关读不到时对应字段是 -1`

// deviceTools 暴露给 AI 的工具。Linux 上没有摄像头，所以只有播放器和状态两个。
type deviceTools struct{}

func (deviceTools) Tools() []core.Tool {
	return []core.Tool{
		{
			Name:        toolPlayer,
			Description: toolPlayerDesc,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{
						"type":        "string",
						"description": "完整命令原文，例如 vol 40、volp、ai、aistop、stop 30、alarmlist、alarmadd 0730 1,6",
					},
				},
				"required": []string{"command"},
			},
		},
		{
			Name:        toolStatus,
			Description: toolStatusDesc,
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
	}
}

func (deviceTools) Call(name string, args json.RawMessage) (core.ToolResult, error) {
	switch name {
	case toolPlayer:
		var a struct {
			Command string `json:"command"`
		}
		if len(args) > 0 {
			_ = json.Unmarshal(args, &a)
		}
		// 必须过白名单：模型输出等于外部输入，不能让它拼出 rm/exit 这类命令
		cmd, ok := command.Parse(a.Command)
		if !ok {
			return core.ToolResult{}, errors.New("不支持的播放器命令：" + a.Command)
		}
		if isBuiltinMusicCommand(cmd) {
			return core.ToolResult{}, errors.New("固件内置音乐已停用，请改用 play_song（点歌）、next_song（下一首）、stop_music（停止/关闭音乐）等音乐工具")
		}
		// 这轮要不要收场由播放器说了算：一开始放歌就会通知 xiaozhi 收场
		return core.ToolResult{Text: command.Run(cmd)}, nil
	case toolStatus:
		return core.ToolResult{Text: command.Status()}, nil
	}
	return core.ToolResult{}, errors.New("未知工具：" + name)
}

// builtinMusicCommands 固件内置播放器的点歌/控歌命令，已从语音侧停用。
// 这些命令会播放固件自带的网易云歌单，统一改由 mcpgo 的 play_song/next_song/stop_music 负责；
// 闹钟响铃、本地 HTTP 接口和按键仍直接走 command.Run/player，不受这里影响。
func isBuiltinMusicCommand(cmd string) bool {
	switch cmd {
	case "1key", "pause", "resume", "next", "prev", "like", "nowplay":
		return true
	}
	for _, prefix := range []string{"playmusic ", "playlist ", "search ", "play "} {
		if strings.HasPrefix(cmd, prefix) {
			return true
		}
	}
	return false
}
