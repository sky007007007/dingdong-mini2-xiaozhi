set -e
date +%T
curl -s -m 3 http://127.0.0.1:8080/xiaozhi | grep -o '"state":"[a-z]*"'
curl -s -m 3 http://127.0.0.1:8080/status | grep -o '"isStop":[a-z]*\|"isPaused":[a-z]*' | tr '\n' ' '; echo
ps | grep -E "aplay|arecord" | grep -v grep
md5sum /data/opt/logfilter
