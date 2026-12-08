# ADR-0033: Default remote on a device (`smith remote use`)

Status: ADOPTED (29 October 2026, four operator answers in section 6: `remote use`, reserved `local` plus `smith remote exit`, the binding does not select the remote, `current` in `remotes.yaml`); implemented the same day (D1 to D7, tests, cheatsheet, quickstart §11, CHANGELOG); the check on the reference host is pending | Date: 29 October 2026 | Related: ADR-0018 (project context: the same precedence model and the stderr announcement), ADR-0004 and ADR-0017 D1 (the `smith` client on a laptop), ADR-0030 (prompts, value completion, `smith` without arguments), ADR-0028 (Herdr machines are reconciled per device), handover 19 (remote CLI, A37, A38), `cmd/smith/app.go`, `cmd/smith/client.go`, `cmd/smith/remote.go`, `cmd/smith/context.go`, `cmd/smith/complete.go`, `internal/remote/remotes.go`, `internal/bindings`, `docs/runbooks/quickstart.md` §11

## 1. Context

On 29 October 2026 the operator asked what working from a Mac against smithd on the reference host would look like, and then asked for a way to select the remote once: "some use or activate mode where instead of passing --remote every time ... afterwards we just pass the alias of the registered remote. And then all smith commands work in the context of that remote".

### What exists today (`main`, 29 October 2026)

- `--remote NAME` is a global flag (`cmd/smith/app.go:169`). `connect()` in `cmd/smith/client.go` picks the local socket from `config.yaml` when the flag is empty, otherwise the SSH stdio transport to the `smith-operator` account on the registered host; in remote mode the host configuration is not read. The sandbox SSH aliases (`ssh`, `attach`, `code`, `forward`, `ssh-config`) use the same flag to pick the local or the gateway variant (`cmd/smith/sshclient.go`).
- The registry is `~/.config/smith/remotes.yaml` (`SMITH_REMOTES` changes it; `schema_version: 1`; per remote `gateway_host`, `gateway_port`, `operator_user`, `operator_identity`, `known_hosts_file`, `host_uuid` which the first `sync` pins). Commands: `remote add`, `list`, `sync`, `remove`. `remove` and `add` send nothing to the host. Reading uses `KnownFields(true)`, so an unknown field fails parsing.
- The flag is read in 20 places in `cmd/smith` (`a.remote`). Folder binding (ADR-0018) writes `remote` into `bindings.yaml` and applies only under the same `--remote`; the local repository record (`internal/localrepo/state.go`) also remembers the remote. `prune` names the host in its header (`hostLabel`: `workstation NAME` or `this host`). `doctor` with `--remote` checks the control channel from this device. `remote sync NAME` sets `a.remote` itself.
- Commands that reject or bypass `--remote`: `access key add` (A37: a remote operator must not register keys; the daemon rejects the method, the client says so in advance), `doctor --state/--lock` (files of this host), the `install --client` step skips key registration under `--remote` and prints the manual command.
- `--remote` has no TAB value completion: `registerCompletions` in `cmd/smith/complete.go` completes the flags `auth-profile`, `setup`, `project` and `sandbox`, and remote names only as positional arguments of `remote sync` and `remote remove`.
- Environment variables the client reads: `SMITH_PROJECT`, `SMITH_BINDINGS`, `SMITH_REMOTES`, `SMITH_CONFIG`, `SMITH_CLIENT_DIR`, `SMITH_LOCAL_REPOS`, `SMITH_AGENT_STATE_DIR`. There is none for the remote.

### Why the flag on a laptop is not a choice but an obligation

On a device without smithd (a Mac, or a laptop with a copied binary) every command without `--remote` fails with `smithd control socket not found`. There the flag does not choose between two hosts, it is a required prefix of every command, and the `Next` hints that commands print (`smith attach 2`, `smith fetch 1`) do not work without it. On the reference host itself the flag stays a rarely used choice.

