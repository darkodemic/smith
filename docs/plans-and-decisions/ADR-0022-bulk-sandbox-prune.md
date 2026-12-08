# ADR-0022: Bulk sandbox cleanup (`smith prune`)

Status: ADOPTED and implemented (11 October 2026, operator: "They look like good proposals to me. We adopt them."; D1 to D8 implemented, section 7, including both deviations from the first proposal); the same day `destroy --all` was adopted as the same path as `prune --all --apply` (§8, ADR-0024) | Date: 11 October 2026 | Related: ADR-0018 (D1 project context, D6 `destroy` always requires a name, D7 `smith list` per project), ADR-0019 (D4 protection of work on purge), ADR-0020 (output design)

## 1. Context

The operator has no single command that removes all sandboxes on the host. `smith destroy NAME|N [--purge] [--yes] [--discard-unfetched]` works on exactly one named sandbox, and deliberately so: ADR-0018 D6 says that `destroy` deletes, so it requires an explicit choice and never guesses the name. `smith gc [--apply]` removes only resources that no live sandbox references (runtimes without a sandbox, volumes of removed sandboxes, port leases without an owner); it never lists the volumes of a live sandbox. After a day with several `smith up` in several projects, cleanup means `smith list`, then `smith stop` and `smith destroy` for each sandbox.

Facts (verified on 11 October 2026 in the code):

- `sandbox.destroy` rejects a sandbox whose runtime is not `STOPPED`, `FAILED`, `ARCHIVED` or `NEW` (`Service.Destroy`, conflict "stop it before destroying"), and rejects a runtime that the backend sees as live even though the registry says otherwise. The house rule is always `stop` then `destroy`.
- `smith stop` compares a sandbox that `smith up` created from a bound folder with the local checkouts before stopping (`checkBeforeStop`), and `destroy --purge` reads that comparison (`guardPurge`, ADR-0019 D4). The record is on the client, in `~/.local/state/smith/local-repos.json`, and the comparison goes over SSH to the sandbox.
- `destroy --purge` sends the sandbox ID from `sandbox.purge_plan` as confirmation (`DestroyParams.Confirm`).
- The CLI sends the idempotency key `<uuid per CLI invocation>:<method>`. For a repeated key the daemon returns the recorded outcome, and it rejects a key already used on another sandbox (`Service.run`, conflict "idempotency key was already used ... on another sandbox"). Two `sandbox.stop` or two `sandbox.destroy` in the same CLI invocation must therefore have different keys; a trial without that gives exactly that error on the second sandbox.
- `smith list` in a project context shows only the sandboxes of that project, and `--all` shows all (ADR-0018 D7).

## 2. Decision

### D1. A new command `smith prune`, and `destroy` stays named

Bulk removal gets its own command with a dry run as the default behavior, modeled on `smith gc`. `destroy` does not change: it still works on one named sandbox (addendum the same day: `destroy --all` is the same path as `prune --all --apply`, §8).

### D2. The scope is always explicit

| Invocation | Scope |
| --- | --- |
| `smith prune --project NAME` | sandboxes of that project |
| `smith prune` in a project context (`SMITH_PROJECT` or folder binding) | sandboxes of that project; the header says which project and from where |
| `smith prune --all` | all sandboxes on the host (with `--remote` on that workstation), including those without a project |
| `smith prune` without a context and without a flag | refuses (invalid input, exit 2) with instructions: `--project NAME` or `--all` |

- `--all` and `--project` exclude each other. A sandbox without a project is covered only by `--all`.
- The context narrows the default scope the same way as for `smith list`, but without a context the command does not fall back to the whole host: the whole host is requested only with an explicit `--all`, and the header says so (`smith prune · every sandbox on this host`).

### D3. Without `--apply` the command only lists

- A table `NAME PROJECT RUNTIME ACTION NOTE` on stdout. The action is `remove runtime` or `purge`, with `stop, ` in front for a live runtime, or `skip` when the purge protection refuses; the note says the protection state.
- A dry run stops and removes nothing. For a stopped sandbox from a local folder the protection is already checked in the list (local record and `sandbox.inspect`); for a live one the list says that the comparison runs right before stopping, because it needs SSH to the sandbox.
- `--json` gives the same plan (`kind: prune`, `applied: false`).

### D4. `--apply`: each sandbox goes the same path as `smith stop` then `smith destroy`

