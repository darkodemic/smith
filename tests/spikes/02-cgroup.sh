#!/usr/bin/env bash
# Spike 2: verify that memory, pids and cpu weight limits are enforced for a
# rootless container and land under the operator's user slice.
set -euo pipefail
DOCKER_HOST_SOCK=${SMITH_TEST_DOCKER_HOST:-unix:///run/user/$(id -u)/docker.sock}
d() { docker -H "$DOCKER_HOST_SOCK" "$@"; }
# --init gives the container a reaping PID 1; without it, exited sleepers stay
# zombies and keep counting against pids.max (see observations).
C=$(d run -d --rm --init --label smith.spike=1 --memory 256m --memory-swap 256m --pids-limit 64 --cpu-shares 512 ubuntu:26.04 sleep 600)
trap 'd rm -f "$C" >/dev/null 2>&1 || true' EXIT
sleep 0.5
echo "--- inside container"
d exec "$C" sh -c 'echo "memory.max=$(cat /sys/fs/cgroup/memory.max) memory.swap.max=$(cat /sys/fs/cgroup/memory.swap.max) pids.max=$(cat /sys/fs/cgroup/pids.max) cpu.weight=$(cat /sys/fs/cgroup/cpu.weight) cpu.max=$(cat /sys/fs/cgroup/cpu.max)"'
echo "--- host view"
PID=$(d inspect -f '{{.State.Pid}}' "$C")
CG=$(grep -E '^0::' "/proc/$PID/cgroup" | cut -d: -f3)
echo "container init pid=$PID cgroup=$CG"
echo "under user-$(id -u).slice: $([[ $CG == /user.slice/user-$(id -u).slice/* ]] && echo yes || echo no)"
echo "host memory.max=$(cat "/sys/fs/cgroup$CG/memory.max") pids.max=$(cat "/sys/fs/cgroup$CG/pids.max") cpu.weight=$(cat "/sys/fs/cgroup$CG/cpu.weight")"
OOM_GROUP=$(cat "/sys/fs/cgroup$CG/memory.oom.group")
echo "memory.oom.group=$OOM_GROUP"
echo "--- PID limit test (spawn 100 short sleepers under pids.max=64)"
set +e
# The exec'd shell itself may die once the limit is hit; the pids.events
# counter below is the authoritative evidence.
d exec "$C" bash -c 'for i in $(seq 1 100); do sleep 2 & done; wait' 2>&1 | sort -u | head -3
echo "exec rc=${PIPESTATUS[0]}"
set -e
echo "pids.events: $(cat "/sys/fs/cgroup$CG/pids.events" | tr '\n' ' ')"
# Let the sleepers exit and get reaped so the OOM test can exec again.
sleep 4
echo "--- OOM test (allocate ~300 MiB inside a 256 MiB limit)"
set +e
d exec "$C" sh -c 'x=$(head -c 314572800 /dev/zero | tr "\0" a); echo "allocation survived (${#x} bytes)"'
echo "exec rc=$?"
set -e
sleep 0.5
echo "container still running: $(d inspect -f '{{.State.Running}}' "$C" 2>/dev/null || echo gone) OOMKilled flag: $(d inspect -f '{{.State.OOMKilled}}' "$C" 2>/dev/null || echo gone)"
echo "memory.oom.group was: $OOM_GROUP"
