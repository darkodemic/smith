#!/usr/bin/env bash
# Spike 12: herdr-core (`hc`), the new Herdr runtime, as a second terminal
# provider. Part 1 runs the pinned build headless as dev in the runtime image
# and records the CLI contract a provider would use. Part 2 puts a client and
# an sshd stand-in on one network and records what `hc machine add` does to
# the other side. Uses the dev rootless daemon only; nothing is installed on
# the host. Results: docs/observations/herdr-core-spike.md.
#
# Usage: tests/spikes/12-herdr-core/spike.sh [part1|part2|all]
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
DOCKER_HOST_SOCK=${SMITH_TEST_DOCKER_HOST:-unix:///run/user/$(id -u)/docker.sock}
d() { docker -H "$DOCKER_HOST_SOCK" "$@"; }
IMAGE=${SPIKE_IMAGE:-smith-runtime:ubuntu-26.04-v1}
RELEASES=https://releases.herdr.dev/core
# Pinned builds (linux-x86_64): the archive SHA-256 from <version>/manifest.json.
NEW=0.1.21; NEW_SHA=78424755c10a40dde38a0bdb55c20ac19706e9ae05ed68fc2acf1fcff0d941c1
OLD=0.1.20; OLD_SHA=ac6b86890c451a37584620aaa438b71bc0d0bd430a2e7c1d7e095f052c414e74
NET=smith-spike-hc
TMP=$(mktemp -d "${TMPDIR:-/tmp}/smith-spike-hc.XXXXXX")
cleanup() {
  d rm -f hc-spike hc-spike-none hc-spike-old hc-box hc-cli >/dev/null 2>&1 || true
  d volume rm -f smith-spike-hc-home smith-spike-hc-boxhome >/dev/null 2>&1 || true
  d network rm "$NET" >/dev/null 2>&1 || true
  rm -rf "$TMP"
}
trap cleanup EXIT

fetch() { # fetch VERSION SHA -> $TMP/VERSION/herdr-core
  local v=$1 sha=$2
  mkdir -p "$TMP/$v"
  curl -fsSL "$RELEASES/$v/herdr-core-linux-x86_64.tar.gz" -o "$TMP/$v/hc.tar.gz"
  echo "$sha  $TMP/$v/hc.tar.gz" | sha256sum -c - >/dev/null
  tar -xzf "$TMP/$v/hc.tar.gz" -C "$TMP/$v" herdr-core
}
hcmount() { printf '%s\n' -v "$TMP/$1/herdr-core:/usr/local/bin/herdr-core:ro" -v "$TMP/$1/herdr-core:/usr/local/bin/hc:ro"; }
HARDEN=(--label smith.spike=1 --cap-drop ALL --security-opt no-new-privileges --read-only --tmpfs /tmp:size=64m --tmpfs /run:mode=755)
ENVS=(-u dev -e HOME=/home/dev -e TERM=xterm-256color)
ps_in() { d exec "$1" ps -eo pid,ppid,user,cmd | grep -E 'hc |herdr-core|sleep [0-9]+|sshd-session: dev@' | grep -v 'ps -eo' | cut -c1-150 | sed 's/^/    /'; }

fetch "$NEW" "$NEW_SHA"; fetch "$OLD" "$OLD_SHA"
mapfile -t M_NEW < <(hcmount "$NEW"); mapfile -t M_OLD < <(hcmount "$OLD")

part1() {
  local x=(d exec "${ENVS[@]}" -w /workspace hc-spike)
  d run -d --name hc-spike "${HARDEN[@]}" -v smith-spike-hc-home:/home/dev "${M_NEW[@]}" --entrypoint /usr/bin/tini "$IMAGE" -- /bin/sleep infinity >/dev/null
  echo "=== part 1: headless core in the runtime image"
  echo "--- 1.1 version"; "${x[@]}" hc --version
  echo "--- 1.2 the first CLI call starts a core (no systemd, no XDG_RUNTIME_DIR)"
  "${x[@]}" hc server status --json; ps_in hc-spike
  echo "--- 1.3 state and socket"; "${x[@]}" sh -c 'find ~/.local/state/herdr-core ~/.config/herdr-core 2>/dev/null; stat -c "%a %n" ~/.local/state/herdr-core/default'
  echo "--- 1.4 run --bg with an argv, name, cwd and a label"
  "${x[@]}" hc run --bg --name agent --cwd /workspace --label smith=1 -- sh -c 'echo spike-agent; exec sleep 300'
  sleep 1; "${x[@]}" hc ls --json; "${x[@]}" hc get agent --json; "${x[@]}" hc read agent; ps_in hc-spike
  echo "--- 1.5 exit code, wait, finished record"
  "${x[@]}" hc run --bg --name exit7 -- sh -c 'sleep 1; exit 7' >/dev/null
  "${x[@]}" hc wait exit7 --json --timeout 10
  "${x[@]}" hc get exit7 --json | jq -c '{state,exit_code,reason,signal,pid}'
  "${x[@]}" hc ls --json | jq -c '{live:[.terminals[].name],hidden_finished}'
  echo "--- 1.6 a live name is unique"; "${x[@]}" hc run --bg --name agent -- sleep 5 || echo "    exit=$?"
  echo "--- 1.7 status is what the program reports through OSC 7501"
  "${x[@]}" hc run --bg --name st -- sh -c 'printf "\033]7501;state=working:app=fake-agent\033\\\\"; sleep 2; printf "\033]7501;state=blocked:kind=permission:app=fake-agent\033\\\\"; sleep 300' >/dev/null
  sleep 1; "${x[@]}" hc get st --json | jq -c '{status,reported}'; sleep 2.5; "${x[@]}" hc get st --json | jq -c '{status,reported}'
  "${x[@]}" hc send st hello || echo "    send to a blocked terminal: exit=$?"
  "${x[@]}" hc kill st --json | jq -c '{state,reason,signal,exit_code}'
  echo "--- 1.8 the terminal answers the OSC 7501 query (what Claude Code probes)"
  d exec -i "${ENVS[@]}" hc-spike sh -c 'cat > /tmp/probe.sh' <<'EOF'
old=$(stty -g); stty raw -echo min 0 time 20
printf "\033]7501;?\033\\"
dd bs=64 count=1 2>/dev/null | od -An -c > /tmp/probe.out
stty "$old"
EOF
  "${x[@]}" hc run --bg --rm --name probe -- sh /tmp/probe.sh >/dev/null; sleep 4; "${x[@]}" cat /tmp/probe.out
  echo "--- 1.9 environment inside a terminal"
  "${x[@]}" hc run --bg --rm --name envp -- sh -c 'env | grep -E "^(HC_|TERM|COLORTERM|TERM_PROGRAM)" | sort > /tmp/env.out; stty size >> /tmp/env.out' >/dev/null; sleep 1; "${x[@]}" cat /tmp/env.out
  echo "--- 1.10 attach through a pty, type, detach with ctrl+\\; then --observe"
  "${x[@]}" hc run --bg --name sh1 --cwd /workspace -- /bin/sh >/dev/null
  "${x[@]}" sh -c '( sleep 1; printf "echo typed-via-attach\r"; sleep 1; printf "\034"; sleep 1 ) | script -qfec "hc attach sh1" /dev/null >/dev/null 2>&1; echo "    attach exit=$?"'
  "${x[@]}" sh -c '( sleep 1; printf "echo SHOULD-NOT-APPEAR\r"; sleep 1; printf "\034"; sleep 1 ) | script -qfec "hc attach --observe sh1" /dev/null >/dev/null 2>&1; echo "    observe exit=$?"'
  "${x[@]}" hc read sh1 | tail -3; "${x[@]}" hc kill sh1 --json >/dev/null
  echo "--- 1.11 events"
  ("${x[@]}" timeout 4 hc events --json 2>/dev/null | tail -n +2 | jq -c '.params|{seq,type,terminal,data:(.data|{status,exit_code,reason}|with_entries(select(.value!=null)))}' &)
  sleep 0.5; "${x[@]}" hc run --bg --rm --name ev -- sh -c 'printf "\033]7501;state=working:app=fake\033\\\\"; sleep 1; exit 3' >/dev/null; sleep 4
  echo "--- 1.12 SIGTERM, then SIGKILL to the core: the holder and the program stay"
  for sig in TERM KILL; do
    d exec -u dev hc-spike sh -c "kill -$sig \$(pgrep -x -f '/usr/local/bin/hc serve')"; sleep 1; ps_in hc-spike
    "${x[@]}" hc get agent --json 2>/dev/null | jq -c '{pid,state,reason}'
  done
  echo "--- 1.13 server restart keeps programs; server stop ends them"
  "${x[@]}" hc server restart --json 2>/dev/null | jq -c '{pid,live}'; "${x[@]}" hc get agent --json | jq -c '{pid,state}'
  "${x[@]}" hc server stop --json; sleep 1; ps_in hc-spike || true
  "${x[@]}" hc ls --all --json 2>/dev/null | jq -c '[.terminals[]|{address,name,state,reason}]'
  "${x[@]}" hc server stop --json >/dev/null 2>&1
  echo "--- 1.14 hc serve in the foreground under a parent; SIGTERM ends it with 0"
  d exec -d "${ENVS[@]}" -w /workspace hc-spike sh -c 'hc serve > /tmp/serve.out 2>&1; echo "serve exited $?" >> /tmp/serve.out; sleep 20'; sleep 1
  "${x[@]}" hc run --bg --name agent --cwd /workspace -- sh -c 'echo spike-agent; exec sleep 600' 2>/dev/null | jq -c '{address,name}'
  d exec -u dev hc-spike sh -c 'kill -TERM $(pgrep -x -f "hc serve")'; sleep 1; "${x[@]}" cat /tmp/serve.out; ps_in hc-spike
  echo "--- 1.15 container restart (sandbox stop and start): nothing is started again"
  d restart -t 2 hc-spike >/dev/null; sleep 1; ps_in hc-spike || echo "    no hc processes"
  "${x[@]}" hc ls --all --json 2>/dev/null | jq -c '[.terminals[]|{address,name,state,reason}]'
  echo "--- 1.16 --keep is the only restore: a fresh shell, never the command"
  "${x[@]}" hc run --bg --keep --name kept --cwd /workspace -- sh -c 'exec sleep 600' >/dev/null
  d restart -t 2 hc-spike >/dev/null; sleep 1; "${x[@]}" hc ls --json 2>/dev/null >/dev/null; sleep 3
  "${x[@]}" hc get kept --json | jq -c '{state,keep,argv,foreground:.foreground.argv}'; "${x[@]}" hc kill kept --json >/dev/null
  echo "--- 1.17 hc update with the binary in a read-only system path"
  d run -d --name hc-spike-old "${HARDEN[@]}" --tmpfs /home/dev:uid=1000,gid=1000,mode=750,exec "${M_OLD[@]}" --entrypoint /usr/bin/tini "$IMAGE" -- /bin/sleep infinity >/dev/null
  d exec "${ENVS[@]}" hc-spike-old hc update --json || echo "    exit=$?"
  d exec "${ENVS[@]}" hc-spike-old sh -c 'hc --version; ls ~/.local/bin 2>&1 || true'
  echo "--- 1.18 no network: the core starts, only update fails"
  d run -d --name hc-spike-none "${HARDEN[@]}" --network none --tmpfs /home/dev:uid=1000,gid=1000,mode=750 "${M_NEW[@]}" --entrypoint /usr/bin/tini "$IMAGE" -- /bin/sleep infinity >/dev/null
  d exec "${ENVS[@]}" hc-spike-none hc run --bg --name a -- sleep 60 2>/dev/null | jq -c '{address,state}'
  d exec "${ENVS[@]}" hc-spike-none hc update --json || echo "    exit=$?"
  d exec "${ENVS[@]}" hc-spike-none cat /home/dev/.local/state/herdr-core/default/core.log
  echo "--- 1.19 hosts named in the binary"; strings -n 8 "$TMP/$NEW/herdr-core" | grep -oE 'https://[a-z0-9.-]*herdr[a-z0-9./-]*' | sort -u
  d rm -f hc-spike hc-spike-old hc-spike-none >/dev/null
}

mkbox() { # mkbox [mount args]: a fresh sshd stand-in with an empty persistent home
  d rm -f hc-box >/dev/null 2>&1 || true; d volume rm -f smith-spike-hc-boxhome >/dev/null 2>&1 || true
  d run -d --name hc-box --hostname box --network "$NET" --label smith.spike=1 --cap-drop ALL \
    --cap-add SETUID --cap-add SETGID --cap-add SYS_CHROOT --cap-add CHOWN --cap-add KILL \
    --security-opt no-new-privileges --read-only --tmpfs /tmp:size=64m --tmpfs /run:mode=755 \
    -v smith-spike-hc-boxhome:/home/dev -v "$TMP/ssh":/spike:ro "$@" \
    --entrypoint /usr/bin/tini "$IMAGE" -- /bin/sh /spike/box-entry.sh >/dev/null
  sleep 1.5
}
boxcore() { d exec -d "${ENVS[@]}" -w /workspace hc-box hc serve; sleep 1; }

part2() {
  local c=(d exec "${ENVS[@]}" hc-cli) b=(d exec "${ENVS[@]}" -w /workspace hc-box)
  mkdir -p "$TMP/ssh"; cp "$HERE/box-entry.sh" "$TMP/ssh/"
  ssh-keygen -q -t ed25519 -N '' -f "$TMP/ssh/id" -C hc-spike-throwaway
  ssh-keygen -q -t ed25519 -N '' -f "$TMP/ssh/host_key" -C hc-spike-box
  d network create --label smith.spike=1 "$NET" >/dev/null
  d run -d --name hc-cli --hostname cli --network "$NET" "${HARDEN[@]}" --tmpfs /home/dev:uid=1000,gid=1000,mode=750,exec \
    -v "$TMP/ssh":/spike:ro "${M_NEW[@]}" --entrypoint /usr/bin/tini "$IMAGE" -- /bin/sleep infinity >/dev/null
  "${c[@]}" sh -c 'umask 077; mkdir -p ~/.ssh'
  # The key belongs to the host user, which is root in the rootless container.
  d exec -u root hc-cli cat /spike/id | d exec -i "${ENVS[@]}" hc-cli sh -c 'umask 077; cat > ~/.ssh/id'
  "${c[@]}" sh -c "umask 077; echo '[hc-box]:2222 $(cat "$TMP/ssh/host_key.pub")' > ~/.ssh/known_hosts
    printf 'Host smith-box\n  HostName hc-box\n  Port 2222\n  User dev\n  IdentityFile ~/.ssh/id\n  IdentitiesOnly yes\n  StrictHostKeyChecking yes\n  BatchMode yes\n' > ~/.ssh/config"

  echo "=== part 2: a client reaches the sandbox core over SSH"
  mkbox "${M_NEW[@]}"; boxcore
  "${b[@]}" hc run --bg --name agent --cwd /workspace -- sh -c 'echo box-agent; exec sleep 600' 2>/dev/null | jq -c '{address,name}'
  "${b[@]}" touch /home/dev/.marker; ps_in hc-box
  echo "--- 2.1 machine add without a TTY: the other side is not restarted, nothing is installed"
  "${c[@]}" hc machine add smith-box --name spike --json </dev/null 2>/dev/null; ps_in hc-box
  "${b[@]}" sh -c 'find /home/dev -newer /home/dev/.marker -type f | grep -v herdr-core/default || echo "    no new files in the home"'
  echo "--- 2.2 list, get, read, attach through the machine"
  "${c[@]}" hc machine ls --json | jq -c '[.machines[]|{id,name,target,session,state,version}]'
  "${c[@]}" hc ls --json | jq -c '{machines,terminals:[.terminals[]|{address,name,state}]}'
  "${c[@]}" hc read spike/agent
  "${b[@]}" hc run --bg --name sh1 --cwd /workspace -- /bin/sh >/dev/null
  "${c[@]}" sh -c '( sleep 1.5; printf "echo typed-over-ssh\r"; sleep 1; printf "\034"; sleep 1 ) | script -qfec "hc attach spike/sh1" /dev/null >/dev/null 2>&1; echo "    attach exit=$?"'
  "${b[@]}" hc read sh1 | tail -3; "${b[@]}" hc kill sh1 --json >/dev/null
  echo "--- 2.3 the same core cannot be added twice"
  "${c[@]}" hc machine add smith-box --json </dev/null || echo "    exit=$?"
  echo "--- 2.4 the box stops: unreachable, no disable needed; it starts: the client reconnects"
  d stop -t 2 hc-box >/dev/null; sleep 3; "${c[@]}" hc ls --json | jq -c '.machines'
  d start hc-box >/dev/null; sleep 2; boxcore
  for i in 1 2 3 4 5 6 7 8; do st=$("${c[@]}" hc machine ls --json | jq -r '.machines[0].state'); echo "    t+$((i*5))s $st"; [[ $st == connected ]] && break; sleep 5; done
  echo "--- 2.5 no core on the box: the SSH connection starts one, and it outlives the connection"
  "${b[@]}" hc server stop --json >/dev/null 2>&1; sleep 1
  "${c[@]}" hc run --bg --on spike --name viassh --cwd /workspace -- sleep 600 2>/dev/null | jq -c '{address,state}'; sleep 1; ps_in hc-box
  d exec hc-box sh -c 'kill $(pgrep -f "[s]shd-session: dev@notty")' || true; sleep 2; ps_in hc-box
  echo "--- 2.6 machine rm leaves the remote programs"; "${c[@]}" hc machine rm spike --json; sleep 1; ps_in hc-box
  echo "--- 2.7 older core on the box ($OLD), newer client ($NEW): add works, machine update installs into the home"
  mkbox "${M_OLD[@]}"; boxcore; "${b[@]}" hc run --bg --name agent -- sleep 600 >/dev/null 2>&1
  "${c[@]}" hc machine add smith-box --name old --json </dev/null 2>/dev/null | jq -c '{name,version}'; sleep 2
  "${c[@]}" hc ls --json | jq -c '[.terminals[]|{address,name,state}]'; "${b[@]}" sh -c 'ls ~/.local/bin 2>&1 || true'
  "${c[@]}" hc machine update old --json; ps_in hc-box; "${b[@]}" sh -c 'ls -la ~/.local/bin; hc --version'
  "${c[@]}" hc machine rm old --json >/dev/null
  echo "--- 2.8 no hc on the box: add fails without --install, and --install puts it into the home"
  mkbox
  "${c[@]}" hc machine add smith-box --name bare --json </dev/null || echo "    exit=$?"
  "${c[@]}" hc machine add smith-box --name bare --install --json </dev/null 2>&1 | tail -2 | cut -c1-120
  "${b[@]}" sh -c 'ls -la ~/.local/bin'; ps_in hc-box
}

case ${1:-all} in
  part1) part1 ;;
  part2) part2 ;;
  all) part1; part2 ;;
  *) echo "usage: $0 [part1|part2|all]" >&2; exit 2 ;;
esac
