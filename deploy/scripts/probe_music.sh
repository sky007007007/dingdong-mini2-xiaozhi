echo "== search 郭德纲"
Q=$(printf '郭德纲 于谦 大上寿 相声' | sed 's/ /%20/g')
curl -s -m 12 "https://search.kuwo.cn/r.s?all=郭德纲%20于谦%20大上寿%20相声&ft=music&itemset=web_2013&client=kt&pn=0&rn=5&rformat=json&encoding=utf8" -A "Mozilla/5.0" | head -c 400
echo
echo "== search 白云黑土"
curl -s -m 12 --get --data-urlencode "all=白云黑土" --data "ft=music&itemset=web_2013&client=kt&pn=0&rn=5&rformat=json&encoding=utf8" "https://search.kuwo.cn/r.s" -A "Mozilla/5.0" | grep -o "'MUSICRID':'MUSIC_[0-9]*'\|'NAME':'[^']*'\|'ARTIST':'[^']*'\|'DURATION':'[^']*'" | head -24
echo
head -3 /data/opt/audiod.log
