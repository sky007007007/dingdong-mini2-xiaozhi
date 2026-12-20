#!/usr/bin/env python3
"""Dual-mode (COM/usbser + WinUSB/libusb) MT8516 BootROM listener & watchdog lock.

Strictly read-only (does not touch flash):
- Before Zadig (Windows default usbser.sys COM port): handshakes BROM, disables
  the watchdog timer (0x10007000 = 0x22000000) so the speaker stays safely
  parked in BROM, reads chip/security info, and releases the COM handle so you
  can calmly switch the driver to WinUSB in Zadig without racing a timeout.
- After Zadig (WinUSB / Linux libusb): handshakes via mtkclient, disables the
  watchdog, prints chip/security info, and confirms WinUSB readiness for
  dump_nand_readonly.py / flash_usrdata_adb.py.
"""

import argparse
import os
import struct
import sys
import time
from pathlib import Path

BROM_VID = 0x0E8D
BROM_PIDS = (0x0003, 0x2000)
SCRIPT_DIR = Path(__file__).resolve().parent
REPO_ROOT = SCRIPT_DIR.parent.parent


def log(msg: str) -> None:
    print(f"[{time.strftime('%H:%M:%S')}] {msg}", flush=True)


def read_exact_serial(ser, n: int, timeout_s: float = 1.0) -> bytes:
    buf = bytearray()
    deadline = time.monotonic() + timeout_s
    while len(buf) < n:
        chunk = ser.read(n - len(buf))
        if chunk:
            buf.extend(chunk)
        elif time.monotonic() >= deadline:
            break
    return bytes(buf)


def serial_echo(ser, data: bytes) -> bool:
    ser.write(data)
    ser.flush()
    rx = read_exact_serial(ser, len(data), timeout_s=1.0)
    return rx == data


def brom_sync_serial(ser, max_rounds: int = 20) -> bool:
    seq = [
        (b"\xa0", b"\x5f"),
        (b"\x0a", b"\xf5"),
        (b"\x50", b"\xaf"),
        (b"\x05", b"\xfa"),
    ]
    ser.reset_input_buffer()
    ser.reset_output_buffer()
    idx = 0
    attempts = 0
    while idx < len(seq) and attempts < max_rounds * len(seq):
        attempts += 1
        tx, expect = seq[idx]
        ser.write(tx)
        ser.flush()
        rx = read_exact_serial(ser, 1, timeout_s=0.15)
        if rx == expect:
            idx += 1
        else:
            idx = 0
            time.sleep(0.02)
    return idx == len(seq)


def handshake_com_port(port_name: str):
    import serial

    ser = serial.Serial(
        port=port_name,
        baudrate=115200,
        bytesize=serial.EIGHTBITS,
        parity=serial.PARITY_NONE,
        stopbits=serial.STOPBITS_ONE,
        timeout=0.3,
        write_timeout=0.5,
        xonxoff=False,
        dsrdtr=False,
        rtscts=False,
    )
    try:
        if not brom_sync_serial(ser):
            return None

        hwcode = None
        if serial_echo(ser, b"\xfd"):
            resp = read_exact_serial(ser, 4, timeout_s=0.5)
            if len(resp) == 4:
                hwcode, status = struct.unpack(">HH", resp)
                if status > 0xFF:
                    hwcode = None

        wdt_ok = False
        if (
            serial_echo(ser, b"\xd4")
            and serial_echo(ser, struct.pack(">I", 0x10007000))
            and serial_echo(ser, struct.pack(">I", 1))
        ):
            st1_raw = read_exact_serial(ser, 2, timeout_s=0.5)
            if len(st1_raw) == 2 and struct.unpack(">H", st1_raw)[0] <= 3:
                if serial_echo(ser, struct.pack(">I", 0x22000000)):
                    st2_raw = read_exact_serial(ser, 2, timeout_s=0.5)
                    if len(st2_raw) == 2 and struct.unpack(">H", st2_raw)[0] <= 0xFF:
                        wdt_ok = True

        tc_info = {}
        if serial_echo(ser, b"\xd8"):
            resp = read_exact_serial(ser, 6, timeout_s=0.5)
            if len(resp) == 6:
                tc, status = struct.unpack(">IH", resp)
                if status <= 0xFF:
                    tc_info = {
                        "raw": tc,
                        "sbc": bool(tc & 0x1),
                        "sla": bool(tc & 0x2),
                        "daa": bool(tc & 0x4),
                    }

        return {
            "hwcode": hwcode,
            "wdt_disabled": wdt_ok,
            "target_config": tc_info,
        }
    finally:
        try:
            ser.close()
        except Exception:
            pass


