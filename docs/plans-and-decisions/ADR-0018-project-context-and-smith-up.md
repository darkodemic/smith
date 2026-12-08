# ADR-0018: Project context from the active folder, `smith up` and a shorter setup

Status: ADOPTED (D1 to D10, 23 September 2026) and implemented; amended 11 October 2026: the model from D2 picks only the model of a new conversation, a resumed conversation keeps the last one (§8); `destroy --all` is an explicit choice of the whole host, not a guess (§9, ADR-0024); amended 29 October 2026: the positional argument of `smith up` is the sandbox name, the task goes through `--task` (§10, changes D4); `smith install --reapply` repeats an unchanged reviewed plan with a new build without asking (§11); `smith setup` of D8 and D9 is `smith install` and `--agent-profile` is `--setup` since ADR-0025 D9 (§12) | Date: 23 September 2026

## 1. Context

Today the path from "I want to work on this repo" to a working agent looks like this:

```bash
smith project add my-project --repos-from-path .      # once
smith auth add gh-alice --type git-forge ...           # once
smith project auth allow my-project claude-alice       # once
smith project auth allow my-project gh-alice           # once
smith create my-project-1 --agent claude --project my-project --start   # every time
smith attach my-project-1                              # every time
```

The one-time steps are acceptable. The problem is the everyday part: the operator has to invent a name, repeat `--agent` and `--project` and run `attach` separately. For comparison, `claude` or `codex` in a folder gives an agent right away. The host setup is also seven commands today (`setup`, `sudo setup --apply`, `setup --client`, `smith-imagebuild`, `image import`, `access key add`, `doctor`), even though only one of them really has to run as root.

The constraint from ADR-0012 stays: **a repo file, the `origin` URL or a label must not determine the Project**, because the agent (or anyone with push rights) can change them. That is why a `smith.toml`/`.smithrc` committed to the repo must not pick the project or the grants. It can only suggest and narrow, as `.smith.yaml` already does.

## 2. Decision

### D1. The project is resolved from context, host-side only

When `--project` is not given, the project is resolved in this order; the first match wins:

```mermaid
flowchart TD
    A["--project NAME"] -->|"not given"| B["SMITH_PROJECT env"]
    B -->|"not set"| C["binding for cwd<br/>(smith project use)"]
    C -->|"none"| E["no context: a command that needs it<br/>returns an error; smith up in a TTY offers smith init"]
    A --> OK["project resolved<br/>(the source is printed)"]
    B --> OK
    C --> OK
```

- **Binding** ("activation"): `smith project use NAME [--dir PATH]` writes a `{dir, project, remote}` record to the operator's file outside the repo, `~/.config/smith/bindings.yaml` (`$XDG_CONFIG_HOME` is respected, `SMITH_BINDINGS` overrides it; `0600`, written atomically). `dir` is an absolute path without symbolic links. The longest path prefix wins, so a binding also applies from subfolders. `remote` is the value of `--remote` at binding time (empty for the local daemon); the record applies only under the same `--remote`.
- Before writing, the CLI checks that the project exists on the daemon (`project show`); a binding to a nonexistent project is refused.
- The binding stores the project **name**, not the ID: it is the operator's choice on their host, not a grant, so there is nothing to carry over through a rename or re-creation (grants still go by ID, per ADR-0012).
- `smith project use` without an argument shows which project applies here and why (`--project`, `SMITH_PROJECT` or a binding with its path). `smith project use --clear [--dir PATH]` deletes the binding of that folder.
- **Auto-match by `git origin` is not done.** It can be added later as a separate step after the binding, without changing the rest.
- Commands that use the context always print the source to stderr, for example `project: my-project (binding ~/Projects/my-project)`.

### D2. Per-project defaults, on the host

`smith project set NAME` stores create defaults on the project record in the registry (migration 0013, column `projects.create_defaults`, JSON): `--agent`, `--model`, `--agent-profile`, `--egress`, `--memory-max`. `--unset FIELD` (repeatable; `agent`, `model`, `agent-profile`, `egress`, `memory-max`) deletes a value. `smith project show` displays them.

