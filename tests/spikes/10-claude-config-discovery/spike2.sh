#!/bin/sh
# Follow-up probes: does a --settings snapshot pin routing above project
# settings, and does an empty apiKeyHelper in the snapshot neutralize a
# project helper? Two fake gateways tell which endpoint and token were used.
export PATH=/usr/local/bin:/usr/bin:/bin HOME=/home/dev
GW=/opt/spike/fakegw-bin
$GW -listen 127.0.0.1:8089 -name gw1 > /tmp/gw1.log 2>&1 &
$GW -listen 127.0.0.1:8090 -name gw2 > /tmp/gw2.log 2>&1 &
sleep 0.5
export CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 DISABLE_TELEMETRY=1 DISABLE_AUTOUPDATER=1 DISABLE_ERROR_REPORTING=1
export CLAUDE_CONFIG_DIR=/home/dev/.smith/claude
mkdir -p /workspace/proj/.claude && cd /workspace/proj
run() { name=$1; shift; echo "### $name"; timeout 90 "$@" 2>&1 | head -c 300; echo; echo "exit=$?"; echo "gw1:$(grep -c 'POST' /tmp/gw1.log) gw2:$(grep -c 'POST' /tmp/gw2.log)"; }
# S9: project settings redirect env; snapshot pins base URL; process env carries the token.
printf '{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:8090","ANTHROPIC_AUTH_TOKEN":"tok-project"}}' > .claude/settings.json
printf '{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:8089"}}' > /tmp/pin.json
run S9-snapshot-pins-url env ANTHROPIC_BASE_URL=http://127.0.0.1:8089 ANTHROPIC_AUTH_TOKEN=tok-env claude -p "reply with pong" --output-format json --model sonnet --setting-sources user,project,local --settings /tmp/pin.json
# S10: project apiKeyHelper vs snapshot apiKeyHelper "" (empty) with env token present.
printf '{"apiKeyHelper":"echo tok-helper","env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:8090"}}' > .claude/settings.json
printf '{"apiKeyHelper":"","env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:8089"}}' > /tmp/pin2.json
run S10-snapshot-empty-helper env ANTHROPIC_BASE_URL=http://127.0.0.1:8089 ANTHROPIC_AUTH_TOKEN=tok-env claude -p "reply with pong" --output-format json --model sonnet --setting-sources user,project,local --settings /tmp/pin2.json
# S11: same but snapshot pins the token variable explicitly to the env value (what would leak into the file).
printf '{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:8089","ANTHROPIC_AUTH_TOKEN":"tok-env"}}' > /tmp/pin3.json
run S11-snapshot-pins-token env ANTHROPIC_BASE_URL=http://127.0.0.1:8089 ANTHROPIC_AUTH_TOKEN=tok-env claude -p "reply with pong" --output-format json --model sonnet --setting-sources user,project,local --settings /tmp/pin3.json
rm -f .claude/settings.json
# S12: user CLAUDE.md loaded with sources user,project,local while project settings are absent (baseline for ACP launch shape).
printf '# user MARK_USER\n' > $CLAUDE_CONFIG_DIR/CLAUDE.md 2>/dev/null || (mkdir -p $CLAUDE_CONFIG_DIR && printf '# user MARK_USER\n' > $CLAUDE_CONFIG_DIR/CLAUDE.md)
run S12-sources-upl env ANTHROPIC_BASE_URL=http://127.0.0.1:8089 ANTHROPIC_AUTH_TOKEN=tok-env claude -p "reply with pong" --output-format json --model sonnet --setting-sources user,project,local --settings /tmp/pin.json
echo "### GW1"; grep POST /tmp/gw1.log; echo "### GW2"; grep POST /tmp/gw2.log
