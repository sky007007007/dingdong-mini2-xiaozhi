# 05 · MCP 点歌与角色切换（mcpgo）

> 目标：在小智控制台创建一个 **MCP 接入点**，把 token 写到音箱上，跑起自研 MCP 服务端 `mcpgo`（31 个工具）。
> 完成后就能说「放一首刘德华的中国人 / 来段郭德纲的相声 / 放个小品」→ 小智调 `play_song` → 酷我搜索 → **流式边下边解码** → audiod 音乐通道 → 橙灯流光 + 小智退出监听（播放模式）。
> 角色切换 / 点餐 / 公交 / LED 灯板是附加工具，不用可以不管。

---

## 5.1 工作原理（先懂再配）

```
你说话 ─▶ 小智云端（大模型）
            │  决定调用工具 play_song(query="郭德纲 大上寿")
            ▼  MCP over WSS（小智云端主动连到设备上的 mcpgo）
      /data/opt/mcpgo  ── 酷我搜索候选 ──▶ 试听预判（Content-Length 估算）
            │ 取直链：antiserver.kuwo.cn/anti.s → HTTP 响应体
            │ go-mp3 直接顺序解码（不落盘）→ S16 立体声 → /data/opt/aplay -c 2
            ▼
      audiod music 通道(ch2) ─▶ 喇叭
      同时：touch /tmp/led_music（每 350ms 心跳）→ ledd 橙流光
            GET alarm /playbackstart → 本轮对话收场 → 小智 idle 退出监听
```

- **为什么不用固件自带的点歌**：原厂 alarm 的内置播放器会播放网易默认歌单（经常冒出日文歌），而且不支持相声小品等搜索；改造版 alarm 已在 `xiaozhi/tools.go` 里把 `1key/playmusic/search/playlist/play/next/prev/like` 等内置音乐命令全部拦截，统一引导模型用 `play_song / next_song / stop_music`。
- **为什么是设备上的常驻进程**：音箱无 Python、无包管理器、根文件系统只读；`mcpgo` 是纯静态 Go 单二进制，直接放 `/data/opt/` 就能跑。
- **为什么开播要调 `/playbackstart`**：小智在播报时若继续监听，会把歌里的声音当输入，云端模型可能又调固件内置播放器 → 串歌。`/playbackstart` 复用"内置播放器开播"的收场逻辑：正在听立刻停、正在说等这句说完 → 回 idle。灯效则交给 ledd 的 music 状态（会话结束不再闪红）。

---

## 5.2 第一步：在小智控制台创建 MCP 接入点

