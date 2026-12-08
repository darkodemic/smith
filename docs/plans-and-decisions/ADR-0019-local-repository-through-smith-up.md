# ADR-0019: Local repository in the sandbox through `smith up` (implementation of ADR-0015 P2)

Status: ADOPTED; addendum 10 October 2026 (section 9), implemented the same day: untracked files by default, a folder without git through SFTP with a manifest, return into a sibling folder and protection on purge (B-b). Originally (27 September 2026: all four questions decided; D1 amended and D4 decided in section 7, which takes precedence over section 2) | Date: 27 September 2026 | Related: ADR-0015 (section "Transfer of a local repository (P2)", candidate A decided 9 September 2026), ADR-0016 (`smith put`/`get`), ADR-0018 (`smith init`, `smith up`, folder binding), ADR-0020 (output layout)

## 1. Context

Trial M13 on the reference host (27 September 2026): a folder with a git repository that has no `origin` does not give a sandbox with code. According to the code, the flow is this:

- `smith init` scans the folder like `project add --repos-from-path .` (`repos.Scan`). A checkout without `origin` is skipped with the note `no origin remote`. The project is registered without a repository, with a message that sandboxes start with an empty `/workspace`.
- `smith up` then creates a sandbox whose `/workspace` is empty, because the daemon clones only HTTPS URLs from the project's list.

The operator's expectations are different: a local repository is an ordinary case (an experiment, a project that is not on a forge yet), and it should not block work but be transferred into the sandbox.

This was already decided, but not done. On 9 September 2026 ADR-0015 chose **candidate A**: the sandbox is a git remote over the existing SSH alias. The CLI pushes (`git push <alias>:/workspace/<name>`), the sandbox repository has `receive.denyCurrentBranch=updateInstead`, and the return path without a token is `git fetch` from the sandbox. Uncommitted changes go as a temporary commit made over a temporary index (`GIT_INDEX_FILE`, `write-tree`, `commit-tree`), which touches neither the operator's index nor the working directory, and is pushed as `refs/smith/wip`. Untracked files go only with `--include-untracked`, with refusal of files that look like secrets. In M10 this stayed written down as "After M10: P2" and was not implemented.

Constraints that shape the solution:

- `smithd` runs as `smith-runtime` and does not read the operator's home (ADR-0015). Everything that starts from the local folder is done by the `smith` CLI as the operator.
- Mounts from the host are excluded (`security.arbitrary_host_mounts` must stay `false`).
- A repository must not determine the project or the grants (ADR-0012). The path of the local repository is the operator's choice, and the folder binding (ADR-0018 D1) already is that choice.

Why git and not a copy of the files (`smith put` from ADR-0016):

| | git over the SSH alias (candidate A) | copy of the tree through `smith put` |
| --- | --- | --- |
| history and branches | transferred, the agent sees `git log` and can create branches | none, or `.git` is copied without checks |
| what goes in | only tracked files; `.gitignore` (e.g. `node_modules`, `.env`) is honored by itself | everything, unless filtered by hand |
| repeated transfer | incremental (only missing objects) | the whole content again |
| bringing work back | `git fetch` from the sandbox, then `merge` or `cherry-pick` on the host | `smith get` and manual comparison |
| new transport | none: sshd, the alias, the pinned host key and `git-receive-pack` already exist | none |

## 2. Decision (proposal)

### D1. The source is the bound folder, not the registry

`smith up` in a folder with a binding (ADR-0018 D1) scans the binding's folder with the same `repos.Scan` as `init`. Checkouts **without** `origin` are the local repositories of that `up`. Checkouts with `origin` are still cloned from the project's list, as today.

- The path of the local repository is not written into the registry. It is data of the operator's machine; the folder binding is already the place where the operator chose the folder. With `--remote` the path is the path on the device being worked from, which is correct.
- The name in `/workspace` is the name of the checkout's folder (validated as a repository name). A collision with a repository name from the project's list is an error with an instruction.
- `smith create` and `--project` outside a bound folder transfer nothing local. `--repo PATH` from ADR-0015 stays for later.

### D2. The `smith up` flow with a local repository

```mermaid
sequenceDiagram
    participant CLI as smith up (operator)
    participant D as smithd
    participant S as sandbox (sshd, git)
    CLI->>D: sandbox.create (name, task)
    CLI->>D: sandbox.start --no-agent
    D-->>CLI: runtime and SSH access READY
    CLI->>S: ssh alias: git init /workspace/NAME, updateInstead
    CLI->>S: git push alias:/workspace/NAME (branches, WIP)
    CLI->>S: ssh alias: checkout of the current branch, apply WIP
    CLI->>D: agent.resume (new conversation, task)
    CLI->>S: attach
```

