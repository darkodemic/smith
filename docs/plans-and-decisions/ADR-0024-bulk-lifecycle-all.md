# ADR-0024: `--all` on the lifecycle commands

Status: ADOPTED and implemented (11 October 2026; the operator picked the options from section 2 in the main session, and the main session added `agent stop` to the group that asks for confirmation; D1 to D10 implemented, section 7) | Date: 11 October 2026 | Related: ADR-0022 (`smith prune`, whose machinery this decision shares), ADR-0018 (D6 `destroy` always asks for a name, amended in §9), ADR-0019 (D4 work protection, comparison before stopping), ADR-0020 (output layout)

## 1. Context

After ADR-0022 the operator has one command that removes all sandboxes (`smith prune --all --apply`), but for every other operation over the whole host they still type one command per sandbox: after a reboot `smith resume` for each, before leaving `smith stop` for each, after a new image `smith upgrade NAME --apply` for each.

Facts (verified on 11 October 2026 in the code, `internal/sandbox/service.go` and `upgrade.go`):

- `sandbox.start` accepts runtime `STOPPED` or `FAILED`; it rejects `RUNNING`, `STARTING`, `PAUSED`, `ARCHIVED`, `NEW` and the transition states (conflict).
- `sandbox.resume`: `RUNNING` returns unchanged, `PAUSED` unfreezes, everything else goes through the same path as start (accepts `STOPPED` and `FAILED`).
- `sandbox.pause` accepts only `RUNNING` (and a backend that can pause); `sandbox.unpause` only `PAUSED`.
- `sandbox.stop` leaves `STOPPED` unchanged; for other states it stops the runtime (paused is unfrozen first). `smith prune` stops exactly what `destroy` refuses (`needsStop`: everything except `STOPPED`, `FAILED`, `ARCHIVED`, `NEW`).
- `agent.stop` and `agent.resume` require runtime `RUNNING`. `agent.stop` stops an agent in state `RUNNING`, `STARTING` or `STOPPING`, and does nothing for the others; `agent.resume` starts an agent from `STOPPED`, `NONE` or `FAILED`, and rejects `RUNNING`, `STARTING` and `STOPPING`.
- `sandbox.upgrade` without `apply` is a preflight without changes; the preflight fails for a runtime that is not `RUNNING` or `STOPPED`. With `apply` the daemon checks the preflight again under the lock, stops, makes a backup, re-pins, starts, runs a smoke check, and a failed start goes back to the old pin (`rolled_back`). When the target already has the sandbox's digest, the upgrade is only a restart (`changed: false`, warning).
- The daemon rejects an idempotency key repeated on another sandbox; `client.scoped(ID)` from ADR-0022 gives a key per sandbox.

## 2. Decision

The operator's decisions from the main session (11 October 2026):

1. `--all` goes on `smith start`, `stop`, `resume`, `pause`, `unpause`, `upgrade`, `agent stop`, `agent resume` and `destroy`.
2. `--all` always means every sandbox on the host, like `prune --all`, also in a folder bound to a project. The header says `every sandbox on <host>`. `--all` and the positional `NAME|N` exclude each other (invalid input).
3. Only the commands that interrupt running agents or delete ask for confirmation: `stop --all`, `pause --all`, `upgrade --all --apply`, `agent stop --all` and `destroy --all`. The main session added `agent stop --all` to this group because it also interrupts agents in the middle of their work. On a terminal: the list of sandboxes, then `[y/N]` with "no" as the default; `--yes` skips the question; without a terminal or in `--json` mode the command refuses without `--yes` (precondition). `start --all`, `resume --all`, `unpause --all` and `agent resume --all` ask nothing: they list the sandboxes and act. `--yes` is added to the commands that lack it, and is valid only with `--all` (invalid input otherwise), except for `destroy`, which already has `--yes`.

### D1. A flag on existing commands, not a new command

`--all` is a flag on nine existing commands. There are no new command nodes (the cheatsheet stays at 107). Without `--all` every command works exactly as before.

### D2. `--all` is the whole host, always

