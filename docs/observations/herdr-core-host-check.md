# herdr-core check on the reference host (ADR-0038 slice S4)

Date: 22 November 2026 | Applies to ADR-0038 (`docs/plans-and-decisions/ADR-0038-herdr-core-terminal-provider.md`), slice S4, and to the open points O1, O3 and O4 of `docs/observations/herdr-core-spike.md` | Host the reference host, `smith` and `smithd` installed by the operator from the branch `feat/herdr-core-provider`

Status: S4 is checked. The operator's look at the Herdr app on 23 November 2026 found the agent missing there (section 6), which ADR-0038 D10 answers; the fix was installed and checked on the host the same day (section 7). The operator's `hc machine update` from a 0.1.22 client was checked the same evening (section 8): the supervisor records the image's core as exited and Smith refuses the next agent start, as ADR-0038 D7 says, and the app showed nothing about a sandbox at an older herdr-core (section 9). Two defects were found and fixed: one in the herdr-core adapter (section 4), and one in the tracking of a Codex conversation that does not depend on the terminal provider (ticket T-0034); both fixes were checked on the host the same day (section 5).

## 1. Starting state

| What | State |
| --- | --- |
| Container image | `smith-runtime:ubuntu-26.04-v1`, a full build with herdr-core 0.1.21, then refreshed: Claude Code 2.1.323, Codex 0.171.0, Herdr 0.9.5, herdr-core 0.1.21 |
| Guest image | `smith-runtime-vm:ubuntu-26.04-v1`, built from this branch, with the links for `herdr-core` and `hc` |
| VM tools generation | Claude Code 2.1.323, Codex 0.171.0, Herdr 0.9.5, herdr-core 0.1.21 |
| Operator's client | `hc` 0.1.21 with the Herdr app, default session with terminals of the operator's own; one machine the operator had added by hand under a `smith-` alias during the spike |
| Configuration | `egress.mode: public`, machine sync on, `terminal.provider` at its default (Herdr TUI) |
| `smith doctor` | 42 pass, 3 warn, 0 fail; `herdr-core machines: on, hc 0.1.21` |

The images were built and imported by hand, because `smith install --only image` needs a terminal: `smith-imagebuild interactive` and `smith image import REF --from-docker ENDPOINT`, `smith-imagebuild vm` and `smith image import DIR --vm`, then `smith image refresh`.

The checks ran from an agent shell. A terminal was given to `smith attach` with `script`, and ctrl+\ was sent to it after eight seconds. The `hc` calls ran without the `HC_*` variables of the calling terminal, as a person's shell would run them. Three scratch sandboxes of a project without repositories were used, here called `hc-check` (container), `hc-check-al` (container, `--egress allowlist`) and `hc-check-vm` (`--profile vm`), each created with `--agent claude --terminal herdr-core --start` on a gateway auth profile.

## 2. Results

