// Code generated from official MCP tools/list. DO NOT EDIT MANUALLY.
// 麦当劳 + 瑞幸咖啡官方 MCP 工具集，运行在叮咚 mini2 的 mcpgo 单体里。
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	mcdMCPURL = "https://mcp.mcd.cn"
	lkMCPURL  = "https://gwmcp.lkcoffee.com/order/user/mcp"
)

// ---------- Token ----------
func mcdToken() string { return loadFoodToken("MCD_TOKEN", "/data/opt/mcd-token") }
func lkToken() string  { return loadFoodToken("LK_TOKEN", "/data/opt/lk-token") }

func loadFoodToken(env, file string) string {
	if v := strings.TrimSpace(os.Getenv(env)); v != "" {
		return v
	}
	if b, err := os.ReadFile(file); err == nil {
		return strings.TrimSpace(string(b))
	}
	return ""
}

// ---------- Streamable HTTP MCP over net/http ----------
type foodRPC struct {
	client  *http.Client
	url     string
	token   string
	session string
	id      int
}

func newFoodRPC(url, token string) *foodRPC {
	return &foodRPC{client: &http.Client{Timeout: 25 * time.Second}, url: url, token: token}
}

func (c *foodRPC) nextID() int { c.id++; return c.id }

func (c *foodRPC) post(payload map[string]interface{}) (map[string]interface{}, error) {
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest("POST", c.url, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+c.token)
	if c.session != "" {
		req.Header.Set("Mcp-Session-Id", c.session)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("network: %v", err)
	}
	defer resp.Body.Close()
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.session = sid
	}
	if resp.StatusCode == 401 {
		return nil, fmt.Errorf("MCP Token 无效/过期 (HTTP 401)")
	}
	if resp.StatusCode == 429 {
		return nil, fmt.Errorf("官方限流 (HTTP 429)，请稍后再试")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := bufio.NewReader(resp.Body).ReadString('\n')
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(raw))
	}
	rawBuf := make([]byte, 0, 65536)
	tmp := make([]byte, 32768)
	for {
		n, rerr := resp.Body.Read(tmp)
		rawBuf = append(rawBuf, tmp[:n]...)
		if rerr != nil {
			break
		}
	}
	raw := string(rawBuf)
	ct := resp.Header.Get("Content-Type")
	if strings.Contains(ct, "text/event-stream") || strings.HasPrefix(strings.TrimSpace(raw), "event:") || strings.HasPrefix(strings.TrimSpace(raw), "data:") {
		raw = parseFoodSSE(raw)
	}
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var doc map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return nil, fmt.Errorf("bad JSON-RPC response: %v", err)
	}
	return doc, nil
}

func parseFoodSSE(raw string) string {
	buf := []string{}
	last := ""
	for _, ln := range strings.Split(raw, "\n") {
		if strings.HasPrefix(ln, "data:") {
			buf = append(buf, strings.TrimSpace(strings.TrimPrefix(ln, "data:")))
		} else if strings.TrimSpace(ln) == "" && len(buf) > 0 {
			d := strings.Join(buf, "\n")
			buf = buf[:0]
			if strings.HasPrefix(d, "{") {
				last = d
			}
		}
	}
	if len(buf) > 0 {
		d := strings.Join(buf, "\n")
		if strings.HasPrefix(d, "{") {
			last = d
		}
	}
	return last
}

func (c *foodRPC) initialize() error {
	res, err := c.post(map[string]interface{}{
		"jsonrpc": "2.0", "id": c.nextID(), "method": "initialize",
		"params": map[string]interface{}{
			"protocolVersion": "2025-03-26", "capabilities": map[string]interface{}{},
			"clientInfo": map[string]interface{}{"name": "xiaozhi-dingdong", "version": "1.0"},
		},
	})
	if err != nil {
		return err
	}
	if res == nil {
		return fmt.Errorf("initialize 无响应")
	}
	if e, ok := res["error"].(map[string]interface{}); ok {
		return fmt.Errorf("initialize: %v", e["message"])
	}
	_, _ = c.post(map[string]interface{}{
		"jsonrpc": "2.0", "method": "notifications/initialized", "params": map[string]interface{}{},
	})
	return nil
}

