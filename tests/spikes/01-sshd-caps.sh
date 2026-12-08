#!/usr/bin/env bash
# Spike 1: find the minimal capability set for the session sshd and prove the
# dev-user invariants from a real SSH session. Uses the dev rootless daemon
# only. Usage: tests/spikes/01-sshd-caps.sh [cap-set ...]
# Each cap-set is a comma-separated list, e.g. SETUID,SETGID,SYS_CHROOT.
set -euo pipefail
DOCKER_HOST_SOCK=${SMITH_TEST_DOCKER_HOST:-unix:///run/user/$(id -u)/docker.sock}
d() { docker -H "$DOCKER_HOST_SOCK" "$@"; }
IMAGE=${SPIKE_IMAGE:-smith-spike-sshd:ubuntu-26.04}
TMP=$(mktemp -d "${TMPDIR:-/tmp}/smith-spike-sshd.XXXXXX")
trap 'rm -rf "$TMP"' EXIT
ssh-keygen -q -t ed25519 -N '' -f "$TMP/id" -C spike
PUB=$(cat "$TMP/id.pub")
SSH_OPTS=(-i "$TMP/id" -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$TMP/known_hosts" -o ConnectTimeout=5 -o BatchMode=yes -o LogLevel=ERROR)

# run_set CAPS [IMAGE] [RUN_TMPFS_OPTS]
run_set() {
  local caps=$1 image=${2:-$IMAGE} run_tmpfs=${3:-/run:rw,noexec,nosuid,size=16m,mode=755}
  local args=(--rm -d --label smith.spike=1 --cap-drop ALL --security-opt no-new-privileges --read-only
    --tmpfs "$run_tmpfs" --tmpfs /tmp:rw,nosuid,size=16m
    -p 127.0.0.1:0:2222 -e AUTHORIZED_KEY="$PUB")
  IFS=, read -ra list <<<"$caps"
  for c in "${list[@]}"; do [[ -n $c ]] && args+=(--cap-add "$c"); done
  local ctr port
  ctr=$(d run "${args[@]}" "$image")
  sleep 0.5
  if ! d inspect -f '{{.State.Running}}' "$ctr" 2>/dev/null | grep -q true; then
    echo "=== caps=[$caps] image=$image tmpfs=[$run_tmpfs] container exited early:"; d logs "$ctr" 2>&1 | tail -5 | sed 's/^/    | /'; d rm -f "$ctr" >/dev/null 2>&1 || true; return
  fi
  port=$(d port "$ctr" 2222/tcp | head -1 | sed 's/.*://')
  # Pin the container host key instead of disabling host key checking.
  for _ in $(seq 1 40); do
    if d exec "$ctr" test -f /run/smith-identity/ssh_host_ed25519_key.pub 2>/dev/null; then break; fi; sleep 0.25
  done
  echo "[127.0.0.1]:$port $(d exec "$ctr" cat /run/smith-identity/ssh_host_ed25519_key.pub)" > "$TMP/known_hosts"
  sleep 0.5
  local exec_rc pty_rc sftp_rc
  ssh "${SSH_OPTS[@]}" -p "$port" dev@127.0.0.1 true >"$TMP/exec.out" 2>&1 && exec_rc=0 || exec_rc=$?
  ssh "${SSH_OPTS[@]}" -tt -p "$port" dev@127.0.0.1 'tty >/dev/null && grep -E "^(NoNewPrivs|CapInh|CapPrm|CapEff|CapAmb):" /proc/self/status && id' >"$TMP/pty.out" 2>&1 && pty_rc=0 || pty_rc=$?
  printf 'ls /\n' | sftp -b - "${SSH_OPTS[@]}" -P "$port" dev@127.0.0.1 >"$TMP/sftp.out" 2>&1 && sftp_rc=0 || sftp_rc=$?
  echo "=== caps=[$caps] image=$image tmpfs=[$run_tmpfs] exec_rc=$exec_rc pty_rc=$pty_rc sftp_rc=$sftp_rc"
  [[ $pty_rc -eq 0 ]] && sed 's/^/    pty: /' "$TMP/pty.out" | tr -d '\r'
  echo "    sshd log (tail):"
  d logs "$ctr" 2>&1 | grep -viE 'Connection closed|Received disconnect|Disconnected from|Starting session|Close session|Transferred' | tail -8 | sed 's/^/    | /'
  d rm -f "$ctr" >/dev/null
}

if [[ $# -gt 0 ]]; then
  for s in "$@"; do run_set "$s"; done
else
  run_set "SETUID,SETGID,SYS_CHROOT"
  run_set "SETUID,SETGID,SYS_CHROOT,CHOWN"
  run_set "SETUID,SETGID,SYS_CHROOT,CHOWN,KILL"
  run_set "SETUID,SETGID,SYS_CHROOT,CHOWN,KILL,AUDIT_WRITE"
  # Locked shadow field ("!") must be rejected with UsePAM no.
  run_set "SETUID,SETGID,SYS_CHROOT,CHOWN" "${IMAGE%%:*}-locked:${IMAGE##*:}"
  # Default docker tmpfs mode (1777) on /run must break StrictModes.
  run_set "SETUID,SETGID,SYS_CHROOT,CHOWN" "$IMAGE" "/run:rw,noexec,nosuid,size=16m"
fi
