# ADR-0026 check on the reference host

Record of the checks of the ADR-0026 implementation on the reference host, by the steps from the plan `docs/plans-and-decisions/2026-10-22-subscription-login-implementation.md`. Newer items are on top. The operator runs the check; secrets are not copied, only the outcome is recorded.

## 2026-10-23 ACC08: image refresh smoke test with the real Claude Code

- Anthropic's `stable` channel was at 2.1.308 (already in the image), and `latest` at 2.1.309 (`https://downloads.claude.ai/claude-code-releases/{stable,latest}`). For the check the operator added `image_refresh.components.claude-code: {channel: latest}` to `/etc/smith/config.yaml` and restarted smithd. On the reference host this stays, because it helps detect problems earlier; the default policy from ADR-0027 is still `stable`.
- `smith image refresh --check`: `claude-code 2.1.308 -> 2.1.309 newer`, verified and saved in the cache.
- `smith image refresh`; smithd: `image refreshed ref=smith-runtime:ubuntu-26.04-v1 ... trigger=manual`. The tag moves to the new image only after a smoke test without network, part of which is the login check: `claude auth status` with a made-up `.credentials.json` without a refresh token and `oauthAccount` in `/work` of the check container must give `loggedIn: true`, `authMethod: claude.ai`, the plan and the account. Before an earlier fix that check could not pass in a real container.
- `smith image status`: `claude-code ... IMAGE 2.1.309 POLICY latest channel (configured)`, `last refresh: ... manual: built (claude-code 2.1.308 -> 2.1.309)`.
- Along the way: the CLI returned only after 30 minutes, because cleaning up the old refresh image hung on deletion through the Docker API until the operation deadline. Recorded as T-0015.

## 2026-10-23 Step 5: account rotation and the automatic "continue"

### Setup

