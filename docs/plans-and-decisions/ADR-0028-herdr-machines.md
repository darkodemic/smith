# ADR-0028: Sandboxes as saved Herdr machines

Status: ADOPTED (21 October 2026, operator: reconciliation on the client instead of hooks, the label is the sandbox name "That works, I like it", a stopped sandbox is `disable`, a deleted sandbox deletes the profile, on by default when Herdr is installed; D3, D6 and D7 "Approved"). The spike on the reference host passed the same day (`docs/observations/herdr-machines-spike.md`). Implemented and verified on the reference host on 21 October (T-0009, `docs/observations/herdr-machines-spike.md` section 8), with clarifications in D2, D3, D4, D6 and D7 from the implementation and review. D5 changed the same day: `smith install --client` no longer asks, it only reports the state (see Amendments); D6 and D2 changed the same day after the check with a newer client: `add` by the rule of ADR-0027 D1, Smith's profiles are only those of the `default` session (see Amendments). Since 24 October 2026 a Smith profile is one whose ID is in the device record, no longer one recognized by prefix and session (T-0022); since 22 November 2026 the same sync also keeps herdr-core sandboxes as machines of `hc` (ADR-0038 D8); both in Amendments | Date: 21 October 2026 | Related: ADR-0004 (Herdr client on the host), ADR-0014 (uninstall and fenced blocks in the operator's files), ADR-0025 (`smith install` and `smith uninstall`), ADR-0027 D1 (Herdr compatibility in `smith attach`), `cmd/smith/attach.go`, `cmd/smith/sshclient.go`, `internal/remote/export.go`, ticket T-0009

## 1. Context

Herdr 0.9 added saved SSH machines (herdr.dev/blog/connecting-the-machines and herdr.dev/docs/connecting-machines, read on 21 October 2026). `herdr machine add <ssh-target>` saves a profile, and the local Herdr client then shows the workspaces, tabs and agents of that machine in the same sidebar as the local ones, under the machine's label. A profile has an ID, a label, an SSH target, a session and `enabled`. OpenSSH does the authentication, and the target can be an alias from `~/.ssh/config`. Commands: `list`, `status`, `reconnect`, `add`, `rename`, `remove`, `enable`, `disable` (`herdr machine --help`, 0.9.5). Herdr has no hooks or events for machines, and plugins run on the server.

Smith already has everything a profile needs:

- `smith ssh-config` (and `attach`, `ssh`, `remote sync`) writes an alias `smith-<name>` for every running sandbox into `~/.ssh/smith.conf`, with a pinned host key. `smith install --client` puts a fenced `Include` of that file into `~/.ssh/config` (ADR-0014).
- `smith attach` already opens `herdr --remote smith-<name>` (ADR-0027 D1).
- The Herdr server in the sandbox holds the `default` session on the default socket, supervised by session-init (`internal/sessioninit/supervisor.go`).
- The sandbox's SSH port is leased until purge and stays the same after stop/start (`internal/access/portlease.go`, `AllocatePort` takes the previous port first), so the alias stays the same too.

Doing it by hand works today, but every sandbox has to be added and later deleted. The spike on 21 October on the reference host (Herdr 0.9.5 on both sides) showed:

| Question | Result |
| --- | --- |
| Does `add` restart the server that session-init supervises? `herdr server stop` kills the processes in the panes (`docs/observations/compatibility.md`) | No: the same PID for the server and the agent, only `remote-client-bridge` from `/usr/local/bin/herdr` is new |
| Does `add` install Herdr into the persistent home? | No, when there is no TTY and the versions are the same. When the client is newer than the server, not checked (0.9.5 is the latest release); checked later the same day, see Amendments |
| Can it be done only through the CLI? | Yes: `list --json` gives `id`, `label`, `target`, `session`, `enabled` |
| Background connection without a password? | Yes, `status` is `reachable` without a question |
| Stopped sandbox | Without `disable` a constant error and retries; with `disable` a clean state; after `enable` an open client comes back by itself |
| Repeated `add` for the same target | Creates a duplicate with a new ID |

In the sandbox `~/.local/bin` is in PATH before `/usr/local/bin`. Herdr installed into the home would therefore shadow the version from the image, and since the home is persistent, it would stay even after `smith upgrade`.

## 2. Decision

### D1. The client reconciles Herdr profiles, no hooks

The `smith` client compares the sandboxes the daemon reports with `herdr machine list --json` and brings the profiles into the desired state (D3). Neither a hook per command nor smithd does this.