The daemon applies them in `sandbox.create` when the request names a registered project, only for the fields the request leaves empty. Order of precedence: flag on the command > `project set` > `config.yaml` (`sandbox_defaults`, `sandbox_defaults.agent_model`) > the agent's default. For the model, that order applies only to a new conversation (§8). `.smith.yaml` from the repo adds nothing here (an agent suggestion from the repo is not implemented; it stays for later if needed).

`--agent` is no longer required on the CLI side: the daemon refuses a request without an agent only when the project has none either, with a message that offers `smith project set NAME --agent claude`.

### D3. `NAME` is optional, names are numeric

- `smith create` without a name, with a project (flag or context), gets the name `<project>-<n>`, where `n` is the smallest free number from 1 among the existing names (after `destroy --purge` the number is reused). The daemon picks the name, under a mutex it holds from the choice until the write, so two concurrent `up` calls cannot get the same name.
- Without a name and without a project, `create` returns an error.
- In a project context a sandbox can be addressed by number only: `smith attach 2` means `my-project-2`. Digits alone without context mean the literal name (`2`), as today.

### D4. `smith up ["TASK"]` always creates a new sandbox

```bash
cd ~/Projects/my-project
smith up                                   # new conversation, no task
smith up "fix the flaky test in objectstore"
smith up --task-file ./task.md
```

- `smith up` resolves the project (D1), creates `<project>-<n>` (D2, D3), starts it with a new conversation and attaches right away.
- The positional argument is the task text (the first prompt of the new conversation); `--task-file` is the alternative, mutually exclusive with it.
- Flags: the overrides from `create` (`--agent`, `--model`, `--agent-profile`, `--egress`, `--memory-max`), `--auth-profile` from `start`, `--no-attach`, and the attach flags (`--ssh`, `--native`, `--on-mismatch` and the shared SSH-alias flags).
- Attach is skipped with `--no-attach`, with `--json` and when stdin or stdout is not a terminal; then `smith attach N` is printed.
- When the project already has three or more running sandboxes, `up` prints a warning (but continues).
- Without a project context: in a terminal `up` asks `No project is bound to DIR. Run smith init here now? [Y/n]` and continues after `init`; outside a terminal it returns an error with instructions.

Going back to an old sandbox is `smith attach N`. `create` stays a low-level command and does not change behavior (it does not start or attach on its own).

### D5. `smith init [NAME]`: one-time folder onboarding

In a repo folder, `init` interactively does:

1. **project**: the name is suggested from the folder name (lowercase, disallowed characters become `-`); if the project does not exist, the repositories are scanned as with `project add NAME --repos-from-path .`, shown and registered after confirmation; if it exists, this is skipped;
2. **agent**: `--agent` or a question with a suggestion (the only agent that has a global default, otherwise `claude`); it is written as `project set NAME --agent` (D2);
3. **grants**: offers a grant of that agent's global default profile (`auth default`) and of every `git-forge` profile whose host matches the host of one of the project's repos, each one separately and only if the grant does not exist yet; without a profile for the agent it prints how to add one (`smith auth add`);
4. **binding** of the folder (D1).

`--yes` accepts all suggestions without asking. Outside a terminal or with `--json`, `init` without `--yes` returns an error. Nothing is granted silently. At the end it prints `Next: smith up`.

### D6. Commands without a name or with a number

- `attach`, `ssh`, `code`, `start`, `stop`, `resume`, `pause`, `unpause`, `logs`, `inspect`: `NAME` can be left out or replaced with a number (D3). Without a name, the project's only sandbox is used; several or none is an error with a list.
- `put`, `get` and `destroy`: the first argument is always the sandbox (name or number) and cannot be left out. For `put` and `get` leaving it out would be ambiguous with local paths, and `destroy` deletes, so it requires an explicit choice (`destroy --all` is such a choice for the whole host, §9).

### D7. `smith list` in a project context