- `--all` does not read the project context (these commands have no `--project`, and `SMITH_PROJECT` and the folder binding are ignored), so it does not write a project in the header either: `smith stop · every sandbox on this host` (with `--remote` `every sandbox on workstation NAME`).
- `--all` with `NAME|N` is invalid input (exit 2): `--all and a sandbox name exclude each other`, before any connection to the daemon.

### D3. Skip rules, derived from the daemon

Every command lists all sandboxes (`sandbox.list`) and skips those for which the daemon would reject the single operation or would do nothing. A skip is not a failure: the sandbox stays untouched, its row in the list says why, and the exit code stays 0.

| Command | Takes | Skips, with the reason in the `NOTE` column |
| --- | --- | --- |
| `start --all` | runtime `STOPPED` or `FAILED` | `RUNNING`, `STARTING`: `already running`; `PAUSED`: `paused`; `ARCHIVED`: `archived`; `NEW`: `not provisioned`; other transition states: `in transition` |
| `stop --all` | live runtime: everything except `STOPPED`, `FAILED`, `ARCHIVED`, `NEW` (`needsStop` from prune) | `STOPPED`: `already stopped`; `FAILED`, `ARCHIVED`, `NEW`: `not running` |
| `resume --all` | `STOPPED`, `FAILED` (start) and `PAUSED` (unpause) | `RUNNING`: `already running`; the rest as for start |
| `pause --all` | `RUNNING` | `PAUSED`: `already paused`; the rest: `not running` |
| `unpause --all` | `PAUSED` | the rest: `not paused` |
| `agent stop --all` | runtime `RUNNING` and agent `RUNNING`, `STARTING` or `STOPPING` | runtime not `RUNNING`: `not running`; agent in another state: `agent not running` |
| `agent resume --all` | runtime `RUNNING` and agent `STOPPED`, `NONE` or `FAILED` | runtime not `RUNNING`: `not running`; agent `STOPPING`: `agent stopping`; agent `RUNNING` or `STARTING`: `agent already running` |
| `upgrade --all` | runtime `RUNNING` or `STOPPED`, after the preflight only if the target is not already the sandbox's digest | `PAUSED`: `paused`; other states as for start; after the preflight: `already on <ref> (<digest>)` |
| `destroy --all` | every sandbox, like `prune --all --apply` | nothing; protection on purge is a failure, as in ADR-0022 D6 |

Differences from the first proposal, with the reason:

- `start --all` does not take `NEW`: the daemon rejects it ("wait for the transition to finish or run reconcile"); a sandbox after `create` is already `STOPPED`.
- `resume --all` also takes `PAUSED`, because the single `resume` unfreezes it; with `--all` it means "bring back everything that is not running".
- `stop --all` does not take `FAILED`: the same rule as `prune` (`needsStop`). Reconcile (and the daemon start) records a runtime the backend sees as live as `RUNNING`, so `FAILED` after reconcile means nothing is running; a single `FAILED` sandbox is still stopped by `smith stop NAME`.
- `upgrade --all` does not take a sandbox that already runs on the target digest: a single upgrade would only restart it and interrupt its agent, which is not what a bulk upgrade asks for.

### D4. Confirmation

```mermaid
flowchart TD
    list["sandbox.list and the rules from D3"] --> plan["upgrade: preflight per sandbox"]
    plan --> table["table NAME PROJECT RUNTIME AGENT ACTION NOTE"]
    table --> pending{"anything to do?"}
    pending -- no --> nothing["nothing to do, exit 0"]
    pending -- yes --> dry{"upgrade without --apply?"}
    dry -- yes --> preflight["preflight only, Next with --apply"]
    dry -- no --> asks{"command asks for confirmation?"}
    asks -- no --> act["sandbox by sandbox, same path as the single command"]
    asks -- yes --> yes{"--yes?"}
    yes -- yes --> act
    yes -- no --> tty{"terminal and not --json?"}
    tty -- no --> refuse["refuses, precondition, exit 8"]
    tty -- yes --> question["question y/N, default no"]
    question -- no --> refuse
    question -- yes --> act
    act --> summary["outcome line per sandbox, summary, exit code of the first failure"]
```

