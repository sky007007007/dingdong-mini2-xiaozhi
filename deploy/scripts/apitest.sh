date +%T
/data/opt/mcpgo -apitest play_song '{"query":"郭德纲 于谦 大上寿 相声"}' > /tmp/apout.txt 2>&1
echo "rc=$?"
cat /tmp/apout.txt
echo ===PS
ps | grep -E "aplay|mcpgo" | grep -v grep
echo ===AUD
tail -5 /data/opt/audiod.log
rm -f /tmp/apout.txt