When there is a project context (D1), `smith list` shows only the sandboxes of that project, with an `N` column (the number from the name), and prints the context source to stderr. `smith list --all` shows everything. The filter also applies to `--json`. Without context the behavior is the same as today. That is why `sandbox.list` also returns the project name of every sandbox.

### D8. `setup --client` offers key registration at the end

After the key and the `Include` block, the client step asks `Register this key for all sandboxes on this host? [Y/n]` and does the same as `smith access key add DEVICE ~/.ssh/id_ed25519_smith.pub --all-sandboxes`. `DEVICE` is the hostname (reduced to an allowed device name), `--device NAME` changes it. The step is skipped with a message when the key is already registered or when the daemon is not reachable (the host is not set up yet); then the manual command is printed. `--register-key yes|no` gives the answer without asking; `--non-interactive` without it means `no`.

### D9. One `smith setup` for host, client and image

The host step has to run as root, and the client and image steps have to run as the operator: the key and `~/.ssh/config` have to belong to the operator, the passphrase and the SSH agent (`SSH_AUTH_SOCK`) exist only in the operator's session, and the image is built in the operator's rootless daemon (ADR-0017 D5). That is why root cannot "continue" with the client. The reverse works: `smith setup` runs as the operator and asks for `sudo` itself, only for the host step.

```mermaid
sequenceDiagram
    participant O as smith setup (operator)
    participant S as sudo smith setup --apply
    participant D as smithd
    O->>O: host plan, display, "Apply? [y/N]"
    O->>S: sudo smith setup --apply --approved <hash>
    S-->>O: host applied
    O->>O: client: key, Include
    O->>D: key registration (D8)
    O->>D: image from the lock not in the runtime daemon?
    O->>O: smith-imagebuild on the operator's daemon
    O->>D: smith image import --from-docker
    O->>D: doctor
```

- The orchestration runs only when `smith setup` is started as the operator (not root), in a terminal, without `--json`, `--diff`, `--non-interactive`, `--apply` and `--uninstall`, and without an explicit `--plan`. In every other case the behavior is the same as today (plan only), so scripts and automation see no change.
- The hash stays: the operator approves exactly the plan they saw, and the `sudo` call gets that hash. A plan with blockers is not offered for applying.
- The image step runs only when the image from the lock file is not in the runtime daemon (a repeated setup skips it), because it takes minutes and needs the network and the operator's rootless Docker; without that daemon the step is skipped with a message, like the `doctor` row `image-builder`.
- `smith setup --only host|client|image` (repeatable, or comma-separated) picks the orchestration phases. `--client` stays and means the same as `--only client`; `--uninstall --client` is unchanged. `sudo smith setup --apply --approved <hash>` stays for automation and starts neither the client nor the image step.

### D10. An agent's first auth profile becomes the default

As with `project auth allow`: when `auth add` creates a profile that serves exactly one agent, and that agent has no global default profile yet, the new profile becomes the default, with a note in the output (`claude-alice: made the global default for claude (first profile for the agent)`). `smith auth add ALIAS --set-default` moves the default to the new profile even when another one already exists. For `git-forge` the flag is refused, because git-forge has no per-agent default; for a profile that can serve several agents `--set-default` is refused with instructions for `smith auth default set AGENT --profile ALIAS`. The decision is made in the daemon, in the same operation as adding the profile.

## 3. Rejected variants

| Variant | Why not |
| --- | --- |
| A committed `smith.toml` in the repo picks the project and settings | Violates ADR-0012: repo content is untrusted and could redirect the sandbox to someone else's grants. |
| A local, gitignored `.smith.local.yaml` in the folder | Works, but the binding (D1) has the same effect without a file that can be committed by accident. |
| Auto-match by `git origin` | Postponed on 23 September: the explicit `project use` is enough and simpler to explain. |
| An idempotent `smith up` (continues an existing sandbox) | Rejected on 23 September: `up` always starts clean; going back is `smith attach N`. |
| `create` starts and attaches by default | Breaks scripts and `--json` flows; `up` is a new command with a clear name. |
| Root `setup --apply` continues with the client | The key, `~/.ssh/config`, the passphrase and the SSH agent belong to the operator's session; root cannot see them or would create them with the wrong owner. |
| `smith setup --host --client` as required flags | By default it does everything, `--only` picks a part; less typing for the common case. |
| TOML format | The rest of Smith (config, `.smith.yaml`, profiles) is YAML. |