A Mac as a client also depends on a darwin build of the client, which does not pass today (`GOOS=darwin go build ./cmd/smith`, 29 October 2026: `internal/control/peercred_linux.go` has no darwin counterpart even though the client uses only the protocol and `Dial`; `internal/agentsetup/collect/collect.go:453` reads `Stat_t.Ctim`, which is `Ctimespec` on darwin). That is separate work, without a ticket; this decision does not depend on it and also applies on a Linux laptop. Since 23 November 2026 the client builds for `darwin/arm64` and `darwin/amd64` (`task client-darwin`, a CI step keeps it so, ADR-0039 D2): the peer credentials, the file change time and the vsock sockets are split per system. What a Mac as a client still needs is in GitHub issue #40: which commands a darwin client offers and which it refuses, release binaries, a runbook and a real pass from a Mac.

### How the tools the operator already uses do it

Based on the known behavior of these tools (not checked again on 29 October 2026):

| Tool | Persistent choice | Per shell | Per command | Back to local |
| --- | --- | --- | --- | --- |
| kubectl | `kubectl config use-context NAME` writes `current-context` into kubeconfig | `KUBECONFIG` selects the file | `--context NAME` | the local cluster context is an ordinary context |
| docker | `docker context use NAME` writes `currentContext` into `~/.docker/config.json`; `context ls` marks the current one with an asterisk | `DOCKER_CONTEXT` | `--context NAME` | `docker context use default` |
| gh | `gh auth switch` | `GH_HOST` | `--hostname` | no local |

Smith already has the same pattern for the project (ADR-0018 D1): `--project` > `SMITH_PROJECT` > folder binding, with the source announced on stderr. The proposal repeats that pattern for the remote, so the operator learns one rule.

## 2. Decision

### D1. Three sources, one order

The remote in effect is resolved once per invocation, in the root command's `PersistentPreRunE`, and from then on applies everywhere `a.remote` is read today:

```mermaid
flowchart TD
    A["--remote NAME"] -->|"not given"| B["SMITH_REMOTE"]
    B -->|"not set"| C["current in remotes.yaml<br/>(smith remote use)"]
    C -->|"absent"| L["local: smithd of this host"]
    A --> R["remote in effect,<br/>announced on stderr"]
    B --> R
    C --> R
```

The flag on the command always wins, the environment variable applies to one shell or script, the record in the file to the whole device. A name from the variable or from the file that is not in the registry is a `not_found` error with a pointer to `smith remote list`, before any connection; a stale `current` is thus visible right away, not only when SSH fails. A typed `--remote` is checked as before, when the channel opens, so errors of the command itself (for example `doctor --lock` under `--remote`) still arrive first.

### D2. `local` is a reserved name for this host

`--remote local`, `SMITH_REMOTE=local` and `smith remote use local` mean smithd of this host, regardless of the file. Two names are reserved: `local` and `exit` (the subcommand name from D3). `smith remote add` rejects them (`invalid_input`), and a registry that already contains them is rejected on read with a message that names the line. One word in all three sources; without it `SMITH_REMOTE=` (empty) would fall back to `current` from the file and there would be no way for the shell to override the device.

### D3. `smith remote use [NAME|local]` and `smith remote exit`

- `smith remote use NAME` checks that the name is in the registry (or `local`), writes `current: NAME` into `remotes.yaml` with the same atomic write (`0600`) and prints the step `using remote NAME (devbox) on this device`. It opens no connection. `Next`: `smith remote sync NAME` when `host_uuid` is not pinned yet, otherwise `smith list`. `--json`: `{remote, previous, path}`.
- `smith remote use` without an argument says which remote applies here and why, like `smith project use` without an argument: `remote home (SMITH_REMOTE)`, `remote home (remotes.yaml)`, `remote home (--remote)` or `local (no remote in effect)`. `--json`: `{remote, source}`.
- `smith remote use local` deletes the `current` field from the file. `smith remote exit` does the same, as a command that reads "exit remote mode" (operator, 29 October 2026). Both say when `SMITH_REMOTE` in the shell still selects a remote, because a process cannot remove it from the parent shell: they print `unset SMITH_REMOTE`.
- `smith remote remove NAME` that removes the current remote also deletes `current` in the same write and says that the device is local again.
- `smith remote list` marks the current remote with an asterisk next to the name (like `docker context ls`) and below the table says `current: home (remotes.yaml)` or `current: local`; JSON keeps the map and adds `current` to the current entry.
- TAB completion (ADR-0030): the positional argument of `remote use` completes names from the registry and `local`; the global `--remote` gets the same completion, which it does not have today.
- Commands of the `smith remote` group do not resolve the remote per D1 (they edit the registry itself, so a dangling `current` must be fixable with them), and TAB completion resolves it without an error: when resolution fails, TAB just offers nothing.

