# ADR-0015: How a repository gets into the sandbox and how git auth is solved

- Status: ACCEPTED; phases P1 and P2 are implemented (P2 through `smith up`, ADR-0019), phase P3 (workspace as a registry object, GitHub App tokens, `glab`, PR link in `inspect`) is not. Decision 0 (the workspace/project/sandbox vocabulary and the rename) was **accepted and implemented** on 8 September 2026. Decisions 1, 2 and 3 were **revised and accepted on 9 September 2026**, after the operator clarified the goal (section "Goal that sets the order"). The same day the operator also closed the remaining questions: local transfer goes as candidate A (the sandbox as a git remote over the existing SSH), the token expiry defaults to 365 days, the Workflows permission is off by default, the headless profile is out of scope. Generic file transfer was split out into ADR-0016. The CLI surface of Decision 2 (`smith auth add --type git-forge`) was revised on 9 September 2026 at the operator's request, see the note in the section "`smith auth add`: guided flow with a template URL"; the same revision removed `--trust-domain` from the CLI and renamed `project add --repos-from` to `--repos-from-path`. The grant grammar (`smith project auth allow PROJECT PROFILE`, agent derived from the profile type, the first grant is the default) was revised the same day, see the note in the section "Grant without an agent". Addendum 27 September 2026: P2 (local transfer) is implemented through `smith up` in ADR-0019, with uncommitted changes by default and the way back through `smith fetch`; see the section "Addenda". Addendum 11 October 2026: the git-forge profile also carries an optional git identity (ADR-0021). Addendum 29 October 2026: the Checks permission was removed from the defaults, because a fine-grained token does not have it. Addendum 29 October 2026: the repository list limit is 1024 per request, with `--no-repo-limit` for an exception, and a scanned list with more than one repository asks for confirmation with a default "no"; see the section "Addenda". Addendum 23 November 2026: what of this document is not in the CLI, and what later decisions added; see the section "Addenda".
- Date: 8 September 2026; revision 9 September 2026.
- Finding context: #73 (`create --repo` exists but nothing consumes it), #86 (`export` and `import` carry the archive in one line of the control protocol)
- Related: spec 9.2 (git isolation, S13, S14), ADR-0002 (egress account `smith-runtime`), ADR-0006 (egress proxy), ADR-0011 (auth domain and secret store), ADR-0012 (trusted project), ADR-0013 (chunked image import)

## Goal that sets the order

The operator hands over a task and does nothing until the agent finishes. The agent comes up, clones the repositories, works, pushes a branch and opens a pull request. The result arrives as a PR on the forge, not as something the operator pulls out of the sandbox and then turns into a PR himself.

The first version of this ADR put the path without a token first, because it avoids a secret in the sandbox. That optimized the wrong thing: that whole path exists so that the operator pulls out the work by hand. So the order is reversed: token, clone and task handover are P1; transfer of a local repository and the way back without a token are P2.

```mermaid
sequenceDiagram
    participant O as operator
    participant C as smith CLI
    participant D as smithd
    participant S as sandbox
    participant F as GitHub
    O->>C: smith auth add gh-work --type git-forge [--repo URL | --repos-from-path DIR]
    C-->>O: template URL (and the repository list for the form, if given)
    O->>F: create the token on the prefilled form
    O->>C: paste the token
    C->>F: verify the token (push access per repository, or authentication only)
    C->>D: auth.add (sensitive method, secret in the secret store)
    O->>C: smith create task-42 --project P --task-file T --start
    C->>D: sandbox.create, sandbox.start
    D->>S: credential as a staged tmpfs file, task as a file
    S->>F: git clone through the proxy, the helper gives the token
    S->>S: the agent works on the task
    S->>F: git push, gh pr create
    F-->>O: pull request
```

## Context

Today a sandbox gets an empty `/workspace` volume. `smith create --repo URL` writes `repo_url` into the policy and the story ends there. The operator has projects cloned locally, public and private, and wants to give a task on an existing repository and get a PR back, without a manual step in between.

What exists as a building block, verified in the code on 8 and 9 September:

- Auth domain (ADR-0011): typed profiles (`claude-subscription`, `anthropic-gateway`), secret store, per-project grants (ADR-0012). A grant is the triple project, agent, profile.
- `MountSpec`: read-only bind of a **directory** from the daemon's state dir into the sandbox. The host key and `authorized_keys` already travel this way, and `authorized_keys` is rewritten while the sandbox runs (A23). Limitation: in rootless Docker the container root is the same account as `smith-runtime`, so a mount carries a secret only to a process that runs as root in the container (sshd reads the host key); a file that `dev` would read, mapped to a subuid, would have to be readable by everyone on the host.
- `sessioninit.Prepare()` runs in the container at start, as container root **without** `CAP_DAC_OVERRIDE`. `/workspace` is owned by `dev`, so everything written there goes as `dev` (precedent `mkdirAsUser`). Session-init is started with argv flags (`--profile`, `--run-id`, `--session-id`), without a configuration file; everything smithd asks for after the start goes through exec of its subcommands (`agent stage`, `agent start`). Clone is sandbox-side, as a session-init subcommand that smithd execs after the start: the spec asks for sandbox-side, without host shell hooks.
- The interactive image has `git` and `git-lfs`; it does **not** have `gh`.
- The agent starts as `claude --session-id <id>`, without a task; today the task is typed through `attach`.
- The control channel is a JSON line of up to 1 MiB (`MaxLineBytes`). `sandbox.import` and `sandbox.export` carry the archive in that one line (finding #86). For large payloads there is the chunk protocol `image.import.begin/chunk/commit/abort` with 512 KiB parts (ADR-0013). The channel is also used through the SSH stdio relay (`--remote`), so FD passing is not a general mechanism.
- `VolumeArchiver` (`ArchiveVolume`, `RestoreVolume`) works through a helper container and needs a **stopped** runtime.
- `Executor.Exec` in a live runtime accepts stdin and returns stdout in memory; `Stream` gives a live two-way stream.
- Sandbox sshd: `AllowUsers dev`, publickey only, keys with `no-agent-forwarding,no-X11-forwarding,no-user-rc` but without `restrict` and without a forced command, so the exec channel works (`smith ssh NAME -- CMD`, `smith code`).
- `smith-runtime`, the daemon account, has egress only toward the egress proxy on loopback (nftables, ADR-0002); it has no direct internet access.
- The egress allowlist already carries `github.com:443`, `api.github.com:443`, `*.githubusercontent.com:443`, `gitlab.com:443`.

The constraint that shapes everything else: **`smithd` runs as `smith-runtime` and cannot read the operator's home.** That is intentional. So everything that starts from a local repository must be packed or sent by the `smith` CLI, as the operator.

## Decision 0: workspace, project, sandbox, and what is inside outside our domain

The first version of this proposal put the workspace below the project, as a set of repositories. The operator turned that around and his layout is better, because it matches what already exists in the database as an unnamed notion:

| Layer | What it is | What it carries |
| --- | --- | --- |
| **workspace** | a company or a personal domain | trust and credentials: auth profiles and their grants, default egress and limits, the set of projects under it |
| **project** | one product | code: an ordered set of repositories with a primary one, default agent, default sandbox policy |
| **sandbox** | one instance | boundary: one container, volumes, egress identity, SSH endpoint, resource budget, a conversation that continues |

The argument that this is the right layout, and not a matter of taste: today the `trust_domain` field sits both on the project and on the auth route, as a string. That is already the workspace, only as a label instead of an object. A company credential (Claude Team account, the company's GitHub App) naturally belongs to the company, not to one product, and today this is expressed by granting the same profile by hand to every project. A workspace as an object sorts that out: a profile is registered once at the workspace level, the project inherits it and may only narrow the choice.

```
smith workspace add company
smith auth add gh-work --workspace company --type git-forge --host github.com
smith project add company-product --workspace company \
  --repo https://github.com/org/api#main \
  --repo https://github.com/org/web \
  --repo https://github.com/org/shared-libs#main \
  --primary api
smith create task-42 --project company-product --agent claude --task-file task.md --start
```

A project may also be a single repository; the set is there because a product is often not one repository, and because the agent needs to see neighboring repositories to have context. The agent's working root is `/workspace`, which holds `/workspace/api`, `/workspace/web`, `/workspace/shared-libs`. The root is not the root of one repository.

Two things not to mix up later:

- **`.smith.yaml` is read only from the primary repository.** ADR-0012 gives repo configuration the right to narrow the auth profile choice; if every repository in the project had that right, it would not be clear who decides.
- **The `/workspace` path in the container is not the workspace object.** The path stays because it is a convention that tools expect; the object is the company level. That is also why the commands that work on a sandbox are not called `smith workspace ...` (Decision 1, "Getting the work back").

### Why one sandbox has exactly one runtime

The proposal "one container, several sandboxes in it" fails on what is defined per container today: egress token and mode (through `HTTP_PROXY`, so the audit would lose who asked for what), network policy, cgroup budget, sshd with a host key and a leased relay port, `/home/dev` with agent state and the credential cache, the credential handed to the agent process at start, and all lifecycle operations (`stop`, `pause`, `purge`, `export`). If all that is shared, those "sandboxes" are not isolated from each other and the name would mislead.

The need for wider context is solved with content, not with a new boundary: several repositories in one sandbox (above) and, when the intent is to share everything, several agents in the same sandbox as Herdr panes. The runtime cost is not what limits parallelism; agent memory and processes are. The real cost is disk, because five sandboxes over the same repositories hold five copies. Sharing a volume between sandboxes is not introduced because it would break the same boundary.

### The word "session" means two things; the proposal is to rename ours to **sandbox**

Inside the container the agent has its own sessions and its own subagents. The collision is not cosmetic: the whole domain of this tool is running coding agents, so that word will collide in every conversation, document and output.

The candidates the operator listed and why I chose otherwise:

- **Runtime.** The word is already taken, twice. In the code `RuntimeRef`, `RuntimeStatus`, `RuntimeRunning` and `runtime_state` mean a **one-off box** that is created and destroyed, and the account `smith-runtime` (127 occurrences, visible in `doctor`, `setup` and the nftables rules) owns those boxes. The deciding detail: a session **outlives** its runtime. `smith destroy` removes the runtime and keeps the volumes, the identity and the conversation, so `resume` makes a new runtime over the same data. If we call the lasting thing runtime, we are left without a name for the transient one.
- **Instance.** Clean, but empty: an instance of what. When microVMs arrive, "instance" will read as VM, and the same confusion comes back.
- **Container/VM as two words.** Leaks the backend into the user's vocabulary and into the CLI: every command would have to exist in two forms, and the user would have to know what they have. That is already solved elsewhere, `smith list` shows a `BACKEND` column with `docker-rootless`, so a microVM will be a new value of that field, not a new noun.

The proposal is **sandbox**, for four reasons:

1. The spec already uses it in exactly that meaning, twelve times: "Herdr server inside the sandbox", "`smithd` outside the sandbox", "sandbox-side helper". We do not introduce the word, we acknowledge it.
2. It collides with nothing: it appears three times in the Go code.
3. It names what the thing is, the isolation boundary, and applies equally to a container and to a microVM.
4. It leaves `runtime` to the transient box, where it already is. The sentence "the sandbox's runtime was brought up again after the reboot" makes sense; "the runtime's runtime" does not.

Final vocabulary:

```mermaid
flowchart TD
    W["workspace<br/>company, trust and credentials"] --> P["project<br/>product, set of repositories"]
    P --> S["sandbox<br/>lasting environment, isolation boundary"]
    S --> R["runtime<br/>container or microVM, one-off"]
    R --> C["conversation<br/>the agent's native conversation"]
    C --> A["subagents<br/>outside our domain"]
```

With that `smith list` becomes readable without explanation: a row is a sandbox, the `RUNTIME` column is the state of its box, the `BACKEND` column is its type.

The cost of the rename, measured on today's code:

| Layer | Size | Risk |
| --- | --- | --- |
| documentation, CLI texts and output | a few files | none |
| control protocol (`session.create` and 12 more methods) | 13 names | breaks the contract between `smith` and `smithd`, but they ship together and check the version |
| Go identifiers | about 1059 in the core, 3054 occurrences of the word in total | mechanical, the compiler catches everything |
| database (`sessions`, `session_id` foreign keys) | migration | the only part that touches the live registry on the host |

Recommendation on timing: now, before v1. Today there is one host, one user and one registry; every later moment is more expensive. If it is done, it is done all the way, including the database, because a half rename leaves two vocabularies forever.

**Accepted and implemented on 8 September 2026.** The rename was done as one commit without a behavior change: Go identifiers and the package `internal/session` -> `internal/sandbox`, 13 control protocol methods `session.*` -> `sandbox.*`, database migration 0008 (tables `sessions`, `session_locks`, `session_auth_bindings`, `session_config_bindings` and every `session_id` column), the variable `SMITH_SESSION_ID` -> `SMITH_SANDBOX_ID`, CLI texts and operator documentation.

What was intentionally **not** renamed, and why:

| Stays | Reason |
| --- | --- |
| `native_session_id` in the registry | that is the agent's session, not ours; the name is correct |
| Docker label `smith.session` and role value `session` | a label cannot be changed on a volume that already holds the operator's work; this is an on-disk record, not vocabulary |
| user name `session` in `Proxy-Authorization` | both old and new are accepted: a sandbox that was running while the binaries were changed carries the old one in `HTTP_PROXY`, which cannot be changed (finding #62) |
| scope value `session` in the access manifest | same reason: a live sandbox would be left without SSH until restart |
| keys `session_defaults`, `session_proxy`, `session_listen_port` and values `cache_scope: session`, `identity_scope: session-uuid` in the configuration | the operator's file on the host; old names are translated on read, and `doctor` warns to rename them (otherwise the daemon would go into a restart loop, finding #54) |
| the binary `smith-session-init` and the package `internal/sessioninit` | they live in the image; they change with the next image version, so the rename does not break sandboxes with a pinned old image |
| `MaxSessions` in the sshd drop-in, `[session]` in the Herdr configuration, `auto_memory: session` | other people's vocabularies |

Historical documents (the progress log, the findings table, earlier ADRs) were not rewritten: they carry a note that the word session in them means sandbox.

### What we do not control inside, and what still applies to all of them

The operator is right that we can neither see nor limit subagents and extra conversations one by one, and we do not try. Two levers still act on everything inside at once, no matter how many there are:

- **The sandbox's cgroup budget.** By default 40 GiB of memory and 2048 processes, within the aggregate 48 GiB and 8192. Ten subagents that all build cannot leave that frame or drag the host down with them. That is also the reason per-sandbox limits exist, even though we do not know who uses them.
- **The sandbox's egress policy.** Allowlist or `public`, the same for every process inside, because it is enforced at the proxy and in nftables, not in the agent.

The price we pay in return, which should be said out loud: the audit names the sandbox, not the subagent that sent the request, and there is no boundary between agents in the same sandbox. Isolation exists between sandboxes, never inside one. Whoever wants two jobs not to see each other makes two sandboxes. That is also the only reason a sandbox stays tied to exactly one runtime.

## Decision 1: how a repository gets into the sandbox

### One flag, three forms

| `--repo` value | Meaning | Phase |
| --- | --- | --- |
| (nothing) | an empty lasting volume, as today | exists |
| `URL[#REF]` | session-init clones through the proxy on the first start; token from the grant if the repository needs auth | P1 |
| `PATH[#REF]` | the operator's local clone is transferred into the sandbox | P2 |

A URL and a local path cannot be confused, so the `clone:` and `seed:` prefixes from the first version are not needed. `#REF` picks the branch or tag that is checked out; without it, it is the upstream default branch.

The source is given on the project, or ad hoc on `smith create` for work outside a registered project. On the project there are two forms: a repeatable `--repo`, or `--repos-from-path DIR`, which walks through a folder, takes the URL from the `origin` of each git repository and records them all. Both forms give the same layout in the sandbox.

Layout: `/workspace/<name>`, where the name is the last segment of the URL without `.git`. Two repositories with the same name are resolved explicitly: `--repo api-v2=URL`. `--primary NAME` picks the repository from which `.smith.yaml` is read; without the flag it is the first one given. The agent's working root stays `/workspace`.

URL normalization: the `origin` of a local repository is often the SSH form, `git@github.com:org/api.git`. The sandbox goes only HTTPS through the proxy, so the CLI rewrites it to `https://github.com/org/api.git` and refuses a URL it cannot rewrite, with a message.

### What session-init does

The clone goes from the container, through the proxy, on the first start. After the runtime start and the git credential staging (Decision 2), and before the agent starts, smithd execs `smith-session-init workspace init` with the repository list on stdin. The subcommand runs:

- as `dev`, with `WorkloadEnv` so that the proxy variables apply, and with `GIT_TERMINAL_PROMPT=0` so that git fails at once instead of waiting for input that never comes;
- idempotently: clone into a temporary directory, then rename; if `/workspace/<name>/.git` already exists, skip. A resume over an existing volume touches nothing;
- the credential is read by the same helper the agent later works with (Decision 2), so a private repository passes if the project has a grant, and a public one passes without any grant;
- a failure does not bring the sandbox down: the workspace for that repository stays empty, a marker in the ready directory and the journal say why, `inspect` shows it;
- submodules and LFS objects are not fetched automatically; `.gitmodules` in the clone gives a warning in `inspect`.

### Transfer of a local repository (P2): the sandbox as a git remote

The need: the operator has a repository without a remote, or uncommitted changes he wants to hand to the agent. Both candidates respect spec 9.2: explicit transfer, never a bind mount, uncommitted and untracked only with a clearly shown flag, ignored never.

**A. The sandbox as a git remote over the existing SSH.** The sandbox already has sshd with a pinned host key and the operator's key, and `smith ssh-config` already writes an alias. Git over SSH is then `git push <alias>:/workspace/api feature/x`, without a single new line of transport code: the exec channel is open, `git-receive-pack` is in the image, the git protocol transfers only the missing objects. Flow: `smith create task-42 --repo ~/Projects/api#feature/x --start` creates the sandbox; session-init does `git init`, or a clone from upstream if the local repository has an `origin`; the CLI waits for SSH READY, pushes, and only then lets the agent go with the task. Uncommitted changes go as a temporary commit made over a temporary index (`GIT_INDEX_FILE`, `write-tree`, `commit-tree`), which does not touch the operator's index or working directory, and is pushed as `refs/smith/wip`; untracked files go into that commit only with `--include-untracked`, after the same check for files that look like secrets. Session-init sets `receive.denyCurrentBranch=updateInstead` in the sandbox repository, so that a push into the checked-out branch also refreshes the working directory. The way back without a token is symmetric: `git fetch <alias>:/workspace/api` from the operator's repository. The host thus executes nothing from the agent's repository, it only receives a pack that its git checks (S14). Works with `--remote` too, through the gateway. Cost: it needs the interactive profile (sshd) and a runtime that is running at the moment of transfer.

**B. Bundle through a chunked upload.** The CLI, as the operator, makes a complete `git bundle` (committed only; `--include-dirty` as a patch), checks it with `git bundle verify`, sends it through a generalized chunk protocol (`blob.upload.*`, the same pattern as for the image), the daemon spools it into the state dir and puts it into the workspace volume through `RestoreVolume` before the first start; session-init clones from it and deletes it. The way back: `smith pull NAME` runs `git bundle create -` in the live runtime through `Exec`, incrementally, `refs/heads/* --not --remotes=seed`, so a chunked download is also needed, which does not exist today. Cost: two new transport mechanisms and CLI-side git logic. Advantage: works for the headless profile and for a stopped sandbox too, through a helper container.

**Operator decision, 9 September: A.** The same result, zero new transport, naturally incremental in both directions, and everything it needs already exists. B is not done. It stays recorded as an alternative in case the headless profile is ever needed for this flow, which the operator does not foresee: for now headless serves tests. Generic file transfer, which would share the chunk transport with B, is a separate feature in ADR-0016, and nothing in this ADR waits for it.

### Getting the work back

The primary way back is a pull request (Decision 2). When there is no token, the way back is `git fetch` from the sandbox over the same SSH alias (candidate A); the command `smith pull` from candidate B is not introduced. None of that goes through `ArchiveVolume` while the sandbox runs, because that path needs a stopped runtime, and the operator does not want to shut down the agent in the middle of a conversation to see what it did. Files that are not in git go through `smith put` and `smith get` from ADR-0016.

Names: commands that work on a sandbox are named after the sandbox (`smith put`, `smith get` in ADR-0016), never `smith workspace ...`. In Decision 0 `workspace` is the company object; the `/workspace` path in the container is not that object.

A bind mount of the operator's working directory is **not introduced**, not even read-only. The spec forbids it (9.2), `smith-runtime` could not read it anyway, and it is not needed: the sandbox has a full repository with history and no path back to the host.

## Decision 2: git credentials

Rules that stay in force: the secret does not go into argv, not into the container's `Config.Env`, not into the journal. And the rule the operator asks for: **git never authenticates from scratch inside the container.** That is not an intent but a mechanism: `GIT_TERMINAL_PROMPT=0` in the sandbox environment, so git without a helper fails at once.

### Profile type `git-forge`

"Forge" is the general name for a service that hosts git repositories: GitHub, GitLab, Bitbucket, Gitea. `git-forge` is a new auth profile type in the existing domain, next to `claude-subscription` and `anthropic-gateway`: the same secret store, the same grants, the same secret rules, only a different kind of secret and a different consumer.

| Field | Source | What it is for |
| --- | --- | --- |
| `host` | `--host` (`github`, `gitlab` or the host of a self-hosted instance), optional; without the flag from the `--repo` URLs, otherwise `github.com` | the helper answers only for this host; `auth add` checks that it is on the egress allowlist, because otherwise CONNECT would fail and the error would look like a token problem |
| `forge` | derived from the host: `github.com` is GitHub, `gitlab.com` GitLab, otherwise `generic`; `--forge` only as an override for self-hosted instances | decides which CLI tool gets the token, which user name goes with the token, and which template URL is built |
| `owner` | derived only from the repositories, never a flag, empty without repositories | the resource owner of a GitHub token, only for `target_name` on the form; one token has exactly one |
| `repos` | `--repo URL` (repeatable) and/or `--repos-from-path DIR`, optional | the list for the form, for the token `description` and for the check after entry; without it the token is for the whole account and only authentication is checked |
| `username` | default per forge; `--username` required for `generic` | what git sends with the token; GitHub and GitLab do not check the name |
| `expires_at` | from `--expires-in DAYS`, default 365, manual override allowed, `none` is refused | `auth check` warns 30 days before expiry, which today is not possible even for the Claude token |
| `permissions` | the fixed set below; `--allow-workflows` adds `workflows=write`, off by default; the flag's default value is changed in `config.yaml` (`auth.git_forge.allow_workflows`) | a record of what was requested on the form; a project can require a profile with Workflows (`project add --requires-workflows`), which is checked at grant time |
| token | `--secret-stdin` or prompt | secret store, like every profile |

The credential helper itself does not know about the forge. The git protocol is the same for all: git says which host it needs a credential for, the helper answers with `username` and `password` or stays silent. The forge matters outside the helper: which tool we give the token to (`gh`, `glab`, nobody), which name we send, and whether a short-lived path exists (P3).

### `smith auth add`: guided flow with a template URL

Since 26 August 2025 GitHub supports prefilling the fine-grained token form through URL parameters. The GitLab classic PAT does too, with `name`, `description` and `scopes`; the GitLab fine-grained token (beta in 18.10, GA in 19.2, limited to a project or group) has no documented prefill, so for it the command prints what to choose on the form. The command uses this so that the operator picks nothing by hand except the repositories.

> **CLI surface revision, 9 September 2026, at the operator's request:** adding a git credential is "add a secret to the system", not "describe repositories". `--owner` was removed (it was confusing; the resource owner is still derived, but only from the repository URLs and only to prefill `target_name`). Repositories are **optional** and exist only so the operator can check that the token reaches them; a token for the whole account is the normal case. Without repositories Smith checks only that the token authenticates, and the token's scope is what was chosen on the form: GitHub defaults to "All repositories" there, so such a token as a rule covers the whole account (or the organization chosen as resource owner). The command, `inspect` and `check` say so in those words. `--repos OWNER/NAME,...` was replaced by a repeatable `--repo URL` (https or ssh form, the same normalization as for `project add`), `--repos-from DIR` was renamed to `--repos-from-path DIR` and the path is used only for scanning clones, never for deriving the owner or anything else. `--host` is optional, with the shorthands `github` and `gitlab`; without it, it is derived from the `--repo` URLs, otherwise it is `github.com`. `--open` was replaced by `--no-open`: in an interactive terminal the URL opens by itself. `--trust-domain` was removed from `auth add` and `project add`, because nothing uses it (it was only validated and stored; the database columns stay, the new value is empty).

```
smith auth add gh-test --type git-forge                       # token for the whole account, GitHub, the form opens by itself
smith auth add gh-work --type git-forge --repos-from-path ~/Projects/acme --expires-in 365
smith auth add gh-work --type git-forge --repo git@github.com:acme/api.git --repo https://github.com/acme/web
smith auth add gl-work --type git-forge --host gitlab --no-open
```

| Flag | What it does |
| --- | --- |
| `--host VALUE` | optional; `github` and `gitlab` are shorthands for the public instances, anything else is the host of a self-hosted forge; without the flag the host is derived from the `--repo` URLs (all must be on the same host, otherwise an error naming the hosts), and without them it is `github.com`; the allowlist check on the daemon stays |
| `--repo URL` | optional, repeatable; clone URL in https or ssh form (`git@github.com:owner/name.git` is rewritten to `https://github.com/owner/name`, the same normalization as for `project add`); each is printed for the form and checked for push |
| `--repos-from-path DIR` | optional; walks through the folder (depth 3), takes the URL from the `origin` of each clone on the chosen host; clones from other hosts are skipped with a note; the path is used for nothing else |
| `--expires-in DAYS` | expiry, default 365, `none` is refused; goes into the URL and into the profile; the expiry the forge reports for the token takes precedence |
| `--allow-workflows` | adds `workflows=write`; without it a push that touches `.github/workflows` fails |
| `--no-open` | do not open the URL; without the flag, in an interactive terminal (stdin is a TTY and there is no `--secret-stdin`) the URL is opened through `xdg-open` if it is on PATH, only for GitHub and GitLab; the URL is always printed |
| `--forge`, `--username` | override for self-hosted instances and generic servers; rarely needed |
| `--secret-stdin` | as today |

Resource owner: if the repositories belong to several owners, the command does not guess: it prints the groups, explains that a GitHub fine-grained token has exactly one resource owner and suggests one profile per owner (`--repo` only for the repositories of one owner). Without repositories `target_name` is not sent and the form defaults to the user.

Command flow for the whole account:

```
$ smith auth add gh-test --type git-forge
No repositories given: Smith verifies only that the token authenticates. Its scope is what you choose on the form; the default there, "All repositories", covers every repository of the account (or of the organisation chosen as resource owner).

Open this URL and choose the repositories the token may reach; the form defaults to "All repositories", and the resource owner defaults to your account:
https://github.com/settings/personal-access-tokens/new?name=smith-gh-test&description=...&expires_in=365&contents=write&pull_requests=write&issues=read&actions=read&statuses=read

paste the token the forge just created for profile gh-test (nothing is echoed): ********
Verified: the token authenticates as alice (no repository was checked).
GitHub reports the token expires on 2027-09-09 00:00 UTC.
Profile gh-test stored; expires 2027-09-09.
```

Command flow with repositories:

```
$ smith auth add gh-work --type git-forge --repos-from-path ~/Projects/acme
Repositories the token must reach on github.com (3, owner "acme"):
  acme/api       ~/Projects/acme/api
  acme/web       ~/Projects/acme/web
  acme/shared    ~/Projects/acme/shared

Open this URL and tick the 3 repositories above under "Only select repositories":
https://github.com/settings/personal-access-tokens/new?name=smith-gh-work&description=...&target_name=acme&expires_in=365&contents=write&pull_requests=write&issues=read&actions=read&statuses=read

paste the token the forge just created for profile gh-work (nothing is echoed): ********
Verifying:
  acme/api push OK
  acme/web push OK
  acme/shared push OK
Profile gh-work stored; expires 2027-09-09.
```

What is prefilled and what is not, per the official documentation:

| Form field | Parameter | Values |
| --- | --- | --- |
| token name | `name` | up to 40 characters |
| description | `description` | up to 1024 characters |
| resource owner | `target_name` | user or organization; sent only when derived from the repositories |
| expiry | `expires_in` | 1 to 366 days, or `none` |
| permissions | `<permission>=read|write|admin`, snake_case | `contents=write`, `pull_requests=write`, `workflows=write` are from the official examples |
| **repository choice** | **no parameter** | the operator clicks by hand |

The repository choice is the only gap, and it is closed from two sides: the command prints the list to tick and puts it into `description`, so it is visible on the form itself; after the token is entered, the command checks for every repository in the list whether the token really has push access, and refuses to store the profile if one does not, naming that repository. The check is done **in the CLI, as the operator, at the moment of entry**: that is the only moment when the token is in hand, because the daemon never returns a credential.

Without repositories the check is best-effort and never a scope check: GitHub `GET /user` (or `<host>/api/v3/user` for enterprise) with the same headers; 200 prints the login and stores, 401 refuses ("the token was rejected"), any other status warns that the token was not verified beyond authentication and stores it anyway; the header `github-authentication-token-expiration` is printed and, when it parses and is in the range 1-366 days, becomes the profile expiry instead of `--expires-in` (the command says so). GitLab `GET <host>/api/v4/personal_access_tokens/self` with `PRIVATE-TOKEN`: 200 prints `active`, `scopes` and `expires_at`, `expires_at` becomes the profile expiry, a missing `write_repository` or `api` scope is a warning; 401 refuses, anything else warns and stores. Generic host: stores without a check and says that nothing was verified.

A token has exactly one resource owner (GitHub). If the repositories belong to two owners, the command does not guess: it prints both groups and suggests one profile per owner. A GitLab token is for the whole account, so there the repositories may come from several groups and the owner is not recorded.

Permissions the agent gets as a contributor, without Administration, Secrets, Deployments:

| Permission | Level | Why |
| --- | --- | --- |
| Contents | write | clone and push |
| Pull requests | write | opens a PR, comments |
| Issues | read | reads the task if it is tied to an issue |
| Actions, Commit statuses | read | sees whether CI passes on its PR |
| Workflows | write, only with `--allow-workflows` | without it a push that changes `.github/workflows` fails |
| Metadata | read | GitHub adds it by itself |

The parameter names `contents`, `pull_requests` and `workflows` are from the official examples; `issues`, `actions` and `statuses` are checked on the form during implementation, because the documentation does not give an exhaustive list. Checks was in the table until 29 October 2026 and was removed, see the addendum of that day.

**Workflows, operator decision on 9 September: off by default.** The permission is baked into the token at creation, so after that neither the project nor the sandbox can change it. That is why the setting lives in two places with different roles: `config.yaml` (`auth.git_forge.allow_workflows: true`) changes the flag's default value on `auth add`, and a project can declare that it needs it (`smith project add --requires-workflows`), so `project auth allow` refuses a grant of a profile without that permission, with a message naming the profile and why. GitLab has no equivalent: no scope limits changes to `.gitlab-ci.yml`; `write_repository`, or `Code: Push` for a fine-grained token, allows any push. Protection on GitLab is on the server side: protected branches and protected CI variables, which a pipeline from an unprotected branch does not see. That is why `--allow-workflows` has no effect for a GitLab profile and the command says so.

### Grant without an agent

`smith project auth allow PROJECT gh-work`, without `--agent`: the git token applies to the sandbox, not to one agent, because git and `gh` use it, not the agent process. Today `ProjectGrant` is the triple project, agent, profile; for `git-forge` the agent field is empty or `*`, which is settled during implementation with a migration. `.smith.yaml` from the primary repository may narrow the choice, per ADR-0012.

> **Grant grammar revision, 9 September 2026, at the operator's request:** `--profile` was redundant, and `--agent` and `--default` were unclear. The profile is now the second positional argument: `smith project auth allow PROJECT PROFILE [--agent NAME] [--default]` and `smith project auth revoke PROJECT PROFILE [--agent NAME]`; `--profile` does not exist. The agent is derived from the profile type when the type serves exactly one agent: `git-forge` grants to the whole sandbox (agent `*`, `--agent` is refused with a message), `claude-subscription` and `anthropic-gateway` give `claude`. `--agent` stays as an explicit override, for a future type that could serve several agents (then it is required, the message names the flag) and for test adapters. The first profile granted to a project for some agent becomes the default for that agent by itself, and the command prints so (`made the project default for claude`); `--default` is needed only to move the default to another profile. A repeated `allow` of the same profile (approval of a new metadata revision) keeps the default. `revoke` of the default deletes the default, and if exactly one grant is left for that agent, it becomes the default and the command prints so. `explain`, `apply` and `project show` are unchanged.

### Delivery into the sandbox

Through a staged file in the container, not through the environment and not through a mount from the host:

- After the runtime start, before the clone and before the agent starts, `smithd` writes the **per-sandbox** credential into a tmpfs file in the container, `/run/smith-git/credential`, through exec of `smith-session-init git-credential stage` with the content on stdin: root-owned, group `dev`, `0640`, the same channel through which the Claude token travels today in the staged launch. A bind mount from the host, as it stood in the first version, does not work for this secret: in rootless Docker the container root is the same account as `smith-runtime`, so a `0600` file on the host is readable only by root in the container, and a file readable by `dev` would have to be readable by everyone on the host. The host key goes through a mount because sshd reads it as root; git runs as `dev`. Refreshing is the same exec with new content while the sandbox runs, so `smith auth import` reaches running sandboxes at once, without a restart; nothing is written to the host disk outside the secret store. On `stop` the tmpfs disappears with the runtime.
- The image has `smith-git-credential`, a small program registered as `credential.helper` in the system gitconfig. It works by the documented git credential protocol: `get` on input, `key=value` lines on output, an empty line at the end. It answers **only** when the host in the query matches the profile host; for everything else it stays silent, so the token cannot leak toward another host. It returns `password_expiry_utc` when it knows it, so git does not cache a short-lived token, and `ephemeral=1`. It accepts and ignores `store` and `erase`, so that git does not try to cache the credential in the home volume.
- `gh` enters the image as a pinned artifact (`images/versions.lock.yaml`, SHA-256 like the others). Its token does not go through `GH_TOKEN` in the agent's launch environment: that environment is fixed for the life of the process, so an hourly token from P3 would die after an hour, and every subprocess of the agent inherits it, from build tools to tests. Instead, on every start the host writes a shim `~/.local/bin/gh`, following the precedent of the `smith-agent` script, which reads the current token from the same staged file and execs the real `gh` with `GH_TOKEN` set only for that process. For a self-hosted instance the shim also sets `GH_HOST`. One source of truth, refreshing works for git and for `gh`, the token is never in the agent's environment. GitLab gets the same with `glab` when its turn comes.

What the agent sees: `git push` and `gh pr create` work, without a login. The token appears neither in argv, nor in `Config.Env`, nor in the journal, nor in Herdr text.

### Maintenance

| Command | What it adds for `git-forge` |
| --- | --- |
| `smith auth inspect ALIAS` | host, forge, repository list (can be empty), owner when derived, permissions, expiry date |
| `smith auth check ALIAS` | days to expiry with WARN below 30, host on the egress allowlist; no network call, because the credential is not available to the CLI |
| `smith auth import ALIAS` | renewal: prints the same template URL from the stored metadata (repositories can be empty), reads a new token, checks it as on `add` (push per repository or authentication only), stores it; running sandboxes get the new token through re-staging |

### P3: GitHub App with hourly tokens

When it proves necessary, the same profile gets a second token source, `--github-app` with an App ID and a private key. `smithd` signs a JWT valid for up to ten minutes, calls `POST /app/installations/<id>/access_tokens` with the list of repositories and permissions, and gets a token valid for one hour. That call goes through the egress proxy, because `smith-runtime` has no other way out. Refreshing is a timer in the daemon for every running sandbox that has such a grant, plus re-minting on daemon restart; today the daemon has no periodic job of that type, so this is a new mechanism. The helper and the shim do not change: they read the same staged file. An App can be registered under a personal account and installed only on it, so this is not only for organizations.

### What the providers offer (verified in the official documentation on 8 and 9 September)

| Forge | Short-lived credential | Duration | Reach | User name for HTTPS |
| --- | --- | --- | --- | --- |
| GitHub App installation token | yes, the only real one | exactly 1 hour | `repositories` and `permissions` per request | `x-access-token` |
| GitHub fine-grained PAT | no | up to 366 days or no expiry; an organization can impose a maximum | chosen repositories of one owner | any |
| GitLab personal access token (classic, scopes) | partly, has `rotate` | at most 365 days, an admin can allow up to 400 | the whole account | any non-empty |
| GitLab fine-grained personal access token (GA in 19.2) | partly, `rotate` | 365 days by default | a chosen project or group; git needs `Code: Download` for clone and `Code: Push` for push | not documented separately; as for the classic PAT |
| GitLab project access token | partly | smallest unit one day | one project | any |
| Bitbucket repository access token | not documented | an expiry exists, with no documented minimum | one repository | `x-token-auth` |

Conclusion: being short-lived is a property of the provider, not something Smith can impose. The design works with a long-lived credential and uses a short-lived one when it exists. The price the operator accepts in P1: the PAT lives in the sandbox while it runs. It is mitigated by being narrowed to exactly those repositories and those permissions, it can be revoked with one click, the helper answers only for one host, and `auth check` reports the expiry.

## Decision 3: task handover

The hands-off flow needs the agent to get the task at start, but today it starts without one and waits for `attach`. `smith create` (and `smith start`, when the agent is started later) gets `--task TEXT` or `--task-file PATH`. The text is written into the sandbox as a file through the existing `writeSandboxFile`, outside the repository, and the adapter hands it over as the first prompt of the conversation. The Claude Code adapter does this through an initial prompt with `--session-id`; other adapters per their own contract. The task is not a secret, but it does not go into `Config.Env`, for the same reasons as everything else. When the agent finishes, the PR is on the forge; in P1 `inspect` shows whether the task was handed over, and reading the PR link is a later step.

## SSH to the forge: possible, but not recommended

It is not true that SSH cannot go through our proxy. `ssh` supports `ProxyCommand`, so `git@github.com` goes through a CONNECT tunnel if port 22 is put on the allowlist entry, because the policy looks at host and port, not the protocol. The real obstacle is different: the private key would end up in an untrusted environment, and a key has neither per-sandbox revocation nor a narrow reach like a token. That is why the recommendation is HTTPS with a token. If someone insists on SSH, the only acceptable form is a per-sandbox deploy key that the control plane generates and revokes, which is a separate decision.

This is not to be confused with SSH **into** the sandbox, which already exists and which candidate A in Decision 1 uses: there the operator enters the sandbox with his key, the sandbox gets nothing.

## Mapping to the operator's scenarios

| Scenario | What the operator does | What happens |
| --- | --- | --- |
| Task from scratch, PR back | `smith create task-42 --project P --task-file t.md --start` | the sandbox clones the project's repositories with the token from the grant, the agent works, pushes a branch, opens a PR |
| Review of my branch | pushes the branch to the forge, then the same as above with `#feature/x` | the agent comments or pushes fixes into the same branch |
| Several repositories | a project with several `--repo` or `--repos-from-path DIR` | all in `/workspace/<name>`, `.smith.yaml` from the primary one |
| Repository without a remote or uncommitted work | `--repo ~/Projects/x#branch`, P2 | the CLI pushes into the sandbox over the SSH alias (candidate A) |
| Without any token | the same, P2 | the way back through `git fetch` from the sandbox |
| A file outside git, e.g. `.env` | `smith put`, ADR-0016 | visible in `inspect`, separate from the code |

## Phases

**P1, first in line: the hands-off flow.**

- the `git-forge` profile with a guided `auth add` (template URL, repository list, access check in the CLI, expiry in the profile), `inspect`, `check`, `import`;
- grant without an agent;
- delivery through a staged tmpfs file (`smith-session-init git-credential stage`), `smith-git-credential` in the image, `GIT_TERMINAL_PROMPT=0`;
- `gh` in the image as a pinned artifact, shim in `~/.local/bin`;
- `--repo URL[#REF]` on the project (repeatable, and `--repos-from-path DIR`) and on `create`, several repositories, `--primary`, URL normalization;
- session-init clones as `dev`, idempotently, with a marker and without bringing the sandbox down;
- `--task` and `--task-file`.

Acceptance criterion: from one `smith auth add` and one `smith create --start` over a private repository, the agent gets the task, clones without a single manual login, pushes a branch and opens a PR the operator sees on GitHub; the token appears neither in argv, nor in `Config.Env`, nor in the journal; the helper stays silent for every host outside the profile; `auth import` of a new token reaches a running sandbox without a restart.

**P2: local transfer and the way back without a token.** `--repo PATH[#REF]` per candidate A, content levels (committed only, `--include-dirty`, `--include-untracked` with refusal of files that look like secrets, ignored never), and the way back through `git fetch` from the sandbox. `.env` and other files outside git go through `smith put` from ADR-0016, as a decision separate from the code.

Criterion: from the operator's clone with branch `feature/x` and uncommitted changes, the sandbox gets the branch, the history and the changes, `.env` from the ignored files does **not** arrive, and the operator pulls the agent's work without a token and without shutting down the sandbox.

**P3.** Workspace as an object in the registry (`smith workspace add/list/show`, profiles and grants are lifted to that level, the project inherits and narrows them), GitHub App with hourly tokens and refreshing through the same staged file, `glab` for GitLab, PR link in `inspect`.

## Consequences

- The operator hands over a task with one command and gets a PR; nothing is pulled out by hand.
- One place holds git credentials, with the same rules as the other profiles; one staged file feeds both git and `gh`, and is refreshed without a restart.
- The sandbox gets a full repository with history, and the host has no path that the sandbox can write to.
- Secrets from the working directory do not get in by accident: local transfer is P2 and needs a named flag, and files that look like secrets need a second confirmation too.
- Workspace, project and sandbox get one job each (trust, code, boundary); commands on a sandbox are named after the sandbox.
- Cost: a new profile type, `gh` and `smith-git-credential` in the image, a shim the host writes, a session-init step, `--task`, a grant migration, two settings for Workflows. Local transfer per candidate A needs no new transport.
- Finding #86 and generic file transfer (`put`, `get`) are in ADR-0016.

## Sources

- GitHub Changelog, 26 August 2025: [Template URLs for fine-grained PATs and updated permissions UI](https://github.blog/changelog/2025-08-26-template-urls-for-fine-grained-pats-and-updated-permissions-ui/)
- GitHub Docs: [Managing your personal access tokens](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens), the section on creating a token from a URL
- GitHub Docs: [Permissions required for fine-grained personal access tokens](https://docs.github.com/en/rest/authentication/permissions-required-for-fine-grained-personal-access-tokens)
- GitLab Docs: [Personal access tokens](https://docs.gitlab.com/user/profile/personal_access_tokens/), prefilling through `name`, `description`, `scopes`
- GitLab Docs: [Access token scopes](https://docs.gitlab.com/security/tokens/access_token_scopes/), there is no scope that limits CI configuration
- GitLab Docs: [Fine-grained personal access tokens](https://docs.gitlab.com/auth/tokens/fine_grained_access_tokens/) and [permissions for Git and other operations](https://docs.gitlab.com/auth/tokens/fine_grained_access_tokens_other/), `Code: Download` and `Code: Push`
- GitLab Docs: [CI/CD variables](https://docs.gitlab.com/ci/variables/), protected variables available only to pipelines on protected branches and tags
- `git-credential(1)`, `gitcredentials(7)`, `git-bundle(1)` from git 2.55 on the host: the helper protocol, `password_expiry_utc`, `ephemeral`, `bundle create -`

## Addenda

### 27 September 2026: P2 implemented through ADR-0019

Local transfer from P2 (candidate A) is implemented in ADR-0019, through `smith up` in a folder bound to the project, not through `smith create --repo PATH`. Differences from this ADR, per the operator's decision:

- uncommitted changes of tracked files are transferred by default (`--no-dirty` turns them off), instead of the opt-in `--include-dirty`; untracked files still only with `--include-untracked` and a second confirmation for names that look like secrets;
- the whole repository is transferred (all branches, tags and remote-tracking branches), not only `PATH#REF`;
- the bound folder is always the source of truth, also for a checkout with an `origin`: the clone from upstream stays only as a speed-up under the push;
- the way back is `smith fetch N` (a thin wrapper around `git fetch` over the same alias, not candidate B), and `smith destroy --purge` refuses a sandbox whose work has not been pulled.

`smith create --repo PATH` outside a bound folder was not done.

### 11 October 2026: the git-forge profile also carries a git identity (ADR-0021)

The git-forge profile from Decision 2 gets an optional commit identity (`git_name`, `git_email`; `auth add --git-name --git-email`, `auth set`). The sandbox gives it to repositories whose remote is on the profile host, through `~/.config/git/config`, which smithd writes on every start, together with the token staging. The token, the grant and the staging do not change, and an identity change does not raise the metadata revision, so grants do not go stale. Details and the order of sources are in ADR-0021.

### 29 October 2026: Checks removed from the default permissions

A GitHub fine-grained token has no Checks permission. The official list "Permissions required for fine-grained personal access tokens" (verified on 29 October 2026) has 32 repository-level permissions and Checks is not among them; the check-runs API documentation says that writing check runs is "only available to GitHub Apps". The operator looked for Checks on the form and did not find it, and the form silently ignores the `checks=read` parameter from the template URL.

That is why `checks` is no longer in the default permissions or in the form URL; the table and the examples in Decision 2 were corrected. The agent sees CI through Actions (runs, jobs, logs) and Commit statuses. Profiles created earlier keep `checks=read` in their stored permissions and that parameter in the rotation URL; that does no harm, because the form ignores it, so they are not migrated. It stays open whether a fine-grained token reads the check-runs API on a private repository through some other permission; the documentation does not say.

### 29 October 2026: repository list limit and scan confirmation

Until this addendum `repos.MaxRepos` was 64 and applied everywhere the list is checked (CLI, smithd, session-init in the sandbox). The only reason was a code comment: a project with more repositories means the scan picked up the wrong directory. It was not a security boundary, and the number was never measured. The operator decided (29 October 2026):

- Protection against a wrong directory comes from a confirmation, not a limit. `smith init` and `smith project add --repos-from-path` print the scanned repositories and ask before recording them; when there is more than one, the default answer is "no" (`[y/N]`), so Enter does not accept a list from `~` or `~/Projects`. Without a terminal and with `--json`, `--yes` is needed. For one repository the default stays "yes".
- `repos.MaxRepos` is 1024 and applies only to the list the client sends in one request: `project add`, `init` and `create --repo`. It is protection against a broken or runaway request, not a project size policy. `--no-repo-limit` (on `init`, `project add`, `create`) lifts it.
- A list the project has once accepted is not counted again: a sandbox that inherits the project's list and `project repo add`/`remove` (one repository at a time) have no limit.
- session-init in the sandbox no longer counts repositories: the only caller is smithd, which applied the limit on receipt, and each clone has its own timeout. An image built before this change still refuses more than 64 repositories, until a new one is built.
- `--yes` also accepts the list without review; when no human is looking (a script, an agent), there is no protection against a wrong directory. The operator accepted that.

### 23 November 2026: what is not built, and later additions

Phase P3 is not implemented. There is no workspace object, so `smith workspace add` and the `--workspace` flag in the example of Decision 0 do not exist; a profile is granted to each project with `smith project auth allow`. There is no GitHub App token source (`--github-app`), no `glab` in the image and no PR link in `inspect`. Since this document the git-forge profile also carries a commit signing key (ADR-0035), and `smith project auth allow` takes several profiles and offers the ungranted ones on a terminal when none is given (ADR-0030). Of the configuration keys in the table of Decision 0, `session_listen_port` (later `sandbox_listen_port`) was removed by ADR-0034; a file that still carries it loads, and the key is ignored.
