date +%T
echo -n "reject since restart: "; awk '/audiod started pid=28659/{f=1} f' /data/opt/audiod.log | grep -c "reject (busy)"
echo -n "alarm tts errors since 16:16:21: "; awk '$1=="2026/12/20" && $2>="16:16:21"' /data/opt/alarm.log | grep -c -E "播放队列已满|写入失败"
echo "== last audiod:"; tail -6 /data/opt/audiod.log
echo "== state:"; curl -s -m 3 http://127.0.0.1:8080/xiaozhi | grep -o '"state":"[a-z]*"\|"running":[a-z]*' | tr '\n' ' '; echo
curl -s -m 3 http://127.0.0.1:8080/status | grep -o '"isStop":[a-z]*\|"isPaused":[a-z]*' | tr '\n' ' '; echo