```mermaid
flowchart TD
    start["sandbox from the plan"] --> live{"runtime live?"}
    live -- yes --> compare["comparison with local checkouts<br/>(only a sandbox from a bound folder)"]
    compare --> guardLive{"--purge and protection refuses?"}
    guardLive -- yes --> skip["skipped, stays as it was"]
    guardLive -- no --> stop["sandbox.stop"]
    live -- no --> purge{"--purge?"}
    stop --> purge
    purge -- no --> destroy["sandbox.destroy"]
    purge -- yes --> plan["sandbox.purge_plan<br/>ID must be the listed one"]
    plan --> guardStopped{"protection refuses?"}
    guardStopped -- yes --> skip
    guardStopped -- no --> destroyPurge["sandbox.destroy --purge<br/>then delete the local record"]
```

- A live runtime is any state except `STOPPED`, `FAILED`, `ARCHIVED` and `NEW`; it is stopped through `sandbox.stop`, with the same check before stopping as `smith stop`.
- With `--purge` the protection from ADR-0019 D4 is checked right before the first change: for a live sandbox after the comparison and before stopping, so a sandbox the protection refuses stays live and untouched; for a stopped one before deletion. The protection is checked once per sandbox.
- `--discard-unfetched` turns off the protection as for `destroy` and makes sense only with `--purge` (without it the command refuses, invalid input).
- The confirmation for `sandbox.destroy` is the ID from `sandbox.purge_plan`. If it differs from the ID in the list (the name was reused in the meantime), that sandbox fails with a conflict, and the others go on.
- After a purge the CLI deletes the local record of the sandbox, like `destroy --purge`.

### D5. Confirmation before a change

- On a terminal, before any change and with the list above: without `--purge` the prompt `Stop and remove the runtimes of N sandboxes? Their data, grants and identities stay [y/N]`, default no; with `--purge` a note on what is permanently deleted, and the typed project name is required, or `all` with `--all` (as `destroy --purge` requires the sandbox name).
- Without a terminal, and in `--json` mode, `--apply` refuses (precondition, exit 8) unless `--yes` is given.
- When every sandbox is refused by the protection, there is nothing to confirm and the prompt is skipped.

### D6. The failure of one sandbox does not stop the others

- Each sandbox gets its own outcome lines: `✓ stopped`, `✓ removed the runtime of` or `✓ deleted`, `! skipped NAME, nothing was changed: ...` with the protection instructions, or `✗ could not ...: reason` with a `fix` line. At the end a summary line and a `Next` block (`smith gc`, and without `--purge` also the same command with `--purge`).
- The exit code is the category of the first sandbox that was skipped or failed (a protection refusal is `precondition_failed`, 8; a backend error `backend_failure`, 9). The error at the end lists what was not removed, for example `1 of 3 sandboxes not pruned: app-2 (skipped)`.
- In `--json` mode the report with `outcome`, `error` and `result` per sandbox goes to stdout, and the exit code is the same, without a second JSON wrapper for the error.
- Running the same command again is safe: what was removed by purge is no longer listed, and a sandbox without a runtime just says there is nothing to remove.

### D7. Client only; the daemon and the control API do not change

`smith prune` composes existing methods (`sandbox.list`, `sandbox.inspect`, `sandbox.stop`, `sandbox.purge_plan`, `sandbox.destroy`) over one connection. The client gets `client.scoped(ID)`: the idempotency key of every call for that sandbox also carries its ID, so the daemon does not return the first sandbox's outcome to the second and does not reject the second. A new daemon method is not needed: the purge protection and the comparison before stopping live on the client anyway (local record and SSH to the sandbox), and each individual call already has per-sandbox locking and the operation journal. So the new CLI also works with an already installed `smithd`.

### D8. `smith gc` stays separate

`prune` does not delete the resources that `smith gc` lists. After `--apply` it only suggests `smith gc` in the `Next` block; the operator decides whether to run `smith gc --apply`.

## 3. Examples

```text
$ smith prune
smith prune · project app (binding ~/Projects/app)

NAME   PROJECT  RUNTIME  ACTION                NOTE
app-1  app      RUNNING  stop, remove runtime  -
app-2  app      STOPPED  remove runtime        -

  · dry run: nothing was stopped or removed

Next
  smith prune --apply    stop and remove the runtimes listed above; their data stays

$ smith prune --all --purge --apply --yes
smith prune · every sandbox on this host

NAME     PROJECT  RUNTIME  ACTION       NOTE
app-1    app      RUNNING  stop, purge  -
app-2    app      STOPPED  skip         purge refused: app-2 holds work that is not local yet: app: main
loose    -        RUNNING  stop, purge  -

  ✓ stopped app-1
  ✓ deleted app-1
  ! skipped app-2, nothing was changed: app-2 holds work that is not local yet: app: main
      run `smith fetch app-2` (it starts the sandbox without its agent when it is stopped), then purge again, ...
  ✓ stopped loose
  ✓ deleted loose
  ✓ deleted 2 of 3 sandboxes

Next
  smith gc    list leftover resources that no sandbox references

✗ error  1 of 3 sandboxes not pruned: app-2 (skipped)
  fix    the lines above say why; once that is resolved, run the same command again: what is already gone is not listed again
```