## 4. Consequences

- New CLI nodes: `up`, `init`, `project use`, `project set`; `NAME` optional or a number on the commands from D6; `list --all`; `attach --no-resume`; `auth add --set-default`; `setup --only`, `--device`, `--register-key`. The cheatsheet is updated in the same commit (Rule 2).
- Registry: migration 0013 (`projects.create_defaults`).
- Control API: `project.set`; `sandbox.create` accepts an empty name and an empty agent; `sandbox.list` returns the project; `auth.add` accepts `set_default`.
- The binding file is client-side: with `--remote` the binding is read locally, and the resolved project name goes to the remote daemon.
- `attach` on a stopped sandbox first runs `resume` (same conversation), and on a paused one `unpause`, with a message; `--no-resume` turns that off and returns an error as before.
- The ADR-0017 rules for new code apply (paths through `internal/paths`, no hardcoded host locations).

## 5. UX from zero to everyday work

```mermaid
flowchart LR
    H["Level 0: host<br/>smith setup"] --> A["Level 1: accounts<br/>smith auth add"]
    A --> P["Level 2: project<br/>smith init"]
    P --> D["Level 3: everyday<br/>smith up"]
```

### Level 0: host, once per machine

```bash
smith setup          # plan, sudo apply, key and Include, key registration, image, doctor
```

The parts one by one: `smith setup --only host`, `--only client`, `--only image`.

### Level 1: accounts, once per account

```bash
smith auth add claude-alice                  # first claude profile, automatically the global default
smith auth add gh-alice --type git-forge     # GitHub form, token, check
```

### Level 2: project, once per repo

```text
$ cd ~/Projects/my-project
$ smith init
Project name [my-project]:
Repositories found under .:
  * my-project   https://github.com/acme/my-project (primary)
Register project my-project with 1 repository? [Y/n]
Default agent [claude]:
Grant claude-alice (claude, global default) to my-project? [Y/n]
Grant gh-alice (git-forge, github.com) to my-project? [Y/n]
Bound ~/Projects/my-project -> project my-project

Next: smith up
```

Without questions: `smith init my-project --yes --agent claude`. Another folder of the same project: `smith project use my-project`.

### Level 3: everyday

```bash
cd ~/Projects/my-project
smith up "add pagination to /vehicles"    # my-project-1, new conversation, attach
smith up                                  # my-project-2, in parallel
smith list                                # my-project only
smith attach 1                            # going back; a stopped one is resumed first
smith code 2
smith put 2 ./fixtures.sql --dest db/
smith stop 2 && smith destroy 2 --purge   # destroy requires a name or number
```

### Full control, as before

```bash
smith create review-x --project my-project --agent codex --model gpt-5 \
  --egress public --memory-max 8GiB --repo https://github.com/org/other#main \
  --task-file ./task.md --start
smith attach review-x --ssh
smith --remote home up
```

## 6. Decision history (23 September 2026)

| Question | Answer |
| --- | --- |
| Command name | `smith up` |
| Attach by default | Yes |
| Auto-match by origin | Not for now, only `project use` |
| Naming scheme | Numeric: `<project>-1`, `-2`, ... |
| `setup --client` registers the key | Yes (D8) |
| One `smith setup` | Yes, the operator orchestrates, `sudo` only for the host (D9) |
| Image in setup | Yes, only when it is missing (D9) |
| `auth add --set-default` | Yes, and an agent's first profile is automatically the default (D10) |
| `smith up` semantics | Always a new sandbox and a new conversation; going back through `attach N`, which resumes a stopped sandbox (D4) |
| `-t` | Dropped; the task is the positional argument of `up` |

