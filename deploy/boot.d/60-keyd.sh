#!/bin/sh
# Physical button daemon (Go build): Vol+/Vol- -> /volp /volm,
# O (circle) key -> /ai (WAKE), Moon key -> /aistop (STOP), Mic -> /ai.
# Logs to /data/opt/keyd.log.
if [ -x /data/opt/keyd ] && ! pidof keyd >/dev/null 2>&1; then
    nohup /data/opt/keyd >/dev/null 2>&1 &
fi

