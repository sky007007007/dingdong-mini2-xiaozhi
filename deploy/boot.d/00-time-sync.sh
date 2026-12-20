#!/bin/sh
# Sync system clock (TLS/HTTPS needs correct time). Boot hooks run after network init.
#
# v2 (2026-12-14): try HTTP "Date" header first. Some networks block UDP/123, so
# ntpd never answers and the clock stayed on the fallback date. The HTTP header
# is accurate to the second and answers in under a second.
for u in http://www.baidu.com http://www.qq.com; do
    D=$(curl -sI -m 8 "$u" 2>/dev/null | grep -i '^date:' | cut -d' ' -f2- | tr -d '\r')
    if [ -n "$D" ] && date -u -s "$D" >/dev/null 2>&1; then
        echo "time sync OK (http): $(date)"
        exit 0
    fi
done
for i in 1 2 3; do
    if ntpd -q -n -p ntp.aliyun.com -p pool.ntp.org >/dev/null 2>&1; then
        echo "time sync OK: $(date)"
        exit 0
    fi
    sleep 3
done
# Fallback: fixed base date so TLS still works even if NTP unreachable
date -s "2026-12-11 22:00:00" >/dev/null 2>&1 || busybox date -s "2026-12-11 22:00:00"
echo "NTP failed, fallback date set: $(date)"

