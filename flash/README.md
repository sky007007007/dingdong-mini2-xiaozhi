# flash/ · 刷机脚本目录

目录结构按上游脚本的路径约定排好（脚本用 `Path(__file__).resolve().parent` 推算根目录），**按下面补齐两处你自备的东西即可直接运行**：

```
flash/
├── dingdong_setup.py                     一键向导（备份 → 核验 → 写 USRDATA → 对齐 Slot A → 扩展存储）
├── serial_backup.py                      COM 口 128MB 只读备份（推荐）
├── brom_capture.py                       诊断：抓 BROM 设备并握手关看门狗
├── tools/
│   ├── nand-reader/
│   │   ├── dump_nand_readonly.py         libusb 路线只读读 NAND（向导内部调用）
│   │   ├── descramble_and_extract.py     PRBS-15 解扰 + 切 13 个分区
│   │   ├── wait_brom.py                  BROM 握手（COM/WinUSB 诊断）
│   │   └── prebuilt/mt8516_nand_reader.bin
│   └── root-bootstrap/
│       └── flash_usrdata_adb.py          RAM-boot Fastboot 写 USRDATA（向导内部调用）
├── firmware/
│   └── 2018_baseline/
│       ├── manifest.json                 ✅ 已内置（SHA256 清单）
│       ├── TEE1_2018.bin                 ← 你放：官方 2018 签名基线（7 个文件，见下）
│       ├── BOOTIMG1_2018.bin
│       ├── ROOTFS1_2018.bin.gz
│       ├── MISC_2018.bin
│       ├── lk.bin
│       ├── mtd_flasher
│       └── userdata_universal.ubi
└── mtkclient/                            ← 你放：git clone https://github.com/bkerler/mtkclient.git
```

## 你需要准备的

1. `firmware/2018_baseline/` 下的 7 个固件文件（`manifest.json` 已内置，校验以它为准；不在本仓库分发）。
2. `mtkclient/`：`git clone https://github.com/bkerler/mtkclient.git flash/mtkclient`，并 `pip install -r flash/mtkclient/requirements.txt`。
3. Python 依赖：`pip install pyserial pyusb pycryptodome`；`adb` / `fastboot`（Android platform-tools）。

## 运行（在 `flash/` 目录下）

```powershell
# 1) 只读全量备份（推荐 COM 口通道；COM 口在设备管理器里查）
$env:MT_BROM_PORT = "COM99"; $env:MT_BACKUP_OUT = "D:\dd-backup"
python serial_backup.py

# 2) 一键刷机（默认读 ./firmware/2018_baseline 和 ./mtkclient）
python dingdong_setup.py --wifi-ssid "你的WiFi" --wifi-psk "你的密码"
```

详细说明与安全红线见 [`../docs/02-刷机与提权.md`](../docs/02-刷机与提权.md)。
