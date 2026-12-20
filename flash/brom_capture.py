"""Robust BROM capture: detect device via libusb, find COM port via registry, handshake to disable WDT.
Run THIS in your own PowerShell. Hold Vol+ Vol- and plug in during the 600s window.
"""
import os
import sys
import time
from pathlib import Path

ROOT = Path(os.environ.get("MT8516_ROOT", str(Path(__file__).resolve().parent)))
sys.path.insert(0, str(ROOT / "tools" / "nand-reader"))
from wait_brom import handshake_com_port, init_libusb_backend, scan_libusb, BROM_VID, BROM_PIDS


def log(msg):
    print("[%s] %s" % (time.strftime("%H:%M:%S"), msg), flush=True)


usb_core, backend = init_libusb_backend(ROOT / "mtkclient")
log("libusb backend: %s" % ("OK" if backend else "NONE"))
log("准备就绪：请按住 Vol+ 和 Vol- 不放，然后插入 USB 数据线（窗口 600 秒）")


def com_candidates():
    out = []
    try:
        import winreg
        base = r"SYSTEM\CurrentControlSet\Enum\USB"
        for pid in BROM_PIDS:
            vp = "VID_%04X&PID_%04X" % (BROM_VID, pid)
            try:
                k = winreg.OpenKey(winreg.HKEY_LOCAL_MACHINE, base + "\\" + vp)
            except OSError:
                continue
            i = 0
            while True:
                try:
                    inst = winreg.EnumKey(k, i)
                    i += 1
                except OSError:
                    break
                try:
                    pk = winreg.OpenKey(k, inst + r"\Device Parameters")
                    port, _ = winreg.QueryValueEx(pk, "PortName")
                    port = str(port).strip()
                    if port and port.upper() not in [x.upper() for x in out]:
                        out.append(port)
                    winreg.CloseKey(pk)
                except OSError:
                    pass
            winreg.CloseKey(k)
    except Exception as e:
        log("winreg err: %r" % e)
    return out


deadline = time.monotonic() + 600
last = 0
while time.monotonic() < deadline:
    hits = scan_libusb(usb_core, backend) if (usb_core and backend) else []
    cands = com_candidates()
    now = time.monotonic()
    if (hits or cands) and now - last > 2:
        log("检测到信号: libusb=%s  COM候选=%s" % (hits, cands))
        last = now
    for p in cands:
        try:
            info = handshake_com_port(p)
            if info and info.get("wdt_disabled"):
                tc = info.get("target_config") or {}
                log("SUCCESS on %s: hwcode=%s sbc=%s sla=%s daa=%s" % (
                    p, info.get("hwcode"), tc.get("sbc"), tc.get("sla"), tc.get("daa")))
                log(">>> 设备已锁定在 BROM，保持插线。下一步用 Zadig 换 WinUSB。")
                sys.exit(0)
        except Exception as e:
            if now - last > 2:
                log("  %s 握手失败: %r" % (p, e))
    time.sleep(0.15)

log("超时：未捕获到 BROM 握手")
sys.exit(1)
