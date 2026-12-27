package sandbox

import (
	"context"
	"path"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
)

// The event helper (ADR-0026 D5, D7) is the command Claude Code's hooks and
// statusline run: it hands their input to smithd's event endpoint,
// http://events.smith.internal, through the sandbox's egress proxy, which
// names the sandbox. It holds no credential. It is written from the host on
// every launch, like the agent helper, so a change needs no image rebuild.

// eventHelperRel is the helper's path relative to the sandbox home; its
// statusline state and the operator's statusline command sit next to it.
const (
	eventHelperRel     = ".smith/bin/smith-event"
	statuslineInnerRel = ".smith/statusline-inner"
	statuslineSentRel  = ".smith/statusline-sent"
)

func eventHelperPath(home string) string { return path.Join(home, eventHelperRel) }

// eventHelperScript renders the helper for a sandbox home.
//
//   - `hook`: the event name, the error and the conversation ID of the hook
//     input go to /v1/hook with the time and the PID of the agent the hook
//     belongs to, in the background, detached from the hook's streams, so
//     the hook returns at once and never slows the agent. The rest of the
//     input (the last answer, for one) stays in the sandbox. The agent is
//     the hook's parent, past the shell that may stand between them.
//   - `statusline`: the rate_limits block goes to /v1/statusline when it
//     changed or a minute passed, also in the background; then the
//     operator's statusline command, if the launch found one, runs with the
//     same input and its output is the statusline.
func eventHelperScript(home string) []byte {
	inner := path.Join(home, statuslineInnerRel)
	sent := path.Join(home, statuslineSentRel)
	return []byte(`#!/bin/sh
# Written by smithd. Hands what Claude Code reports about its turns, its
# conversation and its usage to smithd, through the sandbox's egress proxy.
# It holds no credential.
url=http://events.smith.internal/v1
post() { curl -s -o /dev/null --connect-timeout 1 -m 3 -X POST -H 'Content-Type: application/json' --data-binary @- "$url/$1" >/dev/null 2>&1; }
in=$(cat)
case "$1" in
hook)
  pid=$PPID
  while :; do
    case "$(cat "/proc/$pid/comm" 2>/dev/null)" in
    sh|dash|bash) pid=$(sed -n 's/^PPid:[[:space:]]*//p' "/proc/$pid/status" 2>/dev/null) ;;
    *) break ;;
    esac
  done
  ev=$(printf '%s' "$in" | jq -c --arg pid "$pid" '{hook_event_name, error, session_id, agent_pid: ($pid | tonumber? // 0), at: (now * 1000 | floor)}' 2>/dev/null)
  if [ -n "$ev" ]; then
    ( printf '%s' "$ev" | post hook ) >/dev/null 2>&1 </dev/null &
  fi
  ;;
statusline)
  rl=$(printf '%s' "$in" | jq -c '.rate_limits // empty' 2>/dev/null)
  if [ -n "$rl" ]; then
    now=$(date +%s); last_t=0; last_rl=
    if [ -r "` + sent + `" ]; then read -r last_t last_rl < "` + sent + `" || true; fi
    case "$last_t" in ''|*[!0-9]*) last_t=0 ;; esac
    if [ "$rl" != "$last_rl" ] || [ $((now - last_t)) -ge 60 ]; then
      printf '%s %s\n' "$now" "$rl" > "` + sent + `" 2>/dev/null
      ( printf '%s' "$rl" | post statusline ) >/dev/null 2>&1 </dev/null &
    fi
  fi
  if [ -s "` + inner + `" ]; then
    printf '%s' "$in" | sh -c "$(cat "` + inner + `")"
    exit $?
  fi
  ;;
esac
exit 0
`)
}

// writeEventHelper puts the helper into the sandbox home. It runs before
// the settings snapshot is built, so a snapshot never names a helper that
// is not there.
func writeEventHelper(ctx context.Context, exec backend.Executor, user, home string) error {
	target := eventHelperPath(home)
	if err := writeSandboxFile(ctx, exec, user, target, eventHelperScript(home)); err != nil {
		return err
	}
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/chmod", "0755", target}, User: user, Timeout: 15 * time.Second})
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot make "+target+" executable")
	}
	if res.ExitCode != 0 {
		return ops.Newf(ops.CategoryBackend, "chmod %s exited %d: %s", target, res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return nil
}

// writeStatuslineInner records the operator's statusline command the helper
// runs in turn; an empty command removes an earlier one.
func writeStatuslineInner(ctx context.Context, exec backend.Executor, user, home, statusline string) error {
	inner := path.Join(home, statuslineInnerRel)
	if statusline == "" {
		_, err := exec.Exec(ctx, backend.Command{Argv: []string{"/bin/rm", "-f", inner}, User: user, Timeout: 15 * time.Second})
		return err
	}
	return writeSandboxFile(ctx, exec, user, inner, []byte(statusline))
}
