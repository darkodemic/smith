# Smith CLI Cheatsheet

Complete surface of the `smith` command as built from `cmd/smith`. Every command
node, its positional arguments and its own flags are listed here.

> **This file is generated from the source of truth, not from memory.** When a
> command, argument or flag changes in `cmd/smith`, this cheatsheet must change
> in the same commit. See [Keeping this file current](#keeping-this-file-current).

- Command nodes: **125** (every command and subcommand, `help` excluded)
- Verified against: `go build ./cmd/smith` on 6 December 2026, for version 0.2.0, the first public version.

## Contents

- [`smith` without arguments](#smith-without-arguments)
- [Global flags](#global-flags)
- [Project context: `smith up`, `smith init`](#project-context-smith-up-smith-init)
- [Remote context: `smith remote use`](#remote-context-smith-remote-use)
- [Sandbox lifecycle](#sandbox-lifecycle)
- [Sandbox inspection](#sandbox-inspection)
- [Access and connections](#access-and-connections)
- [`smith herdr` — Herdr machines](#smith-herdr--herdr-machines)
- [Local repositories: `smith fetch`](#local-repositories-smith-fetch)
- [Files: put, get](#files-put-get)
- [`smith agent` — primary agent control](#smith-agent--primary-agent-control)
- [`smith auth` — auth profiles](#smith-auth--auth-profiles)
- [`smith usage` — usage windows and token history](#smith-usage--usage-windows-and-token-history)
- [`smith project` — trusted projects, repositories and grants](#smith-project--trusted-projects-and-grants)
- [`smith setup` — agent setups](#smith-setup--agent-setups)
- [`smith access` — device keys and lockdown](#smith-access--device-keys-and-lockdown)
- [`smith remote` — workstations](#smith-remote--workstations)
- [Portability: export, import, images](#portability-export-import-images)
- [Host setup and diagnostics](#host-setup-and-diagnostics)
- [Shell completion](#shell-completion)
- [Auditing and reports](#auditing-and-reports)
- [Keeping this file current](#keeping-this-file-current)

## `smith` without arguments

On a terminal `smith` alone shows the project of the folder (or that there is none),
how many sandboxes it has and how many run, and offers the commands that make sense
there (`attach`, `up`, `list`, `fetch`, `stop`, `help`; outside a project `init`,
`list --all`, `auth list`, `help`); the pick runs as if typed, and the equivalent
command line is shown (ADR-0030 D5). Without a terminal, with `--json` or with
`--non-interactive`, `smith` prints its help, whose commands are grouped: Everyday;
Sandboxes; Projects, agents and accounts; Host and images; Access and remote
workstations; Additional Commands. When a remote applies that was not typed (see
[Remote context](#remote-context-smith-remote-use)), the menu's header names it and the
`list` choice says which workstation it lists.

## Global flags

Available on every command.

| Flag | Meaning |
| --- | --- |
| `--config PATH` | Path to the configuration file. Default `/etc/smith/config.yaml`. |
| `--json` | Print machine-readable JSON. |
| `--version` | Print the smith version and exit (`smith version` adds the daemon's). |
| `--remote NAME` | Run against a registered workstation over its SSH control channel; `local` means this host. Default: `SMITH_REMOTE`, else the device's choice from `smith remote use`, else this host (ADR-0033, see [Remote context](#remote-context-smith-remote-use)). |
| `--color STRING` | Color in human output: `auto` (default: on terminals, unless `NO_COLOR` is set; `CLICOLOR_FORCE=1` forces it), `always` or `never`. |
| `-v`, `--verbose` | Show more: the daemon's progress messages, error categories and other details. Excludes `-q`. |
| `-q`, `--quiet` | Show less: only results, notes, questions and errors. Excludes `-v`. |
| `--non-interactive` | Never ask: take every answer from flags and arguments, and fail when one is missing. This is also the behaviour without a terminal and with `--json` (ADR-0030 D4). It confirms nothing by itself: commands with `--yes` still need it. |
| `--ui-events` | Hidden, internal (not listed by `--help`): send the human output to the smith that started this one as events, one JSON line each on stderr, for it to render as its own steps (ADR-0020 §9). `smith install` adds it to the root step it runs through `sudo`; the command it shows for typing by hand has no such flag. Excludes `--json`; `-q` and `-v` are then the parent's to apply. |
| `-h`, `--help` | Help for the command. |

Human output (ADR-0020): results go to stdout; steps (`✓ ✗ ! ·`), notes, questions (`?`), the closing
`Next` block and errors (`✗ error`, `fix`, `op`) go to stderr. On a terminal a running step is one
animated line with its elapsed time and, where the total is known, a progress bar; pipes and logs get
the same text without color or animation, and ASCII symbols when the locale is not UTF-8. `--json`
output is unchanged and never mixed with any of it; with `--json` the steps are left out.

Questions (ADR-0030): a command asks only for input it needs and was not given, and only on a
terminal (stdin, stdout and stderr) without `--json` or `--non-interactive`; otherwise the missing
input is an `invalid_input` error that names the flag. Lists are chosen with the arrow keys (typing
filters, Enter chooses, Esc cancels with exit code 130); without raw mode (`TERM=dumb`, piped stdin)
the same prompt is a numbered list and a typed number.

Tables and results (ADR-0030 D6, D7): on a terminal a table has a frame, a rule under the header and
column separators, fits the terminal width (the least important columns leave first and a note on
stderr names them; `-v` keeps them all), and shows times relative to now (`2 min ago`, `yesterday`);
piped output is the plain two-space table with every column and absolute times, as before. After a
change (`auth add`, `import`, `enable`, `project set`, `project auth allow`, ...) the step line is the
result and a `Next` line points at `inspect` or `show`; `-v` prints the whole object as before.
`smith inspect` groups its lines into sections (agent, access, workspace) and shows identifiers with `-v`.

Some commands are deliberately local-only and refuse `--remote` — `smith access key add`
is one, because the private key must stay on the device. They refuse a remote from
`SMITH_REMOTE` or the device's choice the same way, and the message then says where it
came from; on the workstation itself `--remote local` runs them against this host.

## Project context: `smith up`, `smith init`

A folder can be bound to a project once (ADR-0018). Commands run in it, or in any folder below it,
then act on that project without naming it. The project comes from, first match wins:

```mermaid
flowchart TD
    A["--project NAME"] -->|"not given"| B["SMITH_PROJECT"]
    B -->|"not set"| C["binding of the folder<br/>(smith project use)"]
    C -->|"none"| E["no context"]
    A --> OK["project context,<br/>announced on stderr"]
    B --> OK
    C --> OK
```

- Bindings live in `~/.config/smith/bindings.yaml` (`$XDG_CONFIG_HOME` respected,
  `SMITH_BINDINGS` overrides the path), never in the repository. The closest bound ancestor folder
  wins; a binding records the `--remote` in effect and applies only under the same one.
- In a context, sandboxes are numbered: a nameless `create` or `up` makes `<project>-<n>` (the
  lowest free number, picked by the daemon), and `smith attach 2` means `<project>-2`.
- `attach`, `ssh`, `code`, `start`, `stop`, `resume`, `pause`, `unpause`, `logs`, `inspect`,
  `agent stop`, `agent resume` and `agent rotation` take `[NAME|N]`: a name, a number, or nothing when the project has
  exactly one sandbox; with several, a terminal offers them as a list (ADR-0030). `put` and `get` take
  `NAME|N`: a number is accepted, the argument is never inferred. `destroy` takes `[NAME|N]`: on a terminal
  it is chosen from the project's sandboxes, otherwise it is required; the argument is
  never inferred.
- Outside a context a bare number is a literal sandbox name, as before.
- `--all` on `start`, `stop`, `resume`, `pause`, `unpause`, `upgrade`, `agent stop`, `agent resume`
  and `destroy` always means every sandbox on the host, in a bound folder too; it excludes `NAME|N`
  (see [Every sandbox at once](#every-sandbox-at-once---all)).

```bash
cd ~/Projects/my-project
smith init                       # once per folder: project, default agent, grants, binding
smith up --task "fix the flaky test"   # new sandbox my-project-1, new conversation, attached
smith up                               # my-project-2 next to it; the agent starts and waits
smith up review-x --task "review PR 12" # a sandbox of the project named review-x
smith attach 1                   # back to the first; a stopped sandbox is resumed first
smith list                       # this project's sandboxes only; --all for every one
```

### `smith up`

`smith up [NAME] [flags]` — create a new sandbox of the context project (named `NAME`, or `<project>-<n>`
without one, with the project's repositories, grants and create defaults), start it with a new
conversation and attach to its terminal. `NAME` follows the rules of `smith create NAME` (lowercase
letters, digits and dashes, not a bare number); a taken name is refused with a pointer to
`smith attach NAME`. `--task` or `--task-file` is the first prompt; without either the agent starts and
waits. It always makes a new sandbox; go back to an earlier one with `smith attach NAME` or
`smith attach N`. Until 2026-10-29 the argument was the task (ADR-0018 §10); a task typed as the
argument is refused with a pointer to `--task`. The attach is skipped with `--no-attach`, with `--json`, or when stdin or stdout
is not a terminal; `up` then ends with the `Next` block (`smith attach N`, `smith fetch N`, `smith stop N`). From three running sandboxes of the
project on, `up` warns and continues. In a folder without a project, on a terminal, `up` offers to run
`smith init` first; otherwise it fails with a precondition error.

In a bound folder `up` transfers every git checkout of the folder from its local state (ADR-0019): the
sandbox starts without its agent, each checkout is pushed over the sandbox's SSH alias into
`/workspace/<name>` (all branches, tags and remote-tracking branches, the current branch checked out,
uncommitted changes of tracked files applied to the working tree unless `--no-dirty`, untracked files
unless `--no-untracked`, ignored files never), and only then the agent starts with the task. A checkout
with an origin lands under the name of the project repository it belongs to, over the daemon's clone, and
keeps the HTTPS origin, so the agent can push and open a pull request; without an origin, `smith fetch N`
brings the agent's commits back. The operator's index, working tree and refs are never changed.

A bound folder without any git checkout is uploaded file by file over SFTP into `/workspace/<folder>`
(ADR-0019 section 9): every file `.gitignore` (and the global git ignore) leaves in, with mode `0755` when it is
executable locally and `0644` otherwise; links, special files and names the SFTP batch cannot carry stay
local and are listed. No `.git` is created in the folder. More than 2 GiB is refused. An empty folder is
fine: `up` says there is nothing to transfer. Names that look like credentials (`.env*`, `*.pem`, `*.key`,
`id_*`, `*credential*`, `*secret*`) need a second yes on a terminal and stay local otherwise, for checkouts
and folders alike.

```mermaid
sequenceDiagram
    participant CLI as smith up
    participant D as smithd
    participant S as sandbox
    CLI->>D: create, then start without the agent
    CLI->>S: prepare /workspace/NAME (clone or empty repository)
    CLI->>S: git push over the SSH alias
    CLI->>S: check out the branch, apply uncommitted changes
    CLI->>D: agent resume (new conversation, task)
    CLI->>S: attach
```

| Flag | Meaning |
| --- | --- |
| `--profile STRING` | Trust profile: `container-interactive`, `container-headless` or `vm` (default: the project's, else the configuration's). |
| `--terminal STRING` | Terminal of an interactive sandbox: `herdr-tui` or `herdr-core` (default: the project's, else `terminal.provider` of the configuration); a sandbox keeps the one it was created with (ADR-0038). |
| `--project STRING` | Project to create the sandbox for (default: the project context). |
| `--agent STRING` | Agent adapter: `fake`, `claude` or `codex` (default: the project's default agent). |
| `--model STRING` | Model a new conversation starts with (default: the project's, else `sandbox_defaults.agent_model.<agent>`); a resumed conversation keeps the model it last used; with a gateway profile a role name (`opus`, `sonnet`, `haiku`) or one of the profile's models. |
| `--setup NAME[@REV]` | Agent setup (ADR-0025); `@REV` pins a revision by at least seven characters. Default: the project's, then the repository's `.smith.yaml` request, then `smith setup default`. |
| `--no-setup` | Give the sandbox no agent setup, whatever the project or the default say. |
| `--egress STRING` | Egress mode through the proxy: `allowlist` or `public` (default: the project's, else the configuration's). |
| `--memory-max STRING` | Per-sandbox memory limit, e.g. `8GiB` (default: the project's; may only tighten the configuration). |
| `--auth-profile ALIAS` | Explicit auth profile for the agent (must be granted to the project). |
| `--rotation on\|off` | Account rotation of this sandbox across the project's claude.ai logins, over the project's setting (default: the project's). |
| `--task STRING` | Task text handed to the agent as the first prompt of a new conversation. |
| `--task-file PATH` | File with the task text (at most 256 KiB); exclusive with `--task`. |
| `--no-attach` | Create and start only; print how to attach. |
| `--no-dirty` | Local repositories: leave uncommitted changes of tracked files out (they are transferred by default). |
| `--no-untracked` | Local repositories: leave untracked files out (they are transferred by default; ignored files never are, and names that look like credentials need a second yes). |
| `--ssh`, `--native`, `--on-mismatch STRING` | As on [`smith attach`](#shared-ssh-alias-flags). |

`up` also carries the [shared SSH-alias flags](#shared-ssh-alias-flags), including the gateway ones.

### `smith init`

`smith init [NAME] [flags]` — set a folder up once: register the project (name suggested from the folder,
repositories scanned from the git checkouts under it like `project add --repos-from-path .`) unless it
exists, record the default agent (`project set --agent`), offer to grant the agent's global default auth
profile and every git-forge profile whose host matches a repository of the project (each only when not
granted yet, each confirmed), and bind the folder (`project use`). Without a terminal, and with `--json`,
it needs `--yes`. Nothing is granted without a yes. When the scan found more than one repository with an
origin, the registration question lists them and defaults to no (`[y/N]`), so a scan of the wrong folder
does not pass on Enter. More than 1024 scanned repositories are refused unless `--no-repo-limit` is given.

| Flag | Meaning |
| --- | --- |
| `--agent STRING` | Default agent of the project: `claude`, `codex` or `fake` (default: asked, suggesting the agent with a global default profile, else `claude`). |
| `--no-repo-limit` | Accept more than 1024 scanned repositories. |
| `--yes` | Accept every proposal without asking. |

## Remote context: `smith remote use`

The workstation a command runs against when `--remote` is not typed (ADR-0033). First
match wins:

```mermaid
flowchart TD
    A["--remote NAME"] -->|"not given"| B["SMITH_REMOTE"]
    B -->|"not set"| C["current in remotes.yaml<br/>(smith remote use)"]
    C -->|"none"| L["local: smithd of this host"]
    A --> R["remote in effect,<br/>announced on stderr"]
    B --> R
    C --> R
```

- `smith remote use NAME` records the device's choice as `current` in
  `~/.config/smith/remotes.yaml` (`SMITH_REMOTES` overrides the path); `smith remote exit`,
  or `smith remote use local`, clears it. `SMITH_REMOTE=NAME` chooses for one shell, `--remote NAME`
  for one command. `local` from any source means this host; `local` and `exit` cannot be
  registered as remote names.
- The resolved remote behaves exactly as a typed `--remote NAME`: the control channel, the SSH
  aliases, bindings and the local repository records follow it. A name from `SMITH_REMOTE` or the
  file that no one registered is `not_found` before anything connects, with the way out; a stale
  `current` is reported the same way and fixed with `smith remote use` or `smith remote exit`. The
  `smith remote` commands, `install`, `uninstall`, `config`, `lock` and `completion` never read the
  shell's or the device's choice: they act on this host or on its files, and a registry that does
  not parse cannot stop `uninstall --client` from removing it. A typed `--remote` is checked when
  the channel opens, as before.
- A command whose remote was not typed names it once in its header on stderr, `smith list ·
  remote home (remotes.yaml)`, together with the project context when there is one; `-q` silences
  it and `--json` never carries it. Every confirmation of a destructive command names the host
  (`Remove the runtime of demo on workstation home?`).
- `smith remote use` without a name says which remote applies here and why; `smith remote list`
  marks the remote in effect with `*` and names it under the table.
- Shell completion offers the registered names and `local` for `--remote` and for `remote use`.

```bash
smith remote add home --gateway devbox
smith remote sync home
smith remote use home            # every command on this device now runs against devbox
smith list                       # header: smith list · remote home (remotes.yaml)
smith --remote local doctor      # this host, once
SMITH_REMOTE=local smith list    # this host, for this shell
smith remote exit                # back to this host
```

## Sandbox lifecycle

```mermaid
stateDiagram-v2
    [*] --> Created: smith create
    Created --> Running: smith start
    Running --> Stopped: smith stop
    Stopped --> Running: smith resume
    Running --> Paused: smith pause
    Paused --> Running: smith unpause
    Stopped --> [*]: smith destroy
    Running --> Running: smith upgrade --apply
```

### `smith create`

`smith create [NAME] [flags]` — create a sandbox: identity, persistent data and policy, without starting it.
Repositories (`--repo`, or the project's list when `--project` names a registered project) are cloned
into `/workspace/<name>` at the first start; a task (`--task` or `--task-file`) is handed to the agent as
the first prompt of its conversation (ADR-0015). Without `--project` the [project context](#project-context-smith-up-smith-init)
applies; without `NAME` the sandbox is named `<project>-<n>`. `--agent` may be left out when the project
has a default agent (`smith project set NAME --agent claude`); without any project it is still required.

| Flag | Meaning |
| --- | --- |
| `--agent STRING` | Agent adapter: `fake`, `claude` or `codex` (default: the project's default agent; required without one). |
| `--setup NAME[@REV]` | Agent setup (ADR-0025); `@REV` pins a revision by at least seven characters. Default: the project's, then the repository's `.smith.yaml` request, then `smith setup default`. A named setup that does not resolve stops the create before anything is recorded. |
| `--no-setup` | Give the sandbox no agent setup, whatever the project or the default say. |
| `--rotation on\|off` | Account rotation of this sandbox across the project's claude.ai logins, over the project's setting (default: the project's). |
| `--egress STRING` | Egress mode through the proxy: `allowlist` (default) or `public`. `public` needs `egress.mode: public` in the configuration and still denies private and host addresses. |
| `--env KEY=VALUE` | Environment for the agent (repeatable). |
| `--image STRING` | Image reference (default from configuration). |
| `--memory-max STRING` | Per-sandbox memory limit, e.g. `8GiB` (may only tighten the default). |
| `--model STRING` | Model a new conversation starts with, passed to the agent verbatim (default: `sandbox_defaults.agent_model.<agent>` from the configuration, else the agent's own default); a resumed conversation keeps the model it last used; with a gateway profile a role name (`opus`, `sonnet`, `haiku`) or one of the profile's models. |
| `--network STRING` | Network policy: `restricted-egress` or `no-egress`. |
| `--no-repo-limit` | Accept more than 1024 repositories in `--repo` (a project's stored list is never limited here). |
| `--pids-max INT` | Per-sandbox PID limit (may only tighten the default). |
| `--primary NAME` | Name of the primary repository, whose `.smith.yaml` the project reads (default: the first). |
| `--profile STRING` | Trust profile: `container-interactive`, `container-headless` or `vm` (`vm-isolated`, needs `backends.qemu.enabled`; default: the project's, else the configuration's). |
| `--terminal STRING` | Terminal of an interactive sandbox: `herdr-tui` or `herdr-core` (default: the project's, else `terminal.provider` of the configuration); a sandbox keeps the one it was created with (ADR-0038). |
| `--project STRING` | Project name; a registered project also supplies its repositories, auth grants and create defaults (default: the project context). |
| `--repo URL[#REF]` | Repository to clone into `/workspace/<name>`: `URL[#REF]` or `NAME=URL[#REF]`, https only (repeatable). |
| `--start` | Start the sandbox right after creating it. |
| `--task STRING` | Task text handed to the agent as the first prompt of a new conversation. |
| `--task-file PATH` | File with the task text (at most 256 KiB); exclusive with `--task`. |

### Start, stop, resume

| Command | Purpose |
| --- | --- |
| `smith start [NAME\|N]` | Start the runtime and the configured primary agent. |
| `smith stop [NAME\|N]` | Stop the runtime; data and identities stay. A sandbox `up` created from a bound folder is first compared with its local checkouts, for the purge guard of `destroy`. |
| `smith resume [NAME\|N]` | Resume a sandbox: start a stopped runtime and continue the same conversation. |
| `smith pause [NAME\|N]` | Freeze the runtime; SSH, the agent and every pane stop until unpause. |
| `smith unpause [NAME\|N]` | Thaw a paused runtime; clients reconnect on their own. |

`[NAME|N]` is a name, a number within the project context, or nothing when the context project has
exactly one sandbox (see [project context](#project-context-smith-up-smith-init)).

`smith stop` flags. A sandbox `up` created from a bound folder is first compared with its local checkouts
(ADR-0019); the stop never waits on that.

| Flag | Meaning |
| --- | --- |
| `--all` | Stop every running or paused sandbox on the host, after a confirmation; the others are listed as skipped. Excludes `NAME\|N`. |
| `--yes` | Skip the confirmation of `--all`. Only with `--all`. |

`smith resume`, `smith pause`, `smith unpause` flags:

| Command | Flag | Meaning |
| --- | --- | --- |
| `resume` | `--all` | Resume every stopped, failed or paused sandbox on the host; the running ones are listed as skipped. |
| `pause` | `--all` | Pause every running sandbox on the host, after a confirmation; the others are listed as skipped. |
| `pause` | `--yes` | Skip the confirmation of `--all`. Only with `--all`. |
| `unpause` | `--all` | Unpause every paused sandbox on the host; the others are listed as skipped. |

`smith start` flags. The sandbox's repositories are cloned into `/workspace` at the first start; a task
given here replaces the recorded one and reaches the agent as the first prompt of a new conversation,
while a resumed conversation keeps it for the next fresh one.

| Flag | Meaning |
| --- | --- |
| `--all` | Start every stopped or failed sandbox on the host; the others are listed as skipped. Asks nothing. Excludes `NAME\|N`, `--task`, `--task-file` and `--auth-profile`. |
| `--auth-profile ALIAS` | Explicit auth profile for the agent (must be granted to the sandbox's project). |
| `--no-agent` | Bring up SSH, Herdr and the editor-ready environment without the agent. |
| `--task STRING` | Task text handed to the agent as the first prompt of a new conversation. |
| `--task-file PATH` | File with the task text (at most 256 KiB); exclusive with `--task`. |

### Every sandbox at once: `--all`

`--all` (ADR-0024) on `start`, `stop`, `resume`, `pause`, `unpause`, `upgrade`, `agent stop`,
`agent resume` and `destroy` acts on every sandbox on the host (on the workstation with `--remote`),
whatever the project context; the header says `every sandbox on this host`. It excludes a `NAME|N`
argument (invalid input). The command lists the sandboxes (`NAME PROJECT RUNTIME AGENT ACTION NOTE`
on stdout), skips those its operation does not apply to (a skip is not a failure), and sends the rest
one at a time through the same path as the single-sandbox command; `stop` keeps the comparison with
the local checkouts. Each sandbox gets its own outcome line, then a summary; a failure does not stop
the others, and the exit status is the category of the first failure. `--json` prints one report
(`kind: bulk`, an `outcome` of `done`, `skipped`, `failed` or `rolled_back`, the `error` and the
single command's `result` per sandbox) and no second error envelope.

| Command | Takes | Asks first |
| --- | --- | --- |
| `start --all` | stopped or failed runtimes | no |
| `stop --all` | live runtimes: running, paused, in transition | yes |
| `resume --all` | stopped, failed (started) and paused (unpaused) runtimes | no |
| `pause --all` | running runtimes | yes |
| `unpause --all` | paused runtimes | no |
| `agent stop --all` | running runtimes whose agent runs | yes |
| `agent resume --all` | running runtimes whose agent is stopped, failed or never started | no |
| `upgrade --all` | running or stopped runtimes not yet on the target image | with `--apply` |
| `destroy --all` | every sandbox; the same as `smith prune --all --apply` | yes |

The commands that ask list the sandboxes and ask `[y/N]` on a terminal (`destroy --all --purge` wants
`all` typed out); without a terminal, and in `--json` mode, they refuse (`precondition_failed`) unless
`--yes` is given. Of the lifecycle commands only these have `--yes`, and it needs `--all` (`destroy --yes` also skips the
purge confirmation of one sandbox, as before).

```bash
smith stop --all                     # list, ask, stop everything that runs
smith resume --all                   # bring them back, same conversations; asks nothing
smith upgrade --all --image REF      # one preflight table, nothing changed
smith upgrade --all --image REF --apply --yes
smith destroy --all --purge          # = smith prune --all --purge --apply, after typing "all"
```

### `smith destroy`

`smith destroy [NAME|N] [flags]` — remove the runtime; with `--purge` also delete data, grants and the SSH identity. The sandbox is named, or chosen from the project's sandboxes on a terminal; it is never inferred.
The sandbox is always named (a number within the project context is accepted), never inferred. `--all`
instead names every sandbox on the host explicitly and is the same operation as `smith prune --all --apply`
(the same report, confirmation and purge guard); `smith prune --all` lists the same sandboxes first.

| Flag | Meaning |
| --- | --- |
| `--all` | Remove every sandbox on the host, the same as `smith prune --all --apply`. Excludes `NAME\|N`. |
| `--purge` | Delete persistent data, grants and identity. |
| `--yes` | Skip the interactive confirmation of `--purge` and of `--all`. |
| `--discard-unfetched` | Purge a sandbox created from a local folder even when its commits or uncommitted changes never came back with `smith fetch`. Refused without `--purge`. |

On a terminal the list of the project's sandboxes preselects nothing, and the choice is confirmed (yes/no, default no) before the runtime goes; `--purge` then asks for the name to be typed. The sandbox is destroyed only while its runtime is stopped.

For a sandbox `up` created from a bound folder, `--purge` refuses while the sandbox holds commits the
local checkouts lack, uncommitted changes, or was not compared with the checkouts since it last ran (the
comparison happens in `smith stop` and in `smith fetch`); `smith fetch N` or `--discard-unfetched` resolves it.

### `smith prune`

`smith prune [flags]` — stop and remove every sandbox of a project, or of the whole host with `--all` (ADR-0022).
`smith destroy --all` runs `prune --all --apply` (ADR-0024).
The scope is always explicit: `--project NAME`, the [project context](#project-context-smith-up-smith-init)
(`SMITH_PROJECT` or the folder's binding), or `--all` for every sandbox on the host, sandboxes without a project
included. With none of them prune refuses (invalid input). Without `--apply` it only lists the sandboxes, with
their project, runtime state, the action and the purge guard (`NAME PROJECT RUNTIME ACTION NOTE`).

With `--apply` each sandbox goes the way of `smith stop` and then `smith destroy`: a running or paused runtime is
stopped first (a sandbox `up` created from a bound folder is compared with its checkouts right before the stop),
then removed; with `--purge` its data, grants and SSH identity are deleted too. The purge guard of `destroy --purge`
applies per sandbox: a sandbox whose work never came back is skipped and left as it was, the others continue.
A failure on one sandbox does not stop the rest; every sandbox gets its own outcome line, and the exit status is
the category of the first skipped or failed sandbox (`precondition_failed` for a guard refusal). `--apply` asks
first on a terminal (yes/no for runtimes only; for `--purge` the project name, or `all` with `--all`, typed out)
and refuses without a terminal, and in `--json` mode, unless `--yes` is given. Leftover resources stay for `smith gc`.

| Flag | Meaning |
| --- | --- |
| `--project STRING` | Remove only this project's sandboxes (default: the project context). |
| `--all` | Remove every sandbox on the host, of every project and of none. Excludes `--project`. |
| `--apply` | Stop and remove the listed sandboxes instead of only listing them. |
| `--purge` | Also delete persistent data, grants and identity, as `smith destroy --purge` does. |
| `--yes` | Skip the interactive confirmation of `--apply`. |
| `--discard-unfetched` | With `--purge`, also purge sandboxes created from a local folder whose commits or uncommitted changes never came back with `smith fetch`. Needs `--purge`. |

```bash
smith prune                          # list this project's sandboxes and what --apply would do
smith prune --apply                  # stop them and remove their runtimes; data stays
smith prune --all --purge --apply    # delete every sandbox on the host, after typing "all"
```

### `smith upgrade`

`smith upgrade NAME [flags]` — move one sandbox to a new image and prove that it comes back.
With `--all` every running or stopped sandbox on the host is checked and the preflights are shown in one
table; a sandbox that already runs the target image is skipped. `--all --apply` asks first, then upgrades
the sandboxes one at a time, each with its own backup and rollback; a rolled-back sandbox is reported as
such and the others go on.

| Flag | Meaning |
| --- | --- |
| `--all` | Check, or with `--apply` upgrade, every running or stopped sandbox on the host, one at a time. Excludes `NAME`. |
| `--apply` | Run the upgrade instead of only reporting the preflight. |
| `--image STRING` | New image reference; without it the sandbox's current reference is resolved again. |
| `--no-agent` | Bring the sandbox back without the agent; the smoke check then covers the runtime only. |
| `--no-backup` | Skip the pre-upgrade export. |
| `--yes` | Skip the confirmation of `--all --apply`. Only with `--all`. |

## Sandbox inspection

| Command | Purpose |
| --- | --- |
| `smith list` | List sandboxes; in a project context only that project's, with an `N` column. |
| `smith inspect [NAME\|N]` | Show the full state of a sandbox, in sections; identifiers and diagnostics with `-v`. |
| `smith stats` | Show what each sandbox is allowed and what it currently uses. |
| `smith egress log [NAME\|N]` | Show which hosts a sandbox reached through the egress proxy and which requests were refused. |
| `smith info` | Show daemon and backend information. |
| `smith version` | Print the smith version and, when smithd answers within three seconds, the daemon's version; a note says when the two differ. |

`smith list` flags: `--all` lists every sandbox, not only the context project's; `--project STRING` lists
only that project's sandboxes. The filter applies to `--json` too. A ` *` after a name marks a sandbox
that runs an older image than its image reference names now, as after an image refresh (`older_image` in
`--json`); one line under the table says so and points at `smith upgrade --all`. A second line appears only
when the daily image refresh has been failing for more than two days (ADR-0027 D4.1).

`smith logs [NAME|N] [flags]` — show the bounded runtime output of a sandbox.

| Flag | Meaning |
| --- | --- |
| `--limit INT` | Maximum bytes to read from each stream. Default `262144`. |

`smith egress log [NAME|N] [flags]` — show what `smith-egress` recorded for one sandbox: every
request with the proxy's decision (`allow` or `deny`) and, for a refusal, the reason, and for
every connection that ended (`close`) its bytes in and out and its duration. smithd reads the
audit log (`/var/log/smith/egress-audit.jsonl` and its rotations), so the command needs
no access to the file. The log holds hosts and ports, and for a plain `http://` request its
method and path (in `--json` as `detail`); never a header, a query string or a token.
`smith egress` itself is only the group; `log` is its one command.

| Flag | Meaning |
| --- | --- |
| `--denied` | Only the requests the proxy refused. |
| `--since STRING` | Start of the window: a period back from now (`30m`, `24h`, `7d`) or an RFC 3339 time. Default: the last start of the sandbox's runtime. Not with `--all`. |
| `--all` | Everything the audit log still holds for the sandbox instead of its last run. Not with `--since`. |
| `--limit INT` | How many of the newest records to show, 1 to 1000. Default `200`. A note under the table says when records were left out. |
| `--hosts` | One row per host and port instead of the records: requests allowed and denied, bytes in and out, the time and the decision of the last request. Covers the whole window, whatever `--limit` says. |
| `-f`, `--follow` | Keep printing new records until interrupted; asks smithd every two seconds. Not with `--hosts` or `--json`. |

`--json` prints the records, the per-destination sums (`destinations`), the applied start of the
window (`since`), how many records the window holds (`matched`) and whether the list was cut
(`truncated`). An explicit `smith inspect` adds a note when the proxy refused requests of the
sandbox since its runtime started, with the hosts and this command. The command needs a host
installed with a build that has it: `smith install` gives the log directory the control group
(mode 2750, `smith-egress:smith-control`), and records written before that stay readable by
root only, which the command says in a note. A daemon without the proxy (a development daemon)
answers `precondition_failed`.

## Access and connections

| Command | Purpose |
| --- | --- |
| `smith ssh [NAME\|N] [-- COMMAND...]` | Open a shell in a running sandbox through the pinned SSH alias. As with `ssh`, the words after `--` are joined into one command line for the sandbox user's login shell: pass a compound command as one quoted argument, `smith ssh 1 -- 'cd /workspace && make test'`; `smith ssh 1 -- sh -c 'a; b'` runs only `a` under `sh -c`. |
| `smith attach [NAME\|N]` | Attach to the sandbox's terminal (Herdr TUI: native client or SSH fallback; herdr-core: over SSH, or the local hc with `--native`); a stopped sandbox is resumed first, a paused one unpaused. |
| `smith code [NAME\|N]` | Open the sandbox workspace in VS Code through Remote-SSH. |
| `smith forward NAME\|N LOCAL[:REMOTE]` | Forward a local loopback port to a port inside the sandbox while this command runs. |
| `smith ssh-config` | Write the Smith-managed `ssh_config` and `known_hosts` for the reachable sandboxes. |

### Shared SSH-alias flags

`ssh`, `attach`, `up`, `code`, `forward`, `ssh-config` and `remote sync` share this set. Not every
command carries all of them — `remote sync` has no gateway flags.

| Flag | Meaning |
| --- | --- |
| `--alias-prefix STRING` | Prefix of the sandbox aliases. Default `smith-`. |
| `--config-file STRING` | Managed `ssh_config` file to write. Default `~/.ssh/smith.conf`. |
| `--identity STRING` | Device private key referenced from the aliases. Default `~/.ssh/id_ed25519_smith`. |
| `--identity-agent STRING` | SSH agent socket to ask for the device key (default: detected when the private key is not on disk). |
| `--known-hosts STRING` | Managed `known_hosts` file to merge into. Default `~/.ssh/smith_known_hosts`. |
| `--gateway-host STRING` | Jump host name for the gateway variant (default from the remote registry). |
| `--gateway-port INT` | Jump host SSH port. |
| `--gateway-user STRING` | Gateway account (default from the daemon). |

A sandbox created with `--terminal herdr-core` (ADR-0038) is attached over SSH to the agent's terminal (`herdr-core attach primary`; `ctrl+\` detaches), or to herdr-core's terminal picker when the agent is not running; `--ssh` and `--on-mismatch` change nothing for it. With `--native` the local hc attaches instead (`hc attach NAME/primary`), which needs the sandbox as a machine of the local hc: the machine sync adds it (`smith herdr sync`), and the attach adds nothing by itself. Without the agent running there is no terminal to attach to natively.

`smith attach` adds:

| Flag | Meaning |
| --- | --- |
| `--native` | Insist on the native Herdr client even inside a local Herdr pane (needs `allow_nested = true` in Herdr's config); for a herdr-core sandbox: attach with the local hc instead of over SSH. |
| `--ssh` | Always run the Herdr UI over SSH instead of the native remote client. |
| `--on-mismatch STRING` | What to do when the local Herdr client cannot attach natively to the sandbox's version: `ssh-fallback` (default) or `fail`. The same version always attaches; different versions attach when both are Herdr 0.9.0 or newer (ADR-0027 D1). |
| `--no-resume` | Do not resume a stopped sandbox or unpause a paused one before attaching; fail instead (`attach` only). |

`smith ssh-config` adds `--stdout` — print the rendered files instead of writing them.

## `smith herdr` — Herdr machines

`smith herdr` — show the sandboxes as machines in the local Herdr clients, `herdr` and `hc`.
Every interactive sandbox is a machine in the operator's own client on this device, named
after the sandbox and reached through its `smith-NAME` alias. One sync and one switch cover
both clients; each sandbox is a machine of the client of its terminal, for the clients that
are installed here.

A Herdr TUI sandbox is a saved machine of the local herdr (ADR-0028): enabled while it runs,
disabled while it does not (stopped, paused, or its runtime removed by `destroy` or
`prune --apply` without `--purge`), and removed when the sandbox is deleted with `--purge`.

A herdr-core sandbox is a machine of the local hc, which the Herdr app shows as well
(ADR-0038 D8): added when the sandbox first runs and removed when it is deleted with
`--purge`. Nothing is done to it at a stop or a start: herdr-core shows a machine whose
sandbox does not run as `unreachable` and reconnects by itself. The add is `hc machine add`
without a terminal and without `--install`, so hc decides whether the two versions can talk
and never copies a build into the sandbox. An add that hc refused for a reason that lasts
(the name is taken, the core is already a machine under another target, the sandbox has no
hc this one can talk to) is a note once; the sync that follows other commands does not try
it again while neither side changed, and `smith herdr sync` does. A sandbox created again
under the same name has another core, and its machine is replaced. With no herdr-core
sandbox and no machine of Smith's, the sync does not call hc at all (any hc call starts the
operator's core).

`create --start`,
`start`, `stop`, `resume`, `pause`, `unpause`, `destroy`, their `--all` forms,
`prune --apply`, `up`, `attach`, `ssh`, `ssh-config` and `remote sync` keep the machines in
step on their own and never fail because of them; a command that writes the managed
`ssh_config` with another `--config-file` or `--alias-prefix` leaves the clients alone. Machines
that are not Smith's are never touched: Smith changes only the machines it added itself,
which the device records in `~/.local/state/smith/herdr-machines.json` (herdr) and
`~/.local/state/smith/herdr-core-machines.json` (hc); a machine the
operator added under a `smith-` alias name is left alone and named by `smith herdr sync`.
The first Herdr sync with a record takes over the machines the earlier alias rule owned, once,
and says so (ADR-0028, amendment of 2026-10-24).

| Command | Purpose |
| --- | --- |
| `smith herdr sync` | Bring the machines of herdr and hc in step with the sandboxes now, and say why a sandbox is left out. Needs a local herdr with saved machines (Herdr 0.9 or newer) or a local hc (herdr-core), and the `Include` of `~/.ssh/smith.conf` in `~/.ssh/config`. A running Herdr TUI sandbox is added when the local herdr can work with the sandbox's: the same version, or Herdr 0.9.0 or newer on both sides (ADR-0027 D1). A running herdr-core sandbox is added by `hc machine add`. Running sandboxes whose client is not installed on this device are named. With `--json` the hc half is the `herdr_core` member of the `herdr_sync` document. |
| `smith herdr on` | Turn the machine sync on for this device and sync now. |
| `smith herdr off` | Remove the sandboxes from the local herdr and hc and stop syncing them on this device. |

The three commands have no flags of their own. The sync is on by default wherever a local
herdr or hc is installed; `smith install --client` reports it without asking, `smith doctor`
has a row per client, and `smith uninstall --client` removes the sandboxes' machines of both
with the other client files.

## Local repositories: `smith fetch`

`smith fetch [NAME|N] [flags]` — bring the agent's work back from a sandbox that `smith up` created
from a bound folder (ADR-0019). For a git checkout, every sandbox branch lands in
`refs/remotes/smith-<sandbox>/` of the checkout it came from, over the sandbox's SSH alias; no remote is
added to `.git/config`, no local branch moves, the working tree is not touched. Merge, cherry-pick or diff
from there, e.g. `git merge smith-app-1/main`. Uncommitted changes inside the sandbox do not travel; the
command names the repositories that have them. For a folder without git, the sandbox's state of the
folder is written to `<folder>.smith-<sandbox>/` next to it, never over the original: files the original
already has are copied locally, the rest is downloaded with the rules of `smith get` (no links, files
`0600`, nothing executable, 2 GiB cap). Each fetch replaces that directory, and only when an earlier fetch
wrote it; compare with `diff -ru <folder> <folder>.smith-<sandbox>`. A stopped sandbox is started without
its agent for the fetch and stopped again, a paused one unpaused and paused again. `--json` reports the
fetched refs per repository and the changed, new and deleted files per folder. Takes the
[shared SSH-alias flags](#shared-ssh-alias-flags), including the gateway ones.

`smith destroy N --purge` refuses a sandbox whose work never came back (branch tips the checkouts lack,
or folder files that differ from what the last transfer or fetch brought) until `smith fetch N` or
`--discard-unfetched`.

The record of which local folder each sandbox came from is kept by the operator's client in
`~/.local/state/smith/local-repos.json` (`$XDG_STATE_HOME` respected, `SMITH_LOCAL_REPOS`
overrides the path).

## Files: put, get

Copy files into and out of a **running interactive** sandbox over SFTP (ADR-0016, phase F1).
Both commands refresh the managed `ssh_config` like `smith ssh`, drive the system `sftp` in
batch mode against the sandbox alias (relay, pinned host key, `dev` user), and report only
metadata (size, SHA-256) to the daemon; `smith inspect NAME` lists the last 20 transfers.
Stopped sandboxes are refused with a precondition error until phase F2.

```mermaid
flowchart LR
    OP["smith put / get"] -->|"path rules, before any connection"| V{"valid?"}
    V -->|"no"| E["invalid_input, exit 2"]
    V -->|"yes"| P["preflight: ls -lan of the parent<br/>(symlinks, sizes, existing targets)"]
    P --> T["sftp -F managed-config -b - alias"]
    T --> R["sandbox.transfer.record<br/>metadata only"]
```

| Command | Purpose |
| --- | --- |
| `smith put NAME\|N LOCAL... --dest PATH` | Copy local files into a running sandbox over SFTP through the pinned SSH alias. |
| `smith get NAME\|N PATH... --out LOCALDIR` | Copy files out of a running sandbox over SFTP into a local directory. |

Path rules, enforced client-side before anything connects: a relative sandbox path is taken
under `/workspace`; an absolute one must lie under `/workspace` or `/home/dev`; empty paths,
`..` segments, NUL, control characters and the characters `\ * ? [ { }` (which the sftp batch
grammar cannot carry literally) are refused.

`smith put` adds:

| Flag | Meaning |
| --- | --- |
| `--dest STRING` | Target path in the sandbox: relative to `/workspace`, or absolute under `/workspace` or `/home/dev` (required). With one `LOCAL`, `--dest` names the target itself (a file lands inside `--dest` when that already is a directory); with several `LOCAL`s or a trailing slash it is the directory they go into. |
| `--mode STRING` | Octal permission bits for the uploaded files. Default `0600`; directories always get `0700`. Setuid, setgid and sticky bits are refused. |

`smith get` adds:

| Flag | Meaning |
| --- | --- |
| `--out STRING` | Local directory to download into (required; created `0700` when missing). Nothing outside it is touched. |
| `--max-bytes STRING` | Refuse downloads whose total exceeds this size, e.g. `500MiB`. Default `2GiB`. Known sizes are refused before the download; a tree that outgrows the cap while downloading is stopped and removed. |

Both commands share, besides the [SSH-alias flags](#shared-ssh-alias-flags):

| Flag | Meaning |
| --- | --- |
| `--force` | Overwrite an existing file, or merge into an existing directory, at the target. Without it an existing target is a `conflict` (exit 4). |
| `--recursive` | Allow directories and copy them with their contents. Symbolic links inside a tree are skipped in both directions. |
| `--via STRING` | Transport: `ssh` (SFTP through the sandbox alias) or `control` (not implemented in F1, refused as `invalid_input`). Default `ssh`. |

What `get` does with the result: symbolic links and special files are removed and reported,
files are written `0600` and directories `0700`, nothing is extracted, and a symbolic link
inside the sandbox is refused from the parent listing before any byte is downloaded. Text
output prints one line per transferred file on stdout and a closing step on stderr
(`✓ uploaded 3 files to demo (1.2 KiB, via ssh)`), with a progress bar on a terminal while
the batch runs; `--json` carries the full digests.

## `smith agent` — primary agent control

Control only the primary agent of a running sandbox.

| Command | Purpose |
| --- | --- |
| `smith agent resume [NAME\|N]` | Resume the same conversation in the running environment. |
| `smith agent stop [NAME\|N]` | Stop the primary agent; SSH, Herdr and other processes keep running. |
| `smith agent switch NAME\|N` | Change the auth profile of the primary agent and continue the same conversation; a terminal offers the project's grants when neither `--auth-profile` nor `--default` is given. |
| `smith agent rotation [NAME\|N] on\|off\|project` | Set whether account rotation moves this sandbox's agent: `on` or `off` over the project's setting, or `project` to follow it. |

### Account rotation

Account rotation (ADR-0026 D8) moves an agent whose claude.ai login runs full to another login
its project is granted, at the end of a turn: smithd restarts the agent there with `--resume`,
so the conversation goes on. A turn a usage limit interrupted moves at once and is continued
with a fixed prompt; when every login is at its limit the sandbox waits for the first reset and
continues, on the same login if that one is back first. Three continues in a row that hit the
limit again stop rotation for the sandbox until a turn ends normally. Rotation acts only on an agent
between turns, as its last hook event shows; a forced move needs smithd's own usage reading or the
agent's own stop at a limit, never a sandbox's statusline alone. A failed move starts the agent again
on its login and leaves the sandbox alone for ten minutes. It is off unless a project turns it on with
`smith project set NAME --rotation on`, and a project with one login has nowhere to rotate to.
Turning it on prints a warning: Account rotation is in a gray zone of Anthropic's terms of use: it moves an agent between claude.ai logins without a person in between, and Anthropic can limit or close an account for it. Smith leaves it off and warns when you turn it on; you use it at your own risk. The
settings, the most specific first:

| Where | Command | Default |
| --- | --- | --- |
| Sandbox | `smith agent rotation [NAME\|N] on\|off\|project`, or `--rotation on\|off` on `create` and `up` | the project's |
| Project | `smith project set NAME --rotation on\|off`, `--auto-continue on\|off`, `--rotation-strategy best\|consume-first` | off, on, best |
| Login | `smith auth set ALIAS --rotation on\|off`: off means rotation never moves an agent onto the login; an agent on it still moves off when it fills; its grants stay | on |

`smith project show` lists the pool, `smith inspect` the sandbox's setting, its last move and
the continues, and `smith usage` a sandbox that waits for a reset or stopped continuing.

`smith agent stop` flags:

| Flag | Meaning |
| --- | --- |
| `--all` | Stop the agent of every running sandbox on the host, after a confirmation; the others are listed as skipped. Excludes `NAME\|N`. |
| `--yes` | Skip the confirmation of `--all`. Only with `--all`. |

`smith agent resume` flags:

| Flag | Meaning |
| --- | --- |
| `--all` | Start the agent of every running sandbox on the host whose agent is stopped; the others are listed as skipped. Asks nothing. Excludes `NAME\|N`, `--auth-profile` and `--new-conversation`. |
| `--auth-profile ALIAS` | Explicit auth profile for the agent (must be granted to the sandbox's project). |
| `--new-conversation` | Abandon the recorded conversation and start a fresh one; the old agent state is left in place, not deleted. |

`smith agent switch NAME|N [--auth-profile ALIAS \| --default]` flags:

| Flag | Meaning |
| --- | --- |
| `--auth-profile ALIAS` | Target profile alias (must be granted to the sandbox's project). |
| `--default` | Drop the sandbox override and resolve the project default again. |
| `--dry-run` | Show the plan without stopping anything or reading a credential. |
| `--force` | Interrupt a busy agent after the grace period. |
| `--resume` | Start the agent after rebinding when it is stopped in a running sandbox. |

## `smith auth` — auth profiles

Manage auth profiles: who pays for an agent's inference and through which route.
Profile aliases must match `^[a-z0-9][a-z0-9-]{0,47}$` — lowercase letters, digits
and `-`, up to 48 characters. No dots, no `@`, no uppercase.

| Command | Purpose |
| --- | --- |
| `smith auth add [ALIAS]` | Register a profile and import its credential. On a terminal the command asks for what it was not given: the alias, the profile type (when no flag hints at one), then the credential form of a claude-subscription or the forge of a git-forge; a typed `--type` keeps the documented defaults. A gateway's `--base-url` is asked whenever missing; without `--model` the command asks the gateway which models the key may use (one GET of `/v1/models` through smithd's own egress token) and lets you pick a model per role, or type them. `--upstream aws-bedrock` turns Claude Code's experimental betas off for the route (T-0027). A gateway profile is one key with a route per protocol (ADR-0032 D1): `--type anthropic-gateway` creates the Claude Code route, `--type openai-gateway` the Codex route (the OpenAI API at `https://api.openai.com/v1` or a gateway speaking its Responses API, `--model primary=NAME` only), `--type gateway --protocol P` names the protocol itself; `smith auth route add` gives the profile the other route later. |
| `smith auth route add ALIAS PROTOCOL` | Give a gateway profile a route for one more protocol (`anthropic-messages` or `openai-responses`): `--base-url` and the `--model` map of its roles; the agent of the new protocol gets the profile as its global default when it has none. On a terminal the base URL and the models are asked when missing. |
| `smith auth route set ALIAS PROTOCOL` | Change a route: `--base-url`, `--model`, `--upstream`, `--disable-experimental-betas`/`--keep-experimental-betas` (Anthropic route only). A new base URL, model map or upstream moves the profile's metadata revision, so every project granting it approves it again. |
| `smith auth route remove ALIAS PROTOCOL` | Take a route off a gateway profile; the agent of that protocol loses the profile as its global default. The last route stays: remove the profile instead. |
| `smith auth import ALIAS` | Replace the credential of a profile (rotation); running agents keep the old one until restarted, running sandboxes get a rotated git token at once. A claude-subscription login signs in again (`--email`, `--sso`); a codex-subscription runs `codex login` again or shares the host's login with `--from-host`, and the previous login is revoked. |
| `smith auth list` | List profiles (never credentials). |
| `smith auth inspect ALIAS` | Show a profile's metadata, secret generation and bindings. |
| `smith auth check ALIAS [--probe]` | Validate a profile locally: metadata, secret availability, route shape; for a gateway also whether the egress allowlist admits its host and whether the configured and project start models are role names or models of its map (no provider call). `--probe` adds one call to a gateway route: GET `/v1/models` with the profile's key through smithd's own egress token, reported as the rows `reachable`, `credential` (200 against 401 and 403), `models` (every role of the map in the gateway's list) and `start-model` (the configured and project start models against that list). |
| `smith auth rename ALIAS NEW_ALIAS` | Rename a profile; grants and bindings follow its stable id. |
| `smith auth set ALIAS` | Change a profile's settings: the git identity or signing key of a git-forge profile, the rotation of a claude.ai login, the experimental betas of a gateway. |
| `smith auth signing-key ALIAS` | Print the public commit signing key of a git-forge profile to stdout, nothing else, to add it to the forge account by hand (ADR-0035). `--json` gives the key with its fingerprint and registration. |
| `smith auth enable ALIAS` | Allow new launches with the profile. |
| `smith auth disable ALIAS` | Refuse new launches with the profile (does not revoke the credential upstream). |
| `smith auth remove ALIAS` | Remove a profile and its stored credential; a claude.ai login is also revoked at Anthropic, other credentials only locally. |

`smith auth add [ALIAS] [--type claude-subscription|codex-subscription|anthropic-gateway|openai-gateway|gateway|git-forge]` flags:

| Flag | Meaning |
| --- | --- |
| `--type STRING` | Profile type: `claude-subscription` (default), `codex-subscription`, `anthropic-gateway`, `openai-gateway`, `gateway` (with `--protocol`) or `git-forge`; asked on a terminal when no flag tells. |
| `--protocol STRING` | Gateway: the protocol of its first route, `anthropic-messages` (Claude Code) or `openai-responses` (Codex); implied by `--type anthropic-gateway` and `openai-gateway`, required with `--type gateway` (asked on a terminal). |
| `--credential STRING` | claude-subscription: `login` (default; sign in to claude.ai in the browser, smithd refreshes it) or `setup-token` (paste a token that `claude setup-token` printed). |
| `--from-host` | claude-subscription login: take over the claude.ai login Claude Code holds on this machine instead of signing in again; asks first, and Claude Code here then needs `/login`. codex-subscription: share the login Codex holds here (`$CODEX_HOME` or `~/.codex/auth.json`) instead of signing in again; asks first, and Codex here keeps working. |
| `--email STRING` | claude-subscription login: pre-fill this email address on the claude.ai login page. |
| `--sso` | claude-subscription login: force the SSO login flow. |
| `--account-label STRING` | Declared account label (not proof of identity). |
| `--base-url STRING` | Gateway base URL (https; gateway types only). For an `openai-responses` route the one Codex appends `/responses` to, for example `https://api.openai.com/v1`. |
| `--model ROLE=NAME` | Gateway model map (repeatable; roles `primary`, `opus`, `sonnet` and `haiku` for an Anthropic route, `primary` for an OpenAI route); on a terminal without it the command asks the gateway for its models and lets you pick. |
| `--secret-stdin` | Read the credential from stdin instead of the terminal prompt. Not for a login: with `claude-subscription` it needs `--credential setup-token`, and a `codex-subscription` signs in through `codex login` only. |
| `--set-default` | Make the new profile the global default of its agent even when the agent already has one; the first profile of an agent becomes the default without it. Refused for `git-forge`. |
| `--upstream STRING` | Administrator-declared upstream, for example `aws-bedrock`, which also turns the experimental betas off unless `--keep-experimental-betas`. |
| `--disable-experimental-betas` | Gateway: every launch sets `CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1`, so Claude Code sends none of its beta fields and headers to the gateway (the default with `--upstream aws-bedrock`). |
| `--keep-experimental-betas` | Gateway: keep Claude Code's beta fields on although `--upstream` is `aws-bedrock`. |
| `--host STRING` | git-forge: `github`, `gitlab` or the host name of a self-hosted forge (must be on the egress allowlist). Default: the host of the `--repo` URLs, else `github.com`. |
| `--repo URL` | git-forge: repository the token must reach, as a clone URL (https or ssh form; repeatable, optional); listed on the form and verified for push access. |
| `--repos-from-path DIR` | git-forge: directory of local clones (depth 3); the `origin` URL of each clone on the host is taken as a `--repo`. The path is used for nothing else. |
| `--expires-in STRING` | git-forge: token lifetime in days, 1-366; `none` is refused. Default `365`. An expiry the forge reports for the token takes precedence. |
| `--allow-workflows` | git-forge (GitHub): request the Workflows write permission so pushes may change `.github/workflows`. Default from `auth.git_forge.allow_workflows` in `config.yaml` (off). No effect on GitLab. |
| `--no-open` | git-forge: do not open the token page with `xdg-open`. Without it the page opens in an interactive terminal (stdin is a TTY, no `--secret-stdin`) for GitHub and GitLab; the URL is always printed. |
| `--no-signing` | git-forge (GitHub, GitLab): no commit signing key. By default the profile gets an SSH key its sandboxes sign commits with (ADR-0035). |
| `--forge STRING` | git-forge: forge kind of a self-hosted host (`github`, `gitlab`, `generic`) when `--host` does not tell; rarely needed. |
| `--username STRING` | git-forge: username git sends next to the token (default `x-access-token` for GitHub, `oauth2` for GitLab; required for `generic`); rarely needed. |
| `--git-name STRING` | git-forge: name the sandbox's commits carry in repositories on this host (with `--git-email`). Without both flags an interactive terminal asks `Git identity for commits through ALIAS`, proposing your own git identity; `none` leaves the profile without one. |
| `--git-email STRING` | git-forge: email the sandbox's commits carry in repositories on this host (with `--git-name`). |

For `--type claude-subscription` the default form is a claude.ai login (ADR-0026 D1, D2): the
command runs Claude Code's own `claude auth login --claudeai` on this machine in a private,
temporary config directory (the browser opens; `--email` and `--sso` are passed on), reads the
login it leaves there, removes the directory and hands the login to the daemon. The daemon asks
Anthropic whose it is and keeps one live profile per account and organization; your own Claude
Code login is not touched. `--from-host` takes over the login in `$CLAUDE_CONFIG_DIR` or
`~/.claude` instead, under Claude Code's refresh locks, after asking; the daemon refreshes it at
once, so Claude Code on this machine then needs `/login`. A login ends about four weeks after
sign-in; `smith auth import` signs in again. smithd refreshes the access token itself, about 15
minutes before it ends, and writes it into every sandbox whose agent runs with the login; the agent
gets only the access token and the account block in its `CLAUDE_CONFIG_DIR`, never the refresh
token, and no `CLAUDE_CODE_OAUTH_TOKEN` (ADR-0026 D3, D4). `smith auth remove` revokes a login at
Anthropic, and `smith auth import` revokes the previous one after the new one reached the
sandboxes. `--credential setup-token` keeps the earlier behaviour: paste the token of `claude
setup-token`.

For `--type codex-subscription` (ADR-0032 D2 to D5) the command runs Codex's own `codex login` on
this machine with `CODEX_HOME` on a private, temporary directory (the browser opens), reads the
`auth.json` it leaves, removes the directory and hands the file to the daemon, which reads the
account from the tokens' claims; your own Codex login is not touched. `--from-host` shares the
login in `$CODEX_HOME` or `~/.codex/auth.json` instead, after asking; Codex on this machine keeps
working, since a Codex refresh token is not consumed by its use. A sandbox gets the file as it is
in `/home/dev/.codex/auth.json` before every launch and Codex refreshes it there on its own; smithd
keeps its copy. `smith auth remove` revokes the login at its issuer for every copy, `smith auth
import` signs in again and revokes the previous login, and `smith auth check` names the account,
the access token's expiry and the egress hosts a Codex sandbox needs (`chatgpt.com`,
`ab.chatgpt.com`, `auth.openai.com`, `*.oaiusercontent.com`). A sandbox must never run `codex
logout`, which revokes the login everywhere.

The first profile `auth add` creates for an agent becomes that agent's global default, and the command
says so (`claude-work: made the global default for claude (first profile for the agent)`); later profiles
leave the default alone unless `--set-default` is given (ADR-0018 D10).

`smith auth route add|set ALIAS PROTOCOL` flags:

| Flag | Meaning |
| --- | --- |
| `--base-url STRING` | Route base URL (https); for an `openai-responses` route the one Codex appends `/responses` to, for example `https://api.openai.com/v1`. |
| `--model ROLE=NAME` | Model map (repeatable); roles `primary`, `opus`, `sonnet` and `haiku` for an `anthropic-messages` route, `primary` for an `openai-responses` route. |
| `--upstream STRING` | Administrator-declared upstream, for example `aws-bedrock` (on `add` it also turns the experimental betas off). |
| `--disable-experimental-betas` | `anthropic-messages` route: every launch sets `CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1`. |
| `--keep-experimental-betas` | `set` only: turn the experimental betas back on. |

A gateway profile is one key (ADR-0032 D1). Its routes say how each agent talks to what the key opens: the `anthropic-messages` route is Claude Code's, the `openai-responses` route is Codex's. `auth list` shows a profile with one route as `anthropic-gateway` or `openai-gateway` and one with both as `gateway`; `inspect` and `check` prefix the rows of several routes with the protocol; `project auth allow` without `--agent` grants a profile to every agent its routes serve.

For `--type git-forge` the command adds a forge token to the system: it prints the forge's
token page with the form prefilled (GitHub fine-grained token: name, description, expiry,
permissions and, when known, the resource owner; GitLab classic PAT: name, description,
scopes), opens it in an interactive terminal unless `--no-open`, reads the token, verifies it
as the operator and only then stores it. Repositories are optional and exist to verify that
the token reaches them: with `--repo` or `--repos-from-path` each repository is listed on the
form (and in its description) and checked for push access; any repository the token cannot
push to refuses the whole profile. Without repositories Smith verifies only that the token
authenticates (GitHub `/user`, GitLab `/personal_access_tokens/self`): a rejected token
(HTTP 401) refuses, any other answer warns and stores. The token's scope is then whatever was
chosen on the form; GitHub's default there, "All repositories", covers every repository of the
account (or of the organisation chosen as resource owner), and `inspect` and `check` say so for
a profile without a repository list. The GitHub resource owner is derived
from the repository URLs, never from a path or a flag; repositories of several owners refuse
with the groups listed (one profile per owner). A `generic` forge is stored unverified.

A GitHub or GitLab profile also gets an ed25519 SSH key its sandboxes sign commits and tags with
(ADR-0035), unless `--no-signing`. The key is staged into a sandbox next to the token, at
every start, and git signs with it in the repositories whose remote is on the profile's
host; a repository without such a remote stays unsigned. smithd makes the key and keeps the
private half in the secret store next to the token; the public half is profile metadata (`inspect`, `auth
signing-key`). The command registers the public key on the forge account right after the
profile is stored, with the token in hand, when the token may: on GitLab always (the `api`
scope), on GitHub only when the token's resource owner is you and the form was asked for the
account permission "SSH signing keys" (`git_signing_ssh_public_keys=write`, added to the
template URL when no organisation owns the token). A token owned by an organisation cannot
carry account permissions, so for such a profile the command prints the key and the page to
add it on (`https://HOST/settings/ssh/new`, key type Signing Key; GitLab
`/-/user_settings/ssh_keys`, usage type Signing). Registration is best effort: a refusal
prints the manual step and keeps the profile; `auth check` reports `signing`,
`signing-registered` and `signing-identity` without a network call. Signed commits show as
"Verified" on the forge only when the key is on the account and the profile also has a git
identity whose email is on the account.

`smith auth import ALIAS` takes `--secret-stdin` with the same meaning; for a profile that holds
a claude.ai login it signs in again instead (`--email` and `--sso` as for `add`), and the new
login must be of the same account in the same organization. For a git-forge
profile it takes `--expires-in DAYS` (default `365`) for the new token; the template URL is printed
again from the stored metadata (the repository list may be empty), the token is verified like
at add time, and running sandboxes of projects that grant the profile get the rotated token
re-staged without a restart. A signing key that was never registered through a token (made
by `auth set --signing`, or refused by the old token) is registered with the new token when
it may; the template URL then asks for the account permission.
`smith auth remove ALIAS` takes `--force` — remove even when projects or sandboxes still reference the profile.
`smith auth check ALIAS` takes `--probe` — gateway: ask the route for its model list with the profile's key, the only network call of the command.

`smith auth set ALIAS` changes the git identity of a git-forge profile (ADR-0021) or makes
and removes its commit signing key (ADR-0035). Running sandboxes of projects that grant the
profile get a changed identity and a new or removed signing key at once. For a claude.ai login it
sets whether account rotation may move an agent onto it (ADR-0026 D8). For a gateway it turns
Claude Code's experimental betas off or on for every launch through the route (T-0027); the
grants stand, since the flag changes what the agent sends, not whom the profile trusts:

| Flag | Meaning |
| --- | --- |
| `--git-name STRING` | Name the commits carry (with `--git-email`). |
| `--git-email STRING` | Email the commits carry (with `--git-name`). |
| `--no-git-identity` | Remove the git identity of the profile. |
| `--signing` | git-forge (GitHub, GitLab): make an SSH key the profile's sandboxes sign commits with. The daemon never calls a forge: the key is registered at the next `smith auth import ALIAS` when the token may, or by hand on the page the command prints. Alone. |
| `--no-signing` | git-forge: remove the profile's commit signing key; running sandboxes stop signing at once, and the forge-side key is removed by hand (the command names the page). Alone. |
| `--rotation on\|off` | claude.ai login: `on` (default) or `off`; off means rotation never moves an agent onto it, in any project; it stays usable where it is granted. Not together with the git identity flags. |
| `--disable-experimental-betas` | Gateway: every launch sets `CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1` (Bedrock behind a gateway refuses the beta fields). Not together with the other flags. |
| `--keep-experimental-betas` | Gateway: launches send Claude Code's beta fields again (the default). |

Whom a sandbox's commits name (ADR-0021): a repository with a remote on the host of a
granted git-forge profile gets that profile's identity; every other repository gets the
identity the project's profiles share, else your own git identity as `smith create` and
`smith up` read it in the bound folder, else none (the agent then asks). `create` and `up`
print the result (`· git identity: Alice Jones <alice@personal.example> (from ~/.gitconfig)`),
and `smith inspect` shows it. smithd writes it as `~/.config/git/config` in the sandbox on
every start; `~/.gitconfig` and a repository's own configuration stay above it, and an
identity set only in a local checkout's configuration travels with `smith up`.

Commit signing of a sandbox (ADR-0035): for every granted GitHub or GitLab profile with a
signing key, the repositories with a remote on its host sign commits and tags with that
key. A new tag there is a signed tag and takes a message: `git tag NAME -m MESSAGE` (the
message may be empty), a `git tag NAME` without one is refused by git, and `git tag
--no-sign NAME` makes a lightweight tag; the agent is told so at its launch.
`create --start` and `up` print it once the sandbox runs (`· commit signing on github.com:
ssh key SHA256:... (profile gh-acme)`), a `create` without a start says that the key is
staged when the sandbox starts, and `smith inspect` shows one line per host: `signed`, `not
staged` (the profile has a key, the running sandbox does not hold it, commits there are not
signed) or `none` (the profile has no key); a paused sandbox is not checked. A sandbox whose
image was built before commit signing cannot take the key: `create`, `up` and `start` warn,
commits stay unsigned, and a rebuilt image with `smith upgrade NAME` brings signing in. In
the sandbox `git config --global commit.gpgsign false` turns it off, and `git log
--show-signature` verifies the sandbox's own signatures when the profile has a git
identity.

Git-forge profiles and claude.ai logins carry an expiry. For git-forge `smith auth inspect`
shows it and `smith auth check` reports days to expiry (`WARN` below 30, `FAIL` once expired)
plus whether the host is on the egress allowlist, all without a network call. For a login,
`inspect` shows the login state (`active`, `refresh-failing`, `quarantined`, `ended`), the account,
organization, plan, access token validity, the last refresh and the end of the login; `list` shows
the end (with the days left in the last week) or a state that needs `smith auth import`; and `check`
reports the end (`WARN` within 7 days, `FAIL` once ended) and the refresh (`FAIL` when Anthropic
refused the refresh token, which quarantines the login). For the other
profile types the stored profile has no expiry field and `smith auth check` reports `expiry` as `WARN — expiry
unknown; the provider does not expose it`. Rotation is manual, via `smith auth import`, and
is tracked by the secret generation counter.

### `smith auth default`

Global default profile per agent (applies only where the project allows it).

| Command | Purpose |
| --- | --- |
| `smith auth default set AGENT [--profile ALIAS]` | Set the global default profile of an agent; asked on a terminal when `--profile` is not given. |
| `smith auth default clear AGENT` | Remove the global default of an agent. |
| `smith auth default list` | Show global defaults. |

## `smith usage` — usage windows and token history

`smith usage` shows the usage windows of every login profile (ADR-0026 D5): the session
window of five hours, the week over all models and the weeks of single models, each with the
share used, the reset and, for a week, `ahead of pace` when the use runs more than ten points
ahead of an even pace over the seven days. smithd reads them itself, a few times an hour
within the budget of ADR-0026 D9, and takes the session and week windows the sandboxes'
statuslines report in between; the command asks smithd only, never Anthropic, and the `SEEN`
column says where the newest numbers came from and how old they are. Sandboxes whose agent
stopped at a usage limit are listed below with the reset. Profiles with a setup-token or a
gateway key show `n/a`. `smith auth list` has the session and the week in its `USAGE` column,
and `smith auth inspect` every window.

`smith usage --history` shows instead the tokens the agents used over a period (ADR-0026 D6),
for every profile type: input, output, cache reads and cache writes, and the agents' active time
(user and CLI time together). The numbers come from Claude Code's OpenTelemetry exporter in every
sandbox behind `smith-egress`, which smithd receives at `otel.smith.internal:4318`; a sandbox
whose environment, setup secrets or user settings already set up an export of their own
(`CLAUDE_CODE_ENABLE_TELEMETRY`, `OTEL_METRICS_EXPORTER`, `OTEL_EXPORTER_OTLP_*`) has no history.
Grouped by profile, the `COST` column shows an amount only for a gateway profile, marked as an
estimate; a subscription shows tokens, never dollars, and its JSON carries no `cost_usd`. Minute
buckets are kept for 30 days and then summed into days.

| Flag | Meaning |
| --- | --- |
| `--watch` | Show the usage again every 30 seconds until interrupted; not with `--json` or `--history`. |
| `--history` | Show the tokens the agents used over a period instead of the windows. |
| `--since PERIOD` | With `--history`: the period, as hours or days (`24h`, `7d`, `30d`) or any Go duration. Default `7d`. |
| `--by GROUP` | With `--history`: group by `profile`, `project`, `model` or `sandbox`. Default `profile`. |

## `smith project` — trusted projects and grants

Trusted projects and the auth profiles they may use.

| Command | Purpose |
| --- | --- |
| `smith project add NAME` | Register a trusted project with its repositories. |
| `smith project list` | List trusted projects (policy revision, number of repositories, grants, approved repo config). |
| `smith project show NAME` | Show a project's repositories (primary marked `*`), grants, create defaults and approved repo config. |
| `smith project use [NAME]` | Bind a folder to a project, so commands run there act on it; without `NAME` show which project applies here and why. |
| `smith project set NAME` | Set the defaults new sandboxes of the project get (agent, model, agent setup, trust profile, terminal, egress mode, memory limit) and the project's account rotation. |

`smith project add` flags. Repositories are given as `--repo URL[#REF]` (repeatable; `NAME=URL` resolves two
repositories with the same last path segment) or scanned with `--repos-from-path DIR`, whose ssh origins are
rewritten to https; every sandbox created for the project clones them into `/workspace/<name>`. A scan
that found checkouts lists them and asks before they are added, `[y/N]` when it found more than one;
without a terminal, and with `--json`, it needs `--yes`. More than 1024 repositories in one request are
refused unless `--no-repo-limit` is given.

| Flag | Meaning |
| --- | --- |
| `--no-repo-limit` | Accept more than 1024 repositories. |
| `--primary NAME` | Name of the primary repository, whose `.smith.yaml` the project reads (default: the first). |
| `--repo URL[#REF]` | Repository to clone into `/workspace/<name>`: `URL[#REF]` or `NAME=URL[#REF]`, https only (repeatable). |
| `--repos-from-path DIR` | Directory to scan (depth 3) for git checkouts; each origin is rewritten to its https URL. |
| `--requires-workflows` | The project's git token must carry the GitHub Workflows permission; `project auth allow` then refuses a git-forge profile created without `--allow-workflows`. |
| `--yes` | Add the scanned repositories without asking (needed without a terminal). |

### `smith project use`

`smith project use [NAME] [--dir PATH] [--clear]` — write the binding of the folder (default: the working
directory) to `NAME` after checking that the project is registered on the daemon in effect; without
`NAME` print the [project context](#project-context-smith-up-smith-init) that applies and its source;
with `--clear` remove the folder's own binding (a parent folder's binding is named, not removed).

| Flag | Meaning |
| --- | --- |
| `--dir STRING` | Folder to bind or clear (default: the working directory). |
| `--clear` | Remove the binding of the folder. |

### `smith project set`

`smith project set NAME [flags]` — the defaults new sandboxes of the project get (ADR-0018 D2); without any flag a terminal asks which setting to change and for its value (ADR-0030). A flag given
to `create` or `up` always wins; `sandbox_defaults` in the configuration applies to what neither sets. The
model follows the project's default agent: a sandbox created with another `--agent` does not inherit
it. The agent setup applies whatever agent the sandbox runs. The rotation flags set the project's
[account rotation](#account-rotation), which applies to its running sandboxes too.

| Flag | Meaning |
| --- | --- |
| `--agent STRING` | Default agent adapter: `claude`, `codex` or `fake` (checked against the daemon's adapters). |
| `--model STRING` | Default model of the project's agent, passed to it verbatim; with a gateway profile a role name (`opus`, `sonnet`, `haiku`) or one of the profile's models. |
| `--setup STRING` | Default agent setup of new sandboxes of the project, whatever agent they run. |
| `--profile STRING` | Default trust profile: `container-interactive`, `container-headless` or `vm` (`vm-isolated`; needs `backends.qemu.enabled` in the configuration). |
| `--terminal STRING` | Default terminal of new interactive sandboxes: `herdr-tui` or `herdr-core` (without one, `terminal.provider` of the configuration); an existing sandbox keeps the terminal it was created with (ADR-0038). |
| `--egress STRING` | Default egress mode: `allowlist` or `public` (public still needs `egress.mode: public` in the configuration). |
| `--memory-max STRING` | Default per-sandbox memory limit, e.g. `8GiB` (may only tighten the configuration). |
| `--rotation on\|off` | Account rotation of the project's sandboxes across its claude.ai logins (default `off`); in a gray zone of Anthropic's terms of use, at your own risk. |
| `--auto-continue on\|off` | Continue a turn a usage limit interrupted after rotation, when rotation is on (default `on`). |
| `--rotation-strategy STRING` | `best` (default: the login with the most room) or `consume-first` (the login whose week resets soonest first). |
| `--unset FIELD` | Remove a setting: `agent`, `model`, `setup`, `profile`, `terminal`, `egress`, `memory-max`, `rotation`, `auto-continue` or `rotation-strategy` (repeatable). |

### `smith project repo`

The repositories a project's sandboxes clone into `/workspace`. Existing sandboxes keep the list they
were created with; only new sandboxes see a change.

| Command | Purpose |
| --- | --- |
| `smith project repo add PROJECT REPO` | Append a repository (`URL[#REF]` or `NAME=URL[#REF]`) to a project. |
| `smith project repo remove PROJECT NAME` | Remove a repository by its `/workspace` name; removing the primary promotes the first remaining one. |

`smith project repo add` takes `--primary` — make it the primary repository.

### `smith project auth`

Grants, approved repo config and resolution explain.

| Command | Purpose |
| --- | --- |
| `smith project auth allow [PROJECT] [PROFILE...]` | Grant profiles to the project at their current metadata revision; the first grant for an agent becomes that agent's project default. A gateway with routes for both protocols is granted to `claude` and `codex` at once unless `--agent` narrows it (ADR-0032). A git-forge profile is granted to the sandbox as a whole (shown as `*`). Without `PROJECT` the folder's project; without `PROFILE` a terminal offers the profiles not granted yet, to tick. |
| `smith project auth revoke [PROJECT] [PROFILE...]` | Remove grants; bound sandboxes fail closed at their next launch. Revoking the default promotes the only remaining grant of the agent. Without `PROJECT` the folder's project; without `PROFILE` a terminal offers the grants, to tick. |
| `smith project auth apply PROJECT --file PATH` | Approve a repo `.smith.yaml` snapshot for future bindings (existing sandboxes are not rebound). |
| `smith project auth explain PROJECT` | Show how the profile for an agent would be resolved and authorized. |

The profiles are the positional arguments after the project of `allow` and `revoke`, one or more; the former `--profile` flag
is gone. Both print a note when a default was set or moved on its own
(`PROFILE: made the project default for AGENT ...`).

| Flag | Applies to | Meaning |
| --- | --- | --- |
| `--agent NAME` | `allow`, `revoke`, `explain` | Agent adapter the grant applies to. On `allow` and `revoke` it is inferred from the profile type (`claude` for `claude-subscription` and `anthropic-gateway`); an explicit value is an override for a profile type that could serve several agents; refused for a git-forge profile, whose grant applies to the whole sandbox (`*`). `explain` defaults to `claude`. |
| `--default` | `allow` | Move the project default for the agent to this profile. The first grant for an agent is the default without it, and running `allow` again for a granted profile approves its current revision and keeps its default. |
| `--file PATH` | `apply` | Path to the repo's `.smith.yaml`. |
| `--auth-profile ALIAS` | `explain` | Simulate an explicit `--auth-profile` override. |

## `smith setup` — agent setups

Your agent configuration in every sandbox (ADR-0025): a named setup is described
by a manifest in `~/.config/smith/setups/NAME.yaml` on the device you work
from. `push` reads what the manifest selects, as you, follows symbolic links,
refuses credentials (`.ssh`, `.credentials.json`, files whose names look like
secrets, settings keys such as `env` or `apiKeyHelper`, literal secrets in MCP
configuration) and publishes the result to the workstation as an immutable
revision; only content the workstation does not have yet is sent. Running sandboxes that
follow the setup get a new revision at once: home links, the instructions block
and settings keys are rewritten in place, and Claude Code picks up skills,
agents and settings itself; `push` names them, and names what their agents read
only at the next start (instructions, MCP servers, plugins, permission mode,
secrets). A setup in mode `sync` is pushed again by `smith up`, `create`, `start`, `resume` and
`attach` whenever its files changed on this device (one line when it was, nothing
when not; a failure is a note and never stops the command). A `snapshot` setup
changes only with an explicit `push`.

| Command | Purpose |
| --- | --- |
| `smith setup init NAME` | Write a setup manifest from what this device has (`~/.agents`, `~/.claude/CLAUDE.md`, `skills`, `agents`, `hooks`, portable settings keys, enabled plugins, `~/.codex/AGENTS.md`); nothing is published. |
| `smith setup push [NAME]` | Read a setup from this device and publish it when it changed. The first push of a setup shows what leaves the device and asks (refused without a terminal unless `--yes`). Without `NAME` every manifest of this device is pushed. |
| `smith setup list` | List the setups of the workstation and the manifests of this device (`not published` for a manifest the workstation does not have). |
| `smith setup show NAME` | Show a setup: mode, current revision, what it holds (home entries, instructions, skills, agents, settings keys, MCP servers, plugins, secrets) and its history. |
| `smith setup diff NAME` | Show which files of this device would change the setup's current revision; publishes nothing. |
| `smith setup default [NAME] [--none]` | Choose the setup new sandboxes get when nothing else names one, or clear it; a terminal offers the list. |
| `smith setup bind SANDBOX\|N [NAME[@REV]] [--none]` | Give an existing sandbox a setup, pin it to a revision (at least seven characters), or take its setup away; a terminal offers the list. The mount is part of the runtime, so the change applies from the next start. |
| `smith setup secret set SETUP NAME` | Store the value of a secret the setup declares (asked without echo, or `--from-stdin`). It lives in Smith's secret store, reaches an agent only through its launch environment from the next start, and is never shown again. |
| `smith setup secret list SETUP` | List the declared secrets of a setup and whether each has a value (`set (generation N)` or `missing`). |
| `smith setup secret remove SETUP NAME` | Delete the value of a secret. |
| `smith setup oauth login SETUP SERVER` | Grant the setup access to an MCP server its manifest lists under `oauth_mcp`: discovery of the authorization server, client registration, PKCE and a redirect to a loopback port of this device, in a browser here (or paste the address a browser elsewhere ends on). The tokens go to smithd's secret store; agents reach the server at `http://mcp.smith.internal/SERVER` through smithd's gateway, which adds the token, refreshes it and lets only the manifest's `tools` through. A new login replaces the grant. |
| `smith setup oauth list [SETUP]` | List OAuth grants: setup, server, state (`active` or `expired`, with the reason), until when the access token is valid, URL. |
| `smith setup oauth remove SETUP SERVER` | Delete a grant and its tokens; agents lose access to the server at once. The provider still knows the client until you revoke it there. |
| `smith setup remove NAME` | Remove a setup, its revisions and trees from the workstation, and the content no other setup uses; the manifest on this device stays. Asks first unless `--yes`; refused while sandboxes use the setup unless `--force`, which leaves them without a setup from their next start. |

| Command | Flag | Meaning |
| --- | --- | --- |
| `init` | `--mode sync\|snapshot` | `sync` (default): pushed again when the host changes; `snapshot`: only an explicit push. |
| `init` | `--force` | Write the manifest again although it exists. |
| `push` | `--dry-run` | Show what the setup takes from this device without publishing. |
| `push` | `--yes` | Publish a setup that is new on the workstation without asking. |
| `show` | `--files` | List every file of the current revision. |
| `default` | `--none` | Clear the default. |
| `bind` | `--none` | Take the sandbox's setup away. |
| `secret set` | `--from-stdin` | Read the value from stdin instead of asking. |
| `oauth login` | `--scope S` | Scope to ask for (default: what the server asks for, else every scope it lists). |
| `oauth login` | `--client-id ID` | A client registered with the provider beforehand (default: register one dynamically). |
| `oauth login` | `--no-browser` | Print the address only, do not open a browser. |
| `remove` | `--yes` | Remove without asking. |
| `remove` | `--force` | Remove the setup although sandboxes use it. |

## `smith access` — device keys and lockdown

Manage device keys and live access to sandboxes.

| Command | Purpose |
| --- | --- |
| `smith access key add DEVICE KEYFILE` | Register a device public key and grant it sandboxes, or register an operator key. |
| `smith access key list` | List registered device keys and their grants. |
| `smith access key revoke DEVICE` | Revoke a device key; with `--disconnect` also drop live connections of its sandboxes. |
| `smith access disconnect NAME\|N` | Drop every live SSH, VS Code and Herdr connection of a sandbox (lockdown). |

`access key add` flags. Only the public key leaves the device; the private key stays
in its local agent. This is a local operator command and is **not** available over `--remote`.

| Flag | Meaning |
| --- | --- |
| `--sandbox NAME` | Grant access to this sandbox (repeatable). |
| `--all-sandboxes` | Grant access to every current and future sandbox. |
| `--remote-control` | Register an operator key for the remote control channel instead of sandbox access. The key authenticates to the `smith-operator` relay only and never reaches a sandbox (A37). |

`access key revoke` takes `--disconnect` — also terminate every live connection of
the sandboxes this key could reach (affects other devices too).

## `smith remote` — workstations

Register workstations and sync their SSH access configuration.

| Command | Purpose |
| --- | --- |
| `smith remote add NAME --gateway HOST` | Register a workstation for `--remote` use (local registration only, no host changes). Its `Next` block offers `smith remote sync NAME` and `smith remote use NAME`. |
| `smith remote list` | List registered workstations and which one commands on this device run against: the remote in effect is marked `*` and named under the table (`current: home (remotes.yaml)`, or `current: local`); `--json` adds `current: true` to that entry. |
| `smith remote sync NAME` | Refresh the Smith-managed `ssh_config` and `known_hosts` from a workstation. |
| `smith remote remove NAME` | Forget a registered workstation (local registration only, no host changes). The managed `ssh_config` and `known_hosts` stay as the last sync wrote them. Removing the device's current remote clears that choice too (`--json`: `was_current`). |
| `smith remote use [NAME\|local]` | Choose the workstation every command on this device runs against (ADR-0033): records `current` in the remotes file; `local` clears it. Without an argument it says which remote applies here and why (`--remote`, `SMITH_REMOTE`, the remotes file, or local). Says so when `SMITH_REMOTE` in the shell still takes precedence. |
| `smith remote exit` | Leave the remote mode on this device: clears `current`, the same as `smith remote use local`. It cannot unset `SMITH_REMOTE` in the calling shell and says so when that is set. |

`remote add` flags:

| Flag | Meaning |
| --- | --- |
| `--gateway HOST` | Workstation host name or address reachable over the private network (required). |
| `--port INT` | SSH port of the workstation. Default `22`. |
| `--operator-user STRING` | Host account behind the control relay. Default `smith-operator`. |
| `--identity PATH` | Private key for the control channel, kept separate from device access keys. Default `~/.ssh/id_ed25519_smith_admin`. |
| `--known-hosts PATH` | `known_hosts` file holding the workstation and sandbox host keys. Default `~/.ssh/smith_known_hosts`. |

`remote sync` takes `--alias-prefix`, `--config-file`, `--identity` and `--known-hosts`
from the [shared SSH-alias flags](#shared-ssh-alias-flags).

## Portability: export, import, images

`smith export NAME|N --out FILE` — write a portable archive of a stopped sandbox.

| Flag | Meaning |
| --- | --- |
| `--out FILE` | Archive file to write. An existing file is refused without `--force`. |
| `--include-cache` | Also archive the cache volume. |
| `--force` | Replace an existing `--out FILE`. |

`smith import FILE [--name NEW]` — create a sandbox from an export archive.

| Flag | Meaning |
| --- | --- |
| `--name NEW` | Sandbox name on this host (default: the exported name). |
| `--agent STRING` | Agent adapter to bind (default: the exported one). |
| `--project NAME` | Project of the imported sandbox, which decides its grants (default: the project the archive names; the plan warns when that project is registered here or when the archive's image differs from this host's default). |
| `--dry-run` | Validate the archive without creating anything. |
| `--profile PROFILE` | Trust profile of the imported sandbox instead of the exported one (`container-interactive`, `container-headless`, `vm-isolated` or `vm`); `vm` moves a container sandbox to the VM backend (ADR-0037), which refuses an archive with a cache volume. With another profile than the exported one the host's default image of that profile applies. |

`smith image import (ARCHIVE | REF --from-docker ENDPOINT | DIR --vm)` — load a built image into
the runtime account's Docker through the control channel. An image that daemon already
holds (the same image ID, for example a rebuild identical to an earlier build) is not
loaded again; smithd only moves its tag.

| Flag | Meaning |
| --- | --- |
| `--from-docker ENDPOINT` | Read `REF` from this local Docker endpoint (`unix:///run/user/<uid>/docker.sock`) instead of an archive file. |
| `--spool-dir PATH` | Where `--from-docker` and `--vm` spool the archive before sending (default: the user cache directory; `/tmp` is often a RAM disk). |
| `--vm` | `DIR` is a guest image directory of the VM backend (`rootfs.qcow2`, `manifest.json`, `seed/` as `smith-imagebuild vm` wrote it); smithd stores it under its state directory instead of loading it into Docker (ADR-0037). |

`smith image refresh` — refresh Claude Code, Codex and Herdr in the runtime image from
their official sources (ADR-0027). smithd asks through smith-egress for the newest release
each component's policy allows (the image lock's `refresh` block, narrowed by
`image_refresh` in the configuration), never below the lock's pin and never into another
major version, and downloads and verifies a newer one: Claude Code by Anthropic's signed
manifest, Codex by its sigstore bundle, Herdr by two matching checksums. The refreshed
image is one layer on the last full build, committed from a container that never starts (no build, no network);
the configured image tag moves to it only after a smoke test without network passes. New
sandboxes get it; existing ones keep their image until `smith upgrade`. After it answers, a
successful refresh removes in the background the images earlier refreshes built that no tag
names and no sandbox runs, keeping the previous one (`smith gc` lists and removes that one too);
smithd's log names any it had to keep, and the next refresh or `smith gc --apply` tries those
again. Each removal is bounded to a minute and never touches the full build under it.

| Flag | Meaning |
| --- | --- |
| `--check` | Resolve and verify only; build nothing. The verified files stay in smithd's cache. |

`smith image status` — show the image refresh: the configured image and the full build
under it, each component's pin, version and refresh policy, the last refresh and when the
daily one (`image_refresh` in the configuration, on by default, ADR-0027 D4) runs next,
and how many sandboxes still run an older image. No flags of its own.

## Host setup and diagnostics

### `smith install`

Inspect the host, plan the Smith installation and apply an approved plan.
`--plan` is the default action. `smith uninstall` takes the installation off
again (ADR-0025 D9 split the former `smith setup` into these two commands).

Run as the operator at a terminal, `smith install` does the whole installation
in one go (ADR-0018 D8, D9):

```mermaid
flowchart LR
    H["host: plan, review,<br/>Apply? then sudo smith install --apply"] --> C["client: key, Include,<br/>register the key for all sandboxes,<br/>shell completion"]
    C --> I["image: when the runtime daemon lacks it or its full build<br/>has other inputs; smith-imagebuild, image import, refresh"]
    I --> D["doctor"]
```

- **host**: the plan is shown as before; with no blockers and a plan that is
  not already applied (a plan counts as applied only when the setup-state holds
  its hash and every installed binary matches the build, since the plan names
  binaries by path only), install asks `Apply this plan now?` (default no) and
  runs `sudo <this smith> install --apply --approved <hash>`, adding `--config`
  and `--state` only when they were given, and the hidden `--ui-events`, so
  that the root step's steps render as install's own instead of behind the
  gutter (ADR-0020 §9). Afterwards it waits (60 s at most)
  for the control socket. When the socket refuses the process because the
  operator was just added to `smith-control`, the rest continues through
  `sg smith-control` after a question, or the command to run in a new login is
  printed. With `--reapply` the plan is neither asked for nor printed: the
  answers are the saved plan's, the plan built with this binary must have the
  reviewed hash (otherwise install refuses and names the part that changed:
  `answers`, `steps`, ...), one line says since when it is unchanged, the sudo
  command shows and runs without the question, and the rest of the chain
  follows. A host whose installed copies and rendered files already match the
  build skips the root step and goes on to the next phase. Only a plan with
  blockers is printed, with the usual refusal. `--reapply` is for a new build
  with nothing else to change; it excludes the answer flags and needs a saved
  plan, the operator at a terminal and a phase selection that includes `host`.
- **client**: the `--client` step, which ends by offering to register the key
  for all sandboxes of this host (`access key add DEVICE KEY --all-sandboxes`,
  `DEVICE` defaulting to the hostname). Skipped with the manual command when the
  key is already registered, when smithd is not reachable, under `--remote`, or
  with `--non-interactive` and no `--register-key`. Before that it offers shell
  completion for the login shell (`$SHELL`), see [Shell completion](#shell-completion).
- **image**: asks smithd whether the lock's interactive image resolves on the
  runtime daemon and, when it does, which inputs its full build records (the
  `smith.image.inputs` labels; for a refreshed image, those of the full build
  under it). `smith-imagebuild --print-inputs` says what a build would put in
  the image now (from a source tree it compiles the helpers first, as the build
  does). A missing image, or one whose full build has other inputs, is built
  with `smith-imagebuild` in the operator's rootless daemon (package build: the
  installed one; tarball build: the one next to this `smith` in the source
  tree, run from the tree's root) and imported as
  `smith image import REF --from-docker ENDPOINT` does; the output names what
  changed (helper programs, base image, pinned components, recipe). A matching
  image is left alone; one whose inputs cannot be computed, or whose new build
  would be refused without `--allow-unpinned-helpers`, is kept, with the reason
  and the command that continues. `smith-imagebuild` gets the lock the tag came
  from (`--lock`) for the comparison and the build. After an import the image refresh runs at once when the daily
  refresh is on and the image is the configured one, and existing sandboxes on
  an older image are pointed at `smith upgrade --all`. Without the builder
  daemon the step is skipped with doctor's advice.
- **doctor** closes the run.

The chain runs only for the operator (not root) at a terminal and without
`--json`, `--diff`, `--non-interactive`, `--apply` or an explicit `--plan`;
those keep the single-step behaviour, and
`sudo smith install --apply --approved <hash>` still applies without running
the client or image step. A failed phase names the command that resumes the
chain, for example `smith install --only client,image`.

The install mode is baked into the binary (`internal/paths`, ADR-0017). A
tarball build installs the smith binaries and the bash, zsh and fish completion
scripts under `/usr/local` and writes the unit files itself; a package build
(installed by dpkg, rpm or pacman) leaves the binaries, the completion scripts
and the static unit files to the package, writes only the host drop-ins
`<unit>.d/50-smith-host.conf`, refuses `--dist` and refuses to apply while a
tarball install is still present.

| Flag | Meaning |
| --- | --- |
| `--plan` | Print the plan (default action, default `true`). |
| `--reapply` | Apply the reviewed plan again with this build, without the questions and the plan: the answers come from the saved plan, which must come out unchanged; sudo asks for the password, then client, image and doctor follow (ADR-0018 §11). Excludes `--remote-access`, `--interface`, `--gateway-host`, `--herdr` and `--adapters`; needs the orchestrated conditions and `host` among the phases. |
| `--diff` | Print a unified diff for every file the plan writes. |
| `--apply` | Apply the plan; requires root and `--approved`. |
| `--approved HASH` | Hash of the reviewed plan. |
| `--client` | Operator-side step, never root: generate `~/.ssh/id_ed25519_smith` (or keep an agent-held key), add a fenced `Include` to `~/.ssh/config`, offer to register the key for all sandboxes and offer shell completion for the login shell when no system-wide script is installed (same as `--only client`). |
| `--no-ssh-config` | With `--client`: do not touch `~/.ssh/config`, only print the `Include` line. |
| `--only STRINGS` | Run only these phases of the orchestrated install: `host`, `client`, `image` (repeatable or comma separated); doctor closes the run, except for `--only client` alone, which is the `--client` step and also works non-interactively. Refused with `--apply`, and (except `--only client`) outside the orchestrated conditions. |
| `--device STRING` | Client step: device name the key is registered under (default: this host's name, reduced to a valid device name). |
| `--register-key yes\|no` | Client step: register the key for all sandboxes without asking; `--non-interactive` alone means `no`. |
| `--shell-completion yes\|no` | Client step: set up shell completion for the login shell without asking: a fenced line at the end of `~/.zshrc`, or the bash or fish script in your completion directory. `--non-interactive` alone means `no` and only prints what to add. |
| `--allow-unpinned-helpers` | Image step: pass `--allow-unpinned-helpers` to `smith-imagebuild` for a development image (the image records the gap). |
| `--operator STRING` | The human operator's account (default: `SUDO_USER` under sudo, else the current user); required when running as root without sudo. |
| `--adapters STRING` | Comma-separated adapters for the image (`claude`, `codex`). |
| `--dist PATH` | Directory holding the smith binaries to install (default: directory of this executable). Refused by a package build, which installs no binaries. |
| `--gateway-host STRING` | Name or address clients use to reach this host (default: the hostname). |
| `--interface STRING` | Private network interface that carries the gateway. |
| `--remote-access yes\|no` | Configure SSH remote access (gateway, operator relay). |
| `--herdr yes\|no` | Install the Herdr client for the operator. |
| `--lock PATH` | Image lock path (default: `images/versions.lock.yaml` of the source tree when this smith runs from one, e.g. `bin/smith` after `task build`, else `runtime.image_lock` from the configuration; `--apply` keeps the reviewed plan's; in a package build the lock the package installs under its data directory, `/usr/share/smith/images/versions.lock.yaml`). The plan's notes name the lock it was made with. |
| `--state PATH` | Setup-state path. Default `/var/lib/smith-setup/setup-state.json`. |

### `smith uninstall`

Plan the removal of everything `smith install` put on the host and apply an
approved removal plan (ADR-0014). The plan uses the install manifest recorded in
the setup-state: only files whose checksum still matches, only accounts install
created, and only the fenced block it added to `sshd_config`. Review it, then
run `sudo smith uninstall --apply --approved <hash>`; the reviewed plan saves
the data decision, so `--apply` reads it from there. Sandbox data is kept unless
the decision is yes, in which case it is deleted as the very last step.
`uninstall --client` removes the operator's own client files, including the
completion scripts `install --client` wrote, and the fenced blocks it added to
`~/.ssh/config` and `.zshrc`; it runs without root.

| Flag | Meaning |
| --- | --- |
| `--apply` | Apply the removal plan; requires root and `--approved`. |
| `--approved HASH` | Hash of the reviewed removal plan. |
| `--purge-data yes\|no` | Also delete sandbox data as the last step (asked interactively when omitted). |
| `--client` | As the operator, never root: remove this operator's client files instead of planning the host removal. |
| `--diff` | Print a unified diff for every file the plan changes. |
| `--state PATH` | Setup-state path. Default `/var/lib/smith-setup/setup-state.json`. |

### `smith doctor`

Check the host against Smith's requirements.

| Flag | Meaning |
| --- | --- |
| `--auth` | Check auth profiles, grants and sandbox bindings through the daemon. |
| `--deep` | Also list `/etc/claude-code` of the configured image in a throwaway container, to catch managed drop-ins Smith does not ship (T-0025). |
| `--lock PATH` | Image lock path (default: `runtime.image_lock`; in a package build, the lock the package installs under its data directory when that file is not there). |
| `--state PATH` | Setup-state path. Default `/var/lib/smith-setup/setup-state.json`. |

`--state` and `--lock` name files on this host; with `--remote NAME` they are refused, and only the
workstation's control channel is checked.

### Configuration and image lock

| Command | Purpose |
| --- | --- |
| `smith config validate [path]` | Validate a configuration file and print the effective values. |
| `smith lock verify [path]` | Report unresolved pins in the image lock. |

### Housekeeping

`smith gc` — list Smith-owned resources that no live sandbox references: runtimes whose
sandbox is gone or superseded, volumes of removed sandboxes, port leases without an owner,
images an image refresh built that no tag names and no sandbox runs any more (the full build
and the current image stay tagged), and the earlier full builds that `smith image import` left
behind when it moved the tag to a newer build (T-0018): the newest of those stays as the way
back, so does one a tagged refresh was committed on or a sandbox runs. The images it keeps
are listed too, each with its reason (a tag, the sandbox that runs it, the refreshed image
committed on it, or the way back), as `kept` rows and in `--json` under `kept`. Takes
`--apply` to remove the listed resources. To remove the sandboxes themselves, many at once, see
[`smith prune`](#smith-prune); it never removes what `gc` lists.

`smith reconcile` — compare the registry with the backend and record what is observed.

## Shell completion

`smith completion SHELL` prints cobra's completion script for one shell. The
scripts call back into the hidden `smith __complete` request, which is not a
command node, so a rebuilt `smith` completes its new commands and flags without
reinstalling a script. Installation puts the bash, zsh and fish scripts in
place (ADR-0017, amendment of 22 October 2026), and none of the commands below
is needed after it:

- **Package:** the `smith` package ships them under `/usr/share` (`task
  completions` writes them into `dist/completions/`, ADR-0017 D9).
- **Tarball:** `sudo smith install --apply` writes the same scripts under
  `/usr/local/share` (plan step `completions`; `smith uninstall` removes them).

What TAB completes besides commands and flags (ADR-0030 D5, ticket T-0014): sandbox
names with their state, and in a project context the numbers of that project's
sandboxes, on every command that takes `NAME|N` or `SANDBOX|N` (after the sandbox, `put`, `ssh` and `forward` leave the shell to complete local paths and commands, `get` from its third argument); profile aliases on
`auth` commands, `project auth allow|revoke` and `--auth-profile`; project names on
`project` commands and `--project`; setup names on `setup` commands and `--setup`;
registered workstations on `remote sync` and `remote remove`; and the values of flags with a closed set
(`--type`, `--credential`, `--agent`, `--egress`, `--unset`, `--mode` on `setup init` only, `--by`,
`--rotation`, `--auto-continue`, `--rotation-strategy`, `--on-mismatch`, `--color`,
and the `yes|no` flags). A lookup that needs smithd has a deadline of about 1.5 s
and offers nothing, silently, when smithd is not reachable.
  A new shell picks them up. bash needs the `bash-completion` package, zsh
  needs `compinit` in `.zshrc`.
- **Client only** (no system-wide script, for example a laptop with a copied
  binary): `smith install --client` offers it for the login shell and writes
  only with a yes (`--shell-completion yes|no`, default no). zsh gets one fenced
  line at the end of `~/.zshrc` (or `$ZDOTDIR/.zshrc`), never written through a
  symbolic link, into a missing file, or into one of another account or with
  other hard links. bash and fish get the script, with
  a marker line, in `~/.local/share/bash-completion/completions/smith` and
  `~/.config/fish/completions/smith.fish`. Without an answer it only prints what
  to add. `smith uninstall --client` removes what it wrote.

The zsh line `install --client` adds, also fine to add by hand:

```sh
if (( $+commands[smith] && $+functions[compdef] )); then source <(smith completion zsh); fi
```

| Command | Purpose |
| --- | --- |
| `smith completion bash` | Bash script; needs the `bash-completion` package. Current session: `source <(smith completion bash)`. |
| `smith completion zsh` | Zsh script; `smith completion zsh > "${fpath[1]}/_smith"`, with `compinit` enabled. |
| `smith completion fish` | Fish script; `smith completion fish > ~/.config/fish/completions/smith.fish`. |
| `smith completion powershell` | PowerShell script; `smith completion powershell \| Out-String \| Invoke-Expression`. |

| Flag | Meaning |
| --- | --- |
| `--no-descriptions` | Disable completion descriptions (all four shells). |

## Auditing and reports

`smith operation get ID` — show one operation from the journal.

`smith report acceptance [--results FILE] [--out FILE] [--gate]` — render the acceptance report over the reserved ID space. Without `--results` every ID is not-tested.

| Flag | Meaning |
| --- | --- |
| `--results FILE` | Results document (`docs/observations/acceptance-results.yaml`). |
| `--out FILE` | Write the Markdown report to this file instead of stdout. |
| `--gate` | Exit non-zero when any v1 id is not passing. |

## Exit codes

Every error carries a category; the exit status is the category's code. `--json` prints the same category in the error envelope.

| Exit | Category | Typical cause |
| --- | --- | --- |
| 0 | | success; also a bare group command (`smith project`), which prints its help |
| 1 | `internal` | an unexpected failure |
| 2 | `invalid_input` | wrong arguments or flags, an unknown command or subcommand (`smith project bogus`) |
| 3 | `not_found` | a sandbox, profile, project or remote that does not exist |
| 4 | `conflict` | the operation clashes with the current state (a running sandbox on `destroy`, a name in use) |
| 5 | `unauthorized` | the caller may not do this (a remote operator on `access key add`) |
| 6 | `policy_denied` | the request escalates past the configured policy |
| 7 | `unsupported` | the backend or the daemon cannot do this |
| 8 | `precondition_failed` | something must happen first (smithd down, `doctor` found a FAIL, a confirmation refused) |
| 9 | `backend_failure` | Docker, SSH or the control channel failed |
| 10 | `timeout` | a call ran out of time, or smithd went silent for the whole timeout |
| 130 | | cancelled by the operator (Ctrl-C, Esc in a list) |

## Keeping this file current

This cheatsheet is a project-rule artifact. `CLAUDE.md` and `AGENTS.md` both require
that any change to the `smith` CLI surface — a new command, a removed command, a
renamed argument, an added, removed or renamed flag, or a changed default — is
reflected here **in the same commit as the code change**.

To regenerate the raw command tree the cheatsheet is written from:

```bash
go build -o /tmp/smith-cheatsheet-build ./cmd/smith
# then walk the tree, e.g.
/tmp/smith-cheatsheet-build --help
/tmp/smith-cheatsheet-build <group> --help
/tmp/smith-cheatsheet-build <group> <sub> --help
```

Update the command-node count and the verified-at commit in the header when you do.
