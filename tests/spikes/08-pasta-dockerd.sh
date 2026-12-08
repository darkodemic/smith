#!/usr/bin/env bash
# Spike 8 (ADR-0009): a throwaway rootless dockerd with the pasta driver and
# host loopback enabled, started from a short scratch path (Unix socket paths
# are limited to 108 bytes), used to confirm that a container reaches a host
# loopback service through the RootlessKit gateway 10.0.2.2. The development
# daemon is not touched; everything is stopped and removed at the end.
# DETACH=true reproduces the detach-netns failure seen with pasta.
set -u
S=$(mktemp -d /tmp/smith-spike8.XXXXXX)
mkdir -p "$S/run" "$S/data" "$S/exec"
export XDG_RUNTIME_DIR="$S/run"
export DOCKERD_ROOTLESS_ROOTLESSKIT_NET=pasta
export DOCKERD_ROOTLESS_ROOTLESSKIT_DETACH_NETNS=${DETACH:-false}
export DOCKERD_ROOTLESS_ROOTLESSKIT_DISABLE_HOST_LOOPBACK=false
export DOCKERD_ROOTLESS_ROOTLESSKIT_STATE_DIR="$S/run/dockerd-rootless"
export PATH=${DOCKER_ROOTLESS_BIN:-$HOME/.local/libexec/docker-rootless}:$PATH
SOCK="$S/run/docker.sock"
PORT=${SPIKE_PORT:-38472}
dd if=/dev/zero of="$S/payload.bin" bs=1M count=64 status=none
( cd "$S" && python3 -m http.server --bind 127.0.0.1 "$PORT" >server.log 2>&1 ) &
SRV=$!
dockerd-rootless.sh --data-root "$S/data" --exec-root "$S/exec" --pidfile "$S/run/docker.pid" -H "unix://$SOCK" >"$S/dockerd.log" 2>&1 &
DPID=$!
cleanup() {
  kill $SRV 2>/dev/null
  kill $DPID 2>/dev/null; sleep 3; kill -9 $DPID 2>/dev/null
  pkill -f "state-dir=$S/" 2>/dev/null
  rootlesskit rm -rf "$S/data" "$S/exec" 2>/dev/null || true
  rm -rf "$S"
}
trap cleanup EXIT
for _ in $(seq 1 60); do docker -H "unix://$SOCK" info >/dev/null 2>&1 && break; sleep 1; done
if ! docker -H "unix://$SOCK" info >/dev/null 2>&1; then echo "SPIKE: dockerd did not come up"; grep -v '^+' "$S/dockerd.log" | tail -20; exit 1; fi
docker -H "unix://$SOCK" info 2>/dev/null | grep -i -E "rootless|Server Version"
docker -H "unix://$SOCK" pull -q alpine:3.22
docker -H "unix://$SOCK" run --rm alpine:3.22 sh -c '
  echo "--- routes"; ip -4 route
  wget -q -T 10 -O /dev/null http://10.0.2.2:'"$PORT"'/payload.bin && echo "reached 10.0.2.2:'"$PORT"'" || echo "unreachable 10.0.2.2:'"$PORT"'"
  GW=$(ip -4 route | awk "/default/ {print \$3; exit}")
  wget -q -T 5 -O /dev/null http://$GW:'"$PORT"'/payload.bin && echo "reached bridge gateway $GW" || echo "bridge gateway $GW is not the host (expected)"
'