- Questions: `Stop N sandboxes? Their agents are interrupted; data and identities stay`, `Pause N sandboxes? Their agents, SSH and every pane freeze until unpause`, `Stop the agents of N sandboxes? SSH, Herdr and other processes keep running`, `Upgrade N sandboxes, one at a time? A running one is stopped, backed up and started again on the new image` (with `--no-backup` the question says so). `destroy --all` asks like `prune --apply`: `[y/N]` for runtimes, a typed `all` with `--purge`.
- The number in the question counts only the sandboxes the command takes. When there are none, there is no question, and the command does not ask for `--yes` even without a terminal.
- Refusal without a terminal: `smith stop --all asks before it stops anything and there is no terminal to ask on`, hint `review smith list --all first and pass --yes` (for upgrade `smith upgrade --all ...` as the review, for destroy `smith prune --all ...`). In `--json` mode: `smith stop --all needs --yes in JSON mode`.
- Only the commands that ask have `--yes` (`stop`, `pause`, `upgrade`, `agent stop`, `destroy`); without `--all` it is invalid input, except for `destroy`, where it still skips the purge confirmation of a single sandbox. `start`, `resume`, `unpause` and `agent resume` have no `--yes`, because they have nothing to skip.

### D5. The same path as the single command

- Every sandbox goes through the same code as the single command: `runLifecycle` (stop, start, resume, pause, unpause, agent stop, agent resume) shares the step, the call and the text with the single command; only the end of the step differs (the single command ends with an error, `--all` reports it and moves on).
- `stop --all` keeps `checkBeforeStop`: a sandbox that `smith up` made from a bound folder is compared with the local checkouts before stopping (ADR-0019), as with `smith stop`.
- Every sandbox gets its own client with the key `client.scoped(ID)` (ADR-0022 D7).
- Sandboxes go one at a time, in the order from `sandbox.list`.

### D6. `destroy --all` is `prune --all --apply`

- `destroy --all [--purge] [--yes] [--discard-unfetched]` calls the same code as `prune --all --apply` with the same flags: a live runtime goes through `stop` first (with the comparison), the protection from ADR-0019 D4 per sandbox, the confirmation from ADR-0022 D5, the same report (`kind: prune`) and the same exit code. Only the command lines in the output differ (header `smith destroy`, `Next` `smith destroy --all --purge`, refusal `smith destroy --all needs --yes`).
- `--discard-unfetched` without `--purge` is invalid input here too, as with `prune`.
- ADR-0018 D6 says `destroy` always asks for a name and never guesses it. `--all` is not a guess but an explicit choice of the whole host (addendum to ADR-0018 §9); ADR-0022 §5 rejected `destroy --all` for the same reason, which this decision changes (note in ADR-0022 §8).

### D7. `upgrade --all`

- Without `--apply`: a preflight (`sandbox.upgrade` without `apply`) for every sandbox D3 takes, one table, no question and no changes. `NOTE` is `FROM -> TO` for a sandbox ready for the upgrade, `preflight failed: <checks>` for a sandbox whose preflight fails, and `already on ...` for a skipped one. When none is ready, there is no `Next` with `--apply`, but a note that `smith upgrade NAME` shows the checks.
- With `--apply`: confirmation (D4), then upgrade one at a time, each with its own backup and rollback, like a single upgrade. A failure of one does not stop the others.
- A sandbox returned to the old pin has the outcome `rolled_back` (in text `✗ rolled back NAME to its previous image: ...`, in the summary `NAME (rolled back)`), category `backend_failure`. A smoke check that fails on the new image is `failed`, also `backend_failure`.
- A sandbox whose preflight fails is sent to the daemon even with `--apply`, and the daemon rejects it before any change (`the upgrade preflight failed: image`, `precondition_failed`); so the outcome is the one the single command gives.
- `--image`, `--no-agent` and `--no-backup` apply to every sandbox.

### D8. Flags that do not go with `--all`

| Command | Flag | Why, and the hint in the error |
| --- | --- | --- |
| `start` | `--task`, `--task-file` | A task is for one sandbox: `smith start NAME --task ...`, and `start --all` then skips it as already running |
| `start` | `--auth-profile` | An auth profile is granted per project: without it every sandbox uses its own, or `smith start NAME --auth-profile ALIAS` |
| `agent resume` | `--auth-profile` | Same as for `start` |
| `agent resume` | `--new-conversation` | Leaving a conversation is a choice for one sandbox: `smith agent resume NAME --new-conversation` |

