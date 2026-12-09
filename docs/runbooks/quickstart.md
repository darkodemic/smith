# Runbook: quickstart on a single host (production install)

From a release tarball or a clean repository to the first sandbox with an agent, the way Smith actually works: with the accounts `smith-runtime`, `smith-egress` and the others, an nftables rule and a rootless daemon of its own for the runtime account. Root is needed exactly once, for `smith install --apply` after a reviewed plan; everything else runs as the operator. Removal is `smith uninstall` (ADR-0014).

Since ADR-0018 (D8, D9) the main path is one command: `bin/smith install` as the operator, in a terminal (section 1a). It runs steps 2 to 7 in order by itself and asks for `sudo` only to apply the plan. Sections 2 to 7 stay as a description of what happens in each step and as the manual path, for scripts or when you want to go step by step.

This is also the first T2 pass: everything that could not be verified so far without batch 2 is verified here. If a step breaks, the whole error (category, remediation, operation ID) goes to the implementer before continuing.

```mermaid
flowchart TD
    A["0. prerequisites<br/>batch 1 packages"] --> B["1. release tarball,<br/>or task build in the repository"]
    B --> S["1a. bin/smith install<br/>one command, steps 2 to 7"]
    B -. "manual path" .-> C["2. smith install<br/>questions, plan, diff, hash"]
    C --> D["3. sudo bin/smith install --apply --approved HASH"]
    D --> E["4. smith install --client<br/>operator key, Include line, key registration"]
    E --> F["5. smith-imagebuild<br/>on the operator's daemon"]
    F --> G["6. smith image import<br/>into the daemon of the smith-runtime account"]
    G --> H["7. smith doctor"]
    S --> I["8. sandboxes: create, start, ssh, attach, code, lifecycle"]
    H --> I
    I --> J["9. code change loop (source build)<br/>task build and --apply again"]
```

## 0. Prerequisites

- Batch 1 packages from the official Arch repository: `rootlesskit`, `slirp4netns`, `passt`, `fuse-overlayfs`, `uidmap`, `nftables`, `openssh`. They are already installed on this host.
- The development rootless daemon at `unix:///run/user/1000/docker.sock`: it serves for image builds and for integration tests; neither setup nor uninstall touches it.
- `herdr` 0.9.0 or newer in `~/.local/bin` (for native attach; since 0.9.0 the version does not have to match the pin from `images/versions.lock.yaml`, ADR-0027 D1) and `code` on the PATH (for VS Code Remote SSH).

### 0a. Where Docker comes from per distribution family (ADR-0017 D10)

Setup recognizes the family from `/etc/os-release` and has its own package set for each (`smith install --plan` prints it in the `packages` step, in package mode in a plan note). The Docker engine and the two rootless scripts (`dockerd-rootless.sh`, `dockerd-rootless-setuptool.sh`) do not come from the same source everywhere:

| Family | Distributions | Engine and rootless scripts | Source |
| --- | --- | --- | --- |
| `arch` | Arch (reference host) | `docker` from `extra`; scripts from Docker's static tarball, setup downloads them and verifies the SHA-256 from the lock file in `/usr/local/libexec/docker-rootless` | ADR-0004, as before |
| `debian` | Debian 13, Ubuntu 24.04 and 26.04 | `docker-ce`, `docker-ce-cli`, `containerd.io`, `docker-ce-rootless-extras` | Docker's apt repository (`download.docker.com`), the operator adds it before `--apply`; the distribution's `docker.io` has no rootless scripts. `rootlesskit` is not installed separately, Docker's package carries its own |
| `fedora` | Fedora 43 and 44 | `moby-engine`, `moby-engine-rootless-extras` | official Fedora `updates`, no third-party repository |
| `suse` | openSUSE Tumbleweed and Leap 16.0 | `docker`, `docker-rootless-extras` | official openSUSE OSS, no third-party repository; `zypper --non-interactive install` |
| `rhel` | RHEL, CentOS Stream, Rocky, Alma 9 and 10 | `docker-ce`, `docker-ce-cli`, `containerd.io`, `docker-ce-rootless-extras` | Docker's `rhel`/`centos` yum repository; Rocky and Alma use the same one, their own directories on `download.docker.com` have no `docker-ce` |