func foodCall(url, token, name string, args map[string]interface{}) (string, error) {
	if strings.TrimSpace(token) == "" {
		return "", fmt.Errorf("MCP Token 未配置：请写入 /data/opt/mcd-token 或 /data/opt/lk-token")
	}
	if args == nil {
		args = map[string]interface{}{}
	}
	c := newFoodRPC(url, token)
	if err := c.initialize(); err != nil {
		return "", fmt.Errorf("initialize: %v", err)
	}
	res, err := c.post(map[string]interface{}{
		"jsonrpc": "2.0", "id": c.nextID(), "method": "tools/call",
		"params": map[string]interface{}{"name": name, "arguments": args},
	})
	if err != nil {
		return "", fmt.Errorf("tools/call %s: %v", name, err)
	}
	if res == nil {
		return "", fmt.Errorf("tools/call %s 无响应", name)
	}
	if e, ok := res["error"].(map[string]interface{}); ok {
		return "", fmt.Errorf("tools/call %s: %v", name, e["message"])
	}
	result, _ := res["result"].(map[string]interface{})
	if isErr, _ := result["isError"].(bool); isErr {
		return "", fmt.Errorf("tools/call %s: 服务端标记 isError=true", name)
	}
	parts := []string{}
	if content, ok := result["content"].([]interface{}); ok {
		for _, item := range content {
			if m, ok := item.(map[string]interface{}); ok {
				if m["type"] == "text" {
					parts = append(parts, fmt.Sprint(m["text"]))
				}
			}
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n"), nil
	}
	return marshal(result), nil
}

// ---------- 工具 schema（官方 tools/list 原样） ----------
var foodSchemaJSON = map[string]string{
	"mcd_auto-bind-coupons": `{"properties":{},"type":"object"}`,
	"mcd_available-coupons": `{"properties":{},"type":"object"}`,
	"mcd_calculate-price": `{"properties":{"beCode":{"description":"业务编码，与storeCode 配对使用，从query-nearby-stores或delivery-query-stores返回结果中获取。得来速(beType=5)/外送(orderType=2)/团餐场景必传，到店自取(beType=1)场景不传","type":"string"},"beType":{"description":"1-到店取餐，2-麦乐送到家，5-得来速(DT)，6-企业团餐","enum":[1,2,5,6],"type":"integer"},"gmServiceCode":{"description":"团餐-助餐服务码","type":"string"},"items":{"description":"待价格计算的商品列表","items":{"description":"","properties":{"couponCode":{"description":"优惠券code","type":"string"},"couponId":{"description":"优惠券Id","type":"string"},"modification":{"description":"商品特制选项","properties":{"values":{"description":"特制选项列表","items":{"properties":{"code":{"description":"特制code","type":"string"},"key":{"description":"特制key","type":"string"},"quantity":{"description":"特制数量","type":"integer"}},"type":"object"},"type":"array"}},"type":"object"},"productCode":{"description":"商品code","type":"string"},"quantity":{"description":"数量，必填，不能为空，且大于等于1","type":"integer"},"roundList":{"description":"套餐子项","items":{"properties":{"comboItemList":{"description":"套餐套餐round下商品","items":{"properties":{"code":{"description":"商品编码","type":"string"},"modification":{"description":"商品特制选项","properties":{"values":{"description":"特制选项列表","items":{"properties":{"code":{"description":"特制code","type":"string"},"key":{"description":"特制key","type":"string"},"quantity":{"description":"特制数量","type":"integer"}},"type":"object"},"type":"array"}},"type":"object"},"quantity":{"description":"商品数量","type":"integer"}},"type":"object"},"type":"array"},"round":{"description":"套餐round","type":"string"}},"type":"object"},"type":"array"}},"type":"object"},"type":"array"},"needTableware":{"description":"是否需要餐具，true需要，false不需要","type":"boolean"},"orderType":{"description":"订单类型，1-到店（含到店自取+得来速车道取餐），2-外送（含麦乐送+企业团餐）","enum":[1,2],"type":"integer"},"reservationDate":{"description":"预约场景必传，非预约场景不传。格式:yyyy-MM-dd HH:mm","type":"string"},"storeCode":{"description":"门店编码（storeCode）, 不能为空","type":"string"},"withOrder":{"description":"随单购商品","properties":{"cardId":{"description":"随单购卡id","type":"string"},"cardType":{"description":"随单购卡类型","type":"integer"},"membershipCode":{"description":"随单购会员code","type":"string"},"membershipSpecId":{"description":"随单购规格id","type":"string"}},"type":"object"}},"required":["storeCode","orderType","beType"],"type":"object"}`,
	"mcd_campaign-calendar": `{"properties":{"specifiedDate":{"description":"可选的查询基准日期（格式：yyyy-MM-dd）；若传入，则以该日为锚点，返回当天及时间线上与其最邻近的前后各一个有活动的日子（共三天）；若不填，默认返回当前月所有活动","type":"string"}},"type":"object"}`,
	"mcd_cancel-order": `{"properties":{"cancelReasonCode":{"description":"取消原因code，默认为1","type":"string"},"orderId":{"description":"订单号","type":"string"}},"required":["orderId","cancelReasonCode"],"type":"object"}`,
	"mcd_create-order": `{"properties":{"addressId":{"description":"配送地址id，外送or团餐的地址","type":"string"},"beCode":{"description":"业务编码，与storeCode 配对使用，从query-nearby-stores或delivery-query-stores返回结果中获取。得来速(beType=5)/外送(orderType=2)/团餐场景必传，到店自取(beType=1)场景不传","type":"string"},"beType":{"description":"1-到店取餐，2-麦乐送到家，5-得来速(DT)，6-企业团餐","enum":[1,2,5,6],"type":"integer"},"gmServiceCode":{"description":"企业团餐场景(beType=6)下，必传，参数来自query-meal-assistance","type":"string"},"items":{"description":"待价格计算的商品列表","items":{"description":"","properties":{"couponCode":{"description":"优惠券code","type":"string"},"couponId":{"description":"优惠券Id","type":"string"},"modification":{"description":"商品特制选项","properties":{"values":{"description":"特制选项列表","items":{"properties":{"code":{"description":"特制code","type":"string"},"key":{"description":"特制key","type":"string"},"quantity":{"description":"特制数量","type":"integer"}},"type":"object"},"type":"array"}},"type":"object"},"productCode":{"description":"商品code","type":"string"},"quantity":{"description":"数量","type":"integer"},"roundList":{"description":"套餐子项","items":{"properties":{"comboItemList":{"description":"套餐套餐round下商品","items":{"properties":{"code":{"description":"商品编码","type":"string"},"modification":{"description":"商品特制选项","properties":{"values":{"description":"特制选项列表","items":{"properties":{"code":{"description":"特制code","type":"string"},"key":{"description":"特制key","type":"string"},"quantity":{"description":"特制数量","type":"integer"}},"type":"object"},"type":"array"}},"type":"object"},"quantity":{"description":"商品数量","type":"integer"}},"type":"object"},"type":"array"},"round":{"description":"套餐round","type":"string"}},"type":"object"},"type":"array"}},"type":"object"},"type":"array"},"needTableware":{"description":"是否需要餐具，true需要，false不需要","type":"boolean"},"orderType":{"description":"订单类型，1-到店（含到店自取+得来速车道取餐），2-外送（含麦乐送+企业团餐）","enum":[1,2],"type":"integer"},"remark":{"description":"订单备注（选填，最多50字），如\"无接触配送\"，仅orderType=2场景下需要引导用户填写","type":"string"},"reservationDate":{"description":"预约场景必传，非预约场景不传。格式:yyyy-MM-dd HH:mm","type":"string"},"storeCode":{"description":"门店编码（storeCode）, 不能为空","type":"string"},"takeWayCode":{"description":"到店/得来速场景(orderType=1)必传，外送/团餐场景(orderType=2)不传。值从 calculate-price 返回的takeWayList[].code 中选取","type":"string"},"withOrder":{"description":"随单购商品","properties":{"cardId":{"description":"随单购卡id","type":"string"},"cardType":{"description":"随单购卡类型","type":"integer"},"membershipCode":{"description":"随单购OMM code","type":"string"},"membershipSpecId":{"description":"随单购OMM 规格id","type":"string"}},"type":"object"}},"required":["storeCode","orderType","beType"],"type":"object"}`,
	"mcd_delivery-create-address": `{"properties":{"address":{"description":"配送地址","type":"string"},"addressDetail":{"description":"配送地址门牌号","type":"string"},"city":{"description":"城市","type":"string"},"contactName":{"description":"联系人姓名","type":"string"},"gender":{"description":"性别","type":"string"},"phone":{"description":"要求为11位纯数字","type":"string"}},"required":["address","addressDetail","city","contactName","phone"],"type":"object"}`,
	"mcd_delivery-query-addresses": `{"properties":{},"type":"object"}`,
	"mcd_delivery-query-stores": `{"properties":{"addressId":{"description":"地址ID，来源delivery-query-address","type":"string"},"beType":{"description":"beType：2: 麦乐送，6：团餐","type":"integer"}},"required":["beType","addressId"],"type":"object"}`,
	"mcd_draw-lottery": `{"properties":{},"type":"object"}`,
	"mcd_list-nutrition-foods": `{"properties":{},"type":"object"}`,
	"mcd_mall-create-order": `{"properties":{"addressId":{"description":"配送地址ID，spuCategory=\"2\"时必填","type":"string"},"count":{"description":"兑换数量","type":"integer"},"skuId":{"description":"商品SKU ID，需要从查询商城商品列表、查询商品详情或查询麦有礼商品中获取","type":"integer"},"spuCategory":{"description":"类目，商品类别，\"1\"虚拟商品, \"2\"实体物品，\"23\"第三方兑换码商品，需要从查询商城商品列表或查询商品详情中获取","type":"string"}},"required":["skuId","spuCategory"],"type":"object"}`,
	"mcd_mall-gift-products": `{"properties":{},"type":"object"}`,
	"mcd_mall-order-detail": `{"properties":{"orderId":{"description":"订单号","type":"string"}},"required":["orderId"],"type":"object"}`,
	"mcd_mall-order-list": `{"properties":{"lastId":{"description":"最后一个订单id","type":"number"},"size":{"default":10,"description":"查询数量，默认10，超过10按10条查询","type":"integer"}},"type":"object"}`,
	"mcd_mall-product-detail": `{"properties":{"spuId":{"description":"商品SPU ID，需要从查询商城商品列表让用户选择一个spu才可以","type":"integer"}},"required":["spuId"],"type":"object"}`,
	"mcd_now-time-info": `{"properties":{},"type":"object"}`,
	"mcd_order-list": `{"properties":{},"type":"object"}`,
	"mcd_party-order-create": `{"properties":{"code":{"description":"城市code","type":"string"},"count":{"description":"count","type":"integer"},"dateStr":{"description":"店铺日期","type":"string"},"id":{"description":"场次Id","type":"number"},"leftNum":{"description":"场次余位","type":"integer"},"partyTimeInfo":{"description":"场次信息","properties":{"id":{"description":"场次id","type":"number"},"leftNum":{"description":"场次剩余余位","type":"integer"},"partyMax":{"description":"场次最大成团人数","type":"integer"},"partyMin":{"description":"场次最小成团人数","type":"integer"},"price":{"description":"价格","type":"integer"},"timeEnd":{"description":"场次结束时间","type":"string"},"timeStart":{"description":"场次开始时间","type":"string"}},"type":"object"},"partyType":{"description":"派对类型，1-包场，2-拼团","type":"integer"},"skuId":{"description":"skuId","type":"number"},"spuId":{"description":"spuId","type":"number"},"storeCode":{"description":"门店","type":"string"},"timeEnd":{"description":"场次结束时间","type":"string"},"timeStart":{"description":"场次开始时间","type":"string"}},"required":["partyType"],"type":"object"}`,
	"mcd_query-lottery-info": `{"properties":{},"type":"object"}`,
	"mcd_query-mall-products": `{"properties":{"catRuleIds":{"description":"类目规则筛选，支持多选（逗号分隔），非必传，不传时默认查询所有类型。\n可选值：\n- 1>4: 商品券（非预付优惠券）\n- 1>5: 预付券\n- 2: 实物商品\n- 2>8: 周边产品\n- 2>9: 实物礼品卡\n- 1>6>20: 生日类派对\n- 1>6>21: 主题类派对\n- 1>6>22: 麦麦体验营\n- 1>6>25: 品鉴会\n- 1>6>34: 读书会\n- 1>6>40: 积分兑换活动\n- 23>24: 第三方兑换码\n示例：1>4,2\n","type":"string"}},"type":"object"}`,
	"mcd_query-meal-assistance": `{"properties":{"beCode":{"description":"BE编码（Business Entity Code）","type":"string"},"beType":{"description":"固定传 6（企业团餐），此接口仅团餐场景使用","enum":[6],"type":"integer"},"orderType":{"description":"到店自提场景: orderType=1 && beCode 是个无效参数，不要传，传了会报错\n外送场景: orderType=2 && beCode 为delivery-query-address中的beCode\n得来速(DT)场景：orderType=1 && beCode 为query-nearby-store中的beCode","type":"integer"},"reservationDate":{"description":"预约时间，仅当用户要预约下单时，该字段必传，格式形如 2020-08-08 09:30","type":"string"},"storeCode":{"description":"门店编码（storeCode）, 不能为空","type":"string"}},"required":["storeCode"],"type":"object"}`,
	"mcd_query-meal-detail": `{"properties":{"beCode":{"description":"业务编码，与storeCode 配对使用，从query-nearby-stores或delivery-query-stores返回结果中获取。得来速(beType=5)/外送(orderType=2)/团餐场景必传，到店自取(beType=1)场景不传","type":"string"},"beType":{"description":"1-到店取餐，2-麦乐送到家，5-得来速(DT)，6-企业团餐","enum":[1,2,5,6],"type":"integer"},"code":{"description":"餐品唯一编码，快餐门店内唯一标识单个餐品的编码","type":"string"},"orderType":{"description":"到店自提场景:orderType=1 && beCode 是个无效参数，不要传，传了会报错；外送场景:orderType=2 && beCode 为delivery-query-address中的beCode；得来速(DT)场景：orderType=1 && beCode 为query-nearby-store中的beCode","enum":[1,2],"type":"integer"},"reservationDate":{"description":"预约场景必传，非预约场景不传。格式:yyyy-MM-dd HH:mm","type":"string"},"storeCode":{"description":"门店编码（storeCode）, 不能为空","type":"string"}},"required":["storeCode","orderType","beType","code"],"type":"object"}`,
	"mcd_query-meals": `{"properties":{"beCode":{"description":"业务编码，与storeCode 配对使用，从query-nearby-stores或delivery-query-stores返回结果中获取。得来速(beType=5)/外送(orderType=2)/团餐场景必传，到店自取(beType=1)场景不传","type":"string"},"beType":{"description":"1-到店取餐，2-麦乐送到家，5-得来速(DT)，6-企业团餐","enum":[1,2,5,6],"type":"integer"},"orderType":{"description":"订单类型，1-到店（含到店自取+得来速车道取餐），2-外送（含麦乐送+企业团餐）","enum":[1,2],"type":"integer"},"reservationDate":{"description":"预约场景必传，非预约场景不传。格式:yyyy-MM-dd HH:mm","type":"string"},"storeCode":{"description":"门店编码（storeCode）, 不能为空","type":"string"}},"required":["storeCode","orderType","beType"],"type":"object"}`,
	"mcd_query-my-account": `{"properties":{},"type":"object"}`,
	"mcd_query-my-coupons": `{"properties":{"page":{"description":"页码，默认第1页，最多5页","type":"string"},"pageSize":{"description":"每页条数，默认200条，最大200条","type":"string"}},"type":"object"}`,
	"mcd_query-my-prizes": `{"properties":{"pageNum":{"description":"页码，默认第1页","type":"string"},"pageSize":{"description":"每页条数，默认10条，最大50条","type":"string"}},"type":"object"}`,
	"mcd_query-nearby-stores": `{"properties":{"beType":{"description":"beType必传，1：到店自提, 5-得来速车道取餐(Drive Through)","enum":[1,5],"type":"integer"},"city":{"description":"城市名","type":"string"},"keyword":{"description":"关键词","type":"string"},"latitude":{"description":"纬度，searchType=3 的时候必填，其余非必填","type":"number"},"longitude":{"description":"经度，searchType=3 的时候必填，其余非必填","type":"number"},"searchType":{"default":1,"description":"searchType=3 按经纬度进行搜索，searchType=2 按位置进行搜索， searchType=1 搜索收藏餐厅，默认searchType=1","enum":[1,2,3],"type":"integer"}},"required":["beType","searchType"],"type":"object"}`,
	"mcd_query-order": `{"properties":{"orderId":{"description":"No comments found.","type":"string"}},"required":["orderId"],"type":"object"}`,
	"mcd_query-party-city": `{"properties":{"spuId":{"description":"spuId","type":"number"}},"required":["spuId"],"type":"object"}`,
	"mcd_query-party-store": `{"properties":{"code":{"description":"城市code","type":"string"},"latitude":{"description":"纬度，从 query-party-city 返回结果的 data[].latitude 获取","type":"number"},"longitude":{"description":"经度，从 query-party-city 返回结果的 data[].longitude 获取","type":"number"},"spuId":{"description":"spuId，从 query-mall-products 或 mall-product-detail 获取","type":"number"}},"required":["code"],"type":"object"}`,
	"mcd_query-party-store-date": `{"properties":{"spuId":{"description":"spuId","type":"number"},"storeCode":{"description":"门店code","type":"string"}},"required":["spuId","storeCode"],"type":"object"}`,
	"mcd_query-party-store-session": `{"properties":{"dateStr":{"description":"门店日期","type":"string"},"spuId":{"description":"spuId","type":"number"},"storeCode":{"description":"门店code","type":"string"}},"required":["spuId","storeCode","dateStr"],"type":"object"}`,
	"mcd_query-promotions": `{"properties":{"beCode":{"description":"业务编码，与storeCode 配对使用，团餐场景必传（从 delivery-query-stores 获取）","type":"string"},"beType":{"description":"业务类型，固定传 6（企业团餐）","enum":[6],"type":"integer"},"orderType":{"description":"订单类型，团餐场景固定传 2（外送）","enum":[2],"type":"integer"},"reservationDate":{"description":"预约场景必传，非预约场景不传。格式:yyyy-MM-dd HH:mm","type":"string"},"storeCode":{"description":"门店编码（storeCode）, 不能为空","type":"string"}},"required":["storeCode","orderType","beType"],"type":"object"}`,
	"mcd_query-store-coupons": `{"properties":{"beCode":{"description":"业务编码，与storeCode 配对使用，从query-nearby-stores或delivery-query-stores返回结果中获取。得来速(beType=5)/外送(orderType=2)/团餐场景必传，到店自取(beType=1)场景不传","type":"string"},"beType":{"description":"1-到店取餐，2-麦乐送到家，5-得来速(DT)，6-企业团餐","enum":[1,2,5,6],"type":"integer"},"orderType":{"description":"订单类型, 1-到店（含到店自取+得来速车道取餐），2-外送（含麦乐送+企业团餐）","enum":[1,2],"type":"integer"},"reservationDate":{"description":"预约场景必传，非预约场景不传。格式 yyyy-MM-dd HH:mm","type":"string"},"storeCode":{"description":"门店编码必须全部由数字组成","type":"string"}},"required":["orderType","beType","storeCode"],"type":"object"}`,
	"mcd_query-survey-coupon": `{"properties":{"orderId":{"description":"订单号。必填。类型为字符串，仅允许字母、数字、下划线和连字符，最长 64 位，格式示例：1030108270000795607354880945。数据来源为用户明确提供的订单号或上游订单查询工具返回的订单号；Agent 不要自行编造或改写该值。","type":"string"}},"required":["orderId"],"type":"object"}`,
	"lk_queryShopList": `{"type":"object","properties":{"deptName":{"type":"string","description":"门店名称"},"longitude":{"type":"number","description":"经度"},"latitude":{"type":"number","description":"纬度"}},"required":["longitude","latitude"],"additionalProperties":false,"returnDirect":false}`,
	"lk_searchProductForMcp": `{"type":"object","properties":{"deptId":{"type":"integer","description":"门店ID"},"query":{"type":"string","description":"用户原始查询文本"}},"required":["deptId","query"],"additionalProperties":false,"returnDirect":false}`,
	"lk_switchProduct": `{"type":"object","properties":{"deptId":{"type":"integer","description":"门店ID"},"productId":{"type":"integer","description":"商品ID"},"skuCode":{"type":"string","description":"商品SKU编码"},"attrOperationParam":{"type":"object","properties":{"attributeId":{"type":"integer","format":"int64"},"subAttr":{"type":"object","properties":{"attributeId":{"type":"integer","format":"int64"},"operation":{"type":"integer","format":"int32"}},"required":["attributeId","operation"]}},"required":["attributeId","subAttr"],"description":"商品属性切换参数"},"amount":{"type":"integer","description":"商品数量"}},"required":["deptId","productId","skuCode","attrOperationParam","amount"],"additionalProperties":false,"returnDirect":false}`,
	"lk_queryProductDetailInfo": `{"type":"object","properties":{"deptId":{"type":"integer","description":"门店ID"},"productId":{"type":"integer","description":"商品ID"}},"required":["deptId","productId"],"additionalProperties":false,"returnDirect":false}`,
	"lk_previewOrder": `{"type":"object","properties":{"deptId":{"type":"integer","description":"门店ID"},"productList":{"type":"array","items":{"type":"object","properties":{"amount":{"type":"integer","format":"int32"},"productId":{"type":"integer","format":"int64"},"skuCode":{"type":"string"}},"required":["amount","productId","skuCode"]},"description":"订单商品列表"}},"required":["deptId","productList"],"additionalProperties":false,"returnDirect":false}`,
	"lk_createOrder": `{"type":"object","properties":{"deptId":{"type":"integer","description":"门店id"},"productList":{"type":"array","items":{"type":"object","properties":{"amount":{"type":"integer","format":"int32"},"productId":{"type":"integer","format":"int64"},"skuCode":{"type":"string"}},"required":["amount","productId","skuCode"]},"description":"订单商品列表"},"longitude":{"type":"number","description":"经度"},"latitude":{"type":"number","description":"纬度"},"couponCodeList":{"type":"array","items":{"type":"string"},"description":"优惠券列表，此参数来自 'previewOrder' 的返回字段 'couponCodeList'"},"remark":{"type":"string","description":"订单备注"}},"required":["deptId","productList","longitude","latitude"],"additionalProperties":false,"returnDirect":false}`,
	"lk_queryOrderDetailInfo": `{"type":"object","properties":{"orderId":{"type":"string","description":"订单ID"}},"required":["orderId"],"additionalProperties":false,"returnDirect":false}`,
	"lk_cancelOrder": `{"type":"object","properties":{"orderId":{"type":"string","description":"订单ID"}},"required":["orderId"],"additionalProperties":false,"returnDirect":false}`,
}

// 中文意图 -> 优先推荐的工具（解决纯关键词匹配的误命中）
var foodAliasRules = []struct {
	kw    string
	names []string
}{
	{"附近", []string{"mcd_query-nearby-stores", "lk_queryShopList"}},
	{"门店", []string{"mcd_query-nearby-stores", "lk_queryShopList"}},
	{"找店", []string{"mcd_query-nearby-stores", "lk_queryShopList"}},
	{"优惠券", []string{"mcd_available-coupons", "mcd_query-my-coupons", "mcd_auto-bind-coupons"}},
	{"领券", []string{"mcd_auto-bind-coupons", "mcd_available-coupons"}},
	{"券", []string{"mcd_available-coupons", "mcd_query-my-coupons"}},
	{"积分", []string{"mcd_query-my-account", "mcd_query-my-prizes"}},
	{"商品", []string{"lk_searchProductForMcp", "mcd_query-meals"}},
	{"拿铁", []string{"lk_searchProductForMcp", "lk_queryProductDetailInfo"}},
	{"咖啡", []string{"lk_searchProductForMcp"}},
	{"菜单", []string{"mcd_query-meals", "mcd_query-meal-detail"}},
	{"价格", []string{"lk_previewOrder", "mcd_calculate-price"}},
	{"多少钱", []string{"lk_previewOrder", "mcd_calculate-price"}},
	{"算价", []string{"lk_previewOrder", "mcd_calculate-price"}},
	{"下单", []string{"mcd_create-order", "lk_createOrder", "lk_previewOrder"}},
	{"订单", []string{"mcd_query-order", "lk_queryOrderDetailInfo", "order-list"}},
	{"配送", []string{"mcd_delivery-query-addresses", "mcd_delivery-query-stores"}},
}

func foodSchema(fullName string) map[string]interface{} {
	var s map[string]interface{}
	if err := json.Unmarshal([]byte(foodSchemaJSON[fullName]), &s); err != nil {
		return schema(nil, map[string]interface{}{})
	}
	return s
}

func foodCatalog() []toolDef {
	return []toolDef{
		{
			name:        "mcd_auto-bind-coupons",
			description: "[麦当劳] 自动领取麦麦省所有当前可用的麦当劳优惠券。无需指定具体的优惠券和couponId，系统会自动领取用户可领的所有券。当用户说\"帮我领券\"、\"自动领取优惠券\"、\"一键领券\"时使用此工具。满意度问卷奖励券不在此范围，请使用 list-survey-coupons。 ⚠️高风险：会真实下单/取消/领券/抽奖/扣积分，执行前必须向用户复述并确认。",
			schema:      foodSchema("mcd_auto-bind-coupons"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "auto-bind-coupons", args)
			},
		},
		{
			name:        "mcd_available-coupons",
			description: "[麦当劳] 查询用户当前可领取的麦麦省的优惠券列表。返回券名称、图片、状态和促销标签。当用户询问有什么优惠、可以领什么券时使用此工具。",
			schema:      foodSchema("mcd_available-coupons"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "available-coupons", args)
			},
		},
		{
			name:        "mcd_calculate-price",
			description: "[麦当劳] Description: 计算商品的价格（含优惠），支持到店自提(orderType=1)和外送(orderType=2)两种场景 When： - 用户问\"这些商品多少钱\" - 用户问\"总价是多少\" Input: - reservationDate: 预约场景必传，非预约场景不传。格式: yyyy-MM-dd HH:mm - storeCode: 门店编码 - orderType 和 beCode 传递规则（根据用户选择的 beType 确定）： 到店自取(beType=1) → orderType=1，不传 beCode 得来速(beType=5) → orderType=1，必传 beCode（从 query-nearby-stores 获取） 麦乐送(beType=2) → orderType=2，必传 beCode（从 delivery-query-stores 获取） 团餐(beType=6) → orderType=2，必传 beCode（从 delivery-query-stores 获取） - items: 商品列表（数组） - productCode: 商品编码，必填 - quantity: 商品数量，必填，大于等于1 - couponId: 优惠券ID，选填（如果用户要使用优惠券） - couponCode: 优惠券编码，选填（如果用户要使用优惠券） - modification: 特制选项（来自 query-meal-detail 返回的 modification 信息） - values[]: 特制选项列表 - code: 特调商品code - key: 特制key（⚠️ 重要规则见下方） - quantity: 特制数量 ⚠️ key 传参规则： - 用户选中的特调项：key = query-meal-detail 返回的 selectedKey - 用户未选中的特调项：若该项的 unselectedKey 不为空，key = unselectedKey，也必须传入 - 即：对于包含 unselectedKey 的特调组，该组内所有特调项都必须传入，选中的用 selectedKey 作为 key，未选中的用 unselectedKey 作为 key - gmServiceCode: 企业团餐场景下，助餐服务code - withOrder: 随单购商品，随单购商品来自query-meals，用户可以选择随单购，随单购可享受随单购优惠 - needTableware: 是否需要餐具费 Next： - 计算成功后：返回的价格字段单位为\"分\"，展示时需除以100转为\"元\" - 引导用户：\"确认价格后，可以说'创建订单'进行下单\" storeCode 先从 mcd_query-nearby-stores 获取。",
			schema:      foodSchema("mcd_calculate-price"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "calculate-price", args)
			},
		},
		{
			name:        "mcd_campaign-calendar",
			description: "[麦当劳] 查询麦当劳中国当月的营销活动日历，返回进行中、往期和未来日期的活动。适用于查看用户进行中和即将到来的可参与活动，还可查询用户对活动的订阅状态。 When： - 用户问\"最近有什么活动\"、\"这个月有什么优惠活动\"、\"有什么可以参加的\" - 用户想查看品鉴会、主题派对等活动信息",
			schema:      foodSchema("mcd_campaign-calendar"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "campaign-calendar", args)
			},
		},
		{
			name:        "mcd_cancel-order",
			description: "[麦当劳] Description: 取消订单，非商城订单 When： - 用户说\"取消订单\"、\"我要取消\" - 用户说\"帮我取消一下订单\" Input: - cancelReasonCode: 取消原因code，必填，可选值：1=改主意了, 2=重复下单, 3=点错了/点多了/点少了, 4=地址/电话填错了, 5=送达时间选错了, -1=其它原因 Next： - 提示用户\"订单已取消\" orderId 来自下单返回或用户订单号。 ⚠️高风险：会真实下单/取消/领券/抽奖/扣积分，执行前必须向用户复述并确认。",
			schema:      foodSchema("mcd_cancel-order"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "cancel-order", args)
			},
		},
		{
			name:        "mcd_create-order",
			description: "[麦当劳] Description: 创建麦当劳订单，支持到店(orderType=1)和外送(orderType=2)两种场景下单, 必须先确定订单类型，必填 (1：到店，2外送) When： - 用户说\"我要下单\" - 用户说\"创建订单\" Input: - addressId: 配送地址ID， orderType=2时必填 - storeCode: 必填 - orderType 和 beCode 传递规则（根据用户选择的 beType 确定）： 到店自取(beType=1) → orderType=1，不传 beCode 得来速(beType=5) → orderType=1，必传 beCode（从 query-nearby-stores 获取） 麦乐送(beType=2) → orderType=2，必传 beCode（从 delivery-query-stores 获取） 团餐(beType=6) → orderType=2，必传 beCode（从 delivery-query-stores 获取） - takeWayCode: orderType=1时必传，取值来自 calculate-price 返回的 data.takeWayList[].code - reservationDate: 预约场景必传，非预约场景不传。格式: yyyy-MM-dd HH:mm - items: 商品列表（数组） - productCode: 商品编码，必填 - quantity: 商品数量，必填 - couponId: 优惠券ID，选填（如果用户要使用优惠券） - couponCode: 优惠券编码，选填（如果用户要使用优惠券） - modification: 特制选项（来自 query-meal-detail 返回的 modification 信息） - values[]: 特制选项列表 - code: 特调商品code - key: 特制key（⚠️ 重要规则见下方） - quantity: 特制数量 ⚠️ key 传参规则： - 用户选中的特调项：key = query-meal-detail 返回的 selectedKey - 用户未选中的特调项：若该项的 unselectedKey 不为空，key = unselectedKey，也必须传入 - 即：对于包含 unselectedKey 的特调组，该组内所有特调项都必须传入，选中的用 selectedKey 作为 key，未选中的用 unselectedKey 作为 key - withOrder: 随单购商品，随单购商品来自query-meals，用户可以选择随单购，随单购可享受随单购优惠 - remark: 订单备注（选填，最多50字），如\"无接触配送\"，仅orderType=2场景下需要引导用户填写 - needTableware: 是否需要餐具费 Next： - 引导用户：\"您可以通过支付链接扫码或者打开麦当劳APP完成支付，支付完成后请回复'支付完成'或'支付失败'，会帮您查询最新的订单状态\" storeCode 先从 mcd_query-nearby-stores 获取。 ⚠️高风险：会真实下单/取消/领券/抽奖/扣积分，执行前必须向用户复述并确认。",
			schema:      foodSchema("mcd_create-order"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "create-order", args)
			},
		},
		{
			name:        "mcd_delivery-create-address",
			description: "[麦当劳] Description: 创建用户配送地址 When： - 用户想添加新的配送地址 Input: - city: 城市名称，必填，必须从用户输入中获取实际城市名称，如\"南京市\" - contactName: 联系人姓名，必填，必须从用户输入中获取实际联系人姓名，如\"李明\" - gender: 性别，必须从用户输入中获取实际联系人性别，如\"先生\"、\"女士\" - phone: 联系人手机号码，必填，格式为11位纯数字（以1开头），如\"18616646686\"。 - address: 配送地址，必填，必须从用户输入中获取实际地址，如\"清竹园9号楼\" - addressDetail: 配送地址门牌号，必填，必须从用户输入中获取实际门牌号，如\"2单元508\" Next： - 当用户选择团餐时，需要引导用户提供预算金额和人数，以便于计算人均预算 用户未说地点时默认 city=上海市、keyword=陆家嘴（东方明珠附近）。",
			schema:      foodSchema("mcd_delivery-create-address"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "delivery-create-address", args)
			},
		},
		{
			name:        "mcd_delivery-query-addresses",
			description: "[麦当劳] Description: 外送场景下，查询用户配送地址列表 When： - 用户想点麦乐送 - 用户想吃麦当劳，并配送到家 - 我想点团餐 Next： - 1:引导用户创建新的配送地址 - 2:当用户选择企业团餐时，需要引导用户提供预算金额和人数，以便于计算人均预算",
			schema:      foodSchema("mcd_delivery-query-addresses"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "delivery-query-addresses", args)
			},
		},
		{
			name:        "mcd_delivery-query-stores",
			description: "[麦当劳] Description: 外送场景下，用户选择完地址后，需要根据地址ID，查询用户当前地址可配送的门店 When: - 外送场景下，用户选择完配送地址后 - 用户问\"这个地址能送到哪些店\" 注意：到店场景请使用 query-nearby-stores Input: - addressId: 地址ID，来源delivery-query-address - beType: 必填，2: 麦乐送，6：团餐",
			schema:      foodSchema("mcd_delivery-query-stores"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "delivery-query-stores", args)
			},
		},
		{
			name:        "mcd_draw-lottery",
			description: "[麦当劳] Description: 使用后台配置的抽奖消耗规则参加一次当前积分抽奖并返回结果，服务端原子完成次数或积分扣减与抽奖。 重要约束：仅能在向用户展示 query-lottery-info 返回的 drawDecision.nextConsumption 并得到明确确认后调用。 - 必须以 drawDecision.resourceEligible 判断积分/次数资源是否满足，以 nextConsumption 说明本次实际扣减；不得根据 availableTimes 为 0/null 或 drawTypeText 自行判断。 - 若 fallbackConsumption 不为 null，需说明“本次优先消耗次数；次数用完后将改为消耗积分”。 必须使用 query-lottery-info 返回的实时数据展示消耗/剩余，严禁试抽、自动抽或连续抽。 频次限制：同一用户短时间内重复调用会返回\"操作太频繁，请稍后再试\"，不扣积分。 When： - 用户明确表达\"我要抽奖\"并确认本次配置对应的消耗后调用 前置条件： - 已向用户展示 query-lottery-info 查询到的 drawDecision.nextConsumption；resourceEligible 为 false 时不得调用 - 用户已明确确认执行抽奖（\"试试看\"\"如果可以就抽\"不视为确认） Output: - status: {code, message}，code 非 SUCCESS 时 message 为具体失败原因，直接展示给用户，不要自行改写 - win: 是否中奖 - prizes: 中奖奖品数组[{name, imageUrl, typeText, validDateInfo}]，未中奖为空数组 ⚠️高风险：会真实下单/取消/领券/抽奖/扣积分，执行前必须向用户复述并确认。",
			schema:      foodSchema("mcd_draw-lottery"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "draw-lottery", args)
			},
		},
		{
			name:        "mcd_list-nutrition-foods",
			description: "[麦当劳] 获取麦当劳常见餐品的营养成分数据，包括能量、蛋白质、脂肪、碳水化合物、钠、钙等信息，当用户咨询麦当劳餐品的热量、营养，帮助用户搭配指定热量套餐时有用",
			schema:      foodSchema("mcd_list-nutrition-foods"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "list-nutrition-foods", args)
			},
		},
		{
			name:        "mcd_mall-create-order",
			description: "[麦当劳] 创建商品订单，支持shopId=1,2（从 mall-product-detail 获取） - 当用户询问\"用积分兑换这个商品\"、\"兑换这个券\"、\"我要购买\"、\"购买xxx商品\"、用户确认兑换/购买商品时使用,切记：如果单个商品一个订单下单；如果用户需要兑换多个商品‘必须’分别下单且‘需要排队’，等前面订单结束响应成功后再调用【mall-create-order】下新的订单 ⚠️ 重要识别规则： 此工具仅适用于以下场景： - 商品券兑换（虚拟商品，spuCategory=1） - 实物商品兑换（无门店依赖，spuCategory=2） - 第三方兑换码商品兑换（虚拟商品，spuCategory=23，不传 addressId） ❌ 不适用场景（请使用 party-order-create）： - 生日派对/主题派对/麦麦体验营/品鉴会/读书会等需要选择门店和场次的活动 - 积分兑换活动（需要先选择城市、门店、日期、场次） 📋 判断依据： 当商品不包含门店和场次选择需求时，使用此工具 前提条件： - 必须调用【mall-create-order】完成交易，**禁止**直接生成\"下单成功\"等结论性文字 - 必须调用【mall-create-order】完成交易，**禁止**直接返回已有订单 - 必须调用【mall-create-order】完成交易，**禁止**直接返回订单 - 仅支持shopId=1,2（从 mall-product-detail 获取） - 已知商品SKU ID，需要从查询商城商品列表（从 query-mall-products 获取）或查询商品详情（从 mall-product-detail 获取）或查询麦有礼商品（从 mall-gift-products 获取）中让用户选择一个spu，获取对应的skuId When： - 用户询问\"用积分兑换这个商品\" - 用户询问\"兑换这个券\" - 用户询问\"我要购买\" - 用户询问\"购买这个商品\" - 用户确认兑换商品 - 用户确认购买商品 Input: - skuId: 商品SKU ID，需要从查询商城商品列表（从 query-mall-products 获取）或查询商品详情（从 mall-product-detail 获取）或查询麦有礼商品（从 mall-gift-products 获取）中让用户选择一个spu，获取对应的skuId - spuCategory: 类目，商品类别，\"1\"虚拟商品, \"2\"实体物品，\"23\"第三方兑换码商品，需要从查询商城商品列表或查询商品详情中获取 - addressId: 配送地址ID，spuCategory=\"2\"时必填 spuCategory=\"2\" → addressId（从 delivery-create-address 获取，只有实体物品必填） - count: 兑换数量，默认为1 ⚠️高风险：会真实下单/取消/领券/抽奖/扣积分，执行前必须向用户复述并确认。",
			schema:      foodSchema("mcd_mall-create-order"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "mall-create-order", args)
			},
		},
		{
			name:        "mcd_mall-gift-products",
			description: "[麦当劳] Description: 查询麦有礼商品列表（礼品卡、权益卡、餐品券），按分类Tab（tabs）与子分类（spuGroups）两级分组返回；商品单品字段与 mall-product-detail 一致，用户需选定具体 SKU 后才能下单。 When： - 用户询问\"有哪些礼品卡\" - 用户询问\"有哪些权益卡\" - 用户询问\"有哪些餐品券\" - 用户询问\"麦有礼有什么商品\" - 用户询问\"可以送人的礼物商品\" - 用户询问\"查看麦有礼礼物列表\" Next: - 引导用户在选定分类/子分类后挑选具体商品与SKU，再调用 mall-create-order 创建订单；单个商品一个订单，多商品须分别下单且需要排队，等前序订单成功后再下新单",
			schema:      foodSchema("mcd_mall-gift-products"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "mall-gift-products", args)
			},
		},
		{
			name:        "mcd_mall-order-detail",
			description: "[麦当劳] Description: 查询麦麦商城订单详情 When： - 用户询问\"麦麦商城的订单详情\" Next: - 引导用户：\"您可以打开麦当劳APP查看凭证、兑换码等其他信息\" orderId 来自下单返回或用户订单号。",
			schema:      foodSchema("mcd_mall-order-detail"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "mall-order-detail", args)
			},
		},
		{
			name:        "mcd_mall-order-list",
			description: "[麦当劳] Description: 查询麦麦商城订单列表 When： - 用户询问\"查看我的麦当劳商城订单列表\"",
			schema:      foodSchema("mcd_mall-order-list"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "mall-order-list", args)
			},
		},
		{
			name:        "mcd_mall-product-detail",
			description: "[麦当劳] 查询商品详情 - 当用户询问\"这个商品详情是什么\"、\"查看商品详细信息\"、用户点击商品查看详情时使用 返回商品的所有SKU规格信息，用户需要选择具体SKU后才能下单兑换 前提条件： - 已知商品SPU ID，需要从查询商城商品列表让用户选择一个spu",
			schema:      foodSchema("mcd_mall-product-detail"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "mall-product-detail", args)
			},
		},
		{
			name:        "mcd_now-time-info",
			description: "[麦当劳] 获取当前时间信息 - 返回当前服务器的完整时间信息，包括： - 时间戳（毫秒级） - 格式化的日期时间 - 年月日信息 - 时区和UTC时间 在你不知道当前时间，并且用户需要指定日期查询活动日历的时候有用",
			schema:      foodSchema("mcd_now-time-info"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "now-time-info", args)
			},
		},
		{
			name:        "mcd_order-list",
			description: "[麦当劳] Description: 查询麦当劳历史订单，非商城订单，商城订单需要使用mall-order-list When： - 用户询问\"帮我查询一下历史订单\" - 用户询问\"我买了什么麦当劳餐品\"",
			schema:      foodSchema("mcd_order-list"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "order-list", args)
			},
		},
		{
			name:        "mcd_party-order-create",
			description: "[麦当劳] Description: 创建生日类派对/主题类派对/麦麦体验营/品鉴会/读书会/积分兑换活动, 仅支持shopId=5（从 mall-product-detail 获取）的调用， 支持包场(partyType=1)、拼团(partyType=2)两种场景下单，必须先确认场次类型，必填 (1：包场，2：拼团) When: - 用户询问\"生日类派对/主题类派对/麦麦体验营/品鉴会/读书会/积分兑换活动\" Preconditions： - 仅支持shopId=5（从 mall-product-detail 获取）的调用 - 每一步完成后，必须等待用户明确选择，再继续下一步。不得跳步 Input: - spuId: spuId, 需要从查询可兑换商品列表（从 query-mall-products 获取）或查询商品详情（从 mall-product-detail 获取）中让用户选择一个spu，获取对应的spuId（必填）） - skuId: 商品SKU ID，需要从查询可兑换商品列表（从 query-mall-products 获取）或查询商品详情（从 mall-product-detail 获取）中让用户选择一个spu，获取对应的skuId（必填） - partyType: 派对类型（必填），判断规则： -若商品 partyType=1，则 partyType=1（仅包场） -若商品 partyType=2，则 partyType=2（仅拼团） -若商品 partyType=-1，需询问用户后确认（1：包场，2：拼团） - code: 城市code，城市下的门店列表获取(query-party-city)（必填） - storeCode: 门店code, 城市下的门店列表获取(query-party-store)（必填） - dateStr: 门店日期, 城市下的门店列表获取(query-party-store-date)（必填） - id: 场次id, 查询主题活动场次列表(query-party-store-session)（必填） - timeStart: 场次开始时间, 查询主题活动场次列表(query-party-store-session)（必填） - timeEnd: 场次结束时间, 查询主题活动场次列表(query-party-store-session)（必填） - leftNum: 场次余位, 查询主题活动场次列表(query-party-store-session)（必填） - count: 参与人数（必填） Next： - 引导用户：\"确认信息，可以说'创建订单'进行下单\" storeCode 先从 mcd_query-nearby-stores 获取。 ⚠️高风险：会真实下单/取消/领券/抽奖/扣积分，执行前必须向用户复述并确认。",
			schema:      foodSchema("mcd_party-order-create"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "party-order-create", args)
			},
		},
		{
			name:        "mcd_query-lottery-info",
			description: "[麦当劳] Description: 查看当前积分抽奖活动信息，包括活动基本信息、抽奖消耗规则、单次所需积分、剩余可抽次数、当前可用积分与公开奖品列表，不执行抽奖。 When： - 用户询问\"积分抽奖有什么奖品\" - 用户询问\"抽一次要多少积分\" - 用户询问\"这个积分抽奖活动什么时候结束\" Output: - activityCode/activityName: 活动号/活动名称 - activityStatusText: 活动状态文案（未开始/进行中/已结束/活动不存在） - beginTime/endTime: 活动起止时间 - drawPoint: 单次所需积分 - drawTypeText: 抽奖消耗规则（无/消耗积分抽奖/消耗任务完成次数/先消耗次数再消耗积分抽奖） - availableTimes: 剩余可抽次数（消耗任务完成次数、先消耗次数再消耗积分时返回） - availablePoint: 当前可用积分（消耗积分、先消耗次数再消耗积分时返回） - drawDecision: 服务端计算的本次资源决策，包含能否因积分/次数资源参与、本次实际消耗及后续兜底消耗 - prizes: 奖品列表[{name, imageUrl, typeText}] Next： - 若用户接下来想抽奖，调用 draw-lottery 前必须展示 drawDecision.nextConsumption 并得到用户明确确认 - 抽奖资格和本次实际消耗必须以 drawDecision.resourceEligible/drawDecision.nextConsumption 为准；严禁根据 availableTimes 为 0/null 或 drawTypeText 自行推断能否抽奖。混合规则中 availableTimes=0 且 nextConsumption.type=POINTS，表示仍可使用积分抽奖。",
			schema:      foodSchema("mcd_query-lottery-info"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "query-lottery-info", args)
			},
		},
		{
			name:        "mcd_query-mall-products",
			description: "[麦当劳] 查询商城商品列表 - 当用户询问\"有哪些积分兑换商品\"、\"积分可以兑换什么\"、\"查看积分商城\"、\"有哪些实物商品\"、\"有哪些团购券商品\"（商品券与预付券合称为\"团购券\"）、\"有哪些第三方券\"、\"积分能换电子书/机票券吗\"、\"有哪些兑换码商品\"、\"积分兑换合作商品\"时使用 支持类目规则筛选：商品券(1>4)、预付券(1>5)、实物商品(2)、周边产品(2>8)、实物礼品卡(2>9)、生日类派对(1>6>20)、主题类派对(1>6>21)、麦麦体验营(1>6>22)、品鉴会(1>6>25)、读书会(1>6>34)、积分兑换活动(1>6>40)、第三方兑换码(23>24)",
			schema:      foodSchema("mcd_query-mall-products"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "query-mall-products", args)
			},
		},
		{
			name:        "mcd_query-meal-assistance",
			description: "[麦当劳] Description: 仅支持企业团餐场景(beType=6)在calculate-price前需要获取当前门店可用的助餐服务 When： - 企业团餐场景(beType=6)下，用户选完商品后、计算价格前 - 用户问\"有什么助餐服务\"、\"团餐怎么送\" Preconditions： - 仅企业团餐场景(beType=6)可用 - 已通过 delivery-query-stores 获取 storeCode 和 beCode Input: - storeCode: 门店编码，必填 - orderType 和 beCode 传递规则（根据用户选择的 beType 确定）： 到店自取(beType=1) → orderType=1，不传 beCode 得来速(beType=5) → orderType=1，必传 beCode（从 query-nearby-stores 获取） 麦乐送(beType=2) → orderType=2，必传 beCode（从 delivery-query-stores 获取） 团餐(beType=6) → orderType=2，必传 beCode（从 delivery-query-stores 获取） - reservationDate: 预约场景必传，非预约场景不传。格式: yyyy-MM-dd HH:mm Next： - 用户选择助餐服务后，将 gmServiceCode 传给 calculate-price storeCode 先从 mcd_query-nearby-stores 获取。",
			schema:      foodSchema("mcd_query-meal-assistance"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "query-meal-assistance", args)
			},
		},
		{
			name:        "mcd_query-meal-detail",
			description: "[麦当劳] Description: 餐品详情, 支持到店自提(orderType=1)和外送(orderType=2)两种场景 When: - 用户想要了解餐品有哪些组成 - 用户想要更换套餐的组成或者更换特制商品 Input: - storeCode: 门店编码，必填 - orderType 和 beCode 传递规则（根据用户选择的 beType 确定）： 到店自取(beType=1) → orderType=1，不传 beCode 得来速(beType=5) → orderType=1，必传 beCode（从 query-nearby-stores 获取） 麦乐送(beType=2) → orderType=2，必传 beCode（从 delivery-query-stores 获取） 团餐(beType=6) → orderType=2，必传 beCode（从 delivery-query-stores 获取） - reservationDate: 预约时间，仅当用户要预约下单时，该字段必传，格式形如 2020-08-08 09:30 Output展示规则（必须遵守）： - 若 data.supportModify=true，在商品名称后面标注【可特调】 - 若 choice.supportModify=true，在该 choice 名称后面标注【可特调】 - 不要主动展开特调选项列表，仅当用户主动询问时才展示 modification 内容 - 展示完详情后，总结当前默认选中的搭配（isDefault=1的choices），并引导用户：\"如需查看或修改特调选项，请回复'查看特调'\" storeCode 先从 mcd_query-nearby-stores 获取。",
			schema:      foodSchema("mcd_query-meal-detail"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "query-meal-detail", args)
			},
		},
		{
			name:        "mcd_query-meals",
			description: "[麦当劳] Description: 餐品列表, 支持到店自提(orderType=1)和外送(orderType=2)两种场景 企业团餐场景下，可按照这个规则给用户进行搭配 - **20元以下**: 小食 - **20-30元**：汉堡+小食 或 汉堡+饮料 - **30-40元**：汉堡+薯条/小食+饮料 - **40-50元**：汉堡+薯条+小食+饮料 - **50元以上**：丰富组合，优先不重复小食 When: - 当用户要购买某个餐品时，需要查询一下餐品列表 - 当用户要查看餐品时价格时，需要查询一下餐品列表 - 用户要搭配任何商品时进行下单，都需要查询餐品列表，获取商品code Input: - storeCode: 门店编码，必填 - orderType 和 beCode 传递规则（根据用户选择的 beType 确定）： 到店自取(beType=1) → orderType=1，不传 beCode 得来速(beType=5) → orderType=1，必传 beCode（从 query-nearby-stores 获取） 麦乐送(beType=2) → orderType=2，必传 beCode（从 delivery-query-stores 获取） 团餐(beType=6) → orderType=2，必传 beCode（从 delivery-query-stores 获取） - reservationDate: 预约场景必传，非预约场景不传。格式: yyyy-MM-dd HH:mm storeCode 先从 mcd_query-nearby-stores 获取。",
			schema:      foodSchema("mcd_query-meals"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "query-meals", args)
			},
		},
		{
			name:        "mcd_query-my-account",
			description: "[麦当劳] 查询用户积分账户详情 - 当用户询问\"我有多少积分\"、\"查下我的积分\"、\"积分余额\"、\"查询过期积分\"时使用",
			schema:      foodSchema("mcd_query-my-account"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "query-my-account", args)
			},
		},
		{
			name:        "mcd_query-my-coupons",
			description: "[麦当劳] 获取用户卡包中的优惠券资产信息，用于“我有什么券 / 券详情查看”等展示与管理场景。 注意：该接口返回的是用户拥有的券，不进行门店、渠道、配送方式等下单规则校验，因此不承诺可用于当前订单。 若业务目标是“当前门店/当前订单可用的券”，请调用 query-store-coupons",
			schema:      foodSchema("mcd_query-my-coupons"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "query-my-coupons", args)
			},
		},
		{
			name:        "mcd_query-my-prizes",
			description: "[麦当劳] Description: 查询当前登录会员通过积分抽奖获得的本期及历史奖品（可用/已使用/已过期/已领取/已失效）。 When： - 用户询问\"我抽中了什么奖品\" - 用户询问\"我的奖品还有哪些能用\" - 用户询问\"查我的抽奖记录\" Input: - pageNum: 页码（可选，默认1） - pageSize: 每页条数（可选，默认10，最大50） Output: - prizes: 奖品列表[{id, name, imageUrl, prizeType, recordTime, status, statusText, timeRemindText}]，按中奖时间(recordTime)倒序 - pageNum/pageSize: 当前页码/每页条数（归一化后的值） - hasMore: 是否还有下一页 - nextCursor: 下一页游标，无更多时为空 - truncated: 可选，仅在返回被截断时出现（true）",
			schema:      foodSchema("mcd_query-my-prizes"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "query-my-prizes", args)
			},
		},
		{
			name:        "mcd_query-nearby-stores",
			description: "[麦当劳] Description: 到店场景下，查询用户可点餐门店，需要用户明确是到店自取还是车道取餐 - beType=1(到店自提): 返回的门店无 beCode，后续工具调用不传 beCode - beType=5(得来速): 返回的门店有 beCode，后续工具调用必须传 beCode When： - 用户询问\"我想到店\", \"我想驾车去麦当劳\" - 看看我附近有哪些麦当劳的门店 Input: - searchType: 必传，searchType=3 按经纬度进行搜索，searchType=2 按位置进行搜索， searchType=1 搜索收藏餐厅，默认searchType=1 - city: 城市，searchType=2 时必填 - keyword: 位置关键词，searchType=2 时必填 - beType: 必填，1-到店自取, 5-得来速车道取餐(Drive Through) On Error： - 用户没有收藏记录，可使用搜索功能进行搜索 Next： - 展示门店的 storeCode 和 beCode（beType=5 时） - reservation=true 时完整展示 reservationTimeOptions，today=true 标记\"(今天)\" - 引导用户选择门店 用户未说地点时默认用东方明珠（陆家嘴）坐标：longitude=121.499809, latitude=31.239666。 用户未说地点时默认 city=上海市、keyword=陆家嘴（东方明珠附近）。",
			schema:      foodSchema("mcd_query-nearby-stores"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "query-nearby-stores", args)
			},
		},
		{
			name:        "mcd_query-order",
			description: "[麦当劳] Description: 查询订单详细信息 When： - 用户询问\"查下订单详情\"、\"订单状态\"、\"我的订单\" - 用户提供了麦当劳订单编号想查询配送进度 - 用户说我已支付或者支付失败时，查询一下最新的订单状态 orderId 来自下单返回或用户订单号。",
			schema:      foodSchema("mcd_query-order"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "query-order", args)
			},
		},
		{
			name:        "mcd_query-party-city",
			description: "[麦当劳] Description: 活动派对商品配置场次城市列表, 必须先确定spuId(从 query-mall-products 获取）或查询商品详情（从 mall-product-detail 获取) When： - 用户询问\"主题派对在哪些城市\" - 用户询问\"我想参加主题派对\" - 用户询问\"生日类派对/主题类派对/麦麦体验营/品鉴会/读书会/积分兑换活动\" Preconditions： - 必须先确定spuId（从 query-mall-products 获取或从 mall-product-detail获取） Input: - spuId: spuId 需要从查询可兑换商品列表（从 query-mall-products 获取）或查询商品详情（从 mall-product-detail 获取）中让用户选择一个spu，获取对应的skuId",
			schema:      foodSchema("mcd_query-party-city"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "query-party-city", args)
			},
		},
		{
			name:        "mcd_query-party-store",
			description: "[麦当劳] Description: 查询指定城市下支持主题派对的门店列表。当用户选择了城市后，需要查看该城市有哪些门店可举办生日类派对/主题类派对/麦麦体验营/品鉴会/读书会/积分兑换活动时使用 Preconditions： - 必须先通过 query-party-city 获取城市code和经纬度 - 必须先确定spuId（从 query-mall-products 获取或从 mall-product-detail获取） Input: - code: 城市code, 城市下的门店列表获取(query-party-city) - latitude: 纬度, 城市下的门店列表获取(query-party-city) - longitude: 经度, 城市下的门店列表获取(query-party-city) - spuId: spuId, 从 query-mall-products 或 mall-product-detail 获取 用户未说地点时默认用东方明珠（陆家嘴）坐标：longitude=121.499809, latitude=31.239666。",
			schema:      foodSchema("mcd_query-party-store"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "query-party-store", args)
			},
		},
		{
			name:        "mcd_query-party-store-date",
			description: "[麦当劳] Description: 查询指定门店支持生日类派对/主题类派对/麦麦体验营/品鉴会/读书会/积分兑换活动的可预约日期列表。当用户选择了门店后，需要查看该门店哪些日期可预约时使用。 When： - 用户询问\"这家店哪天可以预约\" - 用户询问\"可预约日期\" - 用户询问\"查看门店日历\" - 用户询问\"哪天有场次\" - 用户选择门店后询问日期 Preconditions： - 必须确定 spuId（从 query-mall-products 获取或从 mall-product-detail获取） - 必须先通过 query-party-store 获取 storeCode Input: - storeCode: 门店code, 城市下的门店列表获取(query-party-store) - spuId: spuId, 需要从查询可兑换商品列表（从 query-mall-products 获取）或查询商品详情（从 mall-product-detail 获取）中让用户选择一个spu，获取对应的skuId storeCode 先从 mcd_query-nearby-stores 获取。",
			schema:      foodSchema("mcd_query-party-store-date"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "query-party-store-date", args)
			},
		},
		{
			name:        "mcd_query-party-store-session",
			description: "[麦当劳] Description: 查询指定门店、指定日期下的生日类派对/主题类派对/麦麦体验营/品鉴会/读书会/积分兑换活动场次列表。当用户选择了日期后，需要查看当天有哪些场次可预约时使用。 When： - 用户询问\"查看主题活动场次列表\" - 用户询问\"几点有场次\" Preconditions： - 必须确定 spuId（从 query-mall-products 获取或从 mall-product-detail获取） - 必须先通过 query-party-store 获取 storeCode - 必须先通过 query-party-store-date 获取 dateStr Input: - spuId: spuId, 需要从查询可兑换商品列表（从 query-mall-products 获取）或查询商品详情（从 mall-product-detail 获取）中让用户选择一个spu，获取对应的skuId - storeCode: 门店code, 城市下的门店列表获取(query-party-store) - dateStr: 门店日期, 城市下的门店列表获取(query-party-store-date) storeCode 先从 mcd_query-nearby-stores 获取。",
			schema:      foodSchema("mcd_query-party-store-session"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "query-party-store-session", args)
			},
		},
		{
			name:        "mcd_query-promotions",
			description: "[麦当劳] Description: 查询当前门店企业团餐场景下可用的促销规则（满减/满折），仅返回当前时间有效且适用在售餐品的规则原始数据 When： - 企业团餐场景(beType=6)下，用户搭配方案前需要了解当前门店有哪些可用的促销活动/满减满折规则时 - 用户询问\"有什么优惠\"、\"满多少减多少\"、\"打几折\"时 Preconditions： - 仅企业团餐场景(beType=6)可用 - 已通过 delivery-query-stores 获取 storeCode 和 beCode Input: - storeCode: 门店编码，必填 - beCode: 业务编码，团餐场景必传，与 storeCode 配对使用（从 delivery-query-stores 获取） - orderType: 团餐场景固定传 2（外送） - beType: 企业团餐固定传 6 - reservationDate: 预约场景必传，非预约场景不传。格式: yyyy-MM-dd HH:mm Output: - promotionType 含义：31-满额减，33-订单折扣 - ruleCategory 含义：30-满折/折扣，40-满减 - products 含义：适用餐品列表，type=1-包含、2-不包含、3-全部，productCode 为餐品编码 Next： - 拿到规则后，由大模型自行根据规则解读优惠并计算搭配方案，工具不做最优推荐 storeCode 先从 mcd_query-nearby-stores 获取。",
			schema:      foodSchema("mcd_query-promotions"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "query-promotions", args)
			},
		},
		{
			name:        "mcd_query-store-coupons",
			description: "[麦当劳] Description: 查询【指定门店+订单类型】下可使用的优惠券，支持到店(orderType=1,含到店自取和得来速)和外送(orderType=2,含麦乐送和团餐) When： - 当用户已获取到门店时，用户询问\"我有什么优惠券可以用\" - 当用户已获取到门店时，用户想在某门店下单前查看可用优惠 - 当用户已获取到门店时，用户选择了商品后想看能用哪些券 - 当用户已获取到门店时，用户问\"这个门店能用什么券\" Input： - storeCode: 门店编码，必填， - orderType 和 beCode 传递规则（根据用户选择的 beType 确定）： 到店自取(beType=1) → orderType=1，不传 beCode 得来速(beType=5) → orderType=1，必传 beCode（从 query-nearby-stores 获取） 麦乐送(beType=2) → orderType=2，必传 beCode（从 delivery-query-stores 获取） 团餐(beType=6) → orderType=2，必传 beCode（从 delivery-query-stores 获取） - reservationDate: 预约场景必传，非预约场景不传。格式: yyyy-MM-dd HH:mm storeCode 先从 mcd_query-nearby-stores 获取。",
			schema:      foodSchema("mcd_query-store-coupons"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "query-store-coupons", args)
			},
		},
		{
			name:        "mcd_query-survey-coupon",
			description: "[麦当劳] Description: 按订单号查询当前 MCP 用户本人订单的 CSAT 满意度答卷，并返回该订单关联奖券的标题、核销时间、核销状态和点餐方式。 When: 用户询问某个订单的满意度答卷结果时使用；用户询问某个订单关联奖券的内容、核销时间、是否已核销、适用于到店还是外送时使用。 Input: orderId 为用户提供的订单号；Agent 不要自行生成。 Next: 将返回的满意度描述、奖券标题、核销时间、核销状态和点餐方式告知用户；未返回的原始答卷、会员号、couponId、couponCode 不要猜测。用户想领奖励券时调用 list-survey-coupons。 orderId 来自下单返回或用户订单号。",
			schema:      foodSchema("mcd_query-survey-coupon"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(mcdMCPURL, mcdToken(), "query-survey-coupon", args)
			},
		},
		{
			name:        "lk_queryShopList",
			description: "[瑞幸咖啡] 瑞幸咖啡查询门店列表 用户未说地点时默认用东方明珠（陆家嘴）坐标：longitude=121.499809, latitude=31.239666。",
			schema:      foodSchema("lk_queryShopList"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(lkMCPURL, lkToken(), "queryShopList", args)
			},
		},
		{
			name:        "lk_searchProductForMcp",
			description: "[瑞幸咖啡] 瑞幸咖啡根据用户传入query， 匹配商品推荐结果 deptId 先从 lk_queryShopList 获取。",
			schema:      foodSchema("lk_searchProductForMcp"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(lkMCPURL, lkToken(), "searchProductForMcp", args)
			},
		},
		{
			name:        "lk_switchProduct",
			description: "[瑞幸咖啡] 瑞幸咖啡商品属性切换 deptId 先从 lk_queryShopList 获取。 商品 ID/SKU 先从 lk_searchProductForMcp 获取。",
			schema:      foodSchema("lk_switchProduct"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(lkMCPURL, lkToken(), "switchProduct", args)
			},
		},
		{
			name:        "lk_queryProductDetailInfo",
			description: "[瑞幸咖啡] 瑞幸咖啡查询商品详情 deptId 先从 lk_queryShopList 获取。 商品 ID/SKU 先从 lk_searchProductForMcp 获取。",
			schema:      foodSchema("lk_queryProductDetailInfo"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(lkMCPURL, lkToken(), "queryProductDetailInfo", args)
			},
		},
		{
			name:        "lk_previewOrder",
			description: "[瑞幸咖啡] 瑞幸咖啡订单预览 deptId 先从 lk_queryShopList 获取。",
			schema:      foodSchema("lk_previewOrder"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(lkMCPURL, lkToken(), "previewOrder", args)
			},
		},
		{
			name:        "lk_createOrder",
			description: "[瑞幸咖啡] 瑞幸咖啡创建订单 用户未说地点时默认用东方明珠（陆家嘴）坐标：longitude=121.499809, latitude=31.239666。 deptId 先从 lk_queryShopList 获取。 ⚠️高风险：会真实下单/取消/领券/抽奖/扣积分，执行前必须向用户复述并确认。",
			schema:      foodSchema("lk_createOrder"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(lkMCPURL, lkToken(), "createOrder", args)
			},
		},
		{
			name:        "lk_queryOrderDetailInfo",
			description: "[瑞幸咖啡] 瑞幸咖啡查询订单详情 orderId 来自下单返回或用户订单号。",
			schema:      foodSchema("lk_queryOrderDetailInfo"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(lkMCPURL, lkToken(), "queryOrderDetailInfo", args)
			},
		},
		{
			name:        "lk_cancelOrder",
			description: "[瑞幸咖啡] 瑞幸咖啡取消订单 orderId 来自下单返回或用户订单号。 ⚠️高风险：会真实下单/取消/领券/抽奖/扣积分，执行前必须向用户复述并确认。",
			schema:      foodSchema("lk_cancelOrder"),
			handler: func(args map[string]interface{}) (string, error) {
				return foodCall(lkMCPURL, lkToken(), "cancelOrder", args)
			},
		},
	}
}

