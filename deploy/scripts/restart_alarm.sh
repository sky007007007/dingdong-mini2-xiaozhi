kill $(pidof alarm) $(pidof logfilter) 2>/dev/null
sleep 0.6
pkill -f "alarm 2>&1" 2>/dev/null
mv /data/opt/logfilter.new /data/opt/logfilter
chmod +x /data/opt/logfilter
sh /data/etc/boot.d/20-alarm.sh
sleep 2.5
ps | grep -E "alarm|logfilter" | grep -v grep
echo ===
md5sum /data/opt/logfilter /data/opt/alarm
echo ===
curl -s -m 4 http://127.0.0.1:8080/xiaozhi | head -c 160; echo
tail -4 /data/opt/alarm.log | cut -c1-160
