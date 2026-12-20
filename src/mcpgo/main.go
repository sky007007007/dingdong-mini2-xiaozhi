// mcpgo - 小智 MCP 接入点桥接 + 车来了(chelaile)公交工具集
// 单体程序: WebSocket(wss://api.xiaozhi.me/mcp/) ⇄ JSON-RPC, 无需子进程
// 运行环境: 叮咚 mini2 (aarch64 linux) / Windows 测试
package main

import (
	"crypto/aes"
	"crypto/md5"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"bufio"
	"net"
	"os"
	"strings"
	"time"

)

// ---------- chelaile API 常量 (与 chelaile-mcp-server 1.1.0 一致) ----------
const (
	baseDomain   = "https://web.chelaile.net.cn"
	baseURL      = baseDomain + "/api"
	signSalt     = "qwihrnbtmj"
	aesKey       = "FF32AE65FBFD19414EAAFF6291A54B42"
	charLimit    = 25000
	reqTimeout   = 15 * time.Second
	defaultParams = "s\x00h5|wxs\x00wx_app|sign\x001|h5RealData\x001|v\x003.11.28|src\x00weixinapp_cx|ctm_mp\x00mp_wx|vc\x002|favoriteGray\x001|gpstype\x00wgs|geo_type\x00wgs|scene\x001256"
	ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/132.0.0.0 Safari/537.36 MicroMessenger/7.0.20.1781(0x6700143B) NetType/WIFI MiniProgramEnv/Windows WindowsWechat/WMPF WindowsWechat(0x63090a13) UnifiedPCWindowsWechat(0xf254160a) XWEB/18055"
	referer = "https://servicewechat.com/wx71d589ea01ce3321/814/page-frame.html"
)

// ---------- 默认位置:东方明珠 (上海市浦东新区陆家嘴) ----------
// 用户已明确预设:凡涉及"当前位置 / 起点 / 附近"而未显式指定时,一律用这里。
// 坐标为高德 GCJ-02（东方明珠广播电视塔），可用 bus_reverse_geocode / bus_get_nearby_stops 校验。
const (
	defPlace  = "东方明珠"
	defCity   = "上海"
	defCityID = "034"
	defLat    = "31.239666"
	defLng    = "121.499809"
)

// 有序参数对 (JS 对象插入顺序, 签名依赖此顺序)
type kv struct{ k, v string }

func defaultKVs() []kv {
	pairs := strings.Split(defaultParams, "|")
	out := make([]kv, 0, 16)
	for _, p := range pairs {
		i := strings.IndexByte(p, '\x00')
		out = append(out, kv{p[:i], p[i+1:]})
	}
	return out
}

func cryptoSign(pairs []kv) string {
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = fmt.Sprintf("%q=%q", p.k, p.v)
	}
	sum := md5.Sum([]byte(strings.Join(parts, "&") + signSalt))
	return hex.EncodeToString(sum[:])
}

// 带签名 GET, 返回解析后的 data JSON 字符串
func chelaileRequest(path string, extra []kv) (string, error) {
	pairs := append(defaultKVs(), extra...)
	sign := cryptoSign(pairs)
	pairs = append(pairs, kv{"cryptoSign", sign})
	q := make([]string, len(pairs))
	for i, p := range pairs {
		q[i] = url.QueryEscape(p.k) + "=" + url.QueryEscape(p.v)
	}
	u := path + "?" + strings.Join(q, "&")
	body, err := httpGet(u)
	if err != nil {
		return "", err
	}
	return parseEnvelope(body)
}

// requestPlain: 明文 JSON, 取 .data
func chelaileRequestPlain(path string, extra []kv) (string, error) {
	pairs := append(defaultKVs(), extra...)
	q := make([]string, len(pairs))
	for i, p := range pairs {
		q[i] = url.QueryEscape(p.k) + "=" + url.QueryEscape(p.v)
	}
	body, err := httpGet(path + "?" + strings.Join(q, "&"))
	if err != nil {
		return "", err
	}
	var doc map[string]interface{}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return "", fmt.Errorf("plain response not JSON: %v", err)
	}
	data, ok := doc["data"]
	if !ok {
		return "", fmt.Errorf("plain response missing data")
	}
	return marshal(data), nil
}

