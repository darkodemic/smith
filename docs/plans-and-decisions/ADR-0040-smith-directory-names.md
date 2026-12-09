# ADR-0040: the name is `smith` everywhere: host and client paths, markers and documents lose `agent-smith`

Status: PROPOSED (23 November 2026); implemented the same day in the change that carries this document, checked with the tests and the search of section 3; the upgrade of the reference host (D4) is not done yet. Three answers of the operator are in it: no migration of an existing install, the sandboxes of the one existing install may be deleted (D4), and the two starting documents are renamed, not removed (D5) | Date: 23 November 2026 | Related: ADR-0003 (placement of `smithd`, the state and runtime directories), ADR-0009 (the token directory under `/run`), ADR-0014 (uninstall), ADR-0017 (packaging, the same paths in `packaging/`), ADR-0020 and ADR-0025 D9 (`smith install`), GitHub issue #19 (the acceptance definitions that still live in the handover document)

## 1. Context

The product is called Smith: the commands are `smith` and `smithd`, the accounts `smith-runtime`, `smith-egress`, `smith-gateway` and `smith-operator`, the group `smith-control`, the units `smithd.service`, `smith-egress.service` and `smith-nft.service`. The working name of the first weeks, "Agent Smith", is still in the directories Smith uses on a host and on a client device, in three markers and in the titles and file names of the two starting documents. Before the first public release the old name goes, because a path that is released is a path that has to be supported.

Facts (counted on `main`, 23 November 2026):

- 451 lines in 143 files match `agent[-_ ]smith` without regard to case.
- The directories: `/etc/agent-smith`, `/var/lib/agent-smith`, `/var/lib/agent-smith-setup`, `/var/lib/agent-smith-uninstall-state.json` (and its fallback under `/var/tmp`), `/run/agent-smith`, `/var/log/agent-smith` on the host; `~/.config/agent-smith`, `~/.local/state/agent-smith`, `~/.cache/agent-smith` and `/run/user/UID/agent-smith` for the operator, on the host and on every client device.
- The code has no single place for the name. The system paths come from `internal/config` (defaults), `internal/paths`, the unit templates (`RuntimeDirectory=agent-smith`, `StateDirectory=agent-smith`) and the setup planner; the client paths are built in 14 places in 11 files with `filepath.Join(base, "agent-smith", ...)`.
- Five other things carry the name: the descriptions of the units and of the transient units (`Description=Agent Smith host daemon`); the comment `smith install` gives the accounts it creates ("Agent Smith runtime"), by which an account is recognised as Smith's own when no setup state survived; the fence markers `# BEGIN agent-smith` and `# END agent-smith` that `smith install` writes into `~/.ssh/config`, `~/.zshrc` and `/etc/ssh/sshd_config`; the prefix `agent-smith:` in the hash that makes the host identifier of the setup state (`internal/setup/state.go`); and the entry `.config/agent-smith` in the list of credential paths a sandbox may not mount (`internal/credpaths`).
- The documents: "Agent Smith" 42 times in prose, `docs/AGENT_SMITH_HANDOVER.md` and `docs/AGENT_SMITH_IMPLEMENTATION_PLAN.md` as file names, and four names of the specification packages the work started from.
- Name check, 23 November 2026: on the development host (Arch Linux) no package owns `/etc/smith`, `/var/lib/smith` or `/usr/bin/smith`, no package name starts with `smith`, and none of the new directories exists. The contents search of Debian stable (packages.debian.org) finds no path with `etc/smith` and one file named `smith`, a game map under `/usr/share/games`. Fedora and openSUSE were not checked.
- A sandbox already uses the short name in its own filesystem: `/etc/smith/sshd_config`, `/run/smith/ready` and the `/run/smith-*` directories. Nothing of the host is mounted there under those names.
- The setup state moved from `/var/lib/agent-smith/setup-state.json` to its own root-only directory in October 2026, and `smith install` and `smith uninstall` still read the old place when the new one is empty.
- One install exists, the operator's own, with client files on the operator's devices.

