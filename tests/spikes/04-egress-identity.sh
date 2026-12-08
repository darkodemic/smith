#!/usr/bin/env bash
# Spike 4: prove that outbound container traffic leaves the host as sockets
# owned by the rootless user (through slirp4netns), which is what ADR-0002's
# nftables `meta skuid` rule relies on.
set -euo pipefail
DOCKER_HOST_SOCK=${SMITH_TEST_DOCKER_HOST:-unix:///run/user/$(id -u)/docker.sock}
d() { docker -H "$DOCKER_HOST_SOCK" "$@"; }
TARGET=${TARGET:-1.1.1.1}
C=$(d run -d --rm --label smith.spike=1 alpine:3.22 sh -c "apk add --no-cache socat >/dev/null 2>&1; (sleep 8 | socat - TCP:$TARGET:443) ; sleep 5")
trap 'd rm -f "$C" >/dev/null 2>&1 || true' EXIT
# Wait for the connection to be established inside the container.
for _ in $(seq 1 40); do
  if d exec "$C" sh -c "netstat -tn 2>/dev/null | grep -q '$TARGET:443.*ESTABLISHED'"; then break; fi; sleep 0.5
done
echo "--- inside container (netns of the container)"
d exec "$C" sh -c "netstat -tn 2>/dev/null | grep '$TARGET:443' || echo 'no connection visible inside'"
echo "--- host view: who owns the outbound socket to $TARGET:443"
ss -tnp state established "( dport = :443 )" 2>/dev/null | grep "$TARGET" | sed 's/^/    /' || echo "    no matching host socket"
PIDS=$(ss -tnpH state established "( dport = :443 )" 2>/dev/null | grep "$TARGET" | grep -oE 'pid=[0-9]+' | cut -d= -f2 | sort -u)
for p in $PIDS; do
  echo "    pid=$p user=$(ps -o user= -p "$p") uid=$(ps -o uid= -p "$p" | tr -d ' ') comm=$(ps -o comm= -p "$p") cgroup=$(grep -E '^0::' /proc/$p/cgroup | cut -d: -f3)"
done
echo "--- rootlesskit network driver process"
pgrep -a slirp4netns | head -1 | cut -c1-160 | sed 's/^/    /'
echo "--- source address as seen by the container (slirp gateway)"
d exec "$C" sh -c "ip -o -4 addr show eth0; ip route | head -2"
