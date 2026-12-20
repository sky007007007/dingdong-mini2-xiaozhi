#!/bin/sh
# audiod (Go): keeps one aplay stream open forever so no PCM open/close clicks.
# /data/opt/aplay (volplay) also auto-starts it on demand; this just brings it
# up at boot. Software volume is polled from alarm /status in audiod itself.
if [ -x /data/opt/audiod ] && ! pidof audiod >/dev/null 2>&1; then
    nohup /data/opt/audiod >/dev/null 2>&1 &
fi

