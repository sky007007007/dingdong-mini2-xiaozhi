#!/usr/bin/env python3
"""MT8516 strictly read-only NAND backup over the usbser COM port (CDC-ACM EP1).

The BROM device's bulk endpoint 1 (0x81/0x01) is exactly what usbser.sys exposes
as the COM port data pipe. So the whole read-only NAND reader payload runs over
plain pyserial -- no WinUSB / Zadig required.

Waits for a replug (unplug -> plug), then: byte-invert handshake -> upload SRAM
reader payload (D7) -> jump (DE) -> banner -> PING -> NFI init -> NAND ID ->
full 128MB dump with per-page CRC -> SHA256 -> 4-page spot-check.
"""
import hashlib
import os
import struct
import sys
import time
import zlib
from pathlib import Path

import serial
import serial.tools.list_ports

# ---- 可按你的环境修改（也支持环境变量 MT8516_ROOT / MT_BROM_PORT / MT_BACKUP_OUT）----
ROOT = Path(os.environ.get("MT8516_ROOT", str(Path(__file__).resolve().parent)))
PAYLOAD = Path(os.environ.get("MT_NAND_READER", str(Path(__file__).resolve().parent / "tools" / "nand-reader" / "prebuilt" / "mt8516_nand_reader.bin")))
OUT = Path(os.environ.get("MT_BACKUP_OUT", str(ROOT / "backup")))
PORT = os.environ.get("MT_BROM_PORT", "COM99")  # Windows 设备管理器里 usbser 枚举出的 COM 口

CMD_PING, CMD_READ_ID, CMD_READ_PAGES, CMD_PEEK_REG, CMD_INIT_NFI, CMD_GET_LAST_ERR = range(1, 7)
EXPECTED_HWCODE = 0x8167
BANNER_CAP_PAGE_STATUS = 0x01
READ_FLAG_PAGE_STATUS = 0x01
LEGACY_PIO_TIMEOUT_SENTINEL = b"\xee" * 64
NAND_STATUS_READY, NAND_STATUS_FAIL = 0x40, 0x01
NAND_ID_PREFIXES = {
    b"\x98\xf1": "Toshiba TC58BVG0S3HTA00",
    b"\xec\xf1\x00\x95\x42\xc6": "Samsung EC F1 00 95 42 C6",
    b"\xc8\xd1": "GigaDevice/Unknown 128MiB SLC (c8 d1)",
}
LOG = ROOT / ("serial_backup_%s.log" % time.strftime("%H%M%S"))

rx_stash = bytearray()


def log(msg):
    line = "[%s] %s" % (time.strftime("%H:%M:%S"), msg)
    print(line, flush=True)
    try:
        with open(LOG, "a", encoding="utf-8") as f:
            f.write(line + "\n")
    except Exception:
        pass


def port_present():
    try:
        return PORT in [p.device for p in serial.tools.list_ports.comports()]
    except Exception:
        return False


def wait_for_replug(timeout_unplug=180, timeout_plug=180):
    log("Waiting for UNPLUG (device currently in polluted BROM state)...")
    t0 = time.time()
    while port_present():
        if time.time() - t0 > timeout_unplug:
            log("TIMEOUT waiting for unplug")
            return False
        time.sleep(0.3)
    time.sleep(0.6)
    log("UNPLUG detected. Waiting for PLUG (hold Vol+ & Vol-)...")
    t0 = time.time()
    while not port_present():
        if time.time() - t0 > timeout_plug:
            log("TIMEOUT waiting for plug")
            return False
        time.sleep(0.15)
    time.sleep(0.25)
    log("PLUG detected, grabbing BROM immediately...")
    return True


def read_exact(ser, n, timeout_s=3.0):
    buf = bytearray()
    deadline = time.monotonic() + timeout_s
    while len(buf) < n:
        chunk = ser.read(n - len(buf))
        if chunk:
            buf.extend(chunk)
        elif time.monotonic() >= deadline:
            break
    return bytes(buf)


