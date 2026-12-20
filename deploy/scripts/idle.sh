for i in 1 2 3 4 5 6 7 8 9 10 11 12; do
  s=$(curl -s -m 3 http://127.0.0.1:8080/xiaozhi | grep -o '"state":"[a-z]*"' | head -1)
  t=$(curl -s -m 3 http://127.0.0.1:8080/status | grep -o '"isStop":[a-z]*' | head -1)
  echo "$(date +%T) $s $t"
  if [ "$s" = '"state":"idle"' ] && [ "$t" = '"isStop":true' ]; then echo IDLE; break; fi
  sleep 3
done
