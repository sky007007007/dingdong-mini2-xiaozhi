date +%T
curl -s -m 4 http://127.0.0.1:8080/xiaozhi | grep -o '"state":"[a-z]*"\|"running":[a-z]*' | tr '\n' ' '
echo
curl -s -m 4 http://127.0.0.1:8080/status | grep -o '"isStop":[a-z]*\|"isPaused":[a-z]*\|"volume":[0-9]*' | tr '\n' ' '
echo
ps | grep -E "aplay|arecord" | grep -v grep
tail -3 /data/opt/ledd.log
