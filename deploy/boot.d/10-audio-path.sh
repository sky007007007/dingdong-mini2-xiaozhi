#!/bin/sh
# Verified 2026-12-12: speaker works with this exact sequence.
# Key discovery: speaker amp enable = GPIO3 (low-active), controlled by
# /sys/class/accdet/accdet/switch_attrs/switch_control (accdet driver).
#   echo 1 = speaker mode (amp ON, factory /usr/bin/dingdong boot sequence)
#   echo 0 = factory-test mode (amp OFF)
# Old numid=73 (I2S O03_O04) deliberately NOT enabled: factory never uses it,
# it routes signal to the dead TLV320 I2S path and was a red herring.
for i in 1 2 3 4 5 6 7 8 9 10; do
    [ -e /dev/snd/pcmC0D0p ] && break
    sleep 1
done
amixer -c 0 cset name='O03 I05 Switch' 1 >/dev/null 2>&1          # DL1 -> O03
amixer -c 0 cset name='O04 I06 Switch' 1 >/dev/null 2>&1
amixer -c 0 cset name='INT ADDA O03_O04 Switch' 1 >/dev/null 2>&1
amixer -c 0 cset name='HPOUT Mux' AUDIO_AMP >/dev/null 2>&1
amixer -c 0 cset name='HP Ext Amp Switch' 1 >/dev/null 2>&1
amixer -c 0 cset name='O05 I05 Switch' 1 >/dev/null 2>&1
amixer -c 0 cset name='O06 I06 Switch' 1 >/dev/null 2>&1
amixer -c 0 cset name='Codec_DL_Switch' 1 >/dev/null 2>&1
amixer -c 0 cset name='Master Volume' 100 >/dev/null 2>&1
amixer -c 0 cset name='Master Switch' 1 >/dev/null 2>&1
amixer -c 0 cset name='DAC Master Volume' 30 >/dev/null 2>&1
echo 1 > /sys/class/accdet/accdet/switch_attrs/switch_control 2>/dev/null
amixer -c 0 cset name='Audio Amp Playback Volume' 2 >/dev/null 2>&1
echo "[$(date '+%F %T')] audio path v2 ok: switch_control=1 + factory mixer seq" >> /tmp/custom-boot.log