## 2. Decision

### D1. The directories

| Today | From this decision on |
| --- | --- |
| `/etc/agent-smith/` | `/etc/smith/` |
| `/var/lib/agent-smith/` | `/var/lib/smith/` |
| `/var/lib/agent-smith-setup/` | `/var/lib/smith-setup/` |
| `/var/lib/agent-smith-uninstall-state.json`, `/var/tmp/agent-smith-uninstall-state.json` | `/var/lib/smith-uninstall-state.json`, `/var/tmp/smith-uninstall-state.json` |
| `/run/agent-smith/` | `/run/smith/` |
| `/var/log/agent-smith/` | `/var/log/smith/` |
| `~/.config/agent-smith/` (and under `$XDG_CONFIG_HOME`) | `~/.config/smith/` |
| `~/.local/state/agent-smith/` (and under `$XDG_STATE_HOME`) | `~/.local/state/smith/` |
| `~/.cache/agent-smith/` (and under `$XDG_CACHE_HOME`) | `~/.cache/smith/` |
| `/run/user/UID/agent-smith/` | `/run/user/UID/smith/` |

Only the directory name changes. What is inside, the owners and the modes stay as the earlier decisions set them. The setup state keeps its own directory next to the state directory, because the first belongs to root and the second to `smith-runtime`.

### D2. One constant for the name where a path is built from parts

`paths.DirName` is the name. The client paths, which are put together from an XDG base, the name and a file, use it in all 14 places. The host paths stay written out in full (`/etc/smith/config.yaml`), in the code as in the unit files, because that is how an operator searches for them. `TestUnitDirectoriesMatchDirName` compares the directories in the rendered units and in the configuration defaults with the constant, so the two spellings cannot drift.

### D3. Markers, host identifier, credential path

- The fence markers become `# BEGIN smith` and `# END smith`. The text after the begin marker ("managed by `smith install`; removed by `smith uninstall`") stays.
- The prefix in the hash of the host identifier becomes `smith:`. The identifier of a host changes with that, which matters only to a setup state written before the change, and D4 has none carried over.
- The list of credential paths names `.config/smith`. The agent setups under `~/.config/smith/setups/` stay the one exception, as before.
- The unit descriptions say "Smith host daemon", "Smith egress proxy" and so on, and the account comment becomes "Smith runtime" and the like. The comment is only looked at on accounts with Smith's own names (`smith-runtime` and the others).

### D4. No migration, and no code that knows the old name

The operator, 23 November 2026: nobody else has an install, and the sandboxes of that one install may be deleted. `smith install` does not look for the old directories, `smith uninstall` does not remove them, and `doctor` does not warn about them. The fallback to the setup state of before October 2026 goes for the same reason: under the new name it would read `/var/lib/smith/setup-state.json`, a file no host can have, in a directory the runtime account owns. An install made before this change is removed with the build that made it, and the new build is installed on the clean host:

1. On the host, with the old build: `smith uninstall --purge-data yes`, reviewed and applied as usual. The sandboxes, their volumes and the registry go with it; work that should survive is pushed to its git remote first. The state directory cannot simply be moved, because the registry and the containers record absolute paths under it.
2. On the host and on every client device, with the old build and as the operator: `smith uninstall --client`. It takes the fenced blocks out of `~/.ssh/config` and `~/.zshrc` and removes `~/.ssh/smith.conf`, the registry of remotes and the sandboxes saved as Herdr machines.
3. On every device: `mv ~/.config/agent-smith ~/.config/smith` keeps what step 2 leaves there, the project bindings and the agent setups. The files under `~/.local/state` and `~/.cache` are derived and need not be kept.
4. `smith install` with the new build; the remotes are registered again with `smith remote add`.

These four steps stand in this document only; a runbook for them would be one more file that names the old paths.

### D5. Documents

