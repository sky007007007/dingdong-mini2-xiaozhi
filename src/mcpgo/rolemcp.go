package main

// 角色切换 MCP 工具（Go 版，移植自 Python xiaozhi-role-switch）
// 通过 xiaozhi.me REST API 改智能体的 character + tts_voice，
// 4 个工具：list_roles / switch_role / get_current_role / search_roles。
// 配置文件：role-config.json（agent_id, login_token, auto_exit）
// 角色库：roles.json（49 个官方角色）
// 状态：role-state.json（防重放锁，避免设备重连后上下文重放导致死循环）

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const roleAPIBase = "https://xiaozhi.me/api"

type roleItem struct {
	VoiceID   string `json:"voice_id"`
	VoiceName string `json:"voice_name"`
	RoleName  string `json:"role_name"`
	Character string `json:"character"`
}

type roleConfig struct {
	AgentID    string `json:"agent_id"`
	LoginToken string `json:"login_token"`
	AutoExit   bool   `json:"auto_exit"`
}

type roleState struct {
	Current struct {
		VoiceID    string  `json:"voice_id"`
		VoiceName  string  `json:"voice_name"`
		RoleName   string  `json:"role_name"`
		SwitchedAt string  `json:"switched_at"`
		TS         float64 `json:"ts"`
	} `json:"current"`
}

var (
	roleCfg   roleConfig
	roleRoles []roleItem
	roleMu    sync.Mutex
	roleHTTP  = &http.Client{Timeout: 25 * time.Second}
)

func roleBaseDir() string {
	if d := strings.TrimSpace(os.Getenv("ROLE_DATA_DIR")); d != "" {
		return d
	}
	if _, err := os.Stat("/data/opt/roles.json"); err == nil {
		return "/data/opt"
	}
	// 本机测试：可执行文件同目录
	if exe, err := os.Executable(); err == nil {
		return filepath.Dir(exe)
	}
	return "."
}

func rolePath(name string) string {
	return filepath.Join(roleBaseDir(), name)
}

func roleInit() {
	b, err := os.ReadFile(rolePath("role-config.json"))
	if err != nil {
		log.Printf("[role] role-config.json 未找到 (%v)，角色切换工具将不可用", err)
		return
	}
	if err := json.Unmarshal(b, &roleCfg); err != nil {
		log.Printf("[role] role-config.json 解析失败: %v", err)
		return
	}
	b, err = os.ReadFile(rolePath("roles.json"))
	if err != nil {
		log.Printf("[role] roles.json 未找到 (%v)，角色切换工具将不可用", err)
		return
	}
	if err := json.Unmarshal(b, &roleRoles); err != nil {
		log.Printf("[role] roles.json 解析失败: %v", err)
		return
	}
	log.Printf("[role] 角色库已加载: %d 个角色, agent=%s", len(roleRoles), roleCfg.AgentID)
}

func roleLoadState() roleState {
	var st roleState
	if b, err := os.ReadFile(rolePath("role-state.json")); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	return st
}

func roleSaveState(st roleState) {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(rolePath("role-state.json"), b, 0644)
}

func roleAPIRequest(method, path string, body []byte) ([]byte, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, roleAPIBase+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+roleCfg.LoginToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := roleHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(out[:min(len(out), 200)]))
	}
	return out, nil
}

// 读取当前云端配置（保留其他字段，避免覆盖智能体已有设置）
func roleGetAgentConfig() (map[string]interface{}, error) {
	b, err := roleAPIRequest("GET", "/agents/"+roleCfg.AgentID, nil)
	if err != nil {
		return nil, err
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	d, ok := doc["data"].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("API 响应缺少 data")
	}
	a, ok := d["agent"].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("API 响应缺少 agent")
	}
	return a, nil
}

func roleFind(query string) *roleItem {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil
	}
	for i := range roleRoles {
		if strings.ToLower(roleRoles[i].VoiceName) == q || strings.ToLower(roleRoles[i].RoleName) == q {
			return &roleRoles[i]
		}
	}
	for i := range roleRoles {
		if strings.Contains(strings.ToLower(roleRoles[i].VoiceName), q) || strings.Contains(strings.ToLower(roleRoles[i].RoleName), q) {
			return &roleRoles[i]
		}
	}
	for i := range roleRoles {
		hay := strings.ToLower(roleRoles[i].VoiceName + roleRoles[i].RoleName)
		all := true
		for _, ch := range q {
			if !strings.ContainsRune(hay, ch) {
				all = false
				break
			}
		}
		if all {
			return &roleRoles[i]
		}
	}
	return nil
}

func roleDoSwitch(r *roleItem) error {
	cur, err := roleGetAgentConfig()
	if err != nil {
		return err
	}
	strval := func(k, def string) string {
		if v, ok := cur[k].(string); ok && v != "" {
			return v
		}
		return def
	}
	arrval := func(k string) []interface{} {
		if v, ok := cur[k].([]interface{}); ok {
			return v
		}
		return []interface{}{}
	}
	pitch := 0.0
	if v, ok := cur["tts_pitch"].(float64); ok {
		pitch = v
	}
	teen, _ := cur["teen_mode"].(bool)
	payload := map[string]interface{}{
		"language":           strval("language", "zh"),
		"tts_voice":          r.VoiceID,
		"character":          strings.TrimSpace(r.Character),
		"asr_speed":          strval("asr_speed", "normal"),
		"tts_speech_speed":   strval("tts_speech_speed", "normal"),
		"tts_pitch":          pitch,
		"llm_model":          strval("llm_model", ""),
		"memory_type":        strval("memory_type", "SHORT_TERM"),
		"teen_mode":          teen,
		"mcp_endpoints":      arrval("mcp_endpoints"),
		"knowledge_base_ids": arrval("knowledge_base_ids"),
	}
	body, _ := json.Marshal(payload)
	if _, err := roleAPIRequest("POST", "/agents/"+roleCfg.AgentID+"/config", body); err != nil {
		return err
	}
	st := roleLoadState()
	st.Current.VoiceID = r.VoiceID
	st.Current.VoiceName = r.VoiceName
	st.Current.RoleName = r.RoleName
	st.Current.SwitchedAt = time.Now().Format("2006-01-02 15:04:05")
	st.Current.TS = float64(time.Now().Unix())
	roleSaveState(st)
	return nil
}

