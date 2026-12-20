for RID in 571905037 571982087 82788489 581964529; do
  U=$(curl -s -m 12 "https://antiserver.kuwo.cn/anti.s?type=convert_url&rid=$RID&format=mp3&response=url" -A "Mozilla/5.0")
  SZ=$(curl -s -m 15 -I "$U" -A "Mozilla/5.0" | tr -d '\r' | grep -i '^content-length' | tail -1)
  echo "RID=$RID len=$SZ url=$U"
  curl -s -m 20 -o /tmp/t_$RID.mp3 -r 0-200 "$U" -A "Mozilla/5.0"
  head -c 16 /tmp/t_$RID.mp3 | od -An -tx1
  rm -f /tmp/t_$RID.mp3
done
