#!/bin/sh
# 2222: streams 1 GiB of zeros to every client. 2223: echo.
# BIND selects the listen address: 127.0.0.1 for the relay case, 0.0.0.0 for
# the published-port case (RootlessKit connects to the container IP).
set -eu
BIND=${BIND:-127.0.0.1}
# -U: data flows from the SYSTEM command (right) to the TCP client (left).
socat -U TCP-LISTEN:2222,bind="$BIND",reuseaddr,fork SYSTEM:'head -c 1073741824 /dev/zero' &
socat TCP-LISTEN:2223,bind="$BIND",reuseaddr,fork EXEC:cat &
wait