- The agent starts only once the code is in place, so the first prompt sees the repository. `start --no-agent` and `agent.resume` already exist; the daemon does not change.
- All git traffic goes through the managed `ssh_config` (`GIT_SSH_COMMAND="ssh -F ~/.ssh/smith.conf"`) and the sandbox's pinned host key, like `smith ssh`. It also works with `--remote`, through the gateway alias.
- The host runs nothing from the sandbox: push sends a pack that git in the sandbox checks, and the return `fetch` receives a pack that git on the host checks, without hooks from the other side (ADR-0015 S14).
- Failure after start: the runtime keeps running without an agent, and the error says what broke and how to continue (repeated transfer, then `smith agent resume N`).

### D3. What is transferred

| Content | Proposal | Note |
| --- | --- | --- |
| Local branches and tags | always; checkout of the current branch | the agent sees the history and the other branches |
| Uncommitted changes of tracked files | **yes by default** (`--no-dirty` turns it off), as `refs/smith/wip`, applied in the sandbox to the working directory without a commit | the agent sees the same state as the operator; the operator's index and working directory are not touched. This changes ADR-0015, where this was opt-in (`--include-dirty`); see question 1 |
| Untracked files | only with `--include-untracked`; names that look like secrets (`.env*`, `*.pem`, `*.key`, `id_*`, `*credentials*`) require a second confirmation | as in ADR-0015 |
| Ignored files | never | `.gitignore` decides |

Before the transfer, `up` prints what goes: branches, the number of uncommitted changes and the skipped untracked files.

### D4. Bringing work back: `smith fetch [N]`

A new command, in the local repository:

```sh
smith fetch 1
```

runs `git fetch` from the sandbox's `/workspace/<name>` through the alias, into `refs/remotes/smith-<project>-1/*`, without adding a remote to `.git/config`. The operator then runs `git merge`, `git cherry-pick` or `git diff` as with any remote branch. If the sandbox has uncommitted changes, the command says so, because they are not transferred; the agent should commit.

ADR-0015 rejected `smith pull` from candidate B (bundle through the chunk transport). `smith fetch` is not that mechanism, but a thin wrapper around `git fetch` over the same alias; see question 3.

### D5. `smith init`

For a checkout without `origin`, `init` no longer says "empty /workspace", but `Local repositories without origin: NAME; smith up transfers them from this folder over SSH`.

### D6. Preconditions and refusals

- Interactive profile (sshd). A headless sandbox with a local repository is refused.
- A device key registered for sandboxes (ADR-0018 D8); `up` checks this before creation, also with `--no-attach`, because the transfer goes over SSH.
- `git` on the host.

## 3. Rejected variants

| Variant | Why not |
| --- | --- |
| Copy of the tree through `smith put` | No history, no incremental transfer, no return through git; it also copies ignored files |
| Bind mount of the local folder | Violates `security.arbitrary_host_mounts`; the agent would write directly into the operator's repository |
| `git bundle` through the chunk protocol (ADR-0015 candidate B) | Rejected 9 September 2026: two new transports for the same result |
| Path of the local repository in the project registry | Data of one machine in a shared record; the binding already carries the folder choice |

## 4. Consequences