| # | Checked | Result |
| --- | --- | --- |
| 1 | `smith image refresh` through smith-egress, with herdr-core in the policy | Passed. herdr-core `current` at 0.1.21, Claude Code 2.1.308 to 2.1.323, Codex 0.164.0 to 0.171.0; the smoke test ran its herdr-core part (`herdr-core`, `hc`, the three help calls) on the new image. The proxy's audit log, read by the operator, has under the refresh identity `releases.herdr.dev` port 443 with `allow`, detail `public`, 3.2 MB received in 104 s, next to `downloads.claude.ai`, `api.github.com` and `herdr.dev`. The detail `public` is by design: the refresh has a proxy token of its own in public mode on port 443 and its hosts are fixed in its client, so the host's allowlist does not have to name `releases.herdr.dev` |
| 2 | Create and first start of a herdr-core container sandbox | Started in 2 s. `smith inspect`: `terminal: herdr-core`, `agent terminal: herdr-core 0.1.21 pane t1` |
| 3 | Machine sync at the first start | `added hc-check to hc`. `hc machine ls`: the machine `hc-check`, target `smith-hc-check`, state `connected`, version 0.1.21. The machine the operator had added by hand was reported as "a sandbox's machine that Smith did not add; left alone" and not touched |
| 4 | Status of Claude Code 2.1.323 (spike O3) | `hc ls` shows the terminal `hc-check/t1` named `primary`, agent `claude-code`, status `idle` after the start, `reported: true`. One prompt gave the events of section 3: `working`, a title set by Claude Code, `done`, turn 1. `hc send --wait` returned with reason `status`, status `done` |
| 5 | `smith attach` over SSH | Attached to the agent's terminal, the screen with the earlier exchange was drawn, ctrl+\ detached (`[detached from primary]`), exit 0 |
| 6 | `smith attach --native` | Attached through the local `hc` (`attaching ... natively with hc 0.1.21`), ctrl+\ detached (`[detached from hc-check/primary]`), exit 0. The same from inside a terminal of the operator's `hc` |
| 7 | `smith agent stop`, `smith agent resume` | After the stop the terminal is gone from `hc ls`. After the resume there is a new terminal `t2` with the name `primary`, the same conversation id, and the earlier exchange on the screen |
| 8 | `smith stop`, `smith start` | Stopped: the machine shows `unreachable` (`Connection refused`, and `Could not resolve hostname` once the alias left the managed ssh_config). Started: `connected` again within 5 s with no call from Smith, the same conversation, terminal `t3` |
| 9 | Allowlist mode (spike O1) | The sandbox starts and herdr-core works without any allowed host of its own: the terminal, `hc send`, `hc read`, `hc exec` and the status all work. From inside: `https://herdr.dev/` 200 (on the host's allowlist for Herdr TUI), `https://releases.herdr.dev/core/latest.json` refused, `https://example.com/` refused. So `hc update` cannot fetch a release in such a sandbox, which is what the image's pin wants. Claude Code itself could not reach its gateway, because the host's allowlist does not name that gateway (the host runs in `public` mode); the status stayed `working` while it retried. The proxy's audit log, read by the operator, agrees: in the sandbox's last 40 lines (with the terminal, `hc send`, `hc read` and `hc exec` in use) the only requests for a herdr host are the three probes of this row, within 50 ms of each other (`releases.herdr.dev` `deny` with `not_allowlisted`, `herdr.dev` `allow`, `example.com` `deny`). Everything else is Claude Code and Smith's own services: `github.com`, `raw.githubusercontent.com`, `api.anthropic.com`, the MCP gateway, the event and telemetry endpoints, and 18 refused requests for the gateway's host. herdr-core itself asked for nothing. The lines before those, the sandbox's first seconds, were not read |
| 10 | VM sandbox with herdr-core (spike O4) | Started in 15 s on the guest image and tools generation of section 1. In the guest: `/usr/local/bin/herdr-core -> /opt/smith-tools/herdr-core`, `/usr/local/bin/hc -> herdr-core`, `hc 0.1.21`, `systemd-detect-virt` says `kvm`. The machine is `connected`, Claude Code answered with status `done`, `smith attach --native` attached and detached. After `smith stop` and `smith start` (13 s): `connected`, the same conversation, terminal `t2` |
| 11 | `smith herdr sync` and `smith doctor` with three herdr-core sandboxes | `hc is in step: 3 sandbox machines`; `herdr-core machines: on, hc 0.1.21; 3 sandboxes are machines of the local hc` |
| 12 | Purge | `smith destroy NAME --purge --yes` of the stopped allowlist and VM sandboxes: `removed NAME from hc` for each, `hc machine ls` keeps only the remaining sandbox and the operator's own machine, the doctor row counts 1 |

Findings outside herdr-core, seen on the way and already known: the alias block of a stopped or purged sandbox stays in the managed ssh_config until the next render (here the VM sandbox's block was still there after its purge).

## 3. The status events of one prompt

`hc events --json` on the operator's device, for the terminal of the container sandbox, while `hc send` delivered one prompt:

```text
{"type":"status","terminal":"hc-check/t1","data":{"reported":true,"status":{"app":"claude-code","state":"working"}}}
{"type":"title","terminal":"hc-check/t1","data":{"title":"PONG reply test"}}
{"type":"status","terminal":"hc-check/t1","data":{"reported":true,"status":{"app":"claude-code","state":"done"}}}
{"type":"turn","terminal":"hc-check/t1","data":{"state":"done","turn":1}}
```

`hc get` on that terminal shows what herdr-core runs: the argv `smith-session-init agent launch --id primary`, the label `smith=primary`, and Claude Code as the foreground program with the conversation id Smith chose.

## 4. Codex in a herdr-core terminal (spike O3)

The operator granted the Codex login (a `codex-subscription` profile) to the project. A fourth scratch sandbox, `hc-check-codex`, was created with `--agent codex --terminal herdr-core --start`, and for comparison one with `--terminal herdr-tui`.

| # | Checked | Result |
| --- | --- | --- |
| 13 | Start | Codex 0.171.0 runs in the terminal `primary` (`permissions: YOLO mode`, no dialog). Smith reports `no codex conversation recorded since launch` and records the agent as `FAILED`. The sandbox on Herdr TUI fails the same way, so this is not a herdr-core matter: ticket T-0034 |
| 14 | Status of Codex 0.171.0 | `hc ls`: agent `codex`, status `idle` after the start. One prompt with a shell command gave `status working`, a stream of title events (a spinner and the prompt's first words, about ten a second), `status done` and a `turn` event. `hc send --wait` returned with status `done` |
| 15 | Where Codex runs its commands (`--no-daemon`) | Smith starts Codex without `--no-daemon` ("Run without the shared background server, even if it is already running"). The command of the prompt ran and wrote its file in `/workspace`. The process list had `codex` as a child of the terminal's holder and `codex-code-mode-host --listen grpc+stdio://` as a child of `codex`, and no Codex process outside the terminal. No shared server runs in a sandbox, so nothing executes outside herdr-core, and the flag is not needed as long as Smith starts one Codex per sandbox |
| 16 | `smith agent resume` after the failed start | Refused with `herdr-core ls is not valid JSON`. Cause: a row of `hc ls` names the status as a bare state (`"status":"done"`), `hc get` as an object (`{"app":"codex","state":"done"}`), and the adapter read both as the object. Every listing with a live terminal whose program reports a status failed: the launch while such a terminal has the agent's name, and the adoption of a running agent by a daemon that lost its handle. Fixed with this check: the adapter reads a row as its own type (`internal/terminal/herdrcore`, `TestListingReadsTerminalsThatReportAStatus`). Checked with the fix installed in row 21 |
| 17 | A program ended from outside | `hc kill` on the Claude Code terminal: the finished row has no status, `smith reconcile` records the agent as `STOPPED`, and `smith agent resume` starts it in a new terminal with the same conversation |

## 5. Codex after the fix of T-0034

The operator installed a build of `smith` and `smithd` that carries the adapter fix of row 16 and the deferred collection of T-0034, on 22 November 2026. Two scratch sandboxes were used, `hc-check-codex` and `hc-check-codex-task`, both `--agent codex --terminal herdr-core --egress public --start`, the second with `--task`.

| # | Checked | Result |
| --- | --- | --- |
| 18 | Start without a task | Started in 1 s, the agent `RUNNING`. `smith inspect`: `conversation: not recorded yet (the agent records it at its first turn)`. `~/.codex/sessions` does not exist |
| 19 | The first prompt | Sent with `hc send --wait` 30 s after the launch, answered, status `done`. Codex wrote `rollout-2026-11-22T19-28-15-<id>.jsonl`: the time in the name is the launch, not the prompt. `smith inspect` shows that ID, source `codex-rollout-filename` |
| 20 | `smith stop`, `smith start` | The stop keeps the ID. The start launches `codex ... resume <id>` in terminal `t2`, the earlier exchange is on the screen, and a second prompt ("what exactly did you reply to my previous message") gets the first reply back. Still one rollout file |
| 21 | `smith agent stop`, `smith agent resume` (row 16 with the fixed adapter) | Passes: terminal `t3`, the same conversation |
| 22 | A conversation stopped before its first prompt | `smith agent resume --new-conversation`: `RUNNING`, `not recorded yet`. `smith stop` with no prompt sent: no conversation, and the launch's mark is gone from the binding. `smith start`: `RUNNING` with a new conversation still to come, no error |
| 23 | Start with `--task` | Started in 1 s, `RUNNING`, `not recorded yet` right after the start; the fourth `smith inspect`, a few seconds later, shows the ID. The stop keeps it and the start launches `codex ... resume <id>` |

Seen on the way:

- The machine sync at the first start of `hc-check-codex` gave up (`hc machine add did not finish within 15s`); `smith herdr sync` right after it added the machine, and the second sandbox was added at its start without a warning. Both purges removed their machines.
- After a stop before the first prompt `smith inspect` prints an empty `conversation:` line, and the stop's hint still says "start it again, same conversation", where the next start opens a new one.

## 6. The view in the Herdr app

23 November 2026, `smith` and `smithd` `v0.1.0-308-g5b3d7ad` (for everything looked at here the code of `main` of 22 November 2026), the operator's `hc` and the sandboxes at herdr-core 0.1.21, the operator at the desktop with the Herdr app. Two scratch sandboxes with Claude Code on herdr-core in a project without repositories; the calls below ran through the operator's `hc` from a shell on the host.

| # | Checked | Result |
| --- | --- | --- |
| 24 | The sandbox in the app after `smith create ... --terminal herdr-core --start` | The operator: the machine appeared, and under it there was no terminal `primary` and no agent. "New space here" made a space `workspace` with a new shell. `hc ls` on the host showed the agent all along (`<machine>/t1`, name `primary`, agent `claude-code`, status `idle`), and `hc attach primary` from the app's shell reaches it |
| 25 | Why | `hc get` of the shell the app started has the labels `herdr.seen`, `herdr.space=sp<32 hex>`, `herdr.tab=tb<32 hex>` and `where: workspace / 1`, and `keep: true`; the agent's terminal had `smith=primary` only. The app's notes (`defaults/AGENTS.md` of `herdrdev/herdr-app`) say that a terminal with the space and tab labels shows up in the app, also one the app did not start, that one without them stays out of its screens, and that an id the app does not know becomes a new space or tab |
| 26 | The two labels set by hand on the agent's terminal (`hc label <machine>/t1 herdr.space=sp<new id> herdr.tab=tb<new id>`) | Within seconds the record had `where: workspace / 1` and `keep: true`: the app took the terminal into a new space under the sandbox's machine and turned keep on |
| 27 | A new run of the agent | After `smith agent stop` and `smith agent resume`, and after `smith stop` and `smith start`, the agent has a new terminal without the labels and is out of the app again. A terminal of the next run labelled with the same two ids got `where: workspace / 1` again. Twice out of four times the app had not taken a labelled terminal when the check moved on, after 16 and after 30 seconds; the reason is not known |
| 28 | Stops with keep on | `smith agent stop`: the terminal finished (`exit_code` 143) and the resume started a new one. `smith stop` and `smith start`: the same, no terminal came back by itself |
| 29 | An agent lost to a signal with keep on (`hc keep`, then `kill -9` of the agent inside the sandbox) | The terminal stayed `live` under the name `primary` with a new process, `/bin/bash`, and the record's `argv` was `["/bin/bash"]` where it had been the launch wrapper's. `smith agent stop` reported the agent stopped, and `smith agent resume` failed: `a live herdr-core terminal named primary (t5) already exists in the sandbox`. `hc kill` on that terminal finished it (`reason: killed`) and no shell came back |
| 30 | The same signal without keep | The terminal finished with `signal: 9`. `smith inspect` kept showing the agent as RUNNING until the agent was stopped through Smith; that is how Smith records an agent that ended on its own, not a herdr-core matter |

Rows 24 to 29 are the reason for ADR-0038 D10: Smith sets the two labels at every launch, with ids derived from the sandbox, and treats a terminal whose `argv` is no longer the launch wrapper's as one without an agent. The integration test `TestIntegrationHerdrCoreAgentInTheHerdrApp` repeats row 29 against the image's herdr-core and passes with the change.

## 7. The app with the labels set by Smith

23 November 2026, `smith` and `smithd` `v0.1.0-322-g07ee184-dirty`, a build of the change of D10 installed by the operator, on one of the scratch sandboxes of section 6.

| # | Checked | Result |
| --- | --- | --- |
| 31 | The agent in the app after `smith agent stop` and `smith agent resume` | The operator: the agent is under the sandbox's machine. `hc get`: the labels `smith=primary`, `herdr.space=sp<32 hex>`, `herdr.tab=tb<32 hex>` from the launch, and from the app `herdr.seen`, `where: workspace / 1` and `keep: true`; `argv` is the launch wrapper's and the foreground is Claude Code |
| 32 | The agent's status in the app | The operator: it changes with a prompt |
| 33 | `smith stop`, `smith start` | The operator: the agent is back in the same place |
| 34 | The agent of the kept terminal lost to a signal (`kill -9` inside the sandbox), then `smith agent resume` | With the shell in the terminal (`argv` `["/bin/bash"]`): the resume passed in 1 s, the shell's terminal was removed, the new one is named `primary` with `where: workspace / 1` and `keep: true`, and `smith inspect` shows the same conversation. This is row 29 with the fix |
| 35 | The moment before the shell | The record of a kept terminal that lost its agent, read every 0.2 s: `live` with `pid: null`, `signal: 9`, `reason: signaled` and the wrapper's `argv` from 0.2 s to 1.6 s after the signal, then `live` with the shell. A resume inside that moment still failed with the conflict of row 29, because the installed build told the shell by its `argv` only. `hc kill` in that moment finished the terminal (`reason: killed`) and no shell came. The adapter now reads that state as a terminal without an agent too; this last step is covered by the unit tests and by the second half of `TestIntegrationHerdrCoreAgentInTheHerdrApp`, and was not installed on the host |

## 8. The operator's `hc machine update`

23 November 2026, about 20:26 UTC, `smith` and `smithd` `v0.1.0-331-gdb2abd0`. The operator had updated the client to herdr-core 0.1.22 (`hc update`) and the Herdr app; the two scratch sandboxes of section 6 still ran the image's 0.1.21.

| # | Checked | Result |
| --- | --- | --- |
| 36 | A sandbox at 0.1.21 next to a client at 0.1.22, nothing asked for | `hc machine ls` shows the second scratch sandbox `connected` with `version: 0.1.21`. Inside it there is no `herdr-core` in `~/.local/bin`, and the supervisor's record of the core is `ready` with the time of the sandbox's start. Neither the client nor the app updated it |
| 37 | `hc machine update` of the first scratch sandbox, run by the operator | The client answers `now runs hc 0.1.22; its terminals kept running`. Inside the sandbox: a new `~/.local/bin/herdr-core` (0.1.22) and a core `~/.local/bin/herdr-core serve` whose parent is process 1. The image's `/usr/local/bin/herdr-core` is untouched (0.1.21), and `hc` on the `PATH` is still the image's. The agent's terminal stayed `live` with the same process id, the same labels and `keep`, under the holder the image's core had started |
| 38 | The supervisor's record after the update | `herdr-core`: `exited` (exit code 0) at the second of the update; `sshd` stays `ready` |
| 39 | `smith inspect` after the update | The agent is RUNNING, and the warning about `~/.local/bin/herdr-core` ahead of the image's on the `PATH` is printed. The line `agent terminal` still says `herdr-core 0.1.21` while the core that answers is 0.1.22: it is the version recorded when the agent was launched, so the warning is the only sign of the other core |
| 40 | `smith agent stop`, `smith agent resume` | The stop passes. The resume is refused: `the herdr-core server exited inside the sandbox: exit code 0`, with the remediation of `smith stop` and `smith start`; the agent is FAILED |
| 41 | `smith stop`, `smith start` | The start passes in 2 s with the same conversation. The core is the image's again (0.1.21, a child of `smith-session-init`, the supervisor's record `ready`) and `hc machine ls` shows `version: 0.1.21`. The build in the home stays: the client's connection runs it (`~/.local/bin/herdr-core connect`) against the 0.1.21 core, and `smith inspect` keeps the warning. The client did not update the sandbox again |

Rows 37 to 41 are what ADR-0038 D5 and D7 describe. Row 36 and the end of row 41 confirm the assumption of D8 for the client: a sandbox is updated by the operator's command only.

## 9. What the app shows about updates

The operator, 23 November 2026, with the app and the client updated and both scratch sandboxes at 0.1.21 (after row 41): the app announces an update of itself or of the desktop's herdr-core with a popup on the desktop. For a sandbox at an older herdr-core than the client the operator noticed nothing, neither a mark on the machine nor an offer to update it. This was a look at the app as it was, not a search through its views, so an offer shown somewhere else is not ruled out.

With this the open point O2 of the spike is answered as far as Smith depends on it: a sandbox is updated by the operator's `hc machine update` only (rows 36 and 41), and Smith reports and refuses that core (rows 38 to 40). Nothing is open in this record.
