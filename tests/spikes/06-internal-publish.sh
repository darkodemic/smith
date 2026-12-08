#!/usr/bin/env bash
# Spike 6: does port publishing work for a container on an --internal network
# in this rootless Docker version? Recorded for completeness; ADR-0001 chose
# the exec relay and does not depend on the answer.
set -euo pipefail
DOCKER_HOST_SOCK=${SMITH_TEST_DOCKER_HOST:-unix:///run/user/$(id -u)/docker.sock}
d() { docker -H "$DOCKER_HOST_SOCK" "$@"; }
NET=smith-spike-internal
d network create --internal --label smith.spike=1 "$NET" >/dev/null
trap 'd rm -f spike-int >/dev/null 2>&1 || true; d network rm "$NET" >/dev/null 2>&1 || true' EXIT
set +e
d run -d --rm --name spike-int --label smith.spike=1 --network "$NET" -p 127.0.0.1:0:8080 alpine:3.22 sh -c 'while true; do echo -e "HTTP/1.0 200 OK\r\n\r\nhello" | nc -l -p 8080; done' >/dev/null
echo "run rc=$?"
sleep 1
PORT=$(d port spike-int 8080/tcp 2>/dev/null | head -1 | sed 's/.*://')
echo "published port on host: ${PORT:-none}"
if [[ -n ${PORT:-} ]]; then
  if timeout 3 bash -c "exec 3<>/dev/tcp/127.0.0.1/$PORT; printf 'GET / HTTP/1.0\r\n\r\n' >&3; head -c 64 <&3"; then echo; echo "RESULT: host reached published port on internal network"; else echo "RESULT: connection to published port failed (rc=$?)"; fi
fi
echo "--- egress from the internal network (expected to fail)"
d exec spike-int sh -c 'timeout 3 nc -zv 1.1.1.1 443 2>&1 || echo "egress blocked rc=$?"'
echo "--- gateway mode of the network"
d network inspect "$NET" -f '{{.Internal}} {{json .Options}} {{range .IPAM.Config}}{{.Subnet}} gw={{.Gateway}}{{end}}'
