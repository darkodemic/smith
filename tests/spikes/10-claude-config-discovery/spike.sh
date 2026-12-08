#!/bin/sh
# ACP C0 capability spike on the pinned Claude Code: instruction and rules
# discovery under CLAUDE_CONFIG_DIR, the effect of --setting-sources "" and of
# a --settings snapshot on model/effort, cleanupPeriodDays retention and
# resume after the config root is recreated from the same bytes. Fake gateway
# logs which markers appear in request bodies; no real provider.
export PATH=/usr/local/bin:/usr/bin:/bin HOME=/home/dev
GW=/opt/spike/fakegw-bin
$GW -listen 127.0.0.1:8089 -name gw -markers "MARK_USER_CLAUDEMD,MARK_USER_RULE,MARK_PROJECT_CLAUDEMD,MARK_PROJECT_RULE,MARK_LOCAL_CLAUDEMD,MARK_DEP_IMPORT,MARK_SMITH_RULE" > /tmp/gw.log 2>&1 &
sleep 0.5
export CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 DISABLE_TELEMETRY=1 DISABLE_AUTOUPDATER=1 DISABLE_ERROR_REPORTING=1
export CLAUDE_CONFIG_DIR=/home/dev/.smith/claude
export ANTHROPIC_BASE_URL=http://127.0.0.1:8089 ANTHROPIC_AUTH_TOKEN=tok-spike
mkdir -p $CLAUDE_CONFIG_DIR/rules/smith /workspace/proj/.claude/rules && cd /workspace/proj && git init -q . 2>/dev/null || true
printf '# user instructions MARK_USER_CLAUDEMD\n@deps/extra.md\n' > $CLAUDE_CONFIG_DIR/CLAUDE.md
mkdir -p $CLAUDE_CONFIG_DIR/deps && printf 'dependency MARK_DEP_IMPORT\n' > $CLAUDE_CONFIG_DIR/deps/extra.md
printf 'user rule MARK_USER_RULE\n' > $CLAUDE_CONFIG_DIR/rules/style.md
printf 'smith env rule MARK_SMITH_RULE\n' > $CLAUDE_CONFIG_DIR/rules/smith/environment.md
printf '# project MARK_PROJECT_CLAUDEMD\n' > /workspace/proj/CLAUDE.md
printf '# local MARK_LOCAL_CLAUDEMD\n' > /workspace/proj/CLAUDE.local.md
printf 'project rule MARK_PROJECT_RULE\n' > /workspace/proj/.claude/rules/proj.md
run() { name=$1; shift; echo "### $name"; timeout 90 "$@" 2>&1 | head -c 400; echo; echo "exit=$?"; }
run S1-default-sources claude -p "reply with pong" --output-format json --model sonnet
run S2-setting-sources-empty claude -p "reply with pong" --output-format json --model sonnet --setting-sources ""
run S3-setting-sources-user claude -p "reply with pong" --output-format json --model sonnet --setting-sources user
run S4-setting-sources-project claude -p "reply with pong" --output-format json --model sonnet --setting-sources project
printf '{"model":"opus","effortLevel":"low"}' > /tmp/snap.json
run S5-settings-model-effort claude -p "reply with pong" --output-format json --setting-sources "" --settings /tmp/snap.json
printf '{"model":"opus"}' > $CLAUDE_CONFIG_DIR/settings.json
run S6-user-settings-model claude -p "reply with pong" --output-format json
run S6b-user-settings-model-sources-empty claude -p "reply with pong" --output-format json --setting-sources ""
rm -f $CLAUDE_CONFIG_DIR/settings.json
echo "### S7 retention: age a transcript 60 days, run again, check it survives"
run S7a-create-session claude -p "reply with pong" --output-format json --model sonnet --session-id 22222222-2222-4222-8222-222222222222
T=$CLAUDE_CONFIG_DIR/projects/-workspace-proj/22222222-2222-4222-8222-222222222222.jsonl
ls -la $T
touch -d '60 days ago' $T
run S7b-another-run claude -p "reply with pong" --output-format json --model sonnet
ls -la $T 2>&1
run S7c-resume-aged claude -p "reply again" --output-format json --model sonnet --resume 22222222-2222-4222-8222-222222222222
echo "### S8 recreate root from the same bytes and resume"
cp -a $CLAUDE_CONFIG_DIR /tmp/root-copy && rm -rf $CLAUDE_CONFIG_DIR && cp -a /tmp/root-copy $CLAUDE_CONFIG_DIR
run S8-resume-after-recreate claude -p "reply once more" --output-format json --model sonnet --resume 22222222-2222-4222-8222-222222222222
echo "### settings keys documented?"; claude --help 2>&1 | grep -i -c "effort" || true
echo "### GW LOG"; grep REQ /tmp/gw.log
echo "### config root listing"; find $CLAUDE_CONFIG_DIR -maxdepth 2 | sort | head -40
