#!/usr/bin/env bash
# Spike 7 (ADR-0009): can a RootlessKit network namespace reach a service on
# the host loopback through the driver gateway, with pasta and slirp4netns,
# and what is the raw throughput? Runs as the invoking user; touches no
# system files and no Docker daemon. Requires rootlesskit, pasta,
# slirp4netns, python3 and curl on the host.
set -u
W=$(mktemp -d "${TMPDIR:-/tmp}/smith-spike7.XXXXXX")
trap 'kill $SRV 2>/dev/null; rm -rf "$W"' EXIT
PORT=${SPIKE_PORT:-38471}
dd if=/dev/zero of="$W/payload.bin" bs=1M count=256 status=none
( cd "$W" && python3 -m http.server --bind 127.0.0.1 "$PORT" >server.log 2>&1 ) &
SRV=$!
sleep 0.5
probe() { # driver [extra rootlesskit flags]
  local drv=$1; shift
  echo "=== driver=$drv flags=$*"
  rootlesskit --net="$drv" --copy-up=/etc --mtu=65520 "$@" -- sh -c '
    echo "--- routes"; ip -4 route
    GW=$(ip -4 route | awk "/default/ {print \$3; exit}")
    echo "gateway=$GW"
    echo "--- host loopback via gateway"
    curl -s -o /dev/null -m 10 -w "http %{http_code} via $GW:'"$PORT"'\n" "http://$GW:'"$PORT"'/payload.bin" || echo "curl failed via gateway"
    echo "--- own loopback (must not be the host)"
    curl -s -o /dev/null -m 3 -w "http %{http_code} via 127.0.0.1\n" "http://127.0.0.1:'"$PORT"'/payload.bin" || echo "curl failed via 127.0.0.1 (expected)"
    echo "--- throughput 256 MiB via gateway, bytes/s, 3 runs"
    for i in 1 2 3; do curl -s -o /dev/null -m 120 -w "%{speed_download}\n" "http://$GW:'"$PORT"'/payload.bin"; done
  ' 2>&1
}
probe pasta
probe pasta --disable-host-loopback
probe slirp4netns
probe slirp4netns --disable-host-loopback
echo "=== versions"; pasta --version 2>&1 | head -1; slirp4netns --version 2>&1 | head -1; rootlesskit --version