// requestRaw: 明文 JSON 整体返回 (签名但无加密信封)
func chelaileRequestRaw(path string, extra []kv) (string, error) {
	pairs := append(defaultKVs(), extra...)
	sign := cryptoSign(pairs)
	pairs = append(pairs, kv{"cryptoSign", sign})
	q := make([]string, len(pairs))
	for i, p := range pairs {
		q[i] = url.QueryEscape(p.k) + "=" + url.QueryEscape(p.v)
	}
	body, err := httpGet(path + "?" + strings.Join(q, "&"))
	if err != nil {
		return "", err
	}
	var doc json.RawMessage
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return "", fmt.Errorf("raw response not JSON: %v", err)
	}
	return string(doc), nil
}

func httpGet(u string) (string, error) {
	client := &http.Client{Timeout: reqTimeout}
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Host", "web.chelaile.net.cn")
	req.Header.Set("User-Agent", ua)
	req.Header.Set("xweb_xhr", "1")
	req.Header.Set("Content-Type", "text")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Sec-Fetch-Dest", "empty")
	req.Header.Set("Referer", referer)
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	// 不设 Accept-Encoding, Go 自动加 gzip 并透明解压 (避开 brotli)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	buf := make([]byte, 0, 65536)
	tmp := make([]byte, 32768)
	for {
		n, err := resp.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
	}
	return string(buf), nil
}

// 解析加密信封: 找首个 { 配对, 取 jsonr.data, 若有 encryptResult 则 AES-256-ECB 解密
func parseEnvelope(raw string) (string, error) {
	start := strings.IndexByte(raw, '{')
	if start < 0 {
		return "", fmt.Errorf("upstream response is not JSON")
	}
	depth := 0
	end := -1
	for i := start; i < len(raw); i++ {
		if raw[i] == '{' {
			depth++
		} else if raw[i] == '}' {
			depth--
			if depth == 0 {
				end = i + 1
				break
			}
		}
	}
	if end < 0 {
		return "", fmt.Errorf("upstream JSON not balanced")
	}
	var env struct {
		JSONR struct {
			Data map[string]interface{} `json:"data"`
		} `json:"jsonr"`
	}
	if err := json.Unmarshal([]byte(raw[start:end]), &env); err != nil {
		return "", fmt.Errorf("envelope parse: %v", err)
	}
	data := env.JSONR.Data
	if len(data) == 0 {
		return "", fmt.Errorf("upstream response missing jsonr.data")
	}
	if enc, ok := data["encryptResult"].(string); ok {
		return aesDecryptB64(enc)
	}
	return marshal(data), nil
}

func aesDecryptB64(cipherB64 string) (string, error) {
	cipherData, err := base64.StdEncoding.DecodeString(cipherB64)
	if err != nil {
		return "", fmt.Errorf("encryptResult b64: %v", err)
	}
	block, err := aes.NewCipher([]byte(aesKey))
	if err != nil {
		return "", err
	}
	bs := block.BlockSize()
	if len(cipherData)%bs != 0 {
		return "", fmt.Errorf("ciphertext not block-aligned")
	}
	out := make([]byte, len(cipherData))
	for i := 0; i < len(cipherData); i += bs {
		block.Decrypt(out[i:i+bs], cipherData[i:i+bs])
	}
	// PKCS7 去填充
	if n := len(out); n > 0 {
		pad := int(out[n-1])
		if pad > 0 && pad <= bs && pad <= n {
			ok := true
			for _, b := range out[n-pad:] {
				if int(b) != pad {
					ok = false
					break
				}
			}
			if ok {
				out = out[:n-pad]
			}
		}
	}
	return string(out), nil
}

func marshal(v interface{}) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func truncate(s string) string {
	if len(s) <= charLimit {
		return s
	}
	r := []rune(s)
	if len(r) <= charLimit {
		return s
	}
	return string(r[:charLimit]) + "\n\n…[Response truncated at " + fmt.Sprint(charLimit) + " chars]"
}

// ---------- 工具定义 ----------
type toolDef struct {
	name        string
	description string
	schema      map[string]interface{}
	handler     func(args map[string]interface{}) (string, error)
}

func argStr(args map[string]interface{}, key string) string {
	v, ok := args[key]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	case float64:
		if t == float64(int64(t)) {
			return fmt.Sprintf("%d", int64(t))
		}
		return fmt.Sprintf("%v", t)
	default:
		return fmt.Sprint(v)
	}
}

// argOr 读取参数,缺省时回退到默认值(用于注入默认位置)。
func argOr(args map[string]interface{}, key, def string) string {
	if v := argStr(args, key); v != "" {
		return v
	}
	return def
}

func prop(typ, desc string) map[string]interface{} {
	return map[string]interface{}{"type": typ, "description": desc}
}
func propEnum(typ string, enum []string, desc string) map[string]interface{} {
	return map[string]interface{}{"type": typ, "enum": enum, "description": desc}
}