All of them are invalid input (exit 2) before any connection to the daemon. Still allowed: `start --no-agent`, `upgrade --image`, `--no-agent`, `--no-backup`, `--apply`, and `destroy --purge`, `--discard-unfetched`.

### D9. Outcome, summary, exit code and `--json`

- Every sandbox gets its own outcome line (`✓ stopped app-1`, `✗ could not start app-2: reason` with a `fix` line), at the end a summary (`✓ stopped 3 sandboxes, 1 skipped`) and a `Next` block.
- A failure of one does not stop the others. The exit code is the category of the first failure; the error at the end lists what did not succeed: `1 of 3 sandboxes failed: app-2`. Running the same command again continues, because what was done is now skipped.
- `--json` gives one report (`kind: bulk`, `command`, `scope: all`, `applied`, `sandboxes`), with `outcome` (`done`, `skipped`, `failed`, `rolled_back`), `skip`, `error` and `result` per sandbox; `result` is what the single command returns (`SandboxInfo`, or the upgrade report). The exit code is the same as in text, without a second JSON wrapper for the error. `destroy --all` gives the `prune` report.
- Here `skipped` is not a failure (the operation does not apply to the sandbox), unlike in `prune`, where `skipped` is a sandbox that the purge protection kept and that raises the exit code.

### D10. Client only; the daemon does not change

All commands compose existing methods (`sandbox.list`, `sandbox.start`, `sandbox.stop`, `sandbox.resume`, `sandbox.pause`, `sandbox.unpause`, `agent.stop`, `agent.resume`, `sandbox.upgrade`, and for `destroy --all` also `sandbox.inspect`, `sandbox.purge_plan`, `sandbox.destroy`). Nothing required a daemon change: every single call already has a lock per sandbox and an operation journal, the skip rules read states that `sandbox.list` already returns, and `client.scoped` solves idempotency. A new `smith` therefore also works with an already installed `smithd`.

## 3. Examples

```text
$ smith stop --all
smith stop · every sandbox on this host

NAME     PROJECT  RUNTIME  AGENT    ACTION  NOTE
app-1    app      RUNNING  RUNNING  stop    -
app-2    app      STOPPED  NONE     skip    already stopped
loose    -        PAUSED   RUNNING  stop    -
other-1  other    RUNNING  NONE     stop    -

? Stop 3 sandboxes? Their agents are interrupted; data and identities stay [y/N] y
  ✓ stopped app-1
  ✓ stopped loose
  ✓ stopped other-1
  ✓ stopped 3 sandboxes, 1 skipped

Next
  smith resume --all    start them again, same conversations

$ smith upgrade --all --image smith-runtime:next --apply --yes
smith upgrade · every sandbox on this host

NAME    PROJECT  RUNTIME  AGENT    ACTION   NOTE
frozen  -        PAUSED   NONE     skip     paused
rest    -        STOPPED  NONE     upgrade  smith-runtime:test (sha256:test) -> smith-runtime:next (sha256:next)
run     -        RUNNING  RUNNING  upgrade  smith-runtime:test (sha256:test) -> smith-runtime:next (sha256:next)

  ✗ rolled back rest to its previous image: backend_failure: runtime could not be provisioned: ...
      backup: ~/.local/state/smith/backups/rest-20261011T013247Z.smith
      fix: the sandbox is on its previous image again; fix the new image, then run the upgrade again
  ✓ upgraded run to smith-runtime:next (sha256:next); the same conversation continues
      backup: ~/.local/state/smith/backups/run-20261011T013247Z.smith
  ✓ upgraded 1 of 2 sandboxes, 1 skipped

✗ error  1 of 2 sandboxes failed: rest (rolled back)
  fix    the lines above say why; once that is resolved, run the same command again: what is already done is skipped then
```

## 4. Consequences

Positive:

- One command for every operation over the whole host, with the same rules as the single command, because it runs the same code.
- Commands that interrupt agents or delete always show the list and ask, or require `--yes`; those that only restore a state do not get in the way with a question.
- No change to the daemon or the API.