- `docs/AGENT_SMITH_HANDOVER.md` becomes `docs/HANDOVER.md` and `docs/AGENT_SMITH_IMPLEMENTATION_PLAN.md` becomes `docs/IMPLEMENTATION_PLAN.md`; their titles become "Smith". Every reference to them in code comments, the acceptance matrix and the documents follows. Whether the two documents stay at all is decided after issue #19.
- "Agent Smith" in prose becomes "Smith". The four specification packages are named by what they are ("the pre-v1 authentication specification package"), not by their old file names.
- The paths are rewritten in every document, the earlier ADRs and the recorded observations included. An observation made before 23 November 2026 was made under the old names; this ADR is the one place that says so.
- `CHANGELOG.md` gets one entry for the rename and keeps the old names in its earlier entries.

### D6. What does not change

The command and unit names, the accounts and the group, the environment variables (`SMITH_*`), the Go module path, the paths inside a sandbox (`/run/smith-git`, `/run/smith-identity` and the other `/run/smith-*` directories, the `smith-*` helpers) and the configuration keys. None of them carries the old name.

## 3. Consequences

- After the change `git grep -i -E 'agent[-_]smith'` and `git grep 'Agent Smith'` find this ADR and the earlier entries of `CHANGELOG.md`, nothing else. The looser pattern the issue of this rename proposed, `agent.smith` without regard to case, also matches three lines that have nothing to do with the name (two lists of helpers, "smith-fake-agent smith-session-init", and one comment).
- The host and the sandbox now use the same names, `/etc/smith` and `/run/smith`, each in its own filesystem. A document that names such a path says which side it means where that is not plain from the file.
- A test fixture kept an MCP file directly in `~/.config/smith/`; that is now the protected client directory, and the fixture moved under `setups/`, where the runbook puts such a file.
- The operator's host is without Smith between the uninstall and the install, and the sandboxes on it are gone. That is the price of D4.
- A host that is upgraded without step 1 keeps a dead `/etc/agent-smith`, `/var/lib/agent-smith` and `/var/log/agent-smith` next to the new ones, and the old fenced blocks next to new ones in the three files. Nothing reads them; they are removed by hand.
- The CLI surface does not change, but help texts and the cheatsheet name paths, so `docs/CLI_CHEATSHEET.md` is regenerated from the built binary in the same change (Rule 2).
- The packaging recipes under `packaging/` get the same paths, although packaging is paused (ADR-0017).

## 4. Alternatives

| Alternative | Why not |
| --- | --- |
| `smith install` moves the old directories, `smith uninstall` removes both (the first text of the issue of this rename) | Code and tests for a path only one host ever had, kept for good. Moving the state directory is also more than a rename: the registry and the rootless Docker data hold absolute paths |
| A check in `smith install` or `doctor` that only warns about the old directories | Cheap, but it keeps the old name in the code for the sake of one host whose operator knows about the change |
| Keep the old paths and rename only the documents | The paths become public with the first release and are then expensive to change |
| A different new name, for example `/etc/smithd` | The daemon is one of five programs that share the directories; the product name fits all of them, and no package on the checked distributions uses it |

## 5. Order of the work and checks

One pull request, because a half-renamed tree does not install:

1. The constant of D2 and the code: defaults, planner, unit templates, client paths, markers, host identifier, credential path, tests and test data.
2. `packaging/`, `images/`, `Taskfile.yml`.
3. The two document renames and every reference to them.
4. The remaining documents and the cheatsheet.
5. The `CHANGELOG.md` entry.

Checks: `task test`, `task lint`, the integration tests on the development daemon, the grep of section 3, and the link check of the documents. The check on the reference host is the operator's upgrade by the four steps of D4, with `smith doctor` afterwards; it is recorded under `docs/observations/`.

## 6. Open

- Fedora and openSUSE package contents were not checked for the new names; issue #1 (install on clean VMs of the supported distributions) covers it in practice.
- Whether `docs/HANDOVER.md` and `docs/IMPLEMENTATION_PLAN.md` stay, after issue #19.