def init_libusb_backend(mtkclient_dir: Path):
    try:
        import usb.backend.libusb1
        import usb.core
    except ImportError:
        return None, None

    if sys.platform == "win32":
        win_dir = mtkclient_dir / "mtkclient" / "Windows"
        dll_name = "libusb-1.0.dll" if (struct.calcsize("P") * 8 == 64) else "libusb32-1.0.dll"
        dll_path = win_dir / dll_name
        if win_dir.is_dir():
            if hasattr(os, "add_dll_directory"):
                os.add_dll_directory(str(win_dir))
            os.environ["PATH"] = str(win_dir) + os.pathsep + os.environ.get("PATH", "")
        if dll_path.is_file():
            backend = usb.backend.libusb1.get_backend(find_library=lambda _: str(dll_path))
            return usb.core, backend
    return usb.core, usb.backend.libusb1.get_backend()


def scan_com_ports():
    hits = []
    seen = set()
    try:
        from serial.tools import list_ports
        for p in list_ports.comports():
            if p.vid == BROM_VID and p.pid in BROM_PIDS:
                hits.append((p.device, p.vid, p.pid, p.description))
                seen.add(p.device.upper())
    except ImportError:
        pass

    # Fallback: registry enumeration when pyserial/WMI cannot see COM ports.
    if sys.platform == "win32":
        try:
            import winreg
            live = set()
            try:
                k = winreg.OpenKey(winreg.HKEY_LOCAL_MACHINE, r"HARDWARE\DEVICEMAP\SERIALCOMM")
                j = 0
                while True:
                    try:
                        _, v, _ = winreg.EnumValue(k, j)
                        j += 1
                        live.add(str(v).strip().upper())
                    except OSError:
                        break
                winreg.CloseKey(k)
            except OSError:
                pass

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
                        if port.upper() in live and port.upper() not in seen:
                            hits.append((port, BROM_VID, pid, "MediaTek USB Port"))
                            seen.add(port.upper())
                        winreg.CloseKey(pk)
                    except OSError:
                        pass
                winreg.CloseKey(k)
        except Exception:
            pass
    return hits


def scan_libusb(usb_core, backend):
    if usb_core is None or backend is None:
        return []
    hits = []
    try:
        for d in usb_core.find(find_all=True, idVendor=BROM_VID, backend=backend):
            if d.idProduct in BROM_PIDS:
                hits.append((d.idVendor, d.idProduct, getattr(d, "bus", None), getattr(d, "address", None)))
    except Exception:
        pass
    return hits


def handshake_winusb(mtkclient_dir: Path):
    sys.path.insert(0, str(mtkclient_dir))
    from mtkclient.config.mtk_config import MtkConfig
    from mtkclient.Library.mtk_class import Mtk

    cfg = MtkConfig(loglevel=30)
    mtk = Mtk(config=cfg, loglevel=30)
    try:
        if not mtk.preloader.init(display=False):
            return None
        tc = mtk.config.target_config or {}
        return {
            "hwcode": mtk.config.hwcode,
            "hwver": mtk.config.hwver,
            "swver": mtk.config.swver,
            "sbc": tc.get("sbc"),
            "sla": tc.get("sla"),
            "daa": tc.get("daa"),
        }
    finally:
        try:
            mtk.port.close()
        except Exception:
            pass


def parse_args():
    parser = argparse.ArgumentParser(
        description="Wait for MT8516 BROM (COM or WinUSB), lock it by disabling WDT, and verify handshake."
    )
    parser.add_argument(
        "--mtkclient",
        type=Path,
        default=REPO_ROOT / "mtkclient",
        help="Path to cloned mtkclient repository (default: ./mtkclient)",
    )
    parser.add_argument(
        "--timeout",
        type=int,
        default=180,
        help="Seconds to wait for BROM connection (default: 180)",
    )
    return parser.parse_args()