A hook on create and destroy changes only the Herdr on the device that ran the command. A destroy from another device or through `--remote`, `--all`, `prune` and an interrupted command would leave profiles without a sandbox, and a `start` from another device would not add a profile here. Reconciliation fixes that on the next call. `smith.conf` already uses the same model, and it is always written from the daemon's description.

smithd is out of the question: it runs as `smith-runtime`, and the machine list belongs to the operator and their device (`~/.local/state/herdr/client/endpoints.json`).

### D2. Profile shape

| Field | Value |
| --- | --- |
| target | alias `smith-<name>` from `smith.conf` |
| label | sandbox name: `<project>-<n>` for a sandbox without a given name, the same name as in `smith attach` |
| session | `default`, always given with `--remote-session` |

A Smith profile is one whose ID is in the device record `~/.local/state/smith/herdr-machines.json` (amendment of 24 October 2026); before that: a profile whose target starts with the alias prefix `smith-` and whose session is `default` (amendment of 21 October), the rule by which the first sync with the record adopts the profiles it finds. Reconciliation always works with the default file `~/.ssh/smith.conf` and the default prefix, because the `Include` that Herdr reads points to them; `--alias-prefix` and `--config-file` stay for a manual `ssh-config`. A command that itself writes `smith.conf` with another `--config-file` or `--alias-prefix` does not reconcile Herdr; the reason is visible with `-v`. Smith does not touch profiles with another target. The label is set only when adding. If the operator changes it (`herdr machine rename`), Smith does not change it back. Of several profiles with the same target one stays, and the others are deleted.

### D3. The profile follows the sandbox state

| Sandbox | Profile |
| --- | --- |
| runtime `RUNNING` | exists and is enabled: `add` if it is missing, `enable` if it is disabled |
| exists but does not run: `STOPPED`, `PAUSED`, `FAILED`, `destroy` or `prune --apply` without `--purge` | if it exists, `disable`; if it is missing, it is not added (without a running server `add` has nothing to prepare, and the alias does not exist) |
| does not exist: `destroy --purge`, `prune --apply --purge` | `remove` |

```mermaid
stateDiagram-v2
    [*] --> Enabled : sandbox runs, add
    Enabled --> Disabled : stop, pause, destroy without purge
    Disabled --> Enabled : start, resume, unpause
    Enabled --> [*] : purge, remove
    Disabled --> [*] : purge, remove
```

Destroy without `--purge` removes only the runtime. The sandbox stays in `smith list`, and `smith start` brings it back with the same data (spike, section 5), so for Herdr it behaves as stopped. The profile disappears only when the sandbox disappears. A paused sandbox is frozen together with its sshd, so the connection would not succeed.

### D4. When reconciliation runs

- At the end of every command that, on this client, changes whether a sandbox runs or exists: `create --start`, `start`, `resume`, `stop`, `pause`, `unpause`, `destroy`, `up`, their `--all` forms and `prune --apply`. `upgrade` is not on the list: after it the sandbox runs if it ran before, so the profile does not change, and Herdr reconnects by itself.
- In the commands that already refresh `smith.conf`: `attach`, `ssh`, `ssh-config`, `remote sync`.
- By hand: `smith herdr sync` (D7).

Before `add` and `enable` Smith refreshes `smith.conf` with the default options, like `smith attach` without flags, because Herdr resolves the alias itself. A command that has just written `smith.conf` itself (`attach`, `ssh`, `ssh-config`, `remote sync`) keeps its file, with the operator's `--identity` and other flags; reconciliation then does not write it again. Reconciliation runs only when `~/.ssh/config` includes `smith.conf` (the check `attach` already has, `includesManagedConfig`). Otherwise it is skipped, and the reason is visible with `-v`, in `smith herdr sync` and in `smith doctor`. The same holds when the local Herdr does not exist or has no `herdr machine`, and when the command runs as root, whose Herdr is not the operator's.

Reconciliation never fails the command. A failure is a note that says what did not succeed and how to repeat it (`smith herdr sync`).

### D5. On by default

Reconciliation is on when a local `herdr` exists and has `herdr machine` (`herdr machine list --json` succeeds). `smith install --client` asks about it when it finds Herdr, with yes as the default answer. The choice is stored on the device, in `~/.config/smith/`, never on the server.

### D6. How Smith calls Herdr