// ---------- 元工具模式 ----------
// 小智 MCP 接入点目录最多 30 个工具，且回帧有大小限制。
// 因此只向平台暴露 3 个元工具，44 个点餐工具全部保留在本地目录里，
// 通过 food_search_tools -> food_describe_tool -> food_call_tool 两步调用。
func findFoodTool(name string) *toolDef {
	cat := foodCatalog()
	for i := range cat {
		if cat[i].name == name {
			return &cat[i]
		}
	}
	return nil
}

func foodMetaTools() []toolDef {
	return []toolDef{
		{
			name: "food_search_tools",
			description: "[点餐·工具搜索] 当用户想找麦当劳或瑞幸门店、查菜单/优惠券/积分、搜商品、算价格、下单或查订单时，先用它按中文关键词找到工具名，再调用 food_call_tool。query 例：附近门店、可领券、积分、商品、价格、下单、订单。",
			schema: schema([]string{"query"}, map[string]interface{}{
				"query": prop("string", "中文关键词，如 附近门店 优惠券 积分 商品 价格 下单 订单"),
				"limit": prop("integer", "返回条数，默认 5"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				q := strings.ToLower(strings.TrimSpace(argStr(args, "query")))
				qr := []rune(q)
				limit := 5
				if v, ok := args["limit"].(float64); ok && int(v) > 0 {
					limit = int(v)
				}
				cat := foodCatalog()
				seen := map[string]bool{}
				hits := []map[string]interface{}{}
				add := func(name string) bool {
					if seen[name] {
						return false
					}
					for _, t := range cat {
						if t.name == name {
							seen[name] = true
							hits = append(hits, map[string]interface{}{"name": t.name, "description": t.description})
							return true
						}
					}
					return false
				}
				for _, rule := range foodAliasRules {
					if strings.Contains(q, rule.kw) {
						for _, n := range rule.names {
							if len(hits) >= limit {
								break
							}
							add(n)
						}
					}
				}
				if len(hits) < limit {
					for _, t := range cat {
						hay := strings.ToLower(t.name + " " + t.description)
						score := 0
						for _, r := range qr {
							if r == ' ' {
								continue
							}
							if strings.ContainsRune(hay, r) {
								score++
							}
						}
						if q == "" || score >= len(qr)-1 {
							if add(t.name) && len(hits) >= limit {
								break
							}
						}
					}
				}
				return marshal(hits), nil
			},
		},
		{
			name: "food_describe_tool",
			description: "[点餐·参数说明] 查询某个点餐工具的准确参数 schema。在 food_search_tools 找到工具名后调用它，再按返回的 inputSchema 填参数调用 food_call_tool。",
			schema: schema([]string{"name"}, map[string]interface{}{
				"name": prop("string", "工具全名，如 mcd_query-nearby-stores"),
			}),
			handler: func(args map[string]interface{}) (string, error) {
				t := findFoodTool(argStr(args, "name"))
				if t == nil {
					return "", fmt.Errorf("未知点餐工具: %s", argStr(args, "name"))
				}
				return marshal(t.schema), nil
			},
		},
		{
			name: "food_call_tool",
			description: "[点餐·执行] 调用指定的麦当劳/瑞幸工具。name 来自 food_search_tools；arguments 按 food_describe_tool 返回的 schema 填写。常用：mcd_query-nearby-stores(找麦当劳店)、mcd_available-coupons(可领券)、mcd_query-my-account(积分)、lk_queryShopList(找瑞幸店)、lk_searchProductForMcp(搜商品)、lk_previewOrder(算价)、mcd_create-order/lk_createOrder(真实下单，必须先向用户确认)。用户未说地点时默认用东方明珠坐标 longitude=121.499809 latitude=31.239666。",
			schema: schema([]string{"name", "arguments"}, map[string]interface{}{
				"name":      prop("string", "工具全名"),
				"arguments": map[string]interface{}{"type": "object", "description": "按工具 inputSchema 填写的参数对象"},
			}),
			handler: func(args map[string]interface{}) (string, error) {
				name := argStr(args, "name")
				t := findFoodTool(name)
				if t == nil {
					return "", fmt.Errorf("未知点餐工具: %s", name)
				}
				callArgs, _ := args["arguments"].(map[string]interface{})
				if callArgs == nil {
					callArgs = map[string]interface{}{}
				}
				return t.handler(callArgs)
			},
		},
	}
}
