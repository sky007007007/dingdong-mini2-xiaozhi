date +%T
curl -s -m 3 http://127.0.0.1:8080/xiaozhi | grep -o '"state":"[a-z]*"' | head -1
/data/opt/mcpgo -apitest play_song '{"query":"\u767d\u4e91\u9ed1\u571f \u6628\u5929\u4eca\u5929\u660e\u5929"}' > /tmp/apout.txt 2>&1
echo rc=$?
cat /tmp/apout.txt
sleep 2.5
echo ===LOG
tail -12 /data/opt/mcpgo.log | cut -c1-230
echo ===PS
ps | grep -E "aplay" | grep -v grep
ls -la /tmp/song-* 2>/dev/null
rm -f /tmp/apout.txt