- Only through the CLI: `machine list --json`, `add`, `enable`, `disable` and `remove`. Smith does not read or write `endpoints.json`, because its format is not documented.
- Always in its own session, without a controlling terminal and with stdin from `/dev/null`, so neither Herdr nor the `ssh` it starts can ask anything (a key with a passphrase outside the agent means a failed `add`, not a question in the middle of another command). Always with `--remote-session default` and with a time limit per call; the timeout kills the whole session, including `ssh`.
- `add` runs only when the local Herdr is the same version as the Herdr in the sandbox (since the amendment of 21 October: the same version or both 0.9.0 or newer, ADR-0027 D1). The sandbox version is the image label `smith.component.herdr`, which the container carries and which the daemon returns in `inspect` (the binary the server actually runs, both for `start --no-agent` and after `upgrade`); the fallback is the version recorded by the agent start. Otherwise registration is skipped with a note that names both versions. When the check with a newer client passes (T-0009), the rule becomes the same as ADR-0027 D1: both sides 0.9.0 or newer.
- `enable`, `disable` and `remove` have no version condition. Herdr says that background connections never install, update, restart or hand over the server (docs/connecting-machines).

The version condition exists because of the interactive `add`, which offers to install or update Herdr on the remote side. In the sandbox such an installation would shadow the pin from the image (section 1). After the amendment of 21 October the reason is different: `add` without a terminal never installs, so the ADR-0027 D1 rule stays only so that a sandbox with Herdr 0.8.x would not produce a failed `add` after every command.

### D7. CLI

A new group `smith herdr`:

- `smith herdr sync`: reconciles right away and prints what was added, enabled, disabled and deleted; with `--json` it gives the same for scripts.
- `smith herdr off`: deletes all Smith profiles and turns off automatic reconciliation on this device.
- `smith herdr on`: turns it on again and reconciles right away.

`smith doctor` on the client reports whether reconciliation is on and how many Smith profiles exist (the `Herdr machines` row), and warns when it is on but cannot work. A sandbox not added because of the version (D6) is visible after a plain command only with `-v`, so the note does not repeat on every command; `smith herdr sync` always lists it. The cheatsheet is updated in the same commit as the code (rule 2 in `CLAUDE.md`).

### D8. Uninstall

`smith uninstall --client` deletes all Smith profiles, as it also deletes the fenced `Include` (ADR-0014). The operator's other machines stay.

## 3. Consequences

Positive:

- Every sandbox appears in the operator's Herdr without a single manual step, with its workspaces and agents, and disappears when it is deleted.
- The model fixes errors itself: a profile left after an interrupted command or a deletion from another device disappears at the next reconciliation.
- The server in the sandbox stays supervised by session-init. Herdr only uses it, like `smith attach`.

Negative:

- Commands that change sandboxes make a few more Herdr calls. `add` took 0.64 s in the spike, and the other commands do not go to the network.
- A sandbox stopped from another device stays enabled in this Herdr, with an error, until the next reconciliation on this device.
- Smith depends on the JSON output of `herdr machine list`, and Herdr changes fast (ADR-0027). The format is covered by a test with recorded output, and unexpected output is a note, not an error.

Risks:

- `add` with a client newer than the server was checked on 21 October in the Herdr 0.9.5 source and with a 0.9.3 server (Amendments). A future Herdr may change the behavior; Smith always calls `add` without a terminal, and Herdr documents that installing and stopping the server ask for confirmation in a terminal.
- If the operator runs an interactive `herdr machine add` by hand and agrees to the installation, Herdr ends up in the sandbox's persistent home. `smith inspect` of a running sandbox reports that as a warning (T-0009, step 8); Smith does not delete such a copy itself.
- Until 24 October 2026 ownership went by the prefix and the `default` session (D2 and amendment), so an operator's host named `smith-...` in Herdr would be taken by Smith as its own and deleted; since then it goes by the ID record (amendment D2, T-0022), and such a host stays untouched and is named in the output. The `smith-` prefix is already the alias namespace in `smith.conf`, so such a host collides with the alias of a sandbox of the same name anyway; if needed, Smith can remember the IDs of the profiles it added itself.

## 4. Alternatives considered

- **A hook at the end of create and destroy** (the first proposal): does not cover deletion from another device, `--all`, `prune` or an interrupted command (D1).
- **smithd registers the machines**: it runs under another account and on a different device from the one where the operator's Herdr is.
- **A Herdr plugin**: Herdr has no events for machines, and plugins run on the server, not on the client.
- **General hooks in Smith** (an operator script after a command): the same shortcoming as a hook on create and destroy, plus a new surface to maintain.
- **A trigger when the command runs in a Herdr pane** (`HERDR_ENV=1`): a sandbox is often made outside Herdr and used in it later. The machine list does not depend on where the command was run.
- **Deleting the profile on stop**: the machine would disappear from the sidebar and come back with a new ID. `disable` keeps it without an error and without retries.
- **Label `smith-sb-N`**: the number is not unique, because every project counts its sandboxes from 1 (`e2e-1`, `general-1`).

## 5. Out of scope

