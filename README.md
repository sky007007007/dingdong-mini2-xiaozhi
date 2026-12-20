# 叮咚 mini2 → 小智语音助手 · 完整复刻指南

把二手 **京东叮咚 mini2（LS-TOP2 / MediaTek MT8516）** 智能音箱，从原厂状态一步步改造成接入 [小智（xiaozhi.me）](https://xiaozhi.me) 的可玩语音助手：

> 语音唤醒「小度小度」· 点歌 / 相声 / 小品 / 评书 / 戏曲 · 流式边下边播 · 播放中语音打断、聊完自动续播 · 八种灯环状态 · 自定义闹钟音乐 · 31 个 MCP 工具（角色切换 / 点餐 / 公交 / 灯板…）

本项目是 **一台真机跑通后的完整复刻资料**：物料清单 → 刷机提权 → 小智绑定 → 组件部署 → 点歌 MCP → 编译 / 排错 / 速查，全部是实际踩过坑之后的定稿版本，不是理论方案。

---

## 它能做到什么

| 能力 | 说明 |
|---|---|
| 语音唤醒 | 喊「小度小度」唤醒（本地 MFCC+DTW，8 麦 + 回声消除），或按 **O 键 / Mic 键** |
| 智能对话 | 原厂 alarm 内置的小智客户端，WSS 连 `api.tenclass.net`，支持激活码配对 |
| 点歌 / 听段子 | 说「放一首刘德华的中国人」「来段郭德纲的相声」「放个小品」「来段评书」→ 小智调 MCP 工具 `play_song` → 酷我搜索 → **流式解码**（不落盘，首音 <1s）→ 立体声播放 |
| 播放模式 | 开播即 **橙灯流光**，并通知 alarm 结束本轮对话（小智退出监听，不再冒出固件自带歌单） |
| 播放中打断 | 播放时喊「小度小度」/ 按 O 键 → 音乐暂停 → 对话 → 聊完从原处续播；说「退下」则保持停止 |
| 停止 / 结束 | 说「退下 / 拜拜 / 再见」，或按月亮键 → **红灯闪 2 下**，回到待机 |
| 音频统一出口 | 常驻 `audiod` 混音：voice（TTS 24k）与 music（44.1k 立体声）双通道，语音优先、音乐让位，无开关 PCM 的爆音 |
| 灯效 | idle 灭 / 唤醒黄闪 / 停止红闪 2 下 / 聆听蓝流光 / 思考紫流光 / 说话绿呼吸 / 音乐橙流光 / 闹钟红呼吸 |
| 闹钟 | 原来只能响网易默认日文歌单 → 改为本地 `/data/opt/alarm_music` 自定义歌单，歌曲可自助增删 |
| MCP 工具 | 自研 `mcpgo`（单二进制常驻）：点歌套件 + 角色切换（49 角色库）+ 点餐 + 公交 + LED 灯板等共 31 个工具 |

---

## 复刻路线（五步）

```
第 1 步 资料收集与物料准备   →  docs/01-资料收集与物料准备.md
第 2 步 刷机提权（BROM 备份） →  docs/02-刷机与提权.md
第 3 步 联网与小智绑定       →  docs/03-联网与小智绑定.md
第 4 步 部署语音助手组件     →  docs/04-部署语音助手组件.md
第 5 步 点歌 MCP 与角色配置  →  docs/05-MCP点歌与角色.md
```

| 步骤 | 你要做的事 | 预计耗时 | 难度 |
|---|---|---|---|
| 1 | 买一台叮咚 mini2 + 一根能传数据的 Micro-USB 线，装好 Python / adb / Go | 0.5 天（等快递不算） | ★ |
| 2 | BROM 全量只读备份（约 20 分钟）→ 一键刷机提权 → 配网 → SSH 登录 | 1~2 小时 | ★★★ |
| 3 | 打开小智开关 → 取配对码 → xiaozhi.me 控制台添加设备 → 对话测试 | 20 分钟 | ★ |
| 4 | 把 `bin/` `deploy/` 传上音箱，配 9 个开机自启脚本，逐个验证 | 1~2 小时 | ★★ |
| 5 | 小智控制台建 MCP 接入点 → 拿 token → 部署 `mcpgo` → 角色切换配置 | 30 分钟 | ★★ |

> 第 4、5 步也可直接从**编译**开始自己做（`docs/06-编译指南.md`）；本仓库 `bin/` 已带可用的 arm64 二进制，可以先跑通再改。

### 配套文档

| 文档 | 内容 |
|---|---|
| [docs/01-资料收集与物料准备.md](docs/01-资料收集与物料准备.md) | 机型识别、物料 BOM、软件工具链、固件与源码清单、动手前检查表 |
| [docs/02-刷机与提权.md](docs/02-刷机与提权.md) | BROM 进入、128MB 只读备份、免拆刷机提权（Root/ADB/SSH/RNDIS）、分区布局、救砖 |
| [docs/03-联网与小智绑定.md](docs/03-联网与小智绑定.md) | 配网、SSH、打开小智客户端、激活码配对、对话验证 |
| [docs/04-部署语音助手组件.md](docs/04-部署语音助手组件.md) | 7 个常驻进程的部署顺序、boot.d、配置说明、逐项验证、日常使用 |
| [docs/05-MCP点歌与角色.md](docs/05-MCP点歌与角色.md) | MCP 接入点 token、`mcpgo` 部署、角色切换、点餐/灯板等可选工具、酷我点歌原理 |
| [docs/06-编译指南.md](docs/06-编译指南.md) | Go 交叉编译（arm64 静态）、alarm 的 Go 1.27.4 工具链、上传与原子替换、重启铁律 |
| [docs/07-故障排查与踩坑.md](docs/07-故障排查与踩坑.md) | 现象 → 根因 → 修复 对照表（音频卡顿、试听片段、退下不关会话、唤醒失效…） |
| [docs/08-速查手册.md](docs/08-速查手册.md) | HTTP 接口、按键码、灯效状态、文件路径、唤醒参数、版本 md5 |

### 原版资料（HTML，离线可看）

- [`docs/reference/full-guide.html`](docs/reference/full-guide.html) — 改造完整说明：架构 / 分工 / 链路 / 里程碑 / 根因 全景（Markdown 文档的"母版"）
- [`docs/reference/quick-reference.html`](docs/reference/quick-reference.html) — 关键数据速查：连接与网络、分区、服务、键位、灯效、接口（早期快照）
- [`docs/reference/flash-and-bind.html`](docs/reference/flash-and-bind.html) — 刷机到绑定六步流程原稿

> 参考 HTML 里的主机名、IP、MAC、配对码、WiFi 已替换为占位值（`aa:bb:cc:dd:ee:ff`、`192.168.1.50` 等），以你设备的实际值为准。

---

## 仓库结构

```
dingdong-mini2-xiaozhi/
├── README.md                 本文
├── docs/                     复刻文档（Markdown 8 篇 + reference HTML）
├── flash/                    刷机脚本（来自 mt8516-speaker-firmware：BROM 备份 / 一键向导 / 解包 / 核验）
│   ├── tools/nand-reader/    NAND reader 脚本 + prebuilt payload
│   ├── tools/root-bootstrap/ flash_usrdata_adb.py 等
│   └── firmware/2018_baseline/manifest.json   官方固件 SHA256 清单（固件自备）
├── src/                      全部改造组件源码（Go，6 份）
│   ├── alarm/                固件主程序（基于 workdayAlarmClockGo 改造：禁用内置点歌 + /playbackstart）
│   ├── mcpgo/                MCP 服务端 31 工具版（main/ws/music/rolemcp/foodmcp/ledmcp + roles.json）
│   ├── waked/                waked.go + aec.go（8ch 采集 + 双通道 NLMS 回声消除 + MFCC/DTW）
│   ├── ledd/                 ledd.go（灯环状态机）
│   ├── keyd/                 keyd.go + logfilter.go（按键映射 + 日志过滤 + 「退下」兜底）
│   └── audiod/               audiod.go（常驻混音）+ volplay_main.go（aplay 兼容客户端）
├── bin/                     arm64 静态二进制（由 src/ 以 -trimpath 构建，md5 见 MD5SUMS.txt）
│   └── alarm mcpgo waked ledd keyd logfilter audiod aplay
├── deploy/                   设备配置与启动脚本
│   ├── boot.d/               00-time-sync … 75-audiod（/data/etc/boot.d/ 开机自启）
│   ├── asound.conf           ALSA 路由（mic8 = ch0~5 六路麦，已修正）
│   ├── wake.tmpl             唤醒词模板（12 条）
│   ├── workdayAlarmClock.json 闹钟 + 小智配置模板（设备身份字段留空，首次运行自动生成）
│   ├── deploy_mcp.sh.tmpl    mcpgo 一键编译部署脚本模板
│   └── scripts/              设备端调试/验证小脚本
└── MD5SUMS.txt               bin/ deploy/ 校验和
```

---

## 硬件与前置条件

| 项目 | 要求 |
|---|---|
| 音箱 | 京东叮咚 mini2，型号 **LS-TOP2**，SoC **MT8516**（aarch64）、128MiB SLC NAND、96~256MB 内存（2018 出厂或 2019 OTA 版本均可） |
| 电脑 | Windows 10/11（刷机脚本在 Windows 上验证；Linux/macOS 可用同一套 Python 脚本，串口名改 `/dev/ttyACM*`） |
| 数据线 | **支持数据传输**的 Micro-USB 线（原装线一般只能充电，是刷机失败的常见原因） |
| 网络 | 2.4GHz Wi-Fi（MT8516 CONSYS 仅 2.4G）；能访问外网（小智云端、酷我） |
| 软件 | Python 3.12 + pyserial/pyusb/pycryptodome、Android platform-tools（adb/fastboot）、Go 1.23+（编译 alarm 需 1.27.4）、小智账号（xiaozhi.me） |

> 不需要拆机、不需要焊接、不需要刷未签名固件。所有写入都走官方签名分区，风险可控（但仍请先读 `docs/02` 的"红线"）。

---

## 安全与免责

- **先只读全量备份，再动手写**。备份是你的"后悔药"，出任何问题都能救回。
- **严禁**刷入未签名的 `UBOOT` / `TEE` / `BOOTIMG` / 自改 `ROOTFS`；**严禁**改 `pgpt` / `NVRAM` / `SEC_RO` / `BMT_RSV`。本方案的刷机只写 `USRDATA` 并让官方签名槽位对齐 2018 基线，不改安全分区。
- 刷机有变砖风险（虽可救）；设备二手价不高但请自行评估，操作造成的损失本项目不承担责任。
- 仓库**不含任何个人凭据**：小智 MCP token、角色 `login_token`、点餐 token、灯板 sharecode 均需你自行申请并写到设备上；`workdayAlarmClock.json` 里的设备身份留空（首次运行自动生成），点歌源为公开的酷我搜索接口，接口若变动需自行适配。
- 语音唤醒依赖本地录制的模板（`wake.tmpl`），你可以直接使用也可用 `waked enrollseg` 录自己的模板。

---

## 致谢 / 上游项目

- [pysn2012/mt8516-speaker-firmware](https://github.com/pysn2012/mt8516-speaker-firmware)（pysn2012，MIT）— MT8516 / 叮咚 mini2 开放固件工具链：BROM 只读备份、NAND reader、免拆 Root/ADB/SSH、一键刷机向导 `dingdong_setup.py`、原始 keyd/ledd/logfilter 与启动脚本。本项目 `flash/` 刷机脚本、`docs/01~02` 刷机流程以及 keyd/ledd/logfilter 的源头。
- [zanjie1999/workdayAlarmClockGo](https://github.com/zanjie1999/workdayAlarmClockGo)（zanjie1999）— Go 重写的「工作咩闹钟」服务端，内含小智客户端 `xiaozhi/`；本项目 `src/alarm`（alarm 主程序）的直接上游，改造内容为禁用固件内置点歌 + 新增 `/playbackstart`。
- [zanjie1999/workdayAlarmClock](https://github.com/zanjie1999/workdayAlarmClock)（zanjie1999）— 最早的 Python 工作日闹钟原版（Google Home 时代）。
- [haoyn231/xiaozhi_linux_rs](https://github.com/haoyn231/xiaozhi_linux_rs)（haoyn231，MIT）— Linux 版小智客户端（Rust），小智端侧协议（WSS / Opus / 音频采集播放）的重要参考实现。
- [小智 AI](https://xiaozhi.me)（虾哥 / xiaozhi-esp32 社区）— 云端对话与 MCP 工具生态
- [bkerler/mtkclient](https://github.com/bkerler/mtkclient) — MediaTek BROM 工具链，刷机脚本的底层依据
- 酷我音乐公开搜索接口 — 点歌音源

> 文档与自研组件（`mcpgo` / `waked` / `ledd` / `keyd` / `logfilter` / `audiod` / `volplay` 等）以 MIT 协议分享；`src/alarm` 与 `flash/` 内的上游代码/脚本版权归原作者，遵循其原仓库协议（`mt8516-speaker-firmware` 为 MIT；`workdayAlarmClockGo` 原仓库未声明许可证，仅供个人学习研究，**禁止商用**）。

---

*整理日期：2026-12-20 · 已在 LS-TOP2 真机（叮咚 mini2）上验证*