## 4. Consequences

Positive:

- One command to clean up a project or the whole host, with a dry run as the default and a scope that is always visible in the header.
- The rule "always stop then destroy" and the protection of work from ADR-0019 also apply to bulk cleanup, with the same code as the single commands.
- No change to the daemon and the API; no version mismatch between `smith` and `smithd`.

Negative:

- Sandboxes are processed one by one; for many sandboxes this takes as long as the sum of the individual `stop` and `destroy`.
- An interruption in the middle of the command leaves part of the sandboxes removed; running the same command again continues with the rest.

Risks:

- `smith prune --all --purge --apply --yes` in a script deletes all sandboxes on the host. Mitigated: the whole host needs an explicit `--all`, `--apply` without a terminal needs `--yes`, and the protection of work from local folders applies even then (except with `--discard-unfetched`).

## 5. Alternatives considered

- **`destroy --all` or `destroy` without a name in a context.** Rejected: contrary to ADR-0018 D6, under which `destroy` always requires a name because it deletes.
- **A new daemon method `sandbox.prune`.** Rejected: even in the daemon the cleanup of several sandboxes would not be atomic (the backend works per sandbox), the purge protection and the comparison before stopping are on the client, and the CLI would require a new `smithd`.
- **The whole host by default without a context.** Rejected: a command run from the wrong folder must not silently cover all projects.
- **Stop first, then protection.** Rejected: a sandbox the protection refuses would stay stopped, not deleted, which is a change the operator did not ask for; the protection is therefore checked before stopping.
- **Automatic `smith gc --apply` after the cleanup.** Rejected: `gc` removes resources outside the command's scope; it stays a suggestion in the `Next` block.
- **Stop at the first error.** Rejected: one broken sandbox should not hold up the others; the per-sandbox outcome and a non-zero exit code are enough for scripts.

## 6. Out of scope

- Filters by state or age (`--stopped`, `--older-than`).
- Parallel removal.
- Automatic `smith fetch` before purge (ADR-0019 D4 deliberately does not do it for a single sandbox either).

## 7. Implementation

- `cmd/smith/prune.go`: command, plan, confirmation, per-sandbox processing, report; `cmd/smith/client.go`: `client.scoped`; `cmd/smith/sandboxes.go`: command registration.
- Tests in `cmd/smith/prune_test.go` over an in-process daemon with a fake backend: scope rules (no scope refuses, `--project`, context from the binding, `--all`, mutually exclusive flags), a dry run does not call `Stop` or `DestroyRuntime`, `--apply` stops a live sandbox before removal, the protection skips one sandbox and the others go on (exit 8, `--discard-unfetched` passes), a backend error on one gives exit 9 while the others are removed, confirmation (without a terminal, `--json`, answer no and yes, typed project name and `all`), and a live sandbox from a bound folder that the protection refuses after the comparison stays live.
- Evidence (11 October 2026): `go build ./...`, `go test -race -count=1 ./...` and `golangci-lint run ./...` (0 issues) clean. The command was not run against a real `smithd` on the host.
- `docs/CLI_CHEATSHEET.md` (107 nodes), `docs/runbooks/recovery-and-lifecycle.md` and `docs/runbooks/dev-quickstart.md` updated.

## 8. Note: `destroy --all` (11 October 2026)

Section 5 rejected `destroy --all` because it would be contrary to ADR-0018 D6. The same day the operator chose `--all` for the lifecycle commands, `destroy` included (ADR-0024). `destroy --all` does not introduce a different behavior: it calls the same code as `prune --all --apply` with the same flags and gives the same report, and ADR-0018 §9 records that `--all` is an explicit choice, not a guess. `prune` stays the command for one project and for a list without changes. The confirmation, the per-sandbox step, the error at the end and the JSON report of `prune` are now shared with the other `--all` commands (`cmd/smith/bulk.go`), without a change in behavior.