- Several workstations at the same time. `smith.conf` today holds the aliases of one workstation (the one the last sync was done with), and reconciliation applies to the same set: profiles with the alias prefix. Two workstations at the same time need a separate `--alias-prefix` per workstation, which is a separate job.
- `herdr --machine <label> agent ...` and the agent CLI across several machines; Herdr still limits it to one server.
- The Herdr Cloud relay, which has not come out yet.

## Amendments

- 21 October 2026, D5 (the question in the installation): the operator found it odd that the question "Show your sandboxes as machines in the Herdr sidebar?" comes only in the client step, after the host plan confirmation, far from the question about installing the Herdr client. Moving it earlier does not fit: the answers from the host part go into the plan that root applies and that is checked by hash, while this is a file on the operator's device; on a laptop `smith install --client` runs without the host questions; and at the time of the host questions Herdr is often not installed yet. The operator decided to drop the question ("drop that question, if someone wants they can turn it off by hand"). The client step now only reports the state, right after the `Include`: `sandboxes show up as Herdr machines; smith herdr off stops that`, a note when the `Include` is missing (`--no-ssh-config`), and `smith herdr on` when reconciliation is off on the device. The switch is not written during installation; without it reconciliation is on.
- 21 October 2026, D6 (check with a newer client, T-0009): a Herdr newer than 0.9.5 has not come out yet, so the "newer client, older server" direction was checked in two ways. The Herdr 0.9.5 source (`src/cli/machine.rs`, `src/remote/attach.rs`, tag `v0.9.5`): `add` picks the remote `herdr` by the server's capabilities (endpoint generation 1, `surface_interest`, `presentation_effects_fence`, `health_check`), not by version; all 0.9.x releases have them. When none fits, installing into `$HOME/.local/bin/herdr` and stopping the server ask for confirmation in a terminal (`stdin().is_terminal()`), and without a terminal `add` ends with an error and changes nothing. On the reference host: the local 0.9.5 added a machine for a session on a 0.9.3 server (the official binary, SHA-256 from the lock history) without an installation and without touching the server (`docs/observations/herdr-machines-spike.md` section 9). D6 therefore moves to the ADR-0027 D1 rule, as it had foreseen: `add` when the versions are the same or both are 0.9.0 or newer. The rule stays in Smith so that a sandbox with an older image (Herdr 0.8.x) would not produce a failed `add` after every command.
- 21 October 2026, D2 (ownership): during that check a case D2 did not cover became visible. A profile with the target `smith-<name>`, but for another session of the same sandbox, the operator adds themselves; by the prefix Smith would take it as a duplicate and delete it. A Smith profile is therefore one with the alias prefix and the `default` session, which Smith always sets; it does not touch the others.
- 22 October 2026, D4 and D6 (time limit for `add`, ticket T-0013): with an SSH agent that waits for key approval before signing (on the reference host that was a locked password manager), every command that reconciles waited a full minute on `herdr machine add`, and again on every following one. Reconciliation after other commands now gives all `add`s together 15 s; the rest are reported as not attempted, and the note after the timeout says to approve the key in the SSH agent. `smith herdr sync` and `smith herdr on` keep a minute per `add`. The operator chose this cheaper variant ("just the cheaper half is fine"), without remembering failures between commands.
- 24 October 2026, D2 (ownership by record, T-0022, code review finding E-I9): Smith keeps on the device a record of the IDs of the profiles it added itself (`~/.local/state/smith/herdr-machines.json`, after every `add` it lists the catalog again and writes the ID of the new profile for that target; removal deletes the ID). `Owned` is "the ID is in the record"; a profile with the alias prefix that is not in the record is the operator's, stays untouched and `smith herdr sync` names it. A device without a record adopts, once, at the first sync all the profiles the old rule (prefix and `default` session) considered Smith's and prints that; after that only the record applies. `smith herdr off` removes only the recorded ones; `smith uninstall --client` removes them and deletes the record when it is left empty. Doctor counts by the record, and without it by the old rule, and writes nothing. On 24 October the operator chose adopting once over an empty record.
- 22 November 2026, D4, D5 and D7 (a second client, ADR-0038 D8): the same sync, switch and commands now also keep the sandboxes that run herdr-core as machines of the operator's `hc` (`smith herdr sync`, `on`, `off`). A sandbox is a machine of the client of its terminal only, so a herdr-core sandbox is no longer a Herdr profile here. What this ADR says about Herdr profiles is unchanged; the herdr-core half has its own record (`herdr-core-machines.json`) and no `enable` or `disable`. A device with only `hc` installed runs only that half, where the sync before needed a local `herdr`.