def sync(ser, max_rounds=60):
    seq = [(b"\xa0", b"\x5f"), (b"\x0a", b"\xf5"), (b"\x50", b"\xaf"), (b"\x05", b"\xfa")]
    ser.reset_input_buffer()
    ser.reset_output_buffer()
    idx, attempts = 0, 0
    while idx < len(seq) and attempts < max_rounds * len(seq):
        attempts += 1
        tx, expect = seq[idx]
        ser.write(tx)
        ser.flush()
        rx = read_exact(ser, 1, 0.25)
        if rx == expect:
            idx += 1
        else:
            idx = 0
            time.sleep(0.01)
    return idx == len(seq)


def echo(ser, data, timeout_s=1.0):
    if isinstance(data, int):
        wire = struct.pack(">I", data)
    elif isinstance(data, bytes):
        wire = data
    else:
        wire = bytes(data)
    ser.write(wire)
    ser.flush()
    return read_exact(ser, len(wire), timeout_s) == wire


def rword(ser, timeout_s=2.0):
    raw = read_exact(ser, 2, timeout_s)
    return struct.unpack(">H", raw)[0] if len(raw) >= 2 else 0xFFFF


def checksum16(data):
    if len(data) % 2:
        data += b"\x00"
    chk = 0
    for (v,) in struct.iter_unpack("<H", data):
        chk ^= v
    return chk & 0xFFFF


def send_da(ser, addr, data):
    if len(data) % 2:
        data += b"\x00"
    chk = checksum16(data)
    for label, d in (("D7", b"\xd7"), ("addr", addr), ("len", len(data)), ("zero", 0)):
        if not echo(ser, d):
            log("send_da: echo %s failed" % label)
            return False
    status = rword(ser)
    if status >= 0x1000:
        log("send_da: header status=0x%04x" % status)
        return False
    for i in range(0, len(data), 0x1000):
        ser.write(data[i:i + 0x1000])
        ser.flush()
    dev_chk, status2 = rword(ser, 4.0), rword(ser, 4.0)
    log("send_da: chk host=0x%04x dev=0x%04x st=0x%04x" % (chk, dev_chk, status2))
    return dev_chk == chk and status2 < 0x1000


def jump(ser, addr):
    for label, d in (("DE", b"\xde"), ("addr", addr), ("01", b"\x01")):
        if not echo(ser, d):
            log("jump: echo %s failed" % label)
            return False
    st1 = rword(ser)
    if st1 >= 0x1000:
        log("jump: st1=0x%04x" % st1)
        return False
    if not echo(ser, b"\x64"):
        log("jump: echo 64 failed")
        return False
    st2 = rword(ser)
    log("jump: st1=0x%04x st2=0x%04x" % (st1, st2))
    return st2 < 0x1000


def send_cmd(ser, cmd, a0=0, a1=0, a2=0):
    ser.write(struct.pack("<4I", cmd, a0, a1, a2))
    ser.flush()


def usb_read_exact(ser, n, timeout_s=10.0):
    while len(rx_stash) < n:
        chunk = read_exact(ser, n - len(rx_stash), timeout_s)
        if not chunk:
            raise RuntimeError("short read: got %d/%d" % (len(rx_stash), n))
        rx_stash.extend(chunk)
    out = bytes(rx_stash[:n])
    del rx_stash[:n]
    return out


def peek_regs(ser, addr, count=1):
    send_cmd(ser, CMD_PEEK_REG, addr, count, 0)
    return struct.unpack("<%dI" % count, usb_read_exact(ser, count * 4, 5.0))


def identify_nand(ser, label="NAND ID"):
    send_cmd(ser, CMD_READ_ID)
    r = usb_read_exact(ser, 16, 8.0)
    nand_id, status, nfi_err = r[:8], r[8], int.from_bytes(r[12:14], "little")
    log("%s: %s status=0x%02x nfi_err=0x%04x" % (label, nand_id.hex(" "), status, nfi_err))
    if nfi_err or not (status & NAND_STATUS_READY) or (status & NAND_STATUS_FAIL):
        return None
    for prefix, name in NAND_ID_PREFIXES.items():
        if nand_id.startswith(prefix):
            return name
    # NAND is healthy (READY, no FAIL, nfi_err=0) but ID not in whitelist.
    # Geometry is fixed by the payload (2048+64 B/page, 65536 pages = 128MiB),
    # so an unknown ID must NOT abort an otherwise healthy read-only dump.
    log("WARN: unknown NAND ID %s but status healthy -> proceeding" % nand_id.hex(" "))
    return "Unknown-but-healthy (%s)" % nand_id[:4].hex(" ")