def main() -> int:
    args = parse_args()
    try:
        import serial  # noqa: F401
        has_pyserial = True
    except ImportError:
        has_pyserial = False

    has_mtkclient = (args.mtkclient / "mtkclient").is_dir()
    usb_core, usb_backend = init_libusb_backend(args.mtkclient) if has_mtkclient else (None, None)

    if not has_pyserial and usb_backend is None:
        log("ERR: Neither pyserial nor mtkclient/libusb backend is available. Run: pip install -r mtkclient/requirements.txt")
        return 2

    log(
        f"Listening for MT8516 BROM (0E8D:0003) "
        f"[COM={'ok' if has_pyserial else 'missing'}, WinUSB={'ok' if usb_backend else 'unavailable'}, timeout={args.timeout}s]..."
    )

    deadline = time.monotonic() + args.timeout
    if (has_pyserial and scan_com_ports()) or scan_libusb(usb_core, usb_backend):
        log("检测到已有 0E8D:0003 设备（可能已握过手），请先拔掉 USB 线...")
        while (has_pyserial and scan_com_ports()) or scan_libusb(usb_core, usb_backend):
            if time.monotonic() >= deadline:
                log(f"等待超时（{args.timeout}s）：已有 BROM 设备未拔出。")
                return 1
            time.sleep(0.15)
        time.sleep(0.3)

    log("请保持音箱断电，同时按住 Vol+ 和 Vol- 不放并插入数据 USB 线...")

    while time.monotonic() < deadline:
        if has_pyserial:
            com_hits = scan_com_ports()
            if com_hits:
                port_name, vid, pid, desc = com_hits[0]
                log(f"检测到 Windows 默认串口模式 BROM: {port_name} ({vid:04X}:{pid:04X} - {desc})")
                time.sleep(0.05)
                try:
                    info = handshake_com_port(port_name)
                    if info and info.get("wdt_disabled"):
                        tc = info.get("target_config") or {}
                        hwcode_str = f"0x{info['hwcode']:04x}" if info.get("hwcode") is not None else "unknown"
                        log(
                            f"BROM 握手成功并已关闭看门狗 (WDT DISABLED): "
                            f"hwcode={hwcode_str} sbc={tc.get('sbc')} sla={tc.get('sla')} daa={tc.get('daa')}"
                        )
                        print(
                            "\n>>> 设备已稳定锁定在 BROM 模式（不会超时自动重启），已释放串口句柄。\n"
                            ">>> 请【保持数据线连接不要拔掉】，现在可从容打开 Zadig：\n"
                            "    1. Options -> List All Devices\n"
                            "    2. 选中 MediaTek USB Port / USB 串行设备 (VID_0E8D&PID_0003)\n"
                            "    3. 将驱动替换为 WinUSB\n",
                            flush=True,
                        )
                        return 0
                    log("COM 握手未就绪，继续重试...")
                except Exception as e:
                    log(f"COM 握手异常 ({port_name}): {e}")
                    time.sleep(0.15)

        winusb_hits = scan_libusb(usb_core, usb_backend)
        if winusb_hits:
            vid, pid, bus, addr = winusb_hits[0]
            log(f"检测到 WinUSB/libusb 模式 BROM: {vid:04X}:{pid:04X} (bus={bus}, addr={addr})")
            time.sleep(0.1)
            try:
                info = handshake_winusb(args.mtkclient)
                if info:
                    log(
                        f"WinUSB 驱动就绪，BROM 握手成功 (WDT DISABLED): "
                        f"hwcode=0x{info['hwcode']:x} hwver=0x{info['hwver']:x} swver=0x{info['swver']:x} "
                        f"sbc={info['sbc']} sla={info['sla']} daa={info['daa']}"
                    )
                    print(
                        "\n>>> WinUSB 驱动与 BROM 通信正常，可拔掉 USB 线，继续运行 dump_nand_readonly.py 开始全量备份。\n",
                        flush=True,
                    )
                    return 0
                log("WinUSB 握手返回 False，继续重试...")
            except Exception as e:
                log(f"WinUSB 握手异常: {e}")
                time.sleep(0.2)

        time.sleep(0.05)

    log(f"等待超时（{args.timeout}s）：未检测到 0E8D:0003 BROM 设备，请确认使用带数据传输功能的 USB 线。")
    return 1


if __name__ == "__main__":
    sys.exit(main())
