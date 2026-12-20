date +%T
/data/opt/mcpgo -playone '昨天今天明天 赵本山 宋丹丹 小品' > /tmp/po.log 2>&1 &
PP=$!
sleep 5
echo "== log after 5s:"
cat /tmp/po.log | cut -c1-200
echo "== aplay procs:"
ps | grep -E "aplay" | grep -v grep
echo "== song tmp files:"
ls -la /tmp/song-* 2>/dev/null
kill $PP 2>/dev/null
sleep 0.5
pkill -f "aplay -t raw -f S16_LE -r 44100 -c 2 -q" 2>/dev/null
rm -f /tmp/po.log
echo done $(date +%T)