## 7. Addenda from the implementation (23 September 2026, M13)

The implementation followed the decisions; the ADR left these points open, or the implementation had to make them precise.

| Topic | How it was done | Why |
| --- | --- | --- |
| Model and agent-profile from `project set` (D2) | Apply only when the sandbox starts the project's default agent, or when the project has no default agent | `smith up --agent codex` on a claude project must not inherit the Claude model |
| `smith list --project NAME` (D7) | Flag added | The first context source from D1 also applies to `list`; a script outside the folder does not have to use `SMITH_PROJECT` |
| `agent stop` (D6) | Accepts `[NAME\|N]` | Shares code with `stop`; `agent resume`, `agent switch` and `forward` still require the full name |
| `smith create NAME` in a bound folder (D1) | Gets the project from the context | A consequence of the rule "when `--project` is not given"; stated in `create --help` |
| CLI check of `--agent` (D2) | Stays when there is no project at all | The answer is known without the daemon |
| The `smith-control` group after the first apply (D9) | Setup offers to continue through `sg smith-control` (without a new login); without `sg` or on "no" it prints `newgrp smith-control` and the command to continue | The first apply adds the operator to the group, and the current process does not see it, so the control socket would refuse the chain right after the host step |
| "Nothing to apply" (D9) | The setup-state has the same `plan_hash` as the new plan, is not partial, **and** every installed binary is the same as in the build; otherwise setup says which ones differ and offers to apply | The plan hash names the binaries only by path, so a new build gives the same hash; the first trial on the reference host skipped the apply because of that and left the old `smithd` |
| Default lock in setup | Without `--lock`, the plan is built with `images/versions.lock.yaml` of the source tree the `smith` came from (e.g. `bin/smith` after `make build`); `--apply` keeps the lock of the reviewed plan; an installed `smith` outside the tree takes `runtime.image_lock`; a plan note says which lock was used | The binaries setup installs come from the same tree, so the lock and the binaries belong together; a copy in `/etc` would go stale after a lock change in the repo |
| Image in a tarball install (D9) | `smith-imagebuild` is not installed; the image step works with `bin/smith` from the source tree and starts the build from the tree root, otherwise it fails with instructions. A missing rootless daemon is a skip, not an error | The tarball does not carry the image recipes; the package carries them (ADR-0017 D5) |
| Unpinned helpers (D9) | `--allow-unpinned-helpers` is never added automatically; a build that fails on pins says to repeat it with that flag | A development image has to be a deliberate decision |
| The key registration question (D8) | Asked only in a terminal; without a terminal and without `--register-key` the step prints the manual command | Existing scripts with `smith setup --client` must not stop at a new question |
| Concurrent registry writes | Transactions start `IMMEDIATE` (`_txlock=immediate`) | A test with eight concurrent `create` calls showed `SQLITE_BUSY_SNAPSHOT` from a deferred transaction that reads and then writes; two concurrent `smith up` calls would fail as an `internal` error |
| `.smith.yaml` agent suggestion (D2) | Not implemented | The ADR leaves it for later |

## 8. Addendum: the model when a conversation is resumed (11 October 2026)

**Trigger.** The operator switched `sandbox_defaults.agent_model.claude` from `claude-opus-5` to `claude-opus-5-5` and asked for the default model to apply only on the first start of a sandbox, and for every later start to continue with the model the agent was shut down with, including a choice made through `/model`.

**State found.** The Claude adapter added `--model <sandbox model>` both on the first start and on every `--resume`, so after `stop`/`start` or a cold resume the `/model` choice was lost and the agent went back to the model recorded at create time. The Codex adapter already resumes with `codex resume <id>` without `--model`.

**Measurement (11 October 2026, Claude Code 2.1.296, the same release as in the image after the pin bump).** One conversation in `-p` mode, with the user setting `"model": "opus"`; the model of each reply read from the transcript (`message.model`):

