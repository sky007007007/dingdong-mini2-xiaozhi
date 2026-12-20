package main

// 灯板 MCP 元工具：通过 HTTP 调用公网「2812灯板MCP」网站（JSON-RPC）。
// 网站负责自然语言->图形/颜色生成并经 MQTT 点亮 ESP32 灯板，本文件只做转发。
// 参考 foodmcp.go 的元工具模式，仅暴露 2 个工具，避免小智工具数超限。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"strings"
	"sync"
	"time"
)

const ledHomeURL = "https://led-panel-mcp.app.workbuddy.host/?sharecode=YOUR_SHARECODE"

type ledRPC struct {
	client *http.Client
	mu     sync.Mutex
	id     int
	ready  bool
}

var ledClient = &ledRPC{}

func init() {
	jar, _ := cookiejar.New(nil)
	ledClient.client = &http.Client{Timeout: 30 * time.Second, Jar: jar}
	// 预热会话：GET 主页让网关注入 sharecode cookie（首次调用时执行）
}

// ensureSession GET 主页建立 sharecode 会话；force=true 时强制重新预热。
// 关键：只有真正拿到 200 才标记 ready，否则保持 false 以便后续重试。
func (c *ledRPC) ensureSession(force bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ready && !force {
		return
	}
	home := os.Getenv("LED_MCP_HOME")
	if strings.TrimSpace(home) == "" {
		home = ledHomeURL
	}
	resp, err := c.client.Get(home)
	if err != nil {
		c.ready = false
		return
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	// 只有 2xx 才算预热成功（发布/重启窗口期可能返回 403/5xx）
	c.ready = resp.StatusCode >= 200 && resp.StatusCode < 300
}

func (c *ledRPC) nextID() int { c.mu.Lock(); defer c.mu.Unlock(); c.id++; return c.id }

func (c *ledRPC) call(method string, params map[string]interface{}) (map[string]interface{}, error) {
	c.ensureSession(false)
	url := os.Getenv("LED_MCP_URL")
	if strings.TrimSpace(url) == "" {
		url = "https://led-panel-mcp.app.workbuddy.host/mcp"
	}
	payload := map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      c.nextID(),
		"method":  method,
	}
	if params != nil {
		payload["params"] = params
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	doPost := func() (*http.Response, []byte, error) {
		req, e := http.NewRequest("POST", url, bytes.NewReader(b))
		if e != nil {
			return nil, nil, e
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		resp, e := c.client.Do(req)
		if e != nil {
			return nil, nil, fmt.Errorf("灯板网站网络错误: %v", e)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, raw, nil
	}
	resp, raw, err := doPost()
	if err != nil {
		return nil, err
	}
	// 403 = sharecode cookie 失效/未建立：强制重新预热后重试一次（自愈）
	if resp.StatusCode == 403 {
		c.ensureSession(true)
		resp, raw, err = doPost()
		if err != nil {
			return nil, err
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("灯板网站 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw))[:minLen(string(raw), 200)])
	}
	// 兼容 SSE：取最后一个 data: 的 JSON
	s := strings.TrimSpace(string(raw))
	if strings.HasPrefix(s, "event:") || strings.HasPrefix(s, "data:") {
		last := ""
		for _, ln := range strings.Split(s, "\n") {
			if strings.HasPrefix(ln, "data:") {
				d := strings.TrimSpace(strings.TrimPrefix(ln, "data:"))
				if strings.HasPrefix(d, "{") {
					last = d
				}
			}
		}
		s = last
	}
	if s == "" {
		return nil, nil
	}
	var doc map[string]interface{}
	if err := json.Unmarshal([]byte(s), &doc); err != nil {
		return nil, fmt.Errorf("灯板网站返回非法JSON: %v", err)
	}
	if e, ok := doc["error"].(map[string]interface{}); ok {
		return nil, fmt.Errorf("灯板网站RPC错误: %v", e["message"])
	}
	return doc, nil
}

func minLen(s string, n int) int {
	if len(s) < n { return len(s) }
	return n
}

// 从 JSON-RPC result 中抽取 text 内容
func ledResultText(doc map[string]interface{}) string {
	if doc == nil {
		return "灯板网站无响应"
	}
	res, ok := doc["result"].(map[string]interface{})
	if !ok {
		return fmt.Sprintf("%v", doc)
	}
	if c, ok := res["content"].([]interface{}); ok && len(c) > 0 {
		if m, ok := c[0].(map[string]interface{}); ok {
			if t, ok := m["text"].(string); ok {
				return t
			}
		}
	}
	return fmt.Sprintf("%v", res)
}

func ledMetaTools() []toolDef {
	return []toolDef{
		{
			name: "led_nl",
			description: "[2812灯板·首选] 用一句自然语言控制8x8 LED灯板：说中文即可，网站会先检索在线示例知识库做预热，" +
				"再生成图形/颜色定义并点亮真实灯板，返回数据含『知识库参考』。支持：在中间画个小圆/大圆/三角形/矩形/直线、" +
				"全屏亮红灯/蓝灯、太亮了/暗一点/改成绿色、画爱心/星星/笑脸/箭头/棋盘、来个彩虹/呼吸灯/跑马灯/波浪/贪吃蛇、" +
				"显示任意数字与大小写字母(走标准点阵,线序正确)、按0/1点阵画自定义图形。" +
				"用户任何关于灯板/LED显示的需求，把原话完整放进 text 调用本工具，不要自己拆解。",
			schema: schema([]string{"text"}, map[string]interface{}{
				"text": prop("string", "用户自然语言原话，如『在中间画个蓝色小圆』『全屏亮红灯』『画个爱心』"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				text := argStr(args, "text")
				if strings.TrimSpace(text) == "" {
					return "", fmt.Errorf("请提供要显示的中文描述(text)")
				}
				doc, err := ledClient.call("tools/call", map[string]interface{}{
					"name": "render_nl",
					"arguments": map[string]interface{}{"text": text},
				})
				if err != nil {
					return "", err
				}
				return ledResultText(doc), nil
			},
		},
		{
			name: "led_control",
			description: "[2812灯板·精确] 按指定工具名和参数精确控制灯板。通常优先用 led_nl；需要精确参数时用本工具。" +
				"可用 name: render_nl(text)、draw_shape(shape=circle/triangle/rect/line,size=small/medium/large,color,position,filled)、" +
				"set_color(color)、set_brightness(value)、draw_pattern(name=heart/star/smile/arrow/checker,color,direction)、" +
				"custom_bitmap(rows=8行0/1字符串,color)、show_text(char,color)、" +
				"animate(name=rainbow/breath/marquee/random/wave/bounce/snake/stop,color,speed)、clear_panel、panel_status、describe_capabilities、" +
				"【知识库·公网在线可增删改,优先用led_nl自动预热】kb_status(规模)、kb_search(query,limit:画前先检索示例预热)、" +
				"kb_add(text,keywords,definition,commands:记住新示例)、kb_update(id,...:改示例)、kb_delete(id:删示例)、" +
				"kb_set_font(char,glyph:改字符5x7点阵)、kb_program(id:读用户最初提供的三段MicroPython参考程序原文prog01贪吃蛇/prog02箭头/prog03绘图,不传id返回清单;用户问『参考程序/原始代码/贪吃蛇怎么写/箭头点阵』时必用)。" +
				"用户说『记住/加个示例/改成XX/删掉示例/改字库/看参考程序』时用对应kb工具。",
			schema: schema([]string{"name"}, map[string]interface{}{
				"name":      prop("string", "工具名，见描述"),
				"arguments": map[string]interface{}{"type": "object", "description": "按工具参数填写的对象"},
			}),
			handler: func(args map[string]interface{}) (string, error) {
				name := argStr(args, "name")
				if strings.TrimSpace(name) == "" {
					return "", fmt.Errorf("请提供工具名(name)")
				}
				callArgs, _ := args["arguments"].(map[string]interface{})
				if callArgs == nil {
					callArgs = map[string]interface{}{}
				}
				doc, err := ledClient.call("tools/call", map[string]interface{}{
					"name": name, "arguments": callArgs,
				})
				if err != nil {
					return "", err
				}
				return ledResultText(doc), nil
			},
		},
	}
}