1. 登录 [xiaozhi.me](https://xiaozhi.me) 控制台
2. 找到 **MCP 接入点**（MCP 服务 / 智能体接入点），新建一个，名称随意（例如 `叮咚-2`）
3. 它会给你一个 **token**（或完整 `wss://api.xiaozhi.me/mcp/?token=xxx` 地址）
4. 把 token 写到设备上（**权限 600**）：

```sh
ssh $DD 'umask 077; cat > /data/opt/mcp-token'   # 粘贴 token（或完整 wss 地址）后按 Ctrl-D
ssh $DD 'chmod 600 /data/opt/mcp-token; wc -c /data/opt/mcp-token'
```

> `mcp-token` 内容两种格式都支持：纯 token（程序自动拼 `wss://api.xiaozhi.me/mcp/?token=`）；或直接写完整 `wss://...` URL。
> 也可以用环境变量 `MCP_ENDPOINT` 或 `MCP_TOKEN_FILE` 覆盖（见 `mcpgo/main.go`）。

---

## 5.3 第二步：部署 mcpgo

### 方式 A：直接用仓库里的成品二进制（最快）

```bash
# 本机仓库目录下
gzip -9 -c bin/mcpgo | base64 -w0 | ssh $DD \
  "base64 -d | gzip -d > /tmp/mcpgo.new && chmod +x /tmp/mcpgo.new && md5sum /tmp/mcpgo.new"
ssh $DD 'kill $(pidof mcpgo) 2>/dev/null; sleep 1; mv /tmp/mcpgo.new /data/opt/mcpgo && chmod +x /data/opt/mcpgo && sync'
# 开机自启脚本（若 4.3 步骤 3 已上传过 boot.d/40-mcp.sh 可跳过）
ssh $DD 'chmod +x /data/etc/boot.d/40-mcp.sh; sh /data/etc/boot.d/40-mcp.sh; sleep 3; tail -5 /data/opt/mcpgo.log'
```

**成功日志**（`/data/opt/mcpgo.log`）：

```
xiaozhi-tools-go started (bus+music+food-meta), tools: 31
[role] role-config.json 未找到 (...), 角色切换工具将不可用     ← 没配角色时会有这行，不影响点歌
Successfully connected ...                                      ← 已连上小智 MCP 网关
```

> 连上之后回到小智控制台，该接入点的工具列表应能看到 `play_song`、`next_song`、`stop_music`、`search_song` 等 31 个工具。
> 如果控制台看不到工具：确认小智控制台里**设备已绑定这个接入点**（在智能体 / 设备设置里关联）。

### 方式 B：从源码自己编（改过代码时）

```bash
# 本机需要 Go 1.23+；在仓库根目录
bash deploy/deploy_mcp.sh.tmpl     # 先看文件头部注释，按需设置环境变量：
#   DD_HOST=<音箱IP>  DD_PASS=<ssh密码>  MCP_SRC=./src/mcpgo  bash deploy/deploy_mcp.sh.tmpl
```

脚本等价于：`CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags "-s -w"` → gzip+base64 上传到 `/tmp/mcpgo.new` → 停旧进程 → `mv` 替换 → 装 `40-mcp.sh` → 重启看日志。

---

## 5.4 第三步：验证点歌

### 离线单发（不用说话，直接测工具链）

```sh
# 在音箱上：-playone <歌名/歌手/段子名>，会走搜索→解码→aplay -c 2→audiod
ssh $DD '/data/opt/mcpgo -playone "刘德华 中国人" > /tmp/po.log 2>&1 & sleep 6; head -30 /tmp/po.log; echo ==PS; ps w | grep -E "aplay|mcpgo" | grep -v grep; echo ==LED; ls -l /tmp/led_music; echo ==XZ; curl -s http://127.0.0.1:8080/xiaozhi | head -c 160'
```

期望：6 秒内已经有声音；日志出现搜索候选、跳过试听、开始解码；`/tmp/led_music` 存在且 mtime 在刷新；`/xiaozhi` 的 `state` 为 `idle`（`/playbackstart` 已让它收场）；灯环橙色流光；`/status` 的 `nowPlaying` 变为歌曲名。

> 测完让它自己播完或 `curl -s http://127.0.0.1:8080/aistop` 停掉；**不要**在用户正在听歌时并发 `-playone`（同通道会互相抢占）。

### 语音实测

| 你说 | 期望 |
|---|---|
| 「放一首刘德华的中国人」 | 1 秒内出声；橙流光；小智自动退出监听；说「下一首」可切歌 |
| 「来段郭德纲的相声」/「放个小品」 | 同上（相声/小品/评书/戏曲都走 `play_song` 搜索） |
| 「停掉 / 别放了」 | 音乐停、灯灭（回到 idle 灭灯）；说「退下」结束对话会红闪 2 下 |
| 播放中喊「小度小度」或按 O 键 | 音乐暂停 → 小智聆听 → 聊完自动续播（说「退下吧」则不续播） |
| 按月亮键 | 立即停音乐 + 红闪 2 下 |

### 常见点歌问题

| 现象 | 原因 | 处理 |
|---|---|---|
| 「放歌」没声音，日志显示选了 11 秒的短歌 | 酷我首条候选是试听片段 | 已内置 Content-Length 预判（标称≥120s 且估算<35% 跳过换下一候选）；若仍遇到，换关键词重说 |
| 说「放歌」却冒出别的中文歌/日文歌 | 固件内置播放器没被禁用（用了旧 alarm） | 确认 `/data/opt/alarm` md5 是改造版；`xiaozhi/tools.go` 的拦截在改造版里 |
| 播放中一直无法唤醒 | `asound.conf` 还是旧路由 / 没有 AEC 版 waked | 见 [04 的 asound.conf 说明](04-部署语音助手组件.md) 与 [07 故障排查](07-故障排查与踩坑.md) |
| 说「退下」只关歌，小智还在听 | 云端未关连接 | logfilter 兜底（需部署 Go 版 logfilter）；10 秒内本地 `/aistop` |
| 播放时卡顿、日志 `播放队列已满/写入失败`、`reject (busy)` | 点歌走了 `-c 1` 占了 voice 通道 | 必须 `-c 2`；audiod 为抢占式；用仓库现成二进制不会出现 |
| 日志 `MCP_ENDPOINT (或 /data/opt/mcp-token) 未配置` | 没放 token | 回到 5.2 |
| 连不上网关 / 401 | token 错、过期或接入点被删 | 控制台重建接入点换 token，重启 mcpgo |
| 控制台里工具列表空 | 控制台没把接入点绑到设备/智能体 | 在控制台设备或智能体设置里关联 MCP 接入点 |

---

## 5.5 可选：角色切换（MCP 角色库）

`mcpgo` 内置 4 个角色工具：`list_roles`、`search_roles`、`get_current_role`、`switch_role`，配套 49 个角色的角色库 `roles.json`。需要你提供两样东西（**只需在控制台能查到**）：

1. 一个 **agent_id**（小智控制台里你的智能体/角色的数字 ID）
2. 一个 **login_token**（控制台登录态，字符串）

```sh
# 从仓库 src/mcpgo/ 上传角色库 + 写好配置（权限 600）
gzip -9 -c src/mcpgo/roles.json | base64 -w0 | ssh $DD "base64 -d | gzip -d > /data/opt/roles.json && chmod 644 /data/opt/roles.json"
ssh $DD 'umask 077; cat > /data/opt/role-config.json' <<'EOF'
{"agent_id":"<你的agent_id>","login_token":"<你的login_token>","auto_exit":true}
EOF
ssh $DD 'chmod 600 /data/opt/role-config.json; kill $(pidof mcpgo); sleep 1; sh /data/etc/boot.d/40-mcp.sh; sleep 2; grep -E "role|tools:" /data/opt/mcpgo.log | tail -3'
```

期望日志：`[role] 角色库已加载: 49 个角色, agent=...`，且 `tools: 31`。

| 字段 | 说明 |
|---|---|
| `agent_id` | 小智控制台你的角色/智能体 ID（切角色就是切它） |
| `login_token` | 登录凭据（**600 权限**，不要入 git） |
| `auto_exit` | 切完角色后让小智自动退下，下次唤醒即以新角色对话 |

用法：对小智说「切成猴哥」「有哪些角色」「搜索一下唐僧」等。切换带 180 秒防重放锁（防模型重复调用）。

> 没配 `role-config.json` 时 mcpgo 照常启动，只少了 4 个角色工具（启动日志有 `[role] ... 未找到` 提示）。`roles.json` 在 `src/mcpgo/roles.json`。

---

## 5.6 可选：其它内置工具

| 工具组 | 工具名 | 额外配置（不配则该组工具调用时返回未配置） |
|---|---|---|
| 点餐（麦当劳/来客）元工具 | `food_search_tools`、`food_describe_tool`、`food_call_tool` | `/data/opt/mcd-token`、`/data/opt/lk-token`（或环境变量 `MCD_TOKEN`/`LK_TOKEN`），由对应 MCP 服务提供 |
| LED 灯板元工具 | `led_nl`、`led_control` | 通过 HTTP 调「2812 灯板 MCP」网站（sharecode 换 cookie）。**源码里的 sharecode 是占位符**，请改成你自己的：环境变量 `LED_MCP_HOME=https://.../?sharecode=你的码`，或改 `src/mcpgo/ledmcp.go` 常量后重编 |
| 公交（车来了） | `bus_list_cities`、`bus_get_city_config`、`bus_search`、`bus_get_line_route`、`bus_plan_transit` 等 15 个 | 无需配置（公开接口，只读查询）；未指定地点时回退到默认位置「东方明珠」（`121.499809, 31.239666`，高德 GCJ-02） |
| 音乐 | `play_song`、`search_song`、`get_play_url`、`next_song`、`stop_music`、`list_sources`、`selftest_audio` | `/data/opt/mcp-token`（5.2） |

> `selftest_audio` 可用于自检音频通道；`list_sources` 列出可用音源（当前酷我为主）。
>
> **默认位置**：公交（`bus_get_my_location` / `bus_get_nearby_stops` / `bus_plan_transit` 起点）和瑞幸点餐在用户没说地点时会回退到「东方明珠」（上海市浦东新区陆家嘴街道世纪大道 1 号，`longitude=121.499809, latitude=31.239666`）。想改成你所在城市的地标，改 `src/mcpgo/main.go` 的 `defPlace / defLat / defLng`（及 `bus_get_my_location` 里的 `district / town / formatted_address`）和 `src/mcpgo/foodmcp.go` 里瑞幸工具描述中的默认坐标，再按 [06 · 编译指南](06-编译指南.md) 重编 mcpgo 即可。

---

**下一步 →** [06 · 编译指南](06-编译指南.md) ｜ [07 · 故障排查与踩坑](07-故障排查与踩坑.md) ｜ [08 · 速查手册](08-速查手册.md)
