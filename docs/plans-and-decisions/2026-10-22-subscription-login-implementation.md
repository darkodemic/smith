# ADR-0026 implementation: Claude subscription with a full profile, usage overview and rotation

Status: IN PROGRESS: all five steps are implemented and verified on the reference host (22 and 23 October 2026: ACC01 to ACC04, ACC06, ACC08 to ACC13); ACC05 and ACC07 are not tested and block v1 (ticket T-0006) | Date: 22 October 2026, shortened in November 2026 | Related: ADR-0026 (decision and amendments), ticket T-0006, `docs/observations/subscription-login-spike.md`, `docs/observations/subscription-login-host-check.md`, `docs/runbooks/auth-profiles.md`

The decisions and what changed during implementation are in ADR-0026 and its amendments (D3, D5, D6, D7, D8). This document keeps the split into steps, what is still open and the definition of the acceptance series ACC (section 7, which `internal/acceptance/matrix.yaml` names as its source). The per-step design and state notes of the original plan were removed.

## 1. Steps

| Step | ADR-0026 | What the operator gets | State |
| --- | --- | --- | --- |
| 1 | D1, D2 | `smith auth add ALIAS --type claude-subscription` guides through Anthropic's login on the client (or takes over a host login with `--from-host`); a profile with a verified identity and the login end date | done, verified 22 October 2026 (ACC01, ACC02) |
| 2 | D3, D4, the smoke test from D9 | Claude in a sandbox with a full profile; smithd alone refreshes the token and delivers it into the sandboxes, without the refresh token; a warning before the login ends; `auth remove` revokes the chain | done; ACC03, ACC04, ACC06 and ACC08 verified; ACC05 and ACC07 open |
| 3 | D5, D7 | `smith usage`, a usage column in `auth list`; the state "limited until X" from the `StopFailure` hook | done, verified 23 October 2026 (ACC09, ACC10) |
| 4 | D6 | `smith usage --history` for all profile types, from OTel metrics the sandbox sends to smithd through `smith-egress` | done, verified 23 October 2026 (ACC11) |
| 5 | D8 | Auto-rotation per project and the automatic "continue" | done, verified 23 October 2026 with three accounts (ACC12, ACC13) |

Rules that held for all steps: secrets are never printed, neither in logs nor in tests, only a fingerprint is recorded; the operator's `~/.claude` is not touched, and every test with a real chain goes into a temporary `CLAUDE_CONFIG_DIR` whose chain is revoked at the end; every step passed lint, tests and a security review before the check on the reference host.

## 2. What is open

- **ACC05** (`invalid_grant` puts the profile in quarantine, `auth import` brings it back) and **ACC07** (a warning seven days before the login ends) are recorded as v1 blockers by the operator's decision of 23 October 2026; how they are checked is in T-0006.
- **A refresh on demand.** The check of the refresh on the reference host waits for a natural refresh during a working day. A `smith auth refresh` command would shorten that, but it changes the CLI and needs the operator's decision.

## 3. Limitations that remain

Usage overview and the limit signal (step 3):

- A statusline change during a session takes effect only after `smith agent resume`, because Smith's statusline from the settings snapshot takes precedence.
- After a smithd restart no agent is "quiet" until its next end of turn, so the first refresh happens at the 15-minute point.
- A sandbox on a shared login can report wrong numbers and so stretch the usage read interval to 15 minutes.

Statistics (step 4):

- After `agent switch` an export the old agent sends on exit can be written to the new profile, because the profile is read from the last execution.
- There is no forwarding to the operator's own collector.

Rotation (step 5):

- After a smithd restart rotation does not know the agent is between turns until its next hook arrives, so a sandbox that stopped at a limit before the restart continues only when the agent reports something again.
- "Continue" on the same account has no 2-minute gap; it is limited by the usage read budget and by three "continue" attempts in a row.
- The `waiting` row of a sandbox that rotation no longer considers (for example after a manual `agent switch`) stays until the next end of turn.

## 7. Acceptance series ACC (ADR-0026)

The `ACC` (accounts) series is in the registry `internal/acceptance/matrix.yaml` and counts toward v1 by the operator's decision of 22 October 2026. The results are in `docs/observations/acceptance-results.yaml`, and `task acceptance` builds `docs/observations/acceptance.md` from them.

| ID | Step | What is proven |
| --- | --- | --- |
| ACC01 | 1 | Login through `smith auth add` on the client; verified identity; host login untouched |
| ACC02 | 1 | `--from-host` takes over the login under the locks; the host `claude` asks for `/login` afterwards |
| ACC03 | 2 | A sandbox on a `login` profile: plan and the full model list, no `CLAUDE_CODE_OAUTH_TOKEN`, a file without a refresh token with permissions 0600 |
| ACC04 | 2 | Refresh and delivery without an agent restart |
| ACC05 | 2 | `invalid_grant` puts the profile in quarantine; `auth import` brings it back |
| ACC06 | 2 | `auth remove` revokes the chain on the server |
| ACC07 | 2 | A warning seven days before the login ends |
| ACC08 | 2 | The refresh smoke test rejects an image whose Claude Code does not read the delivered form |
| ACC09 | 3 | `smith usage` shows the windows for all `login` accounts and `n/a` for the others |
| ACC10 | 3 | `StopFailure` with `rate_limit` gives the state "limited until X" |
| ACC11 | 4 | Usage history through OTel, without personal fields |
| ACC12 | 5 | Rotation at the threshold, at a quiet point |
| ACC13 | 5 | Automatic "continue" after a limit; stop after three failures |