- New CLI surface: `smith up --no-dirty`, `--include-untracked`, `smith fetch [N]`. Cheatsheet in the same commit (Rule 2).
- No change to the daemon, the control API or the database.
- Tests: unit for scanning and names, the WIP commit over a temporary index (the operator's index untouched), the secret filter; integration on the dev daemon: a local repository without `origin` arrives in `/workspace`, the agent starts after the transfer, `smith fetch` brings back a commit from the sandbox.

## 5. Out of scope

- (Originally here: a repository with `origin` and local work that is not pushed. Since 27 September 2026 it is in scope, see section 7, D1 amended.)
- `smith create --repo PATH` outside a bound folder.

## 6. Questions (answers in section 7)

1. Uncommitted changes of tracked files yes by default (proposal, changes ADR-0015) or opt-in `--include-dirty` as ADR-0015 decided?
2. All local branches and tags (proposal) or only the current branch?
3. `smith fetch [N]` as a command (proposal) or only printing the `git fetch` command after `up`?
4. Also the repository with `origin` whose local work is not pushed right away, or separately (proposal: separately, after this)?

## 7. Operator decisions (27 September 2026) and changes to the proposal

| Question | Answer | Consequence for the proposal |
| --- | --- | --- |
| 1. Uncommitted changes | Yes by default, `--no-dirty` turns it off | D3 stands as proposed; this changes the ADR-0015 opt-in `--include-dirty` for the flow through `smith up` |
| 2. Which branches | The whole repository | All local branches (`refs/heads/*`), tags (`refs/tags/*`) and remote-tracking branches (`refs/remotes/*`) are transferred, so the agent also sees the relation to the upstream; checkout of the current branch |
| 4. Repository with `origin` | Always push from the local folder when the folder is given; clone from the URL only when there is no folder | D1 changes, see below |
| 3. `smith fetch N` | As proposed: the operator calls it by hand; `destroy --purge` protects work that has not been fetched | D4 below |

### D1 (amended): the bound folder is always the source of truth

When `smith up` runs in a bound folder, **every** checkout in the binding's folder (with or without `origin`) is transferred from the local state. Clone from the URL stays the path only when there is no folder (`smith create --project X` outside a bound folder, `--remote` from a device without a checkout).

For a checkout with `origin`, the clone stays as a speed-up, not as the source:

1. at start (also with `--no-agent`, because `initWorkspaceRepos` runs before the agent check) the daemon clones the repository from the project's list through the proxy, over the host's network;
2. the CLI then pushes the whole local repository over it, with forced reference updates (`+refs/heads/*:refs/heads/*` and the others); git sends only the missing objects, so the whole history does not go over the gateway from a laptop;
3. `origin` in the sandbox stays the HTTPS URL, so the agent still pushes and opens a PR with the git-forge token (ADR-0015 Decision 2);
4. when the clone fails (a private repository without a grant, the forge unreachable), the CLI creates an empty repository, sets `origin` to the normalized URL and pushes everything.

A checkout without `origin` goes as in D2: an empty repository, then push. A checkout whose `origin` is not in the project's list is transferred under the name of its folder, and `origin` is set from its URL.

The forced update is safe because the sandbox has just been created: there is no work in it that could be lost.

### D4 (decided): who calls `smith fetch N` and when

`smith fetch N` is called by the operator, in their local repository, when they want the agent's work on their side. It is needed only when the agent has nowhere to push (a repository without a remote, or a project without a git-forge grant); with a token the agent pushes the branch and opens a PR itself.

Typical moments: the agent reports that it is done; the operator wants to see how far it got without entering the sandbox; before deleting the sandbox.

Protection: `smith destroy N --purge` for a sandbox whose repositories have commits that are not in the local repository of the bound folder refuses deletion until `smith fetch N` is run or `--discard-unfetched` is given. An automatic `fetch` on `stop` or after attach is not done: it would change the operator's repository without asking, while the sandbox often carries unfinished work.

## 8. Implementation (27 September 2026)

Implemented in `internal/localrepo` (host-side git: `Inspect`, `Snapshot` over a temporary index, refspecs, scripts run in the sandbox over the SSH alias, the state file) and `cmd/smith/localrepo.go` (`smith up`, `smith fetch`, the check before `smith stop`, the protection in `smith destroy --purge`). The daemon, the control API and the database did not change. Milestone M13c.

| Topic | How it was done | Why |
| --- | --- | --- |
| Record of the sandbox's origin | Client file `~/.local/state/smith/local-repos.json` (`$XDG_STATE_HOME`, `SMITH_LOCAL_REPOS`), the key is the sandbox ID | Paths are data of the operator's machine (D1); a name is reused after a purge, an ID never |
| When the check is "valid" | The comparison of the sandbox with the local checkouts is recorded only right before the runtime stops: in `smith stop` and when `smith fetch` itself starts a stopped sandbox and then stops it again. The check is valid only if there was no new start after it | The agent can commit after any earlier check; a stop without `smith stop` (host restart) leaves the sandbox unchecked, so `--purge` asks for `smith fetch` |
| `smith fetch` on a stopped sandbox | Starts it without the agent, fetches, checks and stops it again; a paused one is unpaused and paused again | It must be possible to fetch work after `stop` too, before `destroy` |
| Names that look like secrets | `.env*`, `.netrc`, `.npmrc`, `.pypirc`, `.git-credentials`, `id_*` without `.pub`, `*.pem`, `*.key`, `*.p12`, `*.pfx`, `*.kdbx`, `*.keystore`, `*.jks`, `*credential*`, `*secret*`; `*.example`, `*.sample`, `*.template`, `*.dist` are not secrets. Without a terminal such files stay local with a message | The second confirmation from ADR-0015 must not be silent |
| Operator's repository | Nothing changes except one unreachable commit object of the snapshot (WIP), which git's `gc` removes over time; `push --no-verify` does not run the operator's pre-push hooks | Hooks are for pushing to the forge, not into the sandbox |
| Submodules | Not transferred; `up` says so | Out of scope |
| Scanning | The same `repos.FindCheckouts` (depth 3) as `project add --repos-from-path`, from the binding's folder | One rule for both places |

Evidence: unit tests with real git (`internal/localrepo`: transfer of the whole state and an untouched local repository, push over a clone with `origin`, a branch without a commit, `--no-dirty` with untracked files, fetch back), a CLI flow test (`cmd/smith/localrepo_test.go`), an integration test on the dev daemon with the real image and sshd (`TestIntegrationM13cLocalRepositoryThroughUp`).

## 9. Addenda

### 10 October 2026: findings from the reference host

Trial on the reference host with the build `v0.1.0-18-ga719577` (checked `/usr/local/bin/smith` and `bin/smith`, same SHA-256):

1. **Folder without `.git`:** the transfer works only for git checkouts, so a plain folder stays outside the sandbox without a single word; the agent sees an empty `/workspace`.
2. **Repository without a commit:** after `git init`, files that were never `git add`-ed are untracked for git, not dirty. Without `--include-untracked` there is nothing to transfer, so the folder in the sandbox is empty; `up` said so in only one line (`N untracked files stay local`). After a commit the transfer works.

**Decision A (10 October 2026): untracked files yes by default**, `--no-untracked` turns them off (replaces `--include-untracked`). Ignored files still never go; names that look like secrets still require a second confirmation in the terminal, and without a terminal they stay local. This changes D3 and section 7 and ADR-0015, where untracked files were opt-in. Reason: the operator expects the sandbox to see the working directory as they do ("whatever we worked on, the agent will need"), and `.gitignore` already keeps `node_modules`, build output and `.env` out.

**Decision C (10 October 2026):** an empty sandbox is a legitimate case, so `up` does not stop when nothing was transferred; a better display of this goes through ADR-0020 (CLI output layout).

### Folder without git (B, decided 10 October 2026: B-b)

The operator proposed `smith put` and `smith get` from ADR-0016 (SFTP through the same SSH alias, does not depend on git) for a folder without `.git`. A way to honor `.gitignore` without creating `.git` in the folder was checked (10 October 2026, git 2.55): a temporary git directory outside the folder, `git --git-dir=<tmp> --work-tree=<folder> ls-files --others --exclude-standard -z`, gives exactly the files that `.gitignore` does not exclude.

| | B-a: input through SFTP, return by hand | B-b: input through SFTP, return and protection through a manifest |
| --- | --- | --- |
| Input | the folder's files (per `.gitignore`, if there is one) into `/workspace/<folder>`, with the executable bit kept | same |
| Return | `smith get N /workspace/<folder> --out DIR --recursive`, `up` and `fetch` print it | `smith fetch N` creates a sibling folder `<folder>.smith-<sandbox>/` with the state from the sandbox, never over the original; prints a `diff -ru` command |
| Protection on purge | none (no commits); `--purge` only warns that changes are not tracked | manifest at input; `stop` compares with the sandbox, `--purge` refuses unfetched changes as with git |
| Cost | small | medium: manifest, comparison in the sandbox, copying back |

**Decision B (10 October 2026): B-b.** Reason: `destroy --purge` must not silently delete the agent's work just because the folder is not a git repository; the protection applies the same as for git.

How it works:

| Topic | Rule | Why |
| --- | --- | --- |
| When | A bound folder that contains no git checkout (`repos.FindCheckouts`, depth 3) is transferred as a folder into `/workspace/<folder name>`. A folder with checkouts transfers only the checkouts; files outside them stay local and `up` says so | One model per folder; a mixed folder is rare and stays for later |
| What goes | The files that `ls-files --others --exclude-standard` returns from a temporary git directory outside the folder: the folder's `.gitignore` and the operator's global ignore apply, `.git` is not created in the folder | The same rule as untracked files in a git checkout (decision A) |
| What does not go | Symbolic links, special files, names an SFTP batch cannot carry (`\ * ? [ { }`, control characters), nested repositories deeper than the scan; `up` lists them | Same as `smith put` (ADR-0016) |
| Secrets | Names that look like secrets (`SecretLike`) require a second confirmation in the terminal, without a terminal they stay local | Same as for git (section 8) |
| Size | More than 2 GiB in total is refused with a suggestion to add a `.gitignore` | The same limit as `smith get`; stops an accidental transfer of build output or media |
| Permissions | A file gets `0755` if it is executable locally, otherwise `0644`; directories `0755` | Like a git checkout under umask 022. An exception to ADR-0016 (`0600`, no `+x`) only for this path, because the project's scripts must work |
| Manifest | For each transferred file, the relative path and the git blob ID in SHA-256 format (`git hash-object --no-filters`, a temporary repository with `--object-format=sha256`), in the sandbox's record (`local-repos.json`, field `folders`) | The same tool on both sides, one process for all files, no differences between GNU and uutils coreutils in the image (Ubuntu 26.04) |
| Comparison | In the sandbox, the same list (`.gitignore` from the folder in the sandbox) and the same IDs; the difference against the manifest gives changed, new and deleted files. Recorded as for git: on `smith stop` and on `smith fetch` | The same validity rules for the check (`Verified`) as in section 8 |
| `smith fetch N` | Creates `<folder>.smith-<sandbox>/` next to the folder with the exact state of the folder in the sandbox: files with the same content as the local ones are copied locally, the others are downloaded through SFTP with the `smith get` rules (no links, `0600`/`0700`, size limit). Every fetch replaces that folder entirely (only if a previous fetch created it); the manifest becomes the downloaded state | `diff -ru <folder> <folder>.smith-<sandbox>` shows what the agent did; the original is never touched, nothing from the sandbox becomes executable on the host |
| `destroy --purge` | Refuses while the sandbox has changes that have not been fetched, as for git; `--discard-unfetched` deletes anyway | The same behavior for both cases |

Out of scope for now: a folder inside a git repository that is not its root (transferred as a folder, without the parent's `.gitignore`), files outside the checkouts in a mixed folder, transfer into a stopped sandbox (ADR-0016 F2).

### Implementation of A and B-b (10 October 2026)

| Topic | How it was done |
| --- | --- |
| Decision A | `--no-untracked` replaces `--include-untracked`; untracked files go by default, names that look like secrets still require a second confirmation (`confirmSecrets`, the same question for git and for a folder) |
| Folder list | `localrepo.ListFolder`: a temporary bare repository with `--object-format=sha256` in the system temp directory, `ls-files -z --others --exclude-standard` with `--work-tree=.` from the folder; a nested repository (`dir/`), a link, a special file and a name the SFTP batch cannot carry go into the list of skipped items, `up` prints them as details |
| Content ID | One `git hash-object --no-filters --stdin-paths` for all files, on the host and in the sandbox; a test checks that the ID is `sha256("blob <size>\0" + content)` |
| Input | One SFTP batch (`-mkdir` per directory from shallower to deeper, `put` and `chmod 644/755` per file); progress is read from the echo of the commands that `sftp -b` writes before each one (`sftpLimits.OnLine`), so the bar shows files and bytes |
| Status in the sandbox | `FolderStatusScript` (POSIX `sh`, `tr`, `mktemp`, git from the image): the same list per `.gitignore` from the folder in the sandbox, only regular files (`[ -f ] && [ ! -L ]`), then IDs in the same order; a nonexistent folder means everything was deleted |
| Record | `local-repos.json` gets `folders` (name, folder, `base` as a map of paths to IDs, `fetched_to`); the schema stays 1, because the field is optional |
| `smith fetch` | A staging directory next to the folder, files with the same ID as the local ones are copied, the others go through one SFTP batch with `MaxBytes` and size monitoring, then `transfer.Sanitize` (no links, `0600`/`0700`, 2 GiB limit); after the IDs of the downloaded state are checked, staging replaces the previous `<folder>.smith-<sandbox>/` (only if a previous fetch wrote it); `--json` gives a `fetch` report with branches and changes per folder |
| Purge | The same check validity rule as for git; `Unfetched` carries `name: 1 changed, 1 new, 1 deleted` |

Evidence (10 October 2026): tests in `internal/localrepo/folder_test.go` with real git (`.gitignore`, the executable bit, a link, no `.git` in the folder, the status script run through `/bin/sh` gives the same IDs as the host, a changed/new/deleted file, a nonexistent folder, unsafe paths), the CLI test `TestUpTransfersAFolderWithoutGitAndFetchesItBack` (a sandbox on disk, the SFTP batch applied to it, the real status script), the integration test `TestIntegrationM13dFolderWithoutGitThroughUp` on the dev daemon with the real image (Ubuntu 26.04): owner `dev`, permissions `644`/`755`, `build/` stays out, after the agent's changes `fetch` of a stopped sandbox gives `1 changed, 1 new, 1 deleted · 2 downloaded, 2 copied locally`, the original untouched, purge passes.

Environment limitation: the check before `smith stop` uses the default paths of the SSH files (`~/.ssh/smith.conf`), and ssh resolves `~` from the passwd entry, not from `$HOME`. In the integration test with a different `HOME` the check therefore fails and the sandbox stays unchecked (purge asks for `smith fetch`); for the operator these are the same directories.
