date +%T
echo ===REJ; grep -n "reject (busy)" /data/opt/audiod.log | tail -3
echo ===EVT; grep -v "ch=1 rate=24000" /data/opt/audiod.log | tail -14
echo ===MCP; tail -6 /data/opt/mcpgo.log
echo ===ALARMERR; tail -300 /data/opt/alarm.log | grep -c -E "播放队列已满|写入失败"
echo ===PS; ps | grep -E "aplay|arecord" | grep -v grep
for p in $(pidof audiod) $(pidof alarm); do echo "$p $(tr '\0' ' ' < /proc/$p/cmdline | cut -c1-40) stat=$(awk '{print $14, $15}' /proc/$p/stat 2>/dev/null)"; done