Negative:

- Sandboxes are processed one at a time; `start --all` with many sandboxes takes as long as the sum of the single starts.
- The list is a snapshot from `sandbox.list`; the daemon rejects a sandbox that changed in the meantime, and that is a failure of that sandbox, not a skip.
- On a backend without pause, `pause --all` fails for every sandbox with the same reason.

Risks:

- `smith stop --all --yes` in a script interrupts every agent on the host, including those from other projects. Mitigated: `--all` is always explicit and the header says the whole host; without a terminal the command requires `--yes`.
- `smith upgrade --all --apply --yes` moves every sandbox to a new image. Mitigated: the preflight is visible without `--apply`, every sandbox has its own backup and rollback, and the runbook still says to do one sample first.

## 5. Alternatives considered

- **`--all` in a project context means only that project.** Rejected by the operator: `--all` must mean the same everywhere, like `prune --all` and `list --all`; a single project stays a job for `prune --project` and the single commands.
- **Confirmation for every command with `--all`.** Rejected by the operator: `start`, `resume`, `unpause` and `agent resume` only restore a state the operator already had; a question would be a nuisance without protection.
- **A new command (`smith all stop`, `smith bulk stop`).** Rejected: the operator already knows the single commands; a flag on them adds no new node and no new words.
- **`--yes` on all commands, including those that do not ask.** Rejected: a flag without effect only suggests that the command asks.
- **`upgrade --all` also restarts sandboxes that already run on the target image.** Rejected: it would interrupt agents without any image change.
- **A sandbox whose preflight fails is skipped.** Rejected: the operator asked for an upgrade, and the sandbox cannot get it; that is a failure with a hint (exit 8), not a skip.
- **Parallel processing.** Rejected for now: sequential is predictable, one line per sandbox is readable, and the backend works per sandbox.
- **A daemon method for bulk operations.** Rejected for the same reasons as in ADR-0022 §5: it would not be atomic, the comparison before stopping is on the client, and a new CLI would require a new `smithd`.

## 6. Out of scope

- `--all` on the other commands (`logs`, `inspect`, `export`, `agent switch`, `fetch`).
- Filters (`--project` with `--all`, by state, by age).
- Parallel processing.

## 7. Implementation

- `cmd/smith/bulk.go`: the shared machinery (list, skip rules, table, confirmation, step per sandbox, summary, report, exit code), the `--all` forms of `start` and `upgrade`, the `--all` description for the other commands. `cmd/smith/sandboxes.go`: `--all` and `--yes` on the commands, `runLifecycle` shared by the single command and `--all`, `destroy --all` through `runPrune`. `cmd/smith/prune.go`: confirmation, step, final error and JSON report now from `bulk.go` (no change in behavior), `destroyAll` changes only the command lines in the output.
- Tests in `cmd/smith/bulk_test.go` against an in-process daemon with a fake backend: `--all` with a name and the rejected flags (and `--yes` without `--all`) do not touch the backend; skip rules over all runtime and agent states; `stop --all` (no terminal, `--json`, answer no, empty answer, yes, nothing to stop); confirmation for `pause`, `agent stop` and `upgrade --apply` (no terminal, `--json`, no, `--yes`); `start`, `resume` and `unpause --all` run without a question; `agent stop` and `agent resume --all`; failure of one sandbox (exit 9, the others go on, running again finishes); `destroy --all` gives the same report as `prune --all --apply`, header and confirmation; `upgrade --all` (table, a target that does not resolve, rollback of one while continuing, running again skips the one already moved); `stop --all` in a bound folder compares the sandbox before stopping and also takes a sandbox from another project; output of the single commands unchanged.
- Evidence (11 October 2026): `go build ./...`, `go test -race -count=1 ./...` and `golangci-lint run ./...` (0 issues) clean. The commands were not run against a real `smithd` on the host.
- `docs/CLI_CHEATSHEET.md` (107 nodes, no new ones), `docs/runbooks/recovery-and-lifecycle.md`, `docs/runbooks/dev-quickstart.md`, addendum to ADR-0018 §9 and a note in ADR-0022 §8.
