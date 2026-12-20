Q="郭德纲 于谦 大上寿 相声"
B=$(curl -s -m 12 --get --data-urlencode "all=$Q" --data "ft=music&itemset=web_2013&client=kt&pn=0&rn=5&rformat=json&encoding=utf8" "https://search.kuwo.cn/r.s" -A "Mozilla/5.0")
echo "$B" | grep -o "'MUSICRID':'MUSIC_[0-9]*'\|'NAME':'[^']*'\|'ARTIST':'[^']*'\|'DURATION':'[^']*'\|'FORMATS':'[^']*'" | head -20
RID=$(echo "$B" | grep -o "'MUSICRID':'MUSIC_[0-9]*'" | head -1 | grep -o "[0-9]*")
echo RID=$RID
U=$(curl -s -m 12 "https://antiserver.kuwo.cn/anti.s?type=convert_url&rid=$RID&format=mp3&response=url" -A "Mozilla/5.0")
echo URL=$U
rm -f /tmp/t_gdg.mp3
curl -s -m 30 -o /tmp/t_gdg.mp3 "$U" -A "Mozilla/5.0"
ls -la /tmp/t_gdg.mp3
xxd /tmp/t_gdg.mp3 | head -4
