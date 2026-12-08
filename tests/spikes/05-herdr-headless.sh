#!/usr/bin/env bash
# Spike 5: start the pinned Herdr server headlessly as dev with native agent
# restore disabled, and record the CLI calls that work for 0.8.2.
set -euo pipefail
DOCKER_HOST_SOCK=${SMITH_TEST_DOCKER_HOST:-unix:///run/user/$(id -u)/docker.sock}
d() { docker -H "$DOCKER_HOST_SOCK" "$@"; }
IMAGE=${SPIKE_IMAGE:-smith-spike-herdr:0.8.2}
C=$(d run -d --rm --label smith.spike=1 --cap-drop ALL --security-opt no-new-privileges --read-only --tmpfs /tmp:size=64m --tmpfs /run:mode=755 -v smith-spike-herdr-home:/home/dev "$IMAGE")
trap 'd rm -f "$C" >/dev/null 2>&1 || true; d volume rm -f smith-spike-herdr-home >/dev/null 2>&1 || true' EXIT
d exec -u dev "$C" sh -c 'mkdir -p /home/dev/.config/herdr && printf "[session]\nresume_agents_on_restore = false\n" > /home/dev/.config/herdr/config.toml'
echo "--- config check"; d exec -u dev "$C" herdr config check 2>&1 | head -5
echo "--- start headless server (no client attached)"
d exec -d -u dev -e HOME=/home/dev -e TERM=xterm-256color -w /workspace "$C" herdr server
sleep 3
echo "--- processes"; d exec "$C" ps -eo pid,user,cmd | grep -v ps | sed 's/^/    /'
echo "--- status server --json"; d exec -u dev -e HOME=/home/dev "$C" herdr status server --json 2>&1 | head -30
echo "--- socket path"; d exec -u dev "$C" sh -c 'ls -la /home/dev/.config/herdr/ 2>&1; find /home/dev /tmp /run -name "*.sock" 2>/dev/null'
echo "--- session list"; d exec -u dev -e HOME=/home/dev "$C" herdr session list 2>&1 | head
echo "--- pane list"; d exec -u dev -e HOME=/home/dev "$C" herdr pane list 2>&1 | head
echo "--- api snapshot (head)"; d exec -u dev -e HOME=/home/dev "$C" herdr api snapshot 2>&1 | head -c 1200; echo
echo "--- api schema (head)"; d exec -u dev -e HOME=/home/dev "$C" herdr api schema 2>&1 | head -c 600 || true; echo
echo "--- workspace help"; d exec -u dev -e HOME=/home/dev "$C" herdr workspace --help 2>&1 | sed -n '1,14p' 
echo "--- config check with update/manifest knobs (which keys does 0.8.2 accept?)"
for snippet in 'auto_update = false' '[update]\nauto_update = false' '[updates]\nauto_update = false' '[server]\nauto_update = false' '[agents]\nmanifest_updates = false'; do
  d exec -u dev "$C" sh -c "printf '[session]\nresume_agents_on_restore = false\n$snippet\n' > /tmp/probe.toml; HERDR_CONFIG_PATH=/tmp/probe.toml herdr config check 2>&1 | head -3 | sed \"s|^|    [$snippet] |\"" | tr '\n' ' '; echo
done
echo "--- workspace create --cwd /workspace (root pane is a shell)"
d exec -u dev -e HOME=/home/dev -e TERM=xterm-256color -w /workspace "$C" herdr workspace create --cwd /workspace --label smith 2>&1 | head -c 300; echo
PANE=$(d exec -u dev -e HOME=/home/dev "$C" herdr pane list 2>/dev/null | python3 -c 'import json,sys; p=json.load(sys.stdin)["result"]["panes"]; print(p[0]["pane_id"] if p else "")')
echo "root pane: $PANE"
echo "--- pane run <id> <cmd>"
# pane run types the command line into the pane's shell; quoting is the
# caller's job, so a single argument is the safest form.
d exec -u dev -e HOME=/home/dev -w /workspace "$C" herdr pane run "$PANE" 'echo spike-agent-pane; exec sleep 300' 2>&1 | head -c 300 || true; echo
sleep 1
echo "--- pane read"; d exec -u dev -e HOME=/home/dev "$C" herdr pane read "$PANE" 2>&1 | head -c 400; echo
echo "--- pane process-info"; d exec -u dev -e HOME=/home/dev "$C" herdr pane process-info --pane "$PANE" 2>&1 | head -c 400 || true; echo
echo "--- pane split --direction right"; d exec -u dev -e HOME=/home/dev "$C" herdr pane split "$PANE" --direction right --cwd /workspace 2>&1 | head -c 200; echo
echo "--- pane count"; d exec -u dev -e HOME=/home/dev "$C" herdr pane list 2>/dev/null | python3 -c 'import json,sys; print(len(json.load(sys.stdin)["result"]["panes"]))'
echo "--- agent list"; d exec -u dev -e HOME=/home/dev "$C" herdr agent list 2>&1 | head -c 300; echo
echo "--- report-agent-session on root pane (how M7 records the native id)"
for src in smith integration:smith cli; do
  printf '    --source %s: ' "$src"; d exec -u dev -e HOME=/home/dev "$C" herdr pane report-agent-session "$PANE" --source "$src" --agent fake --agent-session-id 11111111-2222-3333-4444-555555555555 2>&1 | head -c 200 || true; echo
done
d exec -u dev -e HOME=/home/dev "$C" herdr pane get "$PANE" 2>&1 | head -c 700 || true; echo
echo "--- outbound connections opened by the server (update check / manifests)"
d exec -u dev "$C" sh -c 'grep -E "update.check|manifest" /home/dev/.config/herdr/herdr-server.log | cut -c1-160 | head -4' | sed 's/^/    /'
echo "--- HERDR_SOCKET_PATH override"; d exec -u dev -e HOME=/home/dev -e HERDR_SOCKET_PATH=/tmp/nonexistent.sock "$C" herdr session list 2>&1 | head -3
echo "--- headless start inside --network none (does the update check block startup?)"
N=$(d run -d --rm --label smith.spike=1 --network none --read-only --tmpfs /tmp --tmpfs /run:mode=755 -v smith-spike-herdr-none:/home/dev "$IMAGE")
d exec -u dev "$N" sh -c 'mkdir -p /home/dev/.config/herdr && printf "[session]\nresume_agents_on_restore = false\n" > /home/dev/.config/herdr/config.toml'
d exec -d -u dev -e HOME=/home/dev -e TERM=xterm-256color -w /workspace "$N" herdr server; sleep 4
d exec -u dev -e HOME=/home/dev "$N" herdr status server --json 2>&1 | head -c 200; echo
d exec -u dev "$N" sh -c 'grep -iE "update|manifest|error|warn" /home/dev/.config/herdr/herdr-server.log | cut -c1-170 | head -4' | sed 's/^/    /'
d rm -f "$N" >/dev/null; d volume rm -f smith-spike-herdr-none >/dev/null 2>&1 || true
echo "--- server still alive after 5s with no client"; sleep 5; d exec "$C" sh -c 'pgrep -a herdr | sed "s/^/    /"'
echo "--- server log (tail)"; d exec -u dev "$C" tail -n 6 /home/dev/.config/herdr/herdr-server.log 2>&1 | cut -c1-170 | sed 's/^/    /'
echo "--- pane processes before server stop"; d exec "$C" sh -c 'pgrep -a sleep | grep -v infinity || echo none' | sed 's/^/    /'
echo "--- server stop"; d exec -u dev -e HOME=/home/dev "$C" herdr server stop 2>&1 | head -3; sleep 2; d exec "$C" sh -c 'pgrep -a herdr || echo "    no herdr processes"'
echo "--- pane processes after server stop (do they survive the server?)"; d exec "$C" sh -c 'pgrep -a sleep | grep -v infinity || echo "    pane processes gone"' | sed 's/^/    /'
