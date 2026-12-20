echo "== case1: dismiss then listening (cloud failed to close)"
T0=$(wc -l < /data/opt/alarm.log)
( echo "ECHO 你：退下吧。"; sleep 0.3; echo "2026/12/20 16:50:01 小智： 状态 listening -> thinking"; sleep 0.3; echo "2026/12/20 16:50:01 小智： 状态 thinking -> speaking"; sleep 0.3; echo "2026/12/20 16:50:01 小智： 状态 speaking -> listening" ; sleep 0.8 ) | /data/opt/logfilter > /tmp/lf1.log
cat /tmp/lf1.log
echo "== case2: dismiss then server close (normal)"
( echo "ECHO 你：退下吧。"; sleep 0.2; echo "2026/12/20 16:50:02 小智： 服务端关闭连接"; echo "2026/12/20 16:50:02 小智： 状态 speaking -> speaking"; echo "2026/12/20 16:50:02 小智： 状态 speaking -> idle"; sleep 0.5 ) | /data/opt/logfilter > /tmp/lf2.log
cat /tmp/lf2.log
echo "== alarm.log new lines"
awk -v n=$T0 'NR>n' /data/opt/alarm.log | grep -E "aistop|stop|logfilter" | tail -8 | cut -c1-160
rm -f /tmp/lf1.log /tmp/lf2.log