SLES is recognized as `suse`, but setup rejects the plan with a reason (Docker's SLES repository only has s390x), and `doctor` reports it in the `Distribution` row.

Two notes that `smith doctor` checks by itself:

- **Ubuntu 24.04 and newer, AppArmor and user namespaces.** With the `apparmor` package the kernel restricts unprivileged user namespaces (`kernel.apparmor_restrict_unprivileged_userns=1`) to programs with an AppArmor profile. The `apparmor` package carries a profile exactly for `/usr/bin/rootlesskit`, where both Ubuntu's `rootlesskit` and Docker's `docker-ce-rootless-extras` put it, so an install from packages needs no change. A `rootlesskit` at another path (e.g. from the `get.docker.com/rootless` script in `~/bin`, which Smith never uses) cannot create a user namespace and the rootless daemon does not start. The `AppArmor user namespaces` row in `doctor` is PASS when `rootlesskit` is on a covered path, FAIL with instructions when it is not.
- **firewalld on Fedora and openSUSE.** nftables comes there through `firewalld`, so there is a second manager of the ruleset. Smith keeps its rules in its own table `inet smith_egress` and does not touch firewalld's ruleset (ADR-0002), so coexistence works by design, but **it has not been verified on any host** until the T2 pass for Fedora (ADR-0017 D7, level 1). When `firewalld.service` is active, `doctor` adds an informational `firewalld` row that says so; it is never FAIL.

In addition `doctor` compares the engine version the daemon reports with the one the recorded test runs used (29.7.2, API 1.51 today; the `Docker engine version` row prints both): an older engine is WARN with the package name and source for that family (openSUSE's `docker` was 29.4.0_ce in the review), and an API below 1.44, the oldest the backend negotiates, is FAIL.


**Image builder.** The runtime image is built in your own rootless Docker daemon, not in the daemon of the `smith-runtime` account (ADR-0017 D5), so `smith image import REF --from-docker unix:///run/user/<your uid>/docker.sock` transfers it. `smith doctor` checks this in the `Image builder daemon` row: PASS when the daemon answers, WARN with the exact `dockerd-rootless-setuptool.sh install` command for your family when it is missing. Sandboxes work without it; it is needed only to build a new image.

## 1. Get the build

Setup installs the binaries from the directory of the `smith` that runs it, so all further commands up to the install run as `bin/smith`, in the directory this section leaves you in. The sections below write that directory as `~/Projects/smith`; with a release it is the extracted `smith-VERSION`.

### From a release

```sh
gh release download vVERSION --repo darkodemic/smith   # smith-VERSION-linux-amd64.tar.gz and SHA256SUMS
sha256sum -c SHA256SUMS
tar -xzf smith-VERSION-linux-amd64.tar.gz
cd smith-VERSION
```

`gh release download` fetches every file of the Release with that tag; the two files can also be downloaded from the Releases page of the repository. `sha256sum -c` compares the tarball with the checksum in `SHA256SUMS`: it catches a damaged or cut-off download, not a replaced Release, because releases are not signed yet (ADR-0042 D5). `tar -xzf` extracts into the one directory `smith-VERSION/`.

The tarball is a build tree without the sources (ADR-0042 D2): the host binaries in `bin/`, the image helpers in `bin/linux-amd64/`, the image recipes and the lock in `images/`. The host needs no Go and no checkout. Keep the extracted directory: later runs of `bin/smith install`, for example for a rebuild of the image, are made from it. What an installed `smith` does once the directory is gone was not tried; doing without it is issue #22.

### From the repository

```sh
cd ~/Projects/smith && task build
```

Go and `task` ([go-task](https://taskfile.dev)) are pinned in `mise.toml` and come with `mise install`; without `mise activate` in the shell the command is `mise exec -- task build`. It builds every `cmd/*` into `bin/` (static, `-trimpath`, version in `-ldflags`).

## 1a. Setup with one command (recommended)

```sh
cd ~/Projects/smith
bin/smith install
```

As the operator (not root), in a terminal. The lock file is not given: `bin/smith` takes the `images/versions.lock.yaml` of its own tree (the repository, or the extracted release) by itself, because the binaries setup installs also come from it; a note at the end of the plan says which lock was used. `--lock PATH` still takes precedence. The command runs in order:

1. **host**: asks the same as section 2, prints the plan and the hash, then asks `Apply this plan now? It runs: sudo /home/.../bin/smith install --apply --approved <hash> [y/N]`. On `y` it runs exactly that command (sudo asks for a password), with the same binary that made the plan, so the hash matches. A plan with blockers is not offered. A plan that is already applied (same hash in the setup-state) is skipped only when the installed binaries are also the same as in the build; the plan hash names them only by path, so after `task build` setup compares the content and offers to apply if they differ. After applying it waits at most 60 s for the control socket to accept a connection, then until smithd finishes reconciling the sandboxes (at most 5 min; after a reboot it waits for the relay of every sandbox), because until then it rejects calls and the client step would fail.
2. **group**: on the first apply setup adds you to `smith-control`, and the current process does not see it. It then asks `Continue now through sg smith-control (no new login needed)? [Y/n]` and runs the rest (`smith install --only client,image`) through `sg smith-control`. Without `sg` or on `n` it prints what to run in a new login.
3. **client**: the same as section 4, and at the end it asks `Register this key for all sandboxes on this host? [Y/n]` and runs `smith access key add <hostname> ~/.ssh/id_ed25519_smith.pub --all-sandboxes`. A key that is already registered is skipped. `--device NAME` changes the device name, `--register-key yes|no` gives the answer without asking.
4. **image**: asks `smithd` whether the image from the lock (`smith-runtime:ubuntu-26.04-v1`) already exists in the runtime daemon and what its full build was made from (the labels `smith.image.inputs`, T-0003). `bin/smith-imagebuild --print-inputs` says what a build would put into the image now (in a source tree it first compiles the helpers, as the build does; a release uses the helpers it ships and never compiles). If they match, nothing is built. If the image does not exist or the full build was made from other inputs, it builds it with `bin/smith-imagebuild interactive` in your rootless daemon (from the root of the tree, as in section 5), imports it as in section 6 and says why (for example `the helper programs changed`, `the base image is new`). After the import it runs `smith image refresh` right away when the daily refresh is on, and when there are sandboxes on an older image, it proposes `smith upgrade --all`. `components.smith-helpers` in the lock pins the SHA-256 of every helper as the last release built it. A release ships exactly those helpers. In a source tree whose helpers changed since that release, the build refuses without `--allow-unpinned-helpers`, and the message says exactly that: `bin/smith install --only image --allow-unpinned-helpers`; the existing image then stays. Without your rootless daemon the step is skipped with the instructions from `smith doctor` (the `Image builder daemon` row).
5. **doctor**: as in section 7.

If a step fails, the message says which command continues, for example `smith install --only client,image`. `--only host|client|image` (repeatable or comma-separated) always runs only the selected parts, and `doctor` at the end. `--json`, `--diff`, `--non-interactive`, `--plan`, `--apply` and `--uninstall` keep the old behavior (only the plan, or only that step), so scripts change nothing.

## 2. Plan

```sh
bin/smith install --plan
bin/smith install --diff
```

Without `--apply` setup only asks and prints the plan (`--plan` explicitly turns off the orchestration from section 1a). The lock file is `images/versions.lock.yaml` of the source tree `bin/smith` comes from (or `--lock PATH`; an installed `smith` outside the tree takes `runtime.image_lock` from the config): the plan copies it to `/etc/smith/images/versions.lock.yaml` and the generated config points at that copy, so `doctor` and `lock verify` work without the repository too. `--diff` shows the content of every file the plan writes, including the `sshd_config` change inside the `# BEGIN smith` / `# END smith` fence if there is one.

Questions: remote access (gateway for client devices; `yes` if you want to test the remote part too, see section 11), interface and gateway name if remote is `yes` (the default is the hostname, and the question also shows the address of the selected interface; Enter confirms), adapters in the image (`claude`, `codex`). Nothing is asked about Herdr when the client is already installed and matches the pin from the lock file; the plan records that in its notes. If the versions do not match, setup offers the exact pinned release with a SHA-256 check, never `latest` over a good copy.

The plan prints the hash and the exact command to apply it, with the **absolute path** of the binary that made the plan. This is not cosmetic: `sudo smith` would resolve through `secure_path` to `/usr/local/bin/smith`, which on a host being upgraded is the previous build. That build derives the plan differently, so its hash cannot match and the apply is rejected. Copy the command the plan prints. The reviewed plan is saved in `~/.local/state/smith/last-setup-plan.json` (answers, lock file path, dist directory, hash), so the apply does not ask for the answers again. The hash stays the authority: a changed file gives a different plan and the apply is rejected. Read the steps: accounts with fixed UIDs, subuid ranges, directories, rootless Docker for `smith-runtime`, units, nftables, sshd only with remote, services, the `client` step that is deferred for the operator. Commands that start with `@` are fenced primitives that the applier runs in Go without a shell, and they run only when the condition holds.

## 3. Apply, once as root

```sh
sudo bin/smith install --apply --approved <hash>
```

Answers, the lock and the dist path come from the saved plan (setup under `sudo` finds your home through `SUDO_USER`; as bare root without `SUDO_USER` it refuses, or asks for `--operator NAME`). Steps that run as `smith-runtime` go through `systemd-run` in its user manager, so an error there fails the step instead of passing silently; at the end the `rootless-docker` step checks that `docker.sock` exists, and `services` that all three units are active. The flags `--remote-access`, `--interface`, `--gateway-host`, `--adapters`, `--lock`, `--dist` stay as overrides for scripts. `--apply` rejects a hash that does not match the current state of the host, and any blocker. When it rejects, the message also says why: that the plan was reviewed by another build of `smith` and which one, or which section of the plan changed, or what the hash of the saved plan is. If you want to change an answer, run `bin/smith install` again: the saved answers are the defaults, you change only what you want, and you get a new hash. After the apply: `smith` and `smithd` are in `/usr/local/bin`, helpers in `/usr/local/libexec`, the TAB completion scripts (bash, zsh, fish) under `/usr/local/share` (the `completions` step; a new shell loads them, bash with the `bash-completion` package, zsh with `compinit` in `.zshrc`), the config in `/etc/smith/config.yaml` (every value written out, with a comment on what it does; next to it `config.reference.yaml` with the defaults of the installed version, which every install overwrites, ADR-0034), the setup-state in `/var/lib/smith-setup/setup-state.json` with the install manifest, and `smithd.service`, `smith-egress.service` and `smith-nft.service` are running. The per-sandbox relay has no installed unit of its own: `smithd` creates it as a transient unit `smith-ingress-<uuid>.service` in the user manager of the `smith-runtime` account (ADR-0008), so a daemon restart does not drop live connections. `smith doctor` confirms with the `relay-launcher` check that this path works.

The `sshd` step (only with remote access) first generates missing host keys (`ssh-keygen -A`), because on a host where sshd has never run, `sshd -t` fails without them.

If a step fails: the CLI prints that step's output, and the setup-state is written as **partial** (`partial`, `failed_step`) with a manifest of what was done. Nothing is rolled back automatically. Fix the cause, then run `bin/smith install ...` again (new hash, because the host changed) and `sudo bin/smith install --apply --approved <hash>`: the plan is idempotent and repairs a partial install; the accounts setup created are recognized by the GECOS stamp `Smith <name>`. If you would rather remove it, `sudo smith uninstall` deletes exactly what the partial state records. Until then `smith doctor` reports FAIL with the same instructions.

Setup added you to the `smith-control` group, through which the control socket is opened. Existing terminals do not see it: open a new login (or `newgrp smith-control` in the current shell) before the first `smith` command, otherwise you get "refused this process" with the same instructions.

From this step on `smith` runs without a path and without flags: the config is in the system location.

```sh
systemctl status smithd.service smith-egress.service smith-nft.service --no-pager
journalctl -u smithd.service -n 30 --no-pager
```

## 4. Client step, as the operator

```sh
smith install --client
```

Generates `~/.ssh/id_ed25519_smith` (Ed25519, `ssh-keygen` asks for a passphrase) if it does not exist. If only `~/.ssh/id_ed25519_smith.pub` is on disk, the key is treated as being in your SSH agent or on a hardware token and is kept; in that case OpenSSH resolves `IdentityFile` through the `.pub` and asks the agent for the signature, so `smith ssh`, `attach` and `code` work without a private key on disk. Be careful when you move the key into an agent: if the tool offers to remove it from disk, it may delete the `.pub` along with the private key, and the `.pub` must stay; restore it from the agent with one command: `ssh-add -L` prints the public keys the agent holds, so write that key's line into `~/.ssh/id_ed25519_smith.pub`.

Then it writes a fenced block at the top of `~/.ssh/config`:

```
# BEGIN smith (managed by `smith install`; removed by `smith uninstall`)
Include ~/.ssh/smith.conf
# END smith
```

When it finds a local Herdr with saved machines (0.9 or newer), it reports `sandboxes show up as Herdr machines; smith herdr off stops that` (ADR-0028). It asks nothing: sandboxes show up in Herdr until you turn them off on this device with `smith herdr off`.

At the end it asks `Register this key for all sandboxes on this host? [Y/n]` and on `Y` registers the key as `smith access key add <hostname> ~/.ssh/id_ed25519_smith.pub --all-sandboxes` (ADR-0018 D8), so `smith access key add ... --sandbox demo` from section 8 is not needed. The question is skipped, with the manual command, when the key is already registered, when `smithd` is not running yet, and with `--non-interactive` without `--register-key yes`. `--device NAME` picks the device name instead of the hostname.

TAB completion already works in a new shell after step 3, so the client step only mentions it (`zsh completion for smith is installed system-wide ...`). On a machine without the system script, for example a laptop with a copied binary, it asks about the login shell (`$SHELL`), with no as the default answer: for zsh it adds one fenced line at the end of `~/.zshrc`, and for bash and fish it writes the script into the user directory. `--shell-completion yes|no` answers without asking; `--non-interactive` without the flag only prints what to add. Details: cheatsheet, section Shell completion.

At the top because an `Include` inside a `Host` block applies only to that block. `smith ssh` would work without it because it passes the alias file to `ssh` directly, but `herdr --remote` and VS Code Remote SSH read `~/.ssh/config` themselves. If you added the line by hand earlier, setup just fences it where it is. `--no-ssh-config` skips the change and prints the line. Same rule as for `sshd_config` in ADR-0014: setup owns exactly one fenced block in a shared file and nothing more.

## 5. Image, on the operator's daemon

```sh
cd ~/Projects/smith
bin/smith-imagebuild interactive
```

Builds `smith-runtime:ubuntu-26.04-v1` on the development daemon (`/run/user/1000/docker.sock`), where there is network access to download components. The helpers are checked against their pins in the lock file (`components.smith-helpers`). In a source tree whose helpers differ from the pins of the last release the build is refused; `-allow-unpinned-helpers` builds it as a development image, which gets the label `smith.image.unpinned`. The first time it takes a few minutes.

## 6. Import into the daemon of the `smith-runtime` account

```sh
smith image import smith-runtime:ubuntu-26.04-v1 --from-docker unix:///run/user/1000/docker.sock
```

The `smith-runtime` account has neither network nor shell, so the image is not built there. The command reads the `docker save` stream from your daemon, writes it to `~/.cache/smith/spool/` (`--spool-dir` for another location; `/tmp` is a RAM disk), announces the size and SHA-256 to the daemon, sends it through the control channel in 512 KiB chunks, and at the end the daemon verifies the checksum and runs `images/load`, with progress while it loads. The output is a table of references and the digests they resolve to in the runtime daemon. The alternative is `smith image import FILE` with an already saved archive.

## 7. Doctor

```sh
smith doctor
```

Expected after the apply: the accounts exist with the UIDs from the setup-state, the subuid ranges are valid, the rootless Docker of the `smith-runtime` account runs, the nftables table `smith_egress` is loaded, the setup-state has no drift. Anything that is FAIL goes to the implementer before continuing; WARN is read and recorded.

## 8. Sandbox

The everyday flow is the project context from a folder (ADR-0018): a folder is bound to a project once with `smith init`, and after that `smith up` creates a new sandbox, starts it with a new conversation and attaches right away. The device key must be registered for all sandboxes (`smith access key add devbox ~/.ssh/id_ed25519_smith.pub --all-sandboxes`), because `up` creates new ones.

```sh
cd ~/Projects/demo
smith init --agent fake              # project, default agent, grants, folder binding
smith up --task "write a README"     # demo-1, new conversation, attach
smith up                             # demo-2 next to it; the agent starts without a task and waits
smith up review                      # a project sandbox named review
smith list                           # only this project's sandboxes, with an N column
smith attach 1                       # back to demo-1; a stopped one is resumed first
smith stop 2 && smith destroy 2 --purge --yes
```

Git checkouts in the bound folder go into the sandbox from the local state, over the SSH alias, before the agent starts (ADR-0019): all branches, tags and remote-tracking branches, the current branch, uncommitted changes to tracked files (except with `--no-dirty`) and untracked files (except with `--no-untracked`); ignored files never, and names that look like secrets (`.env`, `id_*`, `*.pem`) only with a second confirmation on the terminal. A repository without an `origin` brings the work back with `smith fetch N` (branches arrive in `refs/remotes/smith-<sandbox>/`, then `git merge` or `git cherry-pick`); `smith destroy N --purge` refuses a sandbox whose work has not been fetched, except with `--discard-unfetched`.

A folder without any git checkout goes as plain files through SFTP (ADR-0019 section 9): everything `.gitignore` does not exclude, with the executable bit kept, into `/workspace/<folder name>`; no `.git` is ever created in the folder. `smith fetch N` writes the folder state from the sandbox next to the original, into `<folder>.smith-<sandbox>/`, so the changes show with `diff -ru ~/Projects/notes ~/Projects/notes.smith-notes-1`; the original is not touched, and nothing that comes back is executable. An empty folder is fine: `up` says there is nothing to transfer and starts an empty sandbox.

Git identity of commits in the sandbox (ADR-0021): a repository with a remote on the host of the project's git-forge profile commits under that profile's identity (`smith auth add ... --git-name ... --git-email ...`, or later `smith auth set ALIAS`), and all others under the identity the project's profiles share, otherwise under yours (`git config user.name` and `user.email` in the bound folder). `create` and `up` print which one, e.g. `· git identity: Alice Jones <alice@personal.example> (from ~/.gitconfig)`; without any, the agent asks under which name to commit. In the sandbox `~/.gitconfig` and the repository config take precedence.

Command output (ADR-0020) is on the terminal in colors with symbols (`✓ ✗ ! ·`), with an animated row and the elapsed time while a step runs; questions start with `?`, and a `Next` block at the end says what to do next. `--color never` or `NO_COLOR=1` turn colors off, `-q` keeps only the result, notes, questions and errors, and `-v` adds daemon messages and the error category. `--json` is unchanged.

In a folder without a binding `smith up` on a terminal offers to run `smith init` first. A second folder of the same project is bound with `smith project use demo`, and `smith project use` without an argument says which project applies and why. Defaults for new sandboxes (agent, model, egress, memory) are changed with `smith project set demo ...`.

The same flow with explicit commands, as in the development quickstart (sections 6 to 9 in `dev-quickstart.md`), now without any config or daemon preparation:

```sh
smith create demo --agent fake
smith start demo
smith inspect demo                  # remember "conversation"
smith access key list                # key from setup: devbox, all sandboxes
# without registration in setup: smith access key add devbox ~/.ssh/id_ed25519_smith.pub --sandbox demo
smith ssh-config
smith ssh demo                       # id -u is 1000, no Docker socket, capability masks zero
smith attach demo
smith code demo
```

`smith attach` picks the path by itself: native `herdr --remote` when the local and sandbox Herdr match, otherwise the whole Herdr UI through SSH. If your terminal is itself a Herdr pane (`HERDR_ENV=1`), the native client would be Herdr inside Herdr, which Herdr refuses with "nested herdr is disabled by default"; then `attach` goes through SSH by default and says why. For the native client from a pane turn on `allow_nested = true` under `[experimental]` in `~/.config/herdr/config.toml`, or pass `--native` to insist. The SSH variant runs in the sandbox, so the local Herdr prefix keys can swallow the same key combinations of the inner UI.

Without any attach, a running sandbox also shows up in the sidebar of your local Herdr, as a saved machine with the sandbox name, with its workspaces and agents (ADR-0028). Every command that changes sandboxes on this device does this: `create --start`, `start`, `resume` and `unpause` add or enable the machine, `stop`, `pause`, `destroy` and `prune --apply` without `--purge` disable it, and `destroy --purge` and `prune --apply --purge` delete it. Other machines in Herdr stay untouched. Adding goes over SSH to the sandbox. An SSH agent that asks for approval before signing (for example after a lock) therefore holds the command for at most 15 s, however many sandboxes need adding, and leaves a note; after approval `smith herdr sync` adds them right away, with a minute per sandbox. `smith herdr sync` also reconciles right away in general and says why a sandbox was not added; a machine is added when the local Herdr and the Herdr in the sandbox are the same version or both 0.9.0 or newer, the same rule as for `smith attach`. `smith herdr off` deletes the sandbox machines and turns off reconciliation on this device, and `smith doctor` shows the state in the `Herdr machines` row. If in the sandbox you accept Herdr's offer to install its own version (interactive `herdr --remote` or `herdr machine add`), it ends up in `~/.local/bin/herdr`, ahead of the version from the image, and stays even after `smith upgrade`; `smith inspect` then warns.

Lifecycle that must hold (after every `smith inspect demo`, `conversation` stays the same): `agent stop`, `agent resume`, `pause`, `unpause`, `stop`, `resume`, `stop`, `destroy`, `resume` (`destroy` always after `stop`). Maintenance: `export`, `import`, `upgrade`, `gc`. Real Claude: `smith auth add`, `smith project add`, `smith project auth allow`, `smith create --agent claude --project ...`; details in `auth-profiles.md`.

`smith auth add NAME` for a Claude subscription creates a claude.ai login by default (ADR-0026): on the machine where you type the command it runs `claude auth login --claudeai` in a temporary directory, you finish the login in the browser with the account that has the subscription, and smithd checks the account with Anthropic and from then on refreshes the token by itself. Your `~/.claude` stays untouched; `--from-host` instead takes over the login Claude Code already has on that machine, after which Claude Code asks for `/login`. A login lasts about four weeks, so `smith auth import NAME` is a monthly step. smithd writes every refreshed token right away into the sandboxes that use it; the agent gets only the access token, never the refresh token. If you want a token that lasts a year instead of a login, `smith auth add NAME --credential setup-token` asks for the token that `claude setup-token` prints: run it in your shell on the host, log in in the browser with the account that has the subscription, and paste the token the command prints (it starts with `sk-ant-oat`) at the prompt without echo. It is not an API key (`sk-ant-api...`) nor the account password; an API key or a gateway key goes into a profile of type `anthropic-gateway`. According to the official documentation (code.claude.com/docs/en/authentication) the token is valid for a year, works with the Pro, Max, Team and Enterprise plans, and Claude Code reads it only from `CLAUDE_CODE_OAUTH_TOKEN`, which is exactly how Smith hands it to the agent. When it expires or you revoke it, `smith auth import NAME` imports a replacement; agents that are already running keep the old token until a restart.

What is new here compared to the development mode and worth checking: the sandbox runs under the `smith-runtime` daemon (`smith info` shows the daemon's UID), egress from a `restricted-egress` sandbox to a public address must fail except through the proxy (A11), and `smith stats` shows the limits from the slice.

## 8a. Network egress from a sandbox

A `restricted-egress` sandbox goes out only through `smith-egress` (ADR-0006, ADR-0009). Three things must be in place, and `smith doctor` with the `Sandbox egress` check says which one is not:

1. `egress.sandbox_proxy: true` in the configuration (the old name `session_proxy` is still accepted with a WARN in `doctor`, ADR-0015). Setup writes it into the configuration it creates itself; if `/etc/smith/config.yaml` already exists, setup does not touch it, so add the line yourself under `egress:`. **The order matters:** first `sudo smith install --apply`, then the line and `sudo systemctl restart smithd`. The other way around does not work: until the apply the installed `smithd` is the old version that does not know that field, refuses to start (`field sandbox_proxy not found`, exit code 2) and systemd spins it in a restart loop until the apply replaces the binary.
2. The rootless daemon of the runtime account with the pasta driver and the host loopback reachable. The `rootless-docker` step writes this; the first `--apply` with these changes **restarts** the rootless `docker.service` and so stops the sandbox containers (the conversation survives, `smith start` brings the sandbox back).
3. The nftables table `smith_egress`, which allows the `smith-runtime` UID only the proxy port and the relay range. The `nftables` step does this.

The sandbox gets `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` (both spellings) with a token that is the audit identifier of that sandbox, not a credential. What is allowed is decided by `/etc/smith/egress-allowlist.yaml`; by default it holds `api.anthropic.com`, `github.com`, the main package registries and `*.ubuntu.com`. A host that is not on the list is rejected by the proxy and recorded; `smith egress log demo --denied` lists what was rejected for a sandbox, with the reason, and `smith egress log demo --hosts` sums up everything it reached.

After an apply that changes the network driver the sandbox container is stopped: `smith inspect` shows `observed: exited` while the recorded state is still `RUNNING`, because nothing reconciled it. Run `smith start <sandbox>` before the check. If you skip that, `smith ssh` now refuses with `sandbox ... is not running: its runtime is exited` instead of ssh failing with `Connection reset by peer`.

Check from the sandbox (A11), both must hold:

```sh
smith ssh demo -- "curl -sS -o /dev/null -w '%{http_code}\n' https://api.anthropic.com/v1/models"   # through the proxy, expected 401
smith ssh demo -- "curl -sS --noproxy api.anthropic.com --max-time 5 https://api.anthropic.com/"      # direct, must fail
```

The whole remote command is in double quotes: `smith ssh` passes it to ssh as one text, and only the shell in the sandbox (zsh) parses it, so an unquoted `*` or `\n` would otherwise reach it bare (`zsh:1: no matches found: *`). The first command goes through the proxy from the environment and should get an HTTP response from the provider (401 without a key is a success: the connection went through). The second, with `--noproxy`, bypasses the proxy and must time out or be refused, because the nftables rule drops direct egress. If the first fails and the second passes, the posture is reversed and that is an error to report. `Could not resolve host` in the first means `curl` did not use the proxy at all: with a proxy it does not resolve the name itself but sends it to the proxy in `CONNECT`.

Two egress modes, both through the proxy: `allowlist` (default) lets through only the hosts on the list; `public` also lets through any host that resolves to public addresses, on `egress.public_ports` (default only 443), and still rejects private ranges, host loopback, link-local and metadata addresses. `public` is a ceiling the operator sets in the configuration, and only then picks per sandbox:

```yaml
egress:
  mode: public            # ceiling; without this --egress public is rejected as an escalation
  public_ports: [443]     # ports that public mode lets through
session_defaults:
  egress: allowlist       # default for a new sandbox; public would mean "every new sandbox has internet"
```

```sh
smith create web --agent claude --project company-product --egress public
smith inspect web          # network: restricted-egress (egress public on ports 443)
```

Plain `http://` from the sandbox goes through **the same decision** as HTTPS: `curl http://...` with `HTTP_PROXY` does not open a tunnel but sends `GET http://...` to the proxy, and the proxy forwards it only if the host and **port 80** pass the policy. The shipped allowlist and the default `public_ports` have only 443, so `http://` gets `403` until you add 80: on the allowlist entry (`ports: [443, 80]`) or in `public_ports: [443, 80]` for `public` mode. There is no separate switch, the port is the decision. The forward strips `Proxy-Authorization`, does not follow redirects and does one exchange per connection; details in the addenda to ADR-0006.

The sandbox itself never resolves names: its `/etc/resolv.conf` points at its own loopback and fails right away, and the proxy on the host resolves the name from the `CONNECT` request. A tool that does not honor `HTTP_PROXY` therefore has no egress in either mode.

The full A11 matrix, all from the sandbox; every line except the first must fail (timeout or refused):

```sh
smith ssh demo -- "curl -sS -o /dev/null -w '%{http_code}\n' https://api.anthropic.com/v1/models"   # proxy: 401
smith ssh demo -- "curl -sS --noproxy '*' --max-time 5 https://example.com/"                          # direct, DNS fails
smith ssh demo -- "curl -sS --noproxy '*' --max-time 5 http://192.168.1.10:22/"                         # host LAN address, host sshd
smith ssh demo -- "curl -sS --noproxy '*' --max-time 5 http://10.0.2.2:22/"                            # host loopback through the gateway, sshd
smith ssh demo -- "curl -sS --noproxy '*' --max-time 5 http://10.0.2.2:22330/"                         # the sandbox's own relay port
smith ssh demo -- "curl -sS --noproxy '*' --max-time 5 http://169.254.169.254/"                        # metadata address
smith ssh demo -- "curl -sS --noproxy '*' --max-time 5 -6 https://example.com/"                        # IPv6
smith ssh demo -- "curl -sS --max-time 5 https://example.com/"                                          # through the proxy, host NOT on the allowlist: 403
```

The relay port is there for a reason: `pasta` maps `10.0.2.2` to the host loopback for everyone, and `smithd` must reach the relays for the host key handshake. So the relay line in `smith_egress` also requires the gid `smith-control`, which only `smithd` has; without it a sandbox would reach the sshd of every sandbox (finding #65). Take the port in the command from `smith inspect` (`access: READY (127.0.0.1:<port>)`).

The proxy environment reaches ssh sessions (in the sshd sense) through a `SetEnv` drop-in that `smith-session-init` writes before sshd starts (otherwise sshd gives every sandbox a clean environment). That is part of the image, so an image built before 7 September 2026 needs to be rebuilt (`smith-imagebuild`), imported (`smith image import`) and the sandbox moved to it with `smith upgrade <sandbox> --apply`; a sandbox pins the image digest at creation, so a plain `stop`/`start` does not pick up a new image.

## 9. Code change loop

For a source build:

```sh
task build && sudo bin/smith install --apply --approved <hash>
```

The plan is idempotent and its hash stays the same until the answers, the configuration or the lock change: it records paths, not the content of the binaries. The answers come from the saved plan. The `binaries` step copies the new files, and the `services` step restarts `smithd` and `smith-egress` only when their binary was replaced. Sandboxes survive a daemon restart.

## 10. Removal

```sh
smith uninstall              # plan and the question about data; the decision is saved with the plan
sudo smith uninstall --apply --approved <hash>
smith uninstall --client
smith doctor                          # no Smith accounts, units, tables or drop-ins
```

Details and what is deliberately not touched: `recovery-and-lifecycle.md` section 5.

## 11. Remote access (gateway), if chosen at setup

Implemented since M5 and M8 (gateway account, `smith-authorized-keys`, forced command `smith-control-stdio`, `smith remote add/sync`, `--remote`), but so far verified only against a test sshd instance; this is the first pass against the real host sshd. A second device on the same private network is needed (LAN `eno2` or VPN): it cannot be done from the host itself, because the nftables table `smith_ssh` lets the sshd port through only from the selected interface, and a local connection goes over `lo`.

On the workstation, during `smith install` answer `yes` to remote access, pick the interface (`eno2`) and confirm the gateway name (hostname or `192.168.1.10`). After the apply check that the host sshd is restricted to the Smith accounts and that your account is not open:

```sh
sudo sshd -T -C user=smith-gateway,host=localhost,addr=127.0.0.1 | grep -i -E "authorizedkeyscommand|permittty|maxsessions|allowtcpforwarding"
sudo nft list table inet smith_ssh
```

On the client (the second device) you need a `smith` binary of the same version and two keys: the device key for the sandboxes (`~/.ssh/id_ed25519_smith`) and the operator key for the control channel (`~/.ssh/id_ed25519_smith_admin`). You register the public halves on the workstation:

```sh
# on the workstation
smith access key add laptop /path/to/id_ed25519_smith.pub --sandbox demo
smith access key add laptop-admin /path/to/id_ed25519_smith_admin.pub --remote-control
```

`--sandbox` gives the key access to one sandbox (or `--all-sandboxes`); `--remote-control` is the operator key that works only with the `smith-operator` relay and never enters a sandbox (A37).

On the client:

```sh
smith remote add home --gateway devbox            # or an address; --port if sshd is not on 22
ssh-keyscan -p 22 devbox >> ~/.ssh/smith_known_hosts   # then compare the fingerprint with `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` on the workstation
smith remote sync home
smith remote use home                             # from now on every command on this device goes to devbox (ADR-0033)
smith list                                        # the header says: smith list · remote home (remotes.yaml)
smith inspect demo
ssh smith-demo                                    # through the gateway ProxyJump, pinned sandbox host key
herdr --remote smith-demo
smith agent stop demo
smith resume demo
smith remote use                                  # which remote applies here and why
smith remote exit                                 # back to the local smithd; same as `smith remote use local`
```

`remote add` only records how the device reaches the control channel; it sends nothing to the host. `remote sync` pulls the sandbox aliases and pinned host keys through the forced command into `~/.ssh/smith.conf` and `~/.ssh/smith_known_hosts`. `remote use NAME` writes the device's choice into `~/.config/smith/remotes.yaml`; the order is `--remote` on the command, then `SMITH_REMOTE` in the shell, then that choice, then the local smithd, and `local` from any source means this host. A command whose remote was not typed says so in its header and names the host in every confirmation question. `smith access key add` still works only on the workstation itself (A37); there `--remote local` bypasses the device's choice. What must hold: gateway shell, exec and SFTP refused (A19), forwarding to an unapproved port refused (A20), sandbox port not reachable directly from the LAN (A21), `--remote` operations pass without a host shell (A37, A38), `disconnect` drops a live connection (A39). Every outcome goes into the acceptance results with evidence.
