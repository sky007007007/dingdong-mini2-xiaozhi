echo ==LEDTEST
touch /tmp/led_stop
sleep 0.4; tail -2 /data/opt/ledd.log
sleep 2.2; tail -2 /data/opt/ledd.log
echo ==AUDIOTEST $(date +%T)
curl -s -m 3 "http://127.0.0.1:18098/pause?ms=30000" >/dev/null; sleep 0.3
arecord -D hw:0,1 -f S32_LE -c 8 -r 16000 -t raw -q -d 14 > /tmp/rec8_st.raw 2>/tmp/rec8_st.err &
RP=$!
sleep 0.6
( cat /tmp/tone44s.raw | /data/opt/aplay -t raw -f S16_LE -r 44100 -c 2 -q ) &
MP=$!
sleep 3.0
( cat /tmp/voice24.raw | /data/opt/aplay -q -D default -t raw -f S16_LE -c 1 -r 24000 ) &
VP=$!
wait $MP; echo "music done $(date +%T)"
wait $VP; echo "voice done $(date +%T)"
wait $RP; echo "rec done $(date +%T)"
ls -la /tmp/rec8_st.raw; cat /tmp/rec8_st.err
tail -12 /data/opt/audiod.log