def read_pages_batch(ser, start_p, count, supports_page_status=False):
    flags = READ_FLAG_PAGE_STATUS if supports_page_status else 0
    send_cmd(ser, CMD_READ_PAGES, start_p, count, 2112 | (2 << 16) | (flags << 24))
    pkt_len = 2120 if supports_page_status else 2116
    out = []
    for i in range(count):
        pkt = usb_read_exact(ser, pkt_len, 15.0)
        page = pkt[:2112]
        dev_crc = struct.unpack_from("<I", pkt, 2112)[0]
        if supports_page_status and struct.unpack_from("<I", pkt, 2116)[0] != 0:
            raise RuntimeError("NFI error on page %d" % (start_p + i))
        if not supports_page_status and LEGACY_PIO_TIMEOUT_SENTINEL in page:
            raise RuntimeError("PIO timeout on page %d" % (start_p + i))
        host_crc = zlib.crc32(page) & 0xFFFFFFFF
        if dev_crc != host_crc:
            raise RuntimeError("CRC mismatch page %d host=0x%08x dev=0x%08x" % (start_p + i, host_crc, dev_crc))
        out.append(page)
    return out


def main():
    OUT.mkdir(parents=True, exist_ok=True)
    log("=== SERIAL read-only NAND backup ===")
    payload = PAYLOAD.read_bytes()
    log("payload %d bytes" % len(payload))

    if not wait_for_replug():
        return 1

    ser = serial.Serial(
        port=PORT, baudrate=115200, bytesize=serial.EIGHTBITS,
        parity=serial.PARITY_NONE, stopbits=serial.STOPBITS_ONE,
        timeout=0.5, write_timeout=2.0, xonxoff=False, dsrdtr=False, rtscts=False,
    )
    try:
        log("handshaking BROM...")
        if not sync(ser):
            log("ERR: BROM sync failed")
            return 2
        log("BROM sync OK")

        # 严格照搬 wait_brom.py 里已验证成功的一问一答序列:
        # 每个命令读回显，每个状态响应都读干净，避免缓冲区残留污染后续 D7 命令。
        hwcode = None
        if echo(ser, b"\xfd"):
            resp = read_exact(ser, 4, 0.6)
            if len(resp) == 4:
                hwcode, status = struct.unpack(">HH", resp)
                if status > 0xFF:
                    hwcode = None
        wdt_ok = False
        if (echo(ser, b"\xd4") and echo(ser, struct.pack(">I", 0x10007000))
                and echo(ser, struct.pack(">I", 1))):
            st1 = read_exact(ser, 2, 0.6)
            if len(st1) == 2 and struct.unpack(">H", st1)[0] <= 3:
                if echo(ser, struct.pack(">I", 0x22000000)):
                    st2 = read_exact(ser, 2, 0.6)
                    if len(st2) == 2 and struct.unpack(">H", st2)[0] <= 0xFF:
                        wdt_ok = True
        if echo(ser, b"\xd8"):
            read_exact(ser, 6, 0.6)  # target config, drain to keep stream clean
        log("hwcode=0x%s wdt_disabled=%s (expect hwcode 0x%x)" % (
            "%x" % hwcode if hwcode else "??", wdt_ok, EXPECTED_HWCODE))

        log("uploading payload to 0x201000...")
        # 清掉握手阶段可能残留的任何字节，确保 D7 回显读到的是真响应
        ser.reset_input_buffer()
        if not send_da(ser, 0x201000, payload):
            log("ERR: send_da failed")
            return 3
        log("jumping to payload...")
        if not jump(ser, 0x201000):
            log("ERR: jump failed")
            return 4
        time.sleep(0.2)

        early = usb_read_exact(ser, 16, 8.0)
        if early[:8] != b"MT8516OK":
            rx_stash.clear()
            early = usb_read_exact(ser, 16, 8.0)
        if early[:8] != b"MT8516OK":
            log("ERR: no banner, got %r" % early)
            return 5
        e_in, e_out, txm, rxm = struct.unpack_from("<BBHH", early, 8)
        caps = early[14]
        supports_page_status = bool(caps & BANNER_CAP_PAGE_STATUS)
        log("BANNER OK ep=0x%02x/0x%02x tx=%d rx=%d caps=0x%02x pages=%s" % (
            e_in, e_out, txm, rxm, caps, "on" if supports_page_status else "legacy"))

        send_cmd(ser, CMD_PING, 0x12345678, 0, 0)
        pong = usb_read_exact(ser, 16, 8.0)
        log("PING %r echo=0x%08x" % (pong[:4], struct.unpack_from("<I", pong, 4)[0]))

        mux1 = peek_regs(ser, 0x10000004, 1)[0]
        log("TOPCKGEN mux1=0x%08x" % mux1)
        send_cmd(ser, CMD_INIT_NFI, 0x33222222, 0x0B, 0)
        log("INIT_NFI resp=%r" % [hex(x) for x in struct.unpack("<4I", usb_read_exact(ser, 16, 8.0))])
        nfi = peek_regs(ser, 0x11001000, 4)
        log("NFI regs=%s" % [hex(x) for x in nfi])

        model = identify_nand(ser)
        if model is None:
            send_cmd(ser, CMD_INIT_NFI, 0x44333333, 0x0F, 0)
            usb_read_exact(ser, 16, 8.0)
            model = identify_nand(ser, "NAND ID (26M)")
        if model is None:
            log("ERR: unsupported NAND")
            return 6
        log("CONFIRMED %s: 128MiB SLC (2048+64 B/page)" % model)

        p0a = read_pages_batch(ser, 0, 1, supports_page_status)[0]
        p0b = read_pages_batch(ser, 0, 1, supports_page_status)[0]
        if p0a != p0b:
            log("ERR: page 0 nondeterministic")
            return 7
        log("Page 0 deterministic OK")

        total_pages, batch = 65536, 32
        raw_path = OUT / "dingdong_mini2_nand_raw_2112.bin"
        data_path = OUT / "dingdong_mini2_nand_data_2048.bin"
        h_raw, h_data = hashlib.sha256(), hashlib.sha256()
        t0 = time.time()
        log("Starting full 128MB dump...")
        with open(raw_path, "wb") as fr, open(data_path, "wb") as fd:
            for base in range(0, total_pages, batch):
                pages = read_pages_batch(ser, base, batch, supports_page_status)
                for pg in pages:
                    fr.write(pg)
                    h_raw.update(pg)
                    fd.write(pg[:2048])
                    h_data.update(pg[:2048])
                done = base + batch
                if done % 2048 == 0 or done == total_pages:
                    mb = done * 2112 / (1024 * 1024)
                    dt = max(0.001, time.time() - t0)
                    log("Progress %d/%d (%.1f%%) %.1fMB @ %.2fMB/s" % (done, total_pages, 100.0 * done / total_pages, mb, mb / dt))
        sha_raw, sha_data = h_raw.hexdigest(), h_data.hexdigest()
        log("DUMP COMPLETE %.1fs" % (time.time() - t0))
        log("RAW  %d bytes SHA256=%s" % (os.path.getsize(raw_path), sha_raw))
        log("DATA %d bytes SHA256=%s" % (os.path.getsize(data_path), sha_data))

        ok = True
        with open(raw_path, "rb") as fc:
            for sp in (0, 1024, 32768, 65535):
                again = read_pages_batch(ser, sp, 1, supports_page_status)[0]
                fc.seek(sp * 2112)
                if again != fc.read(2112):
                    log("SPOT-CHECK MISMATCH page %d" % sp)
                    ok = False
                else:
                    log("spot-check page %d OK" % sp)
        with open(OUT / "checksums.sha256", "w", encoding="utf-8") as cf:
            cf.write("%s  dingdong_mini2_nand_raw_2112.bin\n" % sha_raw)
            cf.write("%s  dingdong_mini2_nand_data_2048.bin\n" % sha_data)
        log("ALL DONE! spot_check=%s Safe to unplug." % ("PASS" if ok else "FAIL"))
        return 0 if ok else 8
    except Exception as e:
        import traceback
        traceback.print_exc()
        log("EXCEPTION: %r" % e)
        return 9
    finally:
        try:
            ser.close()
        except Exception:
            pass


if __name__ == "__main__":
    sys.exit(main())