### D4. Announcement on stderr and the host name in prompts

Every command that opens the control channel or an SSH alias announces the remote once, in the header from ADR-0020 and ADR-0018, when it comes from the variable or the file: `smith list · remote home (remotes.yaml)`; with a project context `smith stop · remote home (remotes.yaml) · project app (binding ~/src/app)`. A typed `--remote` is not announced (the operator sees it in their own command, as today), `-q` turns it off, `--json` never has it. The `smith` menu without arguments (ADR-0030 D5) names the host it works on in its title. Every confirmation prompt of a destructive command names the host, as `prune` already does through `hostLabel`: `destroy`, `destroy --all`, `prune --apply`, `access key revoke --disconnect`, `auth remove`.

### D5. The same behavior as a typed `--remote`

A resolved remote behaves exactly as if it were typed. Commands that reject or bypass `--remote` do the same and say the same, with the source of the remote in the message (`in effect from SMITH_REMOTE`) and the way out `--remote local` (useful only where smithd exists). Folder binding and the local repository record write the resolved name, so a binding made under `current: home` applies under `--remote home` and under `SMITH_REMOTE=home` too. One rule for both ways, instead of two behaviors the operator has to tell apart.

The exception is commands that never open the control channel of the selected host and do not read the choice from the shell or the device: the `smith remote` group (edits the registry itself, so a dangling `current` must be fixable), `install` and `uninstall` (they work on this host, whatever the device selects) and commands over files of this host (`config`, `lock`, `completion`). A typed `--remote` on them keeps the meaning it has today. The reason is practical: `uninstall --client` deletes `remotes.yaml`, so a file that does not parse must not stop it (the test `TestSetupUninstallClientRemovesOperatorFilesOnly` showed this during implementation).

### D6. `current` lives in `remotes.yaml`

The field is optional, `schema_version` stays 1, a file without the field is read as today. One file holds both the list and the choice, so `remove` and `use` cannot drift apart. The cost: because of `KnownFields(true)` an older client rejects a file with `current` and names the field; since the device has one binary, and `smith remote use local` removes the field, this is acceptable and the parser message already says what to delete. The alternative with a separate state file is in section 4.

### D7. Implementation and check

- `internal/remote`: field `Current`, `Use(name)`, `Remove` deletes `current`, reserved `local`, `Resolve(flag, env, reg) (name, source, error)` with a table test of the order from D1.
- `cmd/smith/app.go`: resolution in `PersistentPreRunE` after flag parsing, `a.remoteSource`; `connect()` and the gateway variant in `sshclient.go` announce per D4; `hostLabel` in the prompts from D4.
- `cmd/smith/remote.go`: subcommand `use`, marker in `list`, `remove` deletes `current`. `cmd/smith/complete.go`: completion for `remote use` and for `--remote`.
- Command messages from D5. Tests in `cmd/smith`: source order, header, `remove` of the current one, rejection of `add local`, completion.
- Documentation in the same commit (rule 2 from `CLAUDE.md`): cheatsheet (new node `smith remote use`, value `local` for `--remote`, `SMITH_REMOTE`, node counter and verification commit), quickstart §11 (the laptop flow through `remote use`), CHANGELOG.
- Size: about half a day. The file and order mechanics are checked on the reference host with `local`; the real remote path still needs a second device (quickstart §11).

## 3. Consequences

**Positive.** On a laptop commands look like on the host, and `Next` hints work without rewriting. An operator with two hosts chooses once per device or per shell. The same model as for the project, without a new vocabulary; `--remote` still works for scripts and one-off commands.

**Negative.** One more place that determines where a command runs; hence the announcement in the header and the host name in every confirmation prompt. One more write to `remotes.yaml`. An older client rejects a file with `current` (D6).

