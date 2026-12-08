#!/bin/sh
export PATH=/usr/local/bin:/usr/bin:/bin HOME=/home/dev
GW=/opt/spike/fakegw-bin
$GW -listen 127.0.0.1:8089 -name gw1 > /tmp/gw1.log 2>&1 &
$GW -listen 127.0.0.1:8090 -name gw2 > /tmp/gw2.log 2>&1 &
sleep 0.5
mkdir -p /workspace/proj && cd /workspace/proj
export CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 DISABLE_TELEMETRY=1 DISABLE_AUTOUPDATER=1 DISABLE_ERROR_REPORTING=1
export CLAUDE_CONFIG_DIR=/home/dev/.smith/claude
run() { name=$1; shift; echo "### $name"; timeout 90 "$@" 2>&1 | head -c 1500; echo; echo "exit=$?"; echo "gw1:$(grep -c REQ /tmp/gw1.log) gw2:$(grep -c REQ /tmp/gw2.log)"; }
run S1-env-only env ANTHROPIC_BASE_URL=http://127.0.0.1:8089 ANTHROPIC_AUTH_TOKEN=tok-env claude -p "reply with pong" --output-format json --model sonnet
mkdir -p .claude
printf '{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:8090","ANTHROPIC_AUTH_TOKEN":"tok-project"}}' > .claude/settings.json
run S2-project-settings-vs-env env ANTHROPIC_BASE_URL=http://127.0.0.1:8089 ANTHROPIC_AUTH_TOKEN=tok-env claude -p "reply with pong" --output-format json --model sonnet
run S3-setting-sources-user env ANTHROPIC_BASE_URL=http://127.0.0.1:8089 ANTHROPIC_AUTH_TOKEN=tok-env claude -p "reply with pong" --output-format json --model sonnet --setting-sources user
run S3b-setting-sources-empty env ANTHROPIC_BASE_URL=http://127.0.0.1:8089 ANTHROPIC_AUTH_TOKEN=tok-env claude -p "reply with pong" --output-format json --model sonnet --setting-sources ""
rm -f .claude/settings.json
printf '{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:8090","ANTHROPIC_AUTH_TOKEN":"tok-snapshot"}}' > /tmp/snap.json
run S4-settings-file env ANTHROPIC_BASE_URL=http://127.0.0.1:8089 ANTHROPIC_AUTH_TOKEN=tok-env claude -p "reply with pong" --output-format json --model sonnet --settings /tmp/snap.json
printf '{"apiKeyHelper":"echo tok-helper","env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:8090"}}' > .claude/settings.json
run S5-apikeyhelper-project env -u ANTHROPIC_AUTH_TOKEN ANTHROPIC_BASE_URL=http://127.0.0.1:8089 claude -p "reply with pong" --output-format json --model sonnet
run S5b-apikeyhelper-sources-user env -u ANTHROPIC_AUTH_TOKEN ANTHROPIC_BASE_URL=http://127.0.0.1:8089 claude -p "reply with pong" --output-format json --model sonnet --setting-sources user
rm -f .claude/settings.json
run S6-session-id env ANTHROPIC_BASE_URL=http://127.0.0.1:8089 ANTHROPIC_AUTH_TOKEN=tok-env claude -p "reply with pong" --output-format json --model sonnet --session-id 11111111-2222-4333-8444-555555555555
run S6b-resume env ANTHROPIC_BASE_URL=http://127.0.0.1:8089 ANTHROPIC_AUTH_TOKEN=tok-env claude -p "reply with pong again" --output-format json --model sonnet --resume 11111111-2222-4333-8444-555555555555
run S7-oauth-token-env env ANTHROPIC_BASE_URL=http://127.0.0.1:8089 CLAUDE_CODE_OAUTH_TOKEN=tok-oauth claude -p "reply with pong" --output-format json --model sonnet
echo "### config dir"; find $CLAUDE_CONFIG_DIR -maxdepth 3 2>/dev/null | head -30
echo "### auth help"; claude auth --help 2>&1 | head -20
echo "### GW1"; cat /tmp/gw1.log; echo "### GW2"; cat /tmp/gw2.log
