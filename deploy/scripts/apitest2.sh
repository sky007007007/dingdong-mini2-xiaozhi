date +%T
/data/opt/mcpgo -apitest play_song '{"query":"\u90ed\u5fb7\u7eb2 \u5927\u4e0a\u5bff"}' > /tmp/apout.txt 2>&1
echo rc=$?
cat /tmp/apout.txt
ls -la /tmp/song-* 2>/dev/null
rm -f /tmp/apout.txt /tmp/song-*.mp3