**Risks.** A destructive command on the wrong host: `destroy --all` typed on the reference host while `current` points to another host. The stderr announcement and the host name in the prompt are the defense; the `--json` and `--non-interactive` flow has no prompt, so a script that works locally should say `--remote local` or `SMITH_REMOTE=local`, which the cheatsheet states. `SMITH_REMOTE` in `.zshrc` also changes `smith install --client` on that device (the step skips key registration); the header says why.

## 4. Alternatives considered

- **`smith connect NAME`, `smith activate NAME`.** They suggest a live session, but nothing stays connected: every command opens its own SSH. `connect` would also read like `ssh` or `attach`. Rejected.
- **`smith use NAME` at the top level.** Shorter, but `use` already lives under `project` (`smith project use`), so `remote use` reads the same as the existing command, while a top-level `use` would have to say what is being used. Rejected; question 1.
- **A new noun `smith context` (kubectl, docker).** Another name for the same registry. Rejected.
- **A `--local` flag instead of a reserved name.** Needs a second vocabulary for the environment variable (an empty `SMITH_REMOTE` cannot mean local when the file has `current`). Rejected; question 2.
- **Folder binding selects the remote.** `cd` would silently change the host, and a folder can be bound both locally and remotely (same `dir`, different `remote`). Rejected; question 3.
- **A separate state file `~/.local/state/smith/current-remote`.** An older client does not see it, but `remove` and `use` then write two files and a dangling `current` is discovered only at resolution. Rejected in favor of D6; question 4.
- **`eval $(smith remote env NAME)`.** The `SMITH_REMOTE` variable does the same without a helper command. Rejected.
- **Implicit selection when exactly one remote is registered and there is no local socket.** Magic that ADR-0028 D5 already rejects ("if someone wants, they can do it manually"). Rejected; `remote add` ends with the `Next` hint `smith remote use NAME`.

## 5. Out of scope

- Darwin build of the `smith` client (`peercred_linux.go`, `collect.go`, target in `Taskfile.yml`); a Mac as a client needs it. The build itself passes since 23 November 2026 (`task client-darwin`); the rest is GitHub issue #40.
- The first pass of the remote path from a real second device (quickstart §11 says it has so far been checked only against a test sshd instance).
- `access key add` over a remote (A37 stays).
- Several remotes in one command; TUI (ADR-0031).

## 6. Questions for the operator (answered 29 October 2026)

1. Name: `smith remote use NAME` (recommended, pairs with `smith project use`) or `smith use NAME` at the top level? **Answer:** `remote use NAME`, "makes the most sense".
2. Going back to local: the reserved name `local` in the flag, variable and file (recommended) or a separate `--local` flag? **Answer:** reserved `local`, plus a `smith remote exit` command that leaves remote mode completely (D3).
3. May the folder binding select a remote on its own when none is in effect? Recommendation: no, the host is selected per device or per shell, the binding stays dependent on the remote in effect. **Answer:** "exactly, it must not".
4. `current` in `remotes.yaml` (recommended) or a separate state file, for the sake of an older client? **Answer:** in `remotes.yaml`; the only user is the operator, so an older client bothers nobody.

## 7. Where we are and what comes next

- 29 October 2026: proposal written, the operator answered all four questions, implemented the same day per D7: `internal/remote` (`Current`, reserved names, `Use`, `Resolve`, `Remove` deletes the choice), `cmd/smith/remote_context.go` (resolution in `PersistentPreRunE`, header once per invocation, `announceRemote` in `connect` and in the gateway variant of the aliases), `remote use` and `remote exit`, marker in `remote list`, completion for `remote use` and `--remote`, messages of commands that reject the remote, the host name in the `destroy`, `--all` and `prune` prompts. Tests: `internal/remote` (registry, source order), `cmd/smith` (`remote use/exit/list/remove`, stale choice, header, completion); the whole `cmd/smith` package passes, `task lint` clean. Cheatsheet (119 nodes, section "Remote context"), quickstart §11 and CHANGELOG updated.
- Next: the check on the reference host (`smith remote use` with a registered remote and `local`, header and prompts); a real remote pass when there is a second device with the client (darwin build, section 5).