- **Build:** steps 1 to 5 of the plan, installed with `bin/smith install`; the registry moves to schema 24.
- **Accounts:** three login profiles of Team accounts, `personal` and the new `second` and `third`, added with `smith auth add` and a login in the browser. `smith project auth allow smith-test second` and `third`; `smith project show smith-test` shows `rotation: on (strategy best, automatic continue on)` and `rotation pool: personal, second, third` without a single rotation command.
- **Sandbox:** `smith-test-2` (has Smith's hooks), agent on `personal`. Numbers before the check: `personal` session 0%, week 33%; `second` week 17%; `third` session 43%.
- The real limit is deliberately not used up. Events go through the real path: Smith's script `~/.smith/bin/smith-event` in the sandbox, `smith-egress` with the sandbox token, `events.smith.internal`, smithd.

### ACC12: rotation at the threshold, at the end of a turn

- Statusline with the `personal` session at 95%: `smith usage` shows `personal session (5h) 95% statusline 2s ago`.
- End of turn (`Stop`); smithd two seconds later: `rotation moved the agent sandbox=smith-test-2 from=personal to=second trigger=proactive continued=false`. `second` had the most room (83%).
- `smith inspect smith-test-2`: `auth profile: second (claude-subscription, cli-override)`, `last move: personal → second, ..., the login crossed the threshold`.
- In the sandbox: `claude --resume <id> --setting-sources user,project,local --settings /run/smith-agent-launch/primary/settings.json` (the same conversation, without a continue prompt), `oauthAccount` is the account of `second`, `.credentials.json` written at the moment of the move.

### ACC13: automatic "continue" after a limit

- After the 2-minute gap between limit-driven moves: `StopFailure` with `rate_limit`. smithd: `agent stopped at a usage limit ... profile=second`, then two seconds later `rotation moved the agent sandbox=smith-test-2 from=second to=personal trigger=at-limit continued=true`. The target was `personal` (67% room): smithd's reading had meanwhile replaced the fake statusline with 0% session, and `third` had 57%.
- The agent command line: `claude --resume <id> --settings ... The previous turn stopped at a usage limit before it finished. Continue the task where you left off.`
- Conversation transcript: a user turn with that text, and the agent's answer a few seconds later. Claude Code 2.1.308 sends `[prompt]` with `--resume` as the first turn in interactive mode too, without a human.
- `smith inspect` after that has no `automatic continue`: the continued turn ended normally (`Stop`) and cleared the counter. Stopping after three "continue" in a row that hit the limit again cannot be caused cleanly on the reference host (every continued turn is real and ends normally); a unit test covers it.

## 2026-10-23 Steps 3 and 4, and ACC04

### Setup

- **What was found:** smithd did not run overnight, from the evening of 2026-10-22 to the morning of 2026-10-23. A trial build for another ticket had been installed that knows the registry schema up to 19, while the registry was at 21. smithd refused to start ("registry schema version 21 is newer than this build supports (19)"), and systemd kept restarting it (16,784 times). So there was no overnight refresh, and the access token of the `personal` profile expired during the night. `smith-egress` and `smith-test-1` ran the whole time.
- **Build:** steps 1 to 4 of the plan, installed with `bin/smith install`. The registry moved from schema 21 to 23 (copy `registry.sqlite.bak-21-23`). smithd: `smithd listening`, `MCP gateway listening`, `telemetry receiver listening` on `/run/smith/egress-tokens/telemetry.sock`, `reconciled sandboxes=2 orphans=0 operations_failed=0`.
- **Sandboxes:** `smith-test-1` (agent started 2026-10-22 with the step 2 build, no restart) and `smith-test-2` (started on the morning of 2026-10-23 with the new build, so it gets the hooks, statusline and telemetry), both on the `personal` profile.

### ACC04: refresh and delivery without a restart

- Right after the start: `login delivered sandbox=smith-test-1 generation=2 ms=27` and `login refreshed profile=personal generation=2`. The refresh token was still valid after the access token expired, so smithd refreshed as soon as it started.
- A prompt in `smith-test-1` after that, without an agent restart: the agent answers.
- The overnight flow (refresh 15 minutes before expiry while the agent runs) did not see real work because of the outage; delivery into a running agent and the agent after it did.

### ACC09: `smith usage`

- `personal`: `session (5h)` 0%, `week` 33% and `week · Fable` 41%, both weekly ones with `ahead of pace` (about 19% of the week had passed), `SEEN usage 3m0s ago`. Two setup-token profiles: `n/a (setup-token)`.
- The first read right after the install failed ("cannot reach the Anthropic usage endpoint") because `smith-egress` was restarting at exactly that moment; the next read after 10 minutes succeeded. The installer restarts smithd before `smith-egress`.
- After a prompt in `smith-test-2`: `SEEN statusline 30s ago`, week 32%. Windows also arrive from the sandbox statusline, through the helper script and `events.smith.internal`.

### ACC10: the "limited until X" state

- The real limit is deliberately not used up. In `smith-test-2` Smith's helper script was given the input that Claude Code gives a hook when it stops at a limit: `smith ssh smith-test-2 -- 'echo "{\"hook_event_name\":\"StopFailure\",\"error\":\"rate_limit\"}" | ~/.smith/bin/smith-event hook'`. The event goes through the real path: the script, `smith-egress` with the sandbox token, `events.smith.internal`, smithd.
- smithd: `agent stopped at a usage limit sandbox=<id> profile=personal resets=2026-10-28T21:00:00Z`. `smith usage`: `! smith-test-2 stopped at a usage limit of personal; it resets Wed 22:00 (in 5d 16h)`. `smith inspect smith-test-2`: `usage limit: stopped at a usage limit (rate_limit), resets Wed 22:00`. No window was full, so the reset is from the fullest one (week · Fable, 41%), as D5 says.
- After a real operator prompt in `smith-test-2` the marker in `smith usage` disappears. Repeated for `inspect`: after `StopFailure` the `usage limit` row exists, and after `Stop` from the same script it is gone from both `inspect` and `smith usage`.

### ACC11: history through OTel

- The agent environment in `smith-test-2`: `CLAUDE_CODE_ENABLE_TELEMETRY=1`, `OTEL_METRICS_EXPORTER=otlp`, `OTEL_EXPORTER_OTLP_PROTOCOL=http/json`, `OTEL_EXPORTER_OTLP_METRICS_PROTOCOL=http/json`, `OTEL_EXPORTER_OTLP_ENDPOINT=http://otel.smith.internal:4318`, `OTEL_RESOURCE_ATTRIBUTES=smith.sandbox=<sandbox id>`.
- After one prompt `smith usage --history --since 1h --by sandbox`: `smith-test-2` with INPUT 2, OUTPUT 900, CACHE READ 27.3k, CACHE WRITE 9795. Claude Code's real exporter reached the receiver from the sandbox through `smith-egress`, which the integration test (metrics from the host) did not cover.
- `ACTIVE` showed `0s`: the column rounded to the minute, and the turn lasted a few seconds. After a few more prompts `smith --json usage --history` gives `active_seconds: 79.41`; the column now shows seconds below an hour.

## 2026-10-22 Step 2: refresh in smithd and delivery into the sandbox

### Setup

- **Build:** step 2 of the plan, installed with `bin/smith install`; the registry moves to schema 21.
- **Sandbox:** `smith-test-1` in the project `smith-test` (without a repository), created with `smith up --project smith-test --agent claude --auth-profile personal` after `smith project auth allow smith-test personal`; the project's default profile stays the setup-token profile.

### ACC03: agent with a full profile

- Claude Code in the sandbox shows "Claude Team" in the header, and `/model` offers the full model list.
- `~/.smith/claude/.credentials.json`: `-rw------- dev dev`, 361 bytes, without `refreshToken`.
- The environment of the `claude` process (after `smith stop` then `smith start`, when smithd wrote the current token again): `CLAUDE_CONFIG_DIR=/home/dev/.smith/claude`, without `CLAUDE_CODE_OAUTH_TOKEN`.

### ACC06: revocation on removal

- `smith auth remove second` (the profile from ACC02, without grants): "removed profile second and its stored credential" and "revoked the claude.ai login at Anthropic". Smith gives that message only when Anthropic answers 2xx to `POST https://platform.claude.com/v1/oauth/token/revoke` with the profile's refresh token; a failure would be reported, and the profile removed anyway.
- Egress audit under `00000000-0000-4000-8000-000000000003`: one CONNECT to `platform.claude.com:443` (`allow`, `public`), no other hosts. Starting `smith-test-1` before that did not call Anthropic, because the token was not yet close to expiry.

### ACC04: refresh and delivery without a restart

- It waited for the overnight refresh; smithd did not run that night, so ACC04 was checked on the morning of 2026-10-23 (see above).

## 2026-10-22 Step 1: login on the client and taking over the host login

### Setup

- **Build:** step 1 of the plan (branch `feat/adr-0026-subscription-login`), installed with `bin/smith install`. All 12 root steps passed, `smith doctor` gives 29 pass, 2 warn (unpinned `smith-helpers`, the nftables rule is not readable without root), 0 fail.
- **Claude Code on the host:** 2.1.308.
- **Migration 0020:** after the install the two existing subscription profiles have `CREDENTIAL setup-token`, and their grants are untouched. The git-forge profile has no credential shape.

### ACC01: login through `smith auth add`

- `smith auth add personal --email alice@personal.example` started `claude auth login --claudeai` with the address as `login_hint`; the login finished in the browser.
- Profile `personal`: `credential: login`, identity `verified` (source `anthropic-profile`), with the account, the organization and the plan. The access token is valid for 8 h, the login ends after 28 days.
- `smith auth check personal`: all six checks `PASS`, including `login` and `expiry`.
- Egress audit under `00000000-0000-4000-8000-000000000003`: one CONNECT to `api.anthropic.com:443` (`allow`), closed after 90 s of idle on the client's connection. No other hosts.
- The operator's `~/.claude` was not touched: their login (same account, a different chain) later shows up as an offered login in `--from-host`.

### ACC02: taking over the host login

- A temporary login of a second account: `CLAUDE_CONFIG_DIR=$SPIKE claude auth login --claudeai --email alice@other.example`, where `$SPIKE` is a directory from `mktemp -d`.
- `CLAUDE_CONFIG_DIR=$SPIKE smith auth add second --from-host` offered two logins, alice@other.example in `$SPIKE` and alice@personal.example in `~/.claude`. The first was selected and confirmed.
- Profile `second`: `verified`; the access token is new.
- Egress audit: first `api.anthropic.com` (profile check), 0.3 s later `platform.claude.com` (`public`, refresh). The order confirms the fix from the review: the refresh is the last call, after the checks that can still reject the request.
- `CLAUDE_CONFIG_DIR=$SPIKE claude -p "reply ok"` gives "Failed to authenticate: OAuth session expired and could not be refreshed": the host copy is no longer valid, the chain moved to Smith (same as spike S8).

### Along the way

- `smith auth list` wrote `(none)` in the `CREDENTIAL` column and `-` in the `GATEWAY` column for the git-forge profile; it now writes `-` in both.
- The login in `~/.claude` and the `personal` profile are the same account. Had that entry been selected in `--from-host`, the duplicate check would have rejected it before the refresh, so the host login would have stayed untouched (unit test `TestFromHostRefreshesSoTheChainMovesToSmith`).