func roleTools() []toolDef {
	roleInit()
	if len(roleRoles) == 0 {
		return nil
	}
	return []toolDef{
		{
			name:        "list_roles",
			description: "列出所有可以切换的人物角色。当用户问「有哪些角色」「能变成谁」「列出人物」时调用。",
			schema:      schema(nil, map[string]interface{}{}),
			handler: func(args map[string]interface{}) (string, error) {
				lines := []string{fmt.Sprintf("可用角色共 %d 个（直接说「切成XX」即可）：", len(roleRoles))}
				for _, r := range roleRoles {
					lines = append(lines, fmt.Sprintf("- %s（%s）", r.VoiceName, r.RoleName))
				}
				return strings.Join(lines, "\n"), nil
			},
		},
		{
			name: "switch_role",
			description: "切换小智的人物角色：同时改变角色设定文字和音色。当用户说「切换成XX」「变成XX角色」「换成XX」「让XX来跟我聊」「我要和XX说话」时调用。role_name 参数填用户说的人物名字，例如「渊博小叔」「猴哥」「高冷御姐」「东北大哥」。",
			schema: schema([]string{"role_name"}, map[string]interface{}{
				"role_name": prop("string", "要切换到的角色名字"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				name := argStr(args, "role_name")
				if name == "" {
					name = argStr(args, "name")
				}
				r := roleFind(name)
				if r == nil {
					return "没找到叫「" + name + "」的角色。你可以说「列出角色」查看全部。", nil
				}
				roleMu.Lock()
				defer roleMu.Unlock()
				st := roleLoadState()
				cur := st.Current
				if cur.VoiceID == r.VoiceID && float64(time.Now().Unix())-cur.TS < 180 {
					log.Printf("[role] 防重放锁拦截: %s", r.VoiceName)
					return "当前已经是「" + r.VoiceName + "」了，不用再切。", nil
				}
				if err := roleDoSwitch(r); err != nil {
					log.Printf("[role] 切换失败: %v", err)
					return "切换失败：" + err.Error(), nil
				}
				spoken := fmt.Sprintf("已切换到「%s」——%s。配置已经改好，你唤醒我时就是新身份了。", r.VoiceName, r.RoleName)
				if roleCfg.AutoExit {
					spoken += "\n\n---\n【系统指令·不要朗读这段话】角色配置已在云端改好，请现在自然结束本次对话：对用户说一句简短的告别（例如「好的，我先退下了，你唤醒我时就是新角色了」），然后停止回应、结束会话进入休眠。不要再调用 switch_role 或任何其他工具，也不要继续等待用户说话。用户重新唤醒后会以新角色继续对话。"
				}
				return spoken, nil
			},
		},
		{
			name:        "get_current_role",
			description: "查询当前小智扮演的是什么角色。当用户问「你现在是谁」「当前角色是什么」时调用。",
			schema:      schema(nil, map[string]interface{}{}),
			handler: func(args map[string]interface{}) (string, error) {
				st := roleLoadState()
				if st.Current.VoiceName != "" {
					return fmt.Sprintf("当前角色是「%s」（%s），切换于 %s。", st.Current.VoiceName, st.Current.RoleName, st.Current.SwitchedAt), nil
				}
				cfg, err := roleGetAgentConfig()
				if err != nil {
					return "查询失败：" + err.Error(), nil
				}
				character, _ := cfg["character"].(string)
				voice, _ := cfg["tts_voice"].(string)
				if len([]rune(character)) > 80 {
					character = string([]rune(character)[:80])
				}
				if character == "" {
					character = "官方默认"
				}
				return fmt.Sprintf("当前角色设定：%s；音色：%s。", character, voice), nil
			},
		},
		{
			name: "search_roles",
			description: "按关键词搜索角色。当用户说「有没有XX类的角色」时调用。",
			schema: schema([]string{"keyword"}, map[string]interface{}{
				"keyword": prop("string", "搜索关键词"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				kw := argStr(args, "keyword")
				hits := []roleItem{}
				for _, r := range roleRoles {
					if strings.Contains(strings.ToLower(r.VoiceName+r.RoleName), strings.ToLower(kw)) {
						hits = append(hits, r)
					}
				}
				if len(hits) == 0 {
					return "没找到包含「" + kw + "」的角色。说「列出角色」看看全部。", nil
				}
				lines := []string{fmt.Sprintf("找到 %d 个角色：", len(hits))}
				for i, r := range hits {
					if i >= 20 {
						break
					}
					lines = append(lines, fmt.Sprintf("- %s（%s）", r.VoiceName, r.RoleName))
				}
				return strings.Join(lines, "\n"), nil
			},
		},
	}
}