| Step | Call | Reply model |
| --- | --- | --- |
| T1 | `--session-id U --model claude-haiku-5-5` | `claude-haiku-5-5` |
| T2 | `--resume U --model claude-sonnet-5-5` (simulated model change) | `claude-sonnet-5-5` |
| T3 | `--resume U` without the flag | `claude-sonnet-5-5` |
| T4 | `--resume U --setting-sources user,project,local --settings <snapshot with "model": "claude-haiku-5-5">` (the shape of Smith's start) | `claude-sonnet-5-5` |

So a resumed conversation keeps the model of the last answered turn (the transcript records it as `requestedModel`) ahead of the user settings and ahead of the `--settings` snapshot; only `--model` changes it. The official changelog confirms this: 2.1.144 "Resumed sessions now keep the model they were using", 2.1.271 a fix so that resume does not lose `[1m]`.

**Decision.** The model from the D2 order (flag > `project set` > `config.yaml` > the agent's default) picks only the model a **new** conversation starts with. The Claude adapter no longer passes it on `--resume`; a resumed conversation goes on with the model it used last. When resume is not possible and Smith starts a new conversation, the model from D2 applies again. The `smith inspect` row is called `start model`, and the description of `--model` on `create` and `up` says the same.

**Consequences.** `/model` in a sandbox survives a restart and a cold resume. Changing `agent_model` in the configuration does not switch existing conversations; that is done by `/model` once in each one, or by a new sandbox. Not measured: `/model` without any following reply before shutdown (the model is written to the transcript together with a reply), and whether Codex restores the conversation's model on `codex resume`.

## 9. Addendum: `destroy --all` (11 October 2026)

**Trigger.** ADR-0024 gives `--all` to the lifecycle commands, `destroy` among them (operator decision in the main session on 11 October 2026).

**Decision.** D6 still holds: `destroy` never guesses the sandbox, so without `--all` it requires `NAME|N`, and neither the project context nor the project's only sandbox replaces it. `--all` is not a guess but an explicit choice: the operator types it, it means every sandbox on the host in every folder, it excludes `NAME|N`, the header says so, and the command is the same as `smith prune --all --apply` (ADR-0022), with a list, a confirmation and the work protection from ADR-0019 D4. The details are in ADR-0024 D6.

## 10. Addendum: `smith up [NAME]` and `--task` (29 October 2026)

**Trigger.** On 29 October 2026 the operator asked whether `smith up` can take a sandbox name. It could not: the positional argument was the task (D4), and the name was always `<project>-<n>`. A name could be set only through `smith create NAME`, which does not carry local checkouts (ADR-0019), so a named sandbox meant giving up the `up` flow. The operator's decision the same day: the positional argument of `up` becomes the name, the task goes through `--task`, as with `create`; the breaking change was accepted.

**Decision.** Changes D4 and the "`-t`" row of the decision history (§6):

- `smith up [NAME]`: with a name, the sandbox gets that name and belongs to the project from the context (D1); without a name it stays `<project>-<n>` (D2, D3). The name goes through the same rules as `create NAME` (lowercase letters, digits and hyphens; not digits only, D3).
- `--task TEXT` and `--task-file PATH` give the first prompt and are mutually exclusive, the same flags as on `create`. Without them the agent starts with a new conversation without a prompt and waits.
- An argument that is not a valid name (for example a task out of habit, `smith up "fix the flaky test"`) is refused before any change, and the instructions say the task goes into `--task`. A name in use is refused with the instruction `smith attach NAME`; `up` still always creates a new sandbox.

**Consequences.** `up` and `create` have the same shape (`[NAME]`, `--task`, `--task-file`). Scripts that called `smith up "TASK"` fail with a clear message instead of silently creating a sandbox; a one-word task that is also a valid name (`smith up refactor`) gives a sandbox with that name and an agent without a task.

## 11. Addendum: `smith install --reapply` (29 October 2026)

After every new build with the same answers, `smith install` asked all the questions again, printed the whole plan and asked for confirmation, even though nothing but the binaries had changed. The plan names the binaries by path, so the hash is the same; only `staleCopies` says that the installed copies are not this build. The operator wanted one call that asks only for the `sudo` password, shows the steps of the root part and runs doctor at the end.

Decision: `smith install --reapply` repeats the reviewed plan with this build.

1. **The answers come from the saved plan**, literally, as with `--apply`; nothing is asked. Without a saved plan, `--reapply` refuses (`precondition_failed`) and points to a plain `smith install`. The answer flags (`--remote-access`, `--interface`, `--gateway-host`, `--herdr`, `--adapters`) are excluded (`invalid_input`): whoever changes an answer reviews a new plan.
2. **The plan is built with this binary and must have the reviewed hash.** The hash stays the authority (ADR-0013); when it differs, install refuses and names the sections that moved (`answers`, `steps`, ...), without silently falling back to the interactive flow. The flag promises "nothing has changed", and that promise is strict. The content of the binaries was never part of the review, so repeating the plan loses nothing of the review: the operator applies exactly the plan they saw.
3. **The plan is not printed**; one line says since when it has been unchanged. The question `Apply this plan now?` is skipped: the flag is the consent, and the `sudo` password is the second level. The command that runs is printed on one line, so the operator sees what they are giving the password for. The steps of the root part are shown as usual (ADR-0020 §9), then client, image and doctor. A host whose installed copies and generated files already match the build skips the root step and continues the chain, as before.
4. **Only a plan with blockers is printed**, because the blockers are the only new thing to read; the refusal is the same as in every chain.
5. **The Herdr installer is not run again.** The answer stays in the plan (it is part of the hash); the installer ran when the plan was reviewed.
6. **The conditions are the orchestration conditions** (operator, terminal, without `--json`, `--diff`, `--non-interactive`, `--apply`, `--plan`), and `--only` must include `host`. `--lock`, `--dist`, `--state`, `--config`, `--allow-unpinned-helpers` and the client step flags stay; a different lock or dist changes the plan and gets refused under point 2. After a successful comparison the saved plan is written again with the version and commit of this build, so the messages about a refused `--apply` still tell the truth.

Rejected variant: without a flag, install always first builds the plan with the saved answers and asks only when it differs. Smarter, but it changes the order of the flow (today the questions come before the plan is built, because the answers go into the plan) and hides the decision; the flag is explicit and smaller. It can become the default behavior later, once it turns out that the operator never wants to review an unchanged plan.

The image step for a build from the source tree almost always builds a full image, because the helpers change with every build (§ADR-0013 addendum of 22 October 2026); from the tree `--allow-unpinned-helpers` is still needed, so the development call is `bin/smith install --reapply --allow-unpinned-helpers`.

## 12. Addendum: names and flags changed by later decisions (23 November 2026)

- **`smith setup` is `smith install`.** D8, D9, §5 and §7 call the host installation `smith setup`. Since ADR-0025 D9 it is `smith install` (with `--client`, `--only`, `--device` and `--register-key`), and `smith setup` manages agent setups. `make build` in §7 is `task build` (ADR-0023).
- **`--agent-profile` is `--setup`.** The agent configuration profiles were retired with ADR-0025. `create` and `up` take `--setup NAME` or `--no-setup` instead, `project set` takes `--setup` and `--unset setup`. `project set` and `up` have since gained the trust profile (`--profile`, ADR-0037), the terminal (`--terminal`, ADR-0038) and account rotation (ADR-0026); the full list is in `docs/CLI_CHEATSHEET.md`.
- **Arguments (D6, §7).** `agent resume`, `agent switch` and `forward` take `NAME|N` too. On a terminal a command of D6 that has several sandboxes to pick from offers them as a list, and `destroy` without an argument offers the project's sandboxes (ADR-0030); without a terminal D6 holds as written.
- **Remote (D1).** The remote a binding records and applies under is the remote in effect, which since ADR-0033 can also come from `SMITH_REMOTE` or `smith remote use`.