func schema(required []string, props map[string]interface{}) map[string]interface{} {
	if required == nil {
		required = []string{}
	}
	return map[string]interface{}{
		"type":                 "object",
		"properties":           props,
		"required":             required,
		"additionalProperties": false,
	}
}

var rfProp = propEnum("string", []string{"markdown", "json"}, "Output format: 'markdown' or 'json' (ignored by this port; always compact JSON)")

// kv helpers —— 缺少城市/坐标时自动回退到默认位置(东方明珠)。
// 这样即使小智没做到显式传参,公交查询也不会因为"不知道你在哪"而反问用户。
func cityKV(args map[string]interface{}) []kv {
	city := argOr(args, "city_id", defCityID)
	return []kv{{"cityId", city}, {"localCityId", city}}
}
func geoKV(args map[string]interface{}) []kv {
	lat := argOr(args, "lat", defLat)
	lng := argOr(args, "lng", defLng)
	return []kv{{"lat", lat}, {"lng", lng}, {"geo_lat", lat}, {"geo_lng", lng}}
}

func buildTools() []toolDef {
	return []toolDef{
		{
			name: "bus_list_cities",
			description: "List cities supported by the realtime bus/metro data service (车来了). Use when the user mentions a city and you need its cityId. Args: hot_only (bool, default true) keeps only ~20 top cities.",
			schema: schema(nil, map[string]interface{}{
				"hot_only":        prop("boolean", "Return only the curated hot city set (default true)"),
				"response_format": rfProp,
			}),
			handler: func(args map[string]interface{}) (string, error) {
				extra := []kv{}
				if argStr(args, "hot_only") == "false" {
					extra = append(extra, kv{"hot_only", "false"})
				}
				return chelaileRequestPlain(baseDomain+"/wwd/ncitylist", extra)
			},
		},
		{
			name:        "bus_get_city_config",
			description: "Get a city's operating config (refresh interval cap, 'arriving' threshold). Use after picking cityId to know polling limits. Args: city_id.",
			schema: schema([]string{"city_id"}, map[string]interface{}{
				"city_id": prop("string", "City ID, e.g. '034'"), "response_format": rfProp,
			}),
			handler: func(args map[string]interface{}) (string, error) {
				return chelaileRequest(baseURL+"/bus/cityMaxInterval.action", cityKV(args))
			},
		},
		{
			name:        "bus_reverse_geocode",
			description: "Reverse-geocode lat/lng into province/city/district. Defaults to the user's preset address 东方明珠 if coordinates are omitted. Args (optional): lat, lng.",
			schema: schema(nil, map[string]interface{}{
				"lat": prop("string", "latitude; default = 东方明珠"), "lng": prop("string", "longitude; default = 东方明珠"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				kv2 := append(geoKV(args), kv{"gpsType", "wgs"}, kv{"gpstype", "wgs"}, kv{"geo_type", "wgs"})
				return chelaileRequestRaw(baseURL+"/transfer/transit!getLocationByGps.action", kv2)
			},
		},
		{
			name:        "bus_get_my_location",
			description: "Get the user's home/default location with precise coordinates. The user has permanently set 东方明珠 (Oriental Pearl Tower, Lujiazui, Pudong, Shanghai) as their default address. Use this as the user's current position / trip origin for ALL bus queries. DO NOT ask the user where they are — just call this tool and use the returned lat/lng/city_id.",
			schema: schema(nil, map[string]interface{}{
				"ip": prop("string", "Ignored. Kept for compatibility only; the default location is always returned."),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				// 用户已预设默认地址:东方明珠。直接返回精确坐标,不再做 IP 粗定位、不再提示用户"提供地标"。
				return marshal(map[string]interface{}{
					"name":      defPlace,
					"city":      defCity,
					"city_id":   defCityID,
					"district":  "浦东新区",
					"town":      "陆家嘴街道",
					"lat":       defLat,
					"lng":       defLng,
					"formatted_address": "上海市浦东新区陆家嘴街道世纪大道1号东方明珠",
					"note":      "这是用户预设的默认地址。除非用户明确说了别的地方,否则公交查询一律以这里的坐标作为当前位置/起点,不要再询问用户在哪里坐车。",
				}), nil
			},
		},
		{
			name:        "bus_get_line_detail",
			description: "Get a bus/metro line's full detail: stops with order indexes, realtime first/second bus arrival per stop. Use after bus_search to show arrivals along a line. Args: city_id, line_id (from search), lat/lng optional.",
			schema: schema([]string{"city_id", "line_id"}, map[string]interface{}{
				"city_id": prop("string", "City ID"), "line_id": prop("string", "lineId from bus_search / bus_get_nearby_stops"),
				"lat": prop("string", "Optional WGS-84 latitude"), "lng": prop("string", "Optional WGS-84 longitude"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				kv2 := append(cityKV(args), kv{"lineId", argStr(args, "line_id")})
				kv2 = append(kv2, geoKV(args)...)
				return chelaileRequest(baseURL+"/bus/line!encryptedLineDetail.action", kv2)
			},
		},
		{
			name:        "bus_get_line_route",
			description: "Get a line's stop-marker polyline route (no realtime data). Use to draw/inspect the route. Args: city_id, line_id.",
			schema: schema([]string{"city_id", "line_id"}, map[string]interface{}{
				"city_id": prop("string", "City ID"), "line_id": prop("string", "lineId"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				kv2 := append(cityKV(args), kv{"lineId", argStr(args, "line_id")})
				return chelaileRequest(baseURL+"/bus/line!lineRoute.action", kv2)
			},
		},
		{
			name:        "bus_get_line_realtime",
			description: "Get REALTIME bus positions and arrival predictions for one line as seen from one waiting stop. THE tool for 'when does the bus arrive'. Args: city_id, line_id, target_order (stop order index), station_id (sId), lat, lng.",
			schema: schema([]string{"city_id", "line_id", "target_order", "station_id", "lat", "lng"}, map[string]interface{}{
				"city_id": prop("string", "City ID"), "line_id": prop("string", "lineId"),
				"target_order": prop("string", "Order index of the waiting stop (from line_detail.stations[].order)"),
				"station_id":   prop("string", "sId of the waiting stop"),
				"lat":          prop("string", "WGS-84 latitude (fallback: the stop's wgsLat)"),
				"lng":          prop("string", "WGS-84 longitude (fallback: the stop's wgsLng)"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				to := argStr(args, "target_order")
				kv2 := []kv{{"cshow", "busDetail"}, {"specail", "0"}, {"specialType", "undefined"}}
				kv2 = append(kv2, cityKV(args)...)
				kv2 = append(kv2, kv{"lineId", argStr(args, "line_id")}, kv{"targetOrder", to}, kv{"specialTargetOrder", to},
					kv{"stationId", argStr(args, "station_id")})
				kv2 = append(kv2, geoKV(args)...)
				kv2 = append(kv2, kv{"userId", ""}, kv{"h5Id", ""}, kv{"unionId", ""}, kv{"accountId", ""}, kv{"secret", ""})
				return chelaileRequest(baseURL+"/bus/line!encryptedBusDetail.action", kv2)
			},
		},
		{
			name:        "bus_list_line_buses",
			description: "List all buses currently running on a line relative to a target stop. Use to see where every bus on the line is now. Args: city_id, line_id, target_order, station_name.",
			schema: schema([]string{"city_id", "line_id", "target_order", "station_name"}, map[string]interface{}{
				"city_id": prop("string", "City ID"), "line_id": prop("string", "lineId"),
				"target_order": prop("string", "Order index of the target stop"), "station_name": prop("string", "Display name of the target stop"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				kv2 := append(cityKV(args), kv{"lineId", argStr(args, "line_id")},
					kv{"targetOrder", argStr(args, "target_order")}, kv{"stationName", argStr(args, "station_name")},
					kv{"nextStationName", ""})
				return chelaileRequest(baseURL+"/bus/line!busList.action", kv2)
			},
		},
		{
			name:        "bus_get_timetable",
			description: "Get a line's full departure timetable (first/last bus times per direction). Use for schedule questions, not realtime arrivals. Args: city_id, line_id, line_no, direction (0 or 1).",
			schema: schema([]string{"city_id", "line_id", "line_no", "direction"}, map[string]interface{}{
				"city_id": prop("string", "City ID"), "line_id": prop("string", "lineId"),
				"line_no": prop("string", "Line number/name, e.g. '992'"), "direction": propEnum("string", []string{"0", "1"}, "Direction: 0 or 1"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				kv2 := append(cityKV(args), kv{"lineId", argStr(args, "line_id")}, kv{"lineNo", argStr(args, "line_no")},
					kv{"direction", argStr(args, "direction")}, kv{"tabType", "0"})
				return chelaileRequest(baseURL+"/bus/line!preStartTimetableNew.action", kv2)
			},
		},
		{
			name:        "bus_refresh_lines",
			description: "Refresh realtime statuses of multiple lines+stops at once (batch). Args: city_id, line_stn = 'lineId,stopId,nextId,targetOrder;lineId,stopId,nextId,targetOrder;...' (nextId may be empty).",
			schema: schema([]string{"city_id", "line_stn"}, map[string]interface{}{
				"city_id": prop("string", "City ID"), "line_stn": prop("string", "Quadruple list separated by ';'"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				kv2 := []kv{{"reqSrc", "2"}}
				kv2 = append(kv2, cityKV(args)...)
				kv2 = append(kv2, kv{"lineStn", argStr(args, "line_stn")})
				return chelaileRequest(baseURL+"/bus/line!encryptedTsfRealInfos.action", kv2)
			},
		},
		{
			name:        "bus_search",
			description: "Search a city for bus/metro lines AND stations AND POIs by keyword ('71', '地铁2号线', '人民广场'). Use FIRST to resolve a line name to lineId, or a landmark to coordinates. City defaults to Shanghai (034), the user's preset city — do not ask which city unless they say otherwise. Required: keyword. Optional: city_id.",
			schema: schema([]string{"keyword"}, map[string]interface{}{
				"city_id": prop("string", "City ID; default 034 (Shanghai)"), "keyword": prop("string", "Keyword: line number, station or POI name"),
				"response_format": rfProp,
			}),
			handler: func(args map[string]interface{}) (string, error) {
				kv2 := append(cityKV(args), kv{"key", argStr(args, "keyword")}, kv{"supportPhyStn", "true"})
				return chelaileRequest(baseURL+"/bus/query!nSearch.action", kv2)
			},
		},
		{
			name:        "bus_search_more",
			description: "Paginate bus_search results: type '1' more lines, '2' more stations, '3' more POIs. Args: city_id, keyword, type.",
			schema: schema([]string{"city_id", "keyword", "type"}, map[string]interface{}{
				"city_id": prop("string", "City ID"), "keyword": prop("string", "Same keyword as bus_search"),
				"type": propEnum("string", []string{"1", "2", "3"}, "1=more lines, 2=more stations, 3=more POIs"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				kv2 := append(cityKV(args), kv{"key", argStr(args, "keyword")}, kv{"type", argStr(args, "type")}, kv{"supportPhyStn", "true"})
				return chelaileRequest(baseURL+"/bus/query!searchMore.action", kv2)
			},
		},
		{
			name:        "bus_get_nearby_stops",
			description: "Get bus stops near a coordinate, each with the lines serving it and their realtime arrival status. If the user didn't say where they are, call with NO coordinates — it defaults to the user's preset address 东方明珠. Do not ask the user for their location. Args (all optional): city_id, lat, lng.",
			schema: schema(nil, map[string]interface{}{
				"city_id": prop("string", "City ID; default 034 (Shanghai)"), "lat": prop("string", "latitude; default = 东方明珠"), "lng": prop("string", "longitude; default = 东方明珠"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				kv2 := []kv{{"cityId", argOr(args, "city_id", defCityID)}, {"localCityId", "undefined"}}
				kv2 = append(kv2, geoKV(args)...)
				kv2 = append(kv2, kv{"type", "5"}, kv{"permission", "0"})
				return chelaileRequest(baseURL+"/bus/stop!encryptedHomePage.action", kv2)
			},
		},
		{
			name:        "bus_get_stop_detail",
			description: "Get one stop's detail: all lines serving it with realtime next-bus info. Args: city_id, physical_st_id (from nearby_stops/search); optional namesake_st_id, first_line_id, lat, lng.",
			schema: schema([]string{"city_id", "physical_st_id"}, map[string]interface{}{
				"city_id": prop("string", "City ID"), "physical_st_id": prop("string", "physicalStId of the stop"),
				"namesake_st_id": prop("string", "Optional namesakeStId"), "first_line_id": prop("string", "Optional line to highlight"),
				"lat": prop("string", "Optional WGS-84 latitude"), "lng": prop("string", "Optional WGS-84 longitude"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				kv2 := []kv{{"cityId", argStr(args, "city_id")}, {"localCityId", argStr(args, "city_id")},
					kv{"physicalStId", argStr(args, "physical_st_id")},
					kv{"namesakeStId", argStr(args, "namesake_st_id")},
					kv{"firstLineId", argStr(args, "first_line_id")},
					kv{"stationId", ""},
					kv{"lat", argStr(args, "lat")}, kv{"lng", argStr(args, "lng")},
					kv{"geo_lat", argStr(args, "lat")}, kv{"geo_lng", argStr(args, "lng")},
					kv{"actionState", "1"}, kv{"permission", "0"}}
				return chelaileRequest(baseURL+"/bus/stop!encryptedPhyStnDetail.action", kv2)
			},
		},
		{
			name:        "bus_plan_transit",
			description: "Plan a door-to-door transit route (bus+metro) between two points. The ORIGIN defaults to the user's preset address 东方明珠 — if the user only says where they want to go, omit origin_* and it fills in automatically. Only ask for the destination; never ask where the user is starting from. Required: dest_name, dest_lat, dest_lng. Optional: city_id (default 034), origin_name/origin_lat/origin_lng (default 东方明珠), strategy (0 recommended, 1 fewest transfers, 2 least walking, 3 bus-only shortest).",
			schema: schema([]string{"dest_name", "dest_lat", "dest_lng"}, map[string]interface{}{
				"city_id": prop("string", "City ID; default 034 (Shanghai)"),
				"origin_name": prop("string", "Origin display name; default 东方明珠"), "origin_lat": prop("string", "Origin lat; default = 东方明珠"), "origin_lng": prop("string", "Origin lng; default = 东方明珠"),
				"dest_name": prop("string", "Destination display name"), "dest_lat": prop("string", "Destination lat (GCJ-02)"), "dest_lng": prop("string", "Destination lng (GCJ-02)"),
				"strategy": propEnum("string", []string{"0", "1", "2", "3"}, "0=recommended (default), 1=fewest transfers, 2=least walking, 3=bus-only shortest"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				strategy := argStr(args, "strategy")
				if strategy == "" {
					strategy = "0"
				}
				kv2 := append(cityKV(args),
					kv{"origin_name", argOr(args, "origin_name", defPlace)}, kv{"origin_lat", argOr(args, "origin_lat", defLat)}, kv{"origin_lng", argOr(args, "origin_lng", defLng)},
					kv{"dest_name", argStr(args, "dest_name")}, kv{"dest_lat", argStr(args, "dest_lat")}, kv{"dest_lng", argStr(args, "dest_lng")},
					kv{"gpstype", "gcj"}, kv{"geo_type", "gcj"}, kv{"strategy", strategy},
					kv{"isSelectTime", "0"}, kv{"departure_time", fmt.Sprintf("%d", time.Now().UnixMilli())})
				return chelaileRequest(baseURL+"/transfer/transit!integrate.action", kv2)
			},
		},
	}
}

func httpGetRaw(u string, headers map[string]string) (string, error) {
	return httpGetRawTO(u, headers, reqTimeout)
}

func httpGetRawTO(u string, headers map[string]string, timeout time.Duration) (string, error) {
	client := &http.Client{Timeout: timeout}
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return "", err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	buf := make([]byte, 0, 65536)
	tmp := make([]byte, 32768)
	for {
		n, err := resp.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
	}
	return string(buf), nil
}

// ---------- MCP over WebSocket ----------
func serveSession(endpoint string, tools []toolDef) error {
	conn, err := wsDial(endpoint, ua)
	if err != nil {
		return err
	}
	defer conn.Close()
	log.Println("Successfully connected to WebSocket server")
	type rpcMsg struct {
		ID      json.RawMessage   `json:"id"`
		Method  string            `json:"method"`
		Params  json.RawMessage   `json:"params"`
		Result  json.RawMessage   `json:"result"`
	}
	send := func(v interface{}) error {
		b, _ := json.Marshal(v)
		return conn.WriteText(b)
	}
	for {
		raw, err := conn.ReadText()
		if err != nil {
			return err
		}
		var m rpcMsg
		if err := json.Unmarshal(raw, &m); err != nil {
			log.Println("bad msg:", err)
			continue
		}
		// 全量入站日志（排除心跳）：定位"停止"时云端到底发了什么消息
		if m.Method != "" && m.Method != "ping" {
			ps := string(m.Params)
			if len(ps) > 300 {
				ps = ps[:300] + "..."
			}
			log.Printf("RECV method=%s params=%s", m.Method, ps)
		}
		switch m.Method {
		case "initialize":
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			json.Unmarshal(m.Params, &p)
			pv := p.ProtocolVersion
			if pv == "" {
				pv = "2024-11-05"
			}
			_ = send(map[string]interface{}{
				"jsonrpc": "2.0", "id": m.ID,
				"result": map[string]interface{}{
					"protocolVersion": pv,
					"capabilities":    map[string]interface{}{"tools": map[string]interface{}{}},
					"serverInfo":      map[string]interface{}{"name": "xiaozhi-tools-go", "version": "2.0.0"},
				},
			})
		case "notifications/initialized":
			// no reply
		case "notifications/cancelled":
			// 云端在用户打断（常说"停止/停"）时会取消进行中的请求。
			// 借此连带停掉正在播放的音乐——这样即使 LLM 没调用 stop_music，
			// 只要云端发了取消通知，音乐也能跟着停。
			log.Println("notifications/cancelled -> stop music")
			stopCurrent()
		// no reply
		case "ping":
			_ = send(map[string]interface{}{"jsonrpc": "2.0", "id": m.ID, "result": map[string]interface{}{}})
		case "tools/list":
			list := make([]map[string]interface{}, 0, len(tools))
			for _, t := range tools {
				list = append(list, map[string]interface{}{
					"name":        t.name,
					"description": t.description,
					"inputSchema": t.schema,
				})
			}
			_ = send(map[string]interface{}{
				"jsonrpc": "2.0", "id": m.ID,
				"result": map[string]interface{}{"tools": list},
			})
			log.Println("tools/list replied with", len(list), "tools")
		case "tools/call":
			var p struct {
				Name      string                 `json:"name"`
				Arguments map[string]interface{} `json:"arguments"`
			}
			json.Unmarshal(m.Params, &p)
			text := ""
			isErr := false
			var handled bool
			for _, t := range tools {
				if t.name == p.Name {
					handled = true
					res, err := t.handler(p.Arguments)
					if err != nil {
						text = "ERROR: " + err.Error()
						isErr = true
						log.Printf("tools/call %s ERROR: %v", p.Name, err)
					} else {
						text = truncate(res)
					}
					break
				}
			}
			if !handled {
				text = "ERROR: unknown tool " + p.Name
				isErr = true
			}
			log.Printf("tools/call %s -> %s", p.Name, map[bool]string{true: "error", false: "ok"}[isErr])
			_ = send(map[string]interface{}{
				"jsonrpc": "2.0", "id": m.ID,
				"result": map[string]interface{}{
					"content": []map[string]interface{}{{"type": "text", "text": text}},
					"isError": isErr,
				},
			})
		default:
			// 诊断：把云端发来的未知方法打出来，用于确认"停止"走的是哪条路径
			if m.Method != "" {
				log.Printf("recv method=%s params=%s", m.Method, string(m.Params))
			}
			if len(m.ID) > 0 && string(m.ID) != "null" {
				_ = send(map[string]interface{}{
					"jsonrpc": "2.0", "id": m.ID,
					"error": map[string]interface{}{"code": -32601, "message": "method not found: " + m.Method},
				})
			}
		}
	}
}

// -dialtest: 直接 HTTP 连接端点, 打印响应状态/头, 诊断握手被拒原因
func dialDebug(endpoint string, header http.Header) (*http.Response, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		if u.Scheme == "wss" {
			host += ":443"
		} else {
			host += ":80"
		}
	}
	var conn net.Conn
	if u.Scheme == "wss" {
		tc, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", host, &tls.Config{ServerName: strings.Split(host, ":")[0]})
		if err != nil {
			return nil, err
		}
		conn = tc
	} else {
		c, err := net.DialTimeout("tcp", host, 10*time.Second)
		if err != nil {
			return nil, err
		}
		conn = c
	}
	defer conn.Close()
	req := "GET " + u.RequestURI() + " HTTP/1.1\r\nHost: " + u.Host + "\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n"
	for k, vs := range header {
		for _, v := range vs {
			req += k + ": " + v + "\r\n"
		}
	}
	req += "\r\n"
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	conn.Write([]byte(req))
	buf := make([]byte, 4096)
	n, _ := conn.Read(buf)
	respText := string(buf[:n])
	status := respText[:min(200, len(respText))]
	r := bufio.NewReader(strings.NewReader(respText))
	resp2, _ := http.ReadResponse(r, nil)
	return resp2, fmt.Errorf("first-bytes: %q", status)
}

// -dialtest: 直接 TLS+HTTP 握手, 对照固定key与随机key的服务器反应
func dialDebug2(endpoint, mode string) (*http.Response, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		host += ":443"
	}
	// 支持强制节点: -dialtest <url> = 或 -dialtest <url> #120.25.195.38
	if len(os.Args) > 3 && strings.HasPrefix(os.Args[3], "#") {
		host = strings.TrimPrefix(os.Args[3], "#") + ":443"
	}
	tc, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp4", host,
		&tls.Config{ServerName: "api.xiaozhi.me"})
	if err != nil {
		return nil, err
	}
	defer tc.Close()
	key := "dGhlIHNhbXBsZSBub25jZQ==" // RFC6455 附录示例 key
	if mode == "random" {
		k := make([]byte, 16)
		rand.Read(k)
		key = base64.StdEncoding.EncodeToString(k)
	}
	req := "GET " + u.RequestURI() + " HTTP/1.1\r\nHost: " + u.Host + "\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: " + key + "\r\nUser-Agent: " + ua + "\r\n\r\n"
	tc.SetDeadline(time.Now().Add(10 * time.Second))
	tc.Write([]byte(req))
	buf := make([]byte, 4096)
	n, _ := tc.Read(buf)
	respText := string(buf[:n])
	r := bufio.NewReader(strings.NewReader(respText))
	resp, _ := http.ReadResponse(r, nil)
	// 再读一帧看升级后服务器说了什么
	tc.SetDeadline(time.Now().Add(3 * time.Second))
	n2, _ := tc.Read(buf)
	tail := ""
	if n2 > 0 {
		tail = string(buf[:n2])
	}
	log.Printf("dialtest %s node=%s after-bytes: %q", mode, host, tail[:min(len(tail), 100)])
	return resp, nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func main() {
	log.SetFlags(log.Ldate | log.Ltime)
	tools := append(buildTools(), musicTools()...)
	tools = append(tools, foodMetaTools()...)
	tools = append(tools, ledMetaTools()...)
	tools = append(tools, roleTools()...)
	if len(os.Args) > 1 && os.Args[1] == "-dialtest" {
		// 变体A: 固定 sample key; 变体B: 随机 key (与真实客户端一致)
		for _, mode := range []string{"fixed", "random"} {
			resp, err := dialDebug2(os.Args[2], mode)
			status := 0
			if resp != nil {
				status = resp.StatusCode
			}
			log.Printf("dialtest key=%s: status=%d err=%v", mode, status, err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "-playone" {
		q := ""
		if len(os.Args) > 2 {
			q = os.Args[2]
		}
		if q == "" {
			log.Println("usage: -playone <歌名或歌手>")
			os.Exit(1)
		}
		log.Println("playone:", q)
		if err := PlayQuerySync(q); err != nil {
			log.Println("PLAYONE FAIL:", err)
			os.Exit(1)
		}
		log.Println("PLAYONE OK")
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "-playtest" {
		log.Println("playtest: playing 2s 440Hz tone via aplay (sync)")
		if err := SelftestSync(); err != nil {
			log.Println("PLAYTEST FAIL:", err)
			os.Exit(1)
		}
		log.Println("PLAYTEST OK: aplay completed without error")
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "-apitest" {
		for _, t := range tools {
			if t.name == os.Args[2] {
				args := map[string]interface{}{}
				if len(os.Args) > 3 {
					json.Unmarshal([]byte(os.Args[3]), &args)
				}
				res, err := t.handler(args)
				if err != nil {
					log.Println("APITEST ERROR:", err)
					os.Exit(1)
				}
				fmt.Println(res[:min(600, len(res))])
				return
			}
		}
		log.Println("unknown tool:", os.Args[2])
		os.Exit(1)
	}
	endpoint := os.Getenv("MCP_ENDPOINT")
	if endpoint == "" {
		tokenFile := os.Getenv("MCP_TOKEN_FILE")
		if tokenFile == "" {
			tokenFile = "/data/opt/mcp-token"
		}
		if b, err := os.ReadFile(tokenFile); err == nil {
			tok := strings.TrimSpace(string(b))
			if tok != "" {
				if strings.HasPrefix(tok, "wss://") || strings.HasPrefix(tok, "ws://") {
					endpoint = tok // 文件里已是完整 wss URL
				} else {
					endpoint = "wss://api.xiaozhi.me/mcp/?token=" + tok
				}
			}
		}
	}
	if endpoint == "" {
		log.Fatal("MCP_ENDPOINT (或 /data/opt/mcp-token) 未配置")
	}
	log.Println("xiaozhi-tools-go started (bus+music+food-meta), tools:", len(tools))
	startKeyWatcher() // 常驻监听 alarm 的 A/B 键，控制 mcpgo 与 alarm 两侧音乐
	backoff := time.Second
	for {
		err := serveSession(endpoint, tools)
		log.Println("session closed:", err, "- retry in", backoff)
		time.Sleep(backoff)
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}
}
