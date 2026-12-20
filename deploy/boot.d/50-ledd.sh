#!/bin/sh
# LED ring daemon: off after Wi-Fi connects; animates only while music/alarm
# is playing or Xiaozhi voice conversation is active (polled from alarm :8080).
if [ -x /data/opt/ledd ] && ! pidof ledd >/dev/null 2>&1; then
    nohup /data/opt/ledd >/dev/null 2>&1 &
fi

