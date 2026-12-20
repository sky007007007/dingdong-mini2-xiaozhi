#!/bin/sh
# Wake-word daemon (Go): 小度小度 -> /ai (same as O key / Mic).
# Logs to /data/opt/waked.log.
if [ -x /data/opt/waked ] && ! pidof waked >/dev/null 2>&1; then
    nohup /data/opt/waked run /data/opt/wake.tmpl 16.0 >/dev/null 2>&1 &
fi

