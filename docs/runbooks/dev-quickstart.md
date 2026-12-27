# Runbook: development quickstart on a single host

> Note (6 September 2026): the production path for the same host is `quickstart.md` (`smith install --apply` once as root, `smith image import`, `smith uninstall` for removal); ADR-0013 withdrew the development mode. This document stays as a description of running the daemon from the build tree, which the integration tests use, and as a reference for sections 6 to 9, which the production quickstart shares.

This guide takes the operator from a clean repository to the first sandbox with an agent, without root changes on the host. Everything runs under your account against the development rootless Docker daemon. The gateway, nftables and `smith install --apply` (T2 level) are not part of this guide; what does not work because of that is listed at the end.

Verified on 7 September 2026 on the reference host (Arch, Docker 29.7.2 rootless, Go 1.26.6, Herdr 0.8.2).

```mermaid
flowchart TD
    A["0. prerequisites<br/>dev rootless daemon running"] --> B["1. task build<br/>bin/smith, bin/smithd, helpers"]
    B --> C["2. config<br/>~/.config/smith/config.yaml"]
    C --> D["3. image<br/>smith-imagebuild interactive"]
    D --> E["4. smithd in a second terminal"]
    E --> F["5. doctor and info"]
    F --> G["6. sandbox with the fake agent<br/>create, start, ssh, attach, code"]
    G --> H["7. lifecycle<br/>agent stop/resume, pause, stop, destroy, resume"]
    H --> I["8. export, import, upgrade, gc"]
    I --> J["9. real Claude<br/>auth profile, project, grant"]
```

## 0. Prerequisites

What already exists on the host and what this guide assumes:

- a development rootless `dockerd` under your account at `unix:///run/user/1000/docker.sock`;
- Go, `task` ([go-task](https://taskfile.dev)), `golangci-lint`, `gitleaks` and `lefthook` through `mise`, pinned in `mise.toml` (`mise install` in the repository root; without `mise activate` in the shell, commands run as `mise exec -- task build`). `task secrets` is the gitleaks scan of the git history that CI runs (ADR-0039);
- git hooks installed once per clone with `task hooks` (ADR-0036): before a commit `go build`, `task lint`, `go mod tidy -diff` and the check that `CLAUDE.md` and `AGENTS.md` are identical run; before a push `task test` and `task vuln`. Worktrees share the hooks, and each one runs the `lefthook.yml` of its own branch. `LEFTHOOK=0 git commit` or `--no-verify` skips the hook, and `lefthook run --all-files pre-commit` and `lefthook run --force pre-push` run them by hand;
- `herdr` 0.9.0 or newer in `~/.local/bin` (for native attach; since 0.9.0 the version does not have to match the pin from `images/versions.lock.yaml`, ADR-0027 D1) and `code` on PATH (for VS Code Remote SSH).

Check that the daemon runs:

```sh
docker --host unix:///run/user/1000/docker.sock info --format '{{.ServerVersion}} {{.SecurityOptions}}'
```

`--host` picks the development daemon's socket instead of the rootful one at `/var/run/docker.sock`; `--format` prints only the version and the security options. Expected: `29.7.2 [name=seccomp,profile=builtin name=rootless name=cgroupns]`. The word `rootless` must be there.

## 1. Build

From the repository root:

```sh
cd ~/Projects/smith
task build
```

`task build` builds every `cmd/*` into `bin/`: `CGO_ENABLED=0` gives a static binary, `-trimpath` removes absolute paths from the binary, `-ldflags` writes the version, commit and date. The `bin/` directory is in `.gitignore`.

Result: `bin/smith` (CLI), `bin/smithd` (daemon), `bin/smith-imagebuild` (builds the image), `bin/smith-ingress` (per-sandbox relay) and the other helpers. **Do not separate `smithd` and `smith-ingress`:** the daemon looks for the relay next to itself (`filepath.Dir(os.Executable())/smith-ingress`), so if it were copied alone, it would fall back to `/usr/local/libexec/smith-ingress`.

For convenience in this shell:

```sh
export PATH="$HOME/Projects/smith/bin:$PATH"
```

Further in the guide the commands are without the `bin/` prefix; if you do not add the PATH, write `bin/smith`.

### Package mode: `task package-build` and `task units`

`task build` gives a **tarball** build: the binaries expect to live in `/usr/local/bin` and `/usr/local/libexec`, and `smith install --apply` copies them there and writes the unit files to `/etc/systemd/system` itself. That is the mode for development and for a manual install on the reference host.

For a native package (ADR-0017, D1 and D2) there are two additional tasks:

```sh
task package-build
task units
```

`task package-build` builds every `cmd/*` into `dist/package/` with the same `-trimpath` and `CGO_ENABLED=0`, but with `-ldflags -X` values that write the package paths into the `internal/paths` package: `Bindir=/usr/bin`, `Libexecdir=/usr/lib/smith`, `Datadir=/usr/share/smith`, `Unitdir=/usr/lib/systemd/system` and `Mode=package`. The variables `PKG_BINDIR`, `PKG_LIBEXEC`, `PKG_DATADIR` and `PKG_UNITDIR` in `Taskfile.yml` change those paths if a distribution asks for it, as an argument: `task package-build PKG_BINDIR=...`. `task units` renders the static unit files (`smithd.service`, `smith-egress.service`, `smith-nft.service`) into `dist/units/` with the same templates that `smith install` uses, with `ExecStart=/usr/bin/...`; that is what the package ships in `/usr/lib/systemd/system`. The tool that writes them is `internal/setup/renderunits` (not `cmd/*`, so that it does not end up in `bin/`) and it refuses to run in a tarball build without `-any-mode`.

What `paths.Mode` means for the binary that carries it:

| | `tarball` (`task build`) | `package` (`task package-build`) |
| --- | --- | --- |
| `smith install` | copies the binaries from `--dist` (or from its own executable's directory), installs distribution packages, writes whole unit files and the host drop-ins; `--lock` defaults to `runtime.image_lock` | installs neither binaries nor packages, refuses `--dist`, checks that the package's unit files exist in `/usr/lib/systemd/system`, writes only the host drop-ins `<unit>.d/50-smith-host.conf`; refuses to apply while `/usr/local/bin/smithd` from an earlier tarball install exists; `--lock` defaults to `/usr/share/smith/images/versions.lock.yaml`, which the package installs, and its absence is a precondition error |
| `smith doctor` | as before | an extra `install` check: all package binaries exist, `smithd --version` and `smith-egress --version` give the same version as `smith`, there is no second installation under `/usr/local` |
| `smithd` | looks for `smith-ingress` next to itself, then in `/usr/local/libexec` | next to itself, then in `/usr/lib/smith` |
| uninstall | removes everything the manifest recorded, binaries and units included | removes the drop-ins and the host state, never a file the package owns |

The plan hash includes the mode, so a plan reviewed with one build cannot be applied with another. The package build is not installed on a development machine; `dist/package/smith install --plan` is harmless and shows what the package would do (on the reference host it reports blockers: a leftover `/usr/local/bin/smithd` and missing package unit files).

### Native packages: `task packages`

`task packages` builds all eight artifacts into `dist/packages/` (ADR-0017 D3, D9, D10) and installs nothing: `smith` as `.deb`, `.pkg.tar.zst` and `.rpm`; `smith-host` as `.deb`, `.pkg.tar.zst` and three `.rpm` variants with the same content and different dependencies (`fedora`, `suse`, `el` in the `Release` field, and so in the file name too); plus `SHA256SUMS`. The task depends on `package-build`, `units`, `image-helpers`, `completions` (the bash, zsh and fish scripts that `dist/package/smith completion` prints) and `licenses` (`dist/THIRD_PARTY_LICENSES`: the licenses of all Go modules linked into the binaries, from the module cache). nfpm is pinned in `mise.toml`; `mise install` brings it in.

```sh
task packages
ls dist/packages/
bsdtar -tf dist/packages/smith-host_*.deb        # works for .rpm and .pkg.tar.zst too
```

The recipes are `packaging/nfpm/*.yaml`, **generated** from `internal/packaging` with the command `task nfpm-recipes`; the test `TestCommittedRecipesMatchRender` fails when the committed YAML differs from the generator. The content, the paths and the dependency table are changed in the Go code, not in the YAML.

The version comes from `VERSION` (`git describe --tags --always --dirty`) and is mapped per format so that a development build sorts **after** the tag and **before** the next patch release, and a release candidate (`vX.Y.Z-rc.N`) **before** its release:

| `git describe` | deb | rpm (Version-Release) | Arch (pkgver-pkgrel) |
| --- | --- | --- | --- |
| `v0.1.0` | `0.1.0-1` | `0.1.0-1` | `0.1.0-1` |
| `v0.1.0-8-g0458e9d` | `0.1.0+dev.8.g0458e9d-1` | `0.1.0^dev.8.g0458e9d-1` | `0.1.0.dev.8.g0458e9d-1` |
| `v0.1.0-8-g0458e9d-dirty` | `0.1.0+dev.8.g0458e9d.dirty-1` | `0.1.0^dev.8.g0458e9d.dirty-1` | `0.1.0.dev.8.g0458e9d.dirty-1` |
| `v0.2.0-rc.2` | `0.2.0~rc.2-1` | `0.2.0~rc.2-1` | `0.2.0rc.2-1` |
| `v0.2.0-rc.2-27-ge952c6d` | `0.2.0~rc.2+dev.27.ge952c6d-1` | `0.2.0~rc.2^dev.27.ge952c6d-1` | `0.2.0rc.2.dev.27.ge952c6d-1` |
| `v0.1.0-dirty`, `v0.2.0-rc.2-dirty` | refused | refused | refused |

`task packages RELEASE=1` refuses everything except a clean tag. `SOURCE_DATE_EPOCH` is the date of the last commit (and the build date written into the binaries, so `smith version` shows the commit date, not the clock time), and the rpm `BUILDHOST` is a fixed name: two builds of the same commit give the same bytes, which is checked with `task packages PACKAGES=dist/packages-2 && diff dist/packages/SHA256SUMS dist/packages-2/SHA256SUMS`. Signing (D6) is prepared but turned off: an empty `SMITH_GPG_KEY_FILE` means an unsigned package.

## 2. Configuration

`smith` looks for the configuration in this order: `SMITH_CONFIG`, then `/etc/smith/config.yaml`, then `~/.config/smith/config.yaml`. `smithd` looks only at `SMITH_CONFIG` and `/etc/smith/config.yaml`, so it gets the path through a flag.

```sh
mkdir -p ~/.config/smith ~/.local/state/smith /run/user/1000/smith
```

- `~/.config/smith`: configuration;
- `~/.local/state/smith`: state dir (SQLite registry, sandbox identities, secret store, configuration revisions, backups);
- `/run/user/1000/smith`: the directory for the control socket. `smithd` does not create it itself, and `/run/user/1000` is a tmpfs, so after a reboot this `mkdir` has to be repeated.

Content of `~/.config/smith/config.yaml`:

```yaml
schema_version: 1
runtime:
  backend: docker-rootless
  # Development: the daemon runs under your account. Production: smith-runtime, which `smith install` creates.
  account: alice
  docker_endpoint: unix:///run/user/1000/docker.sock
  control_endpoint: unix:///run/user/1000/smith/control.sock
  state_dir: /home/alice/.local/state/smith
  image_lock: /home/alice/Projects/smith/images/versions.lock.yaml
session_defaults:
  image: smith-runtime:ubuntu-26.04-v1
  profile: container-interactive
  network: restricted-egress
access:
  host_port_pool: [22100, 22199]
```

A missing key takes the built-in default value. All keys, with explanations and allowed values, are in `internal/setup/templates/config.yaml` (on an installed host `/etc/smith/config.reference.yaml`).

What means what:

- `runtime.account`: the account the daemon runs under and whose rootless Docker it uses. `smith doctor` will warn that this is the operator's account (development mode); that is expected.
- `docker_endpoint`: an explicit socket; without it, it would be derived from the account's UID, which gives the same result.
- `control_endpoint`: the Unix socket through which `smith` talks to `smithd`. Authorization goes through `SO_PEERCRED`; without the `smith-control` group the daemon treats its own UID as the operator.
- `state_dir`: an absolute path; the daemon creates it with 0750.
- `image_lock`: an absolute path to the lock file, because a relative one is resolved against the config file's directory.
- `session_defaults.image`: this is the tag that `smith-imagebuild interactive` gives by default (the family name from the lock file). If you change it, change `-tag` at build time too.
- `sandbox_defaults.agent_model`: an adapter -> model map, for example `claude: claude-opus-5-5`; that is the model the agent starts with when `smith create --model` is not given. Without it the agent chooses on its own, which for Claude means its default model.
- `session_defaults.network`: `restricted-egress` is the default. **In development without the nftables rules this is effectively unrestricted egress** (the ADR-0009 chain is not wired in, batch 2 is not applied). `no-egress` gives a container without a network; SSH still works because it goes through the exec relay.
- `access.host_port_pool`: the range of loopback ports for the per-sandbox ingress relay; `[low, high]`, both between 1024 and 65535.

Everything else stays at the default values (per-sandbox limits of 40 GiB memory and 2048 processes, aggregate 48 GiB, egress proxy port 3128, which is not used in development).

Check:

```sh
smith config validate
```

It loads the file, applies the defaults and prints the effective configuration; an unknown field or an invalid value is an error with an explanation.

## 3. Image

From the repository root, because the builder reads `images/<recipe>/` and `images/versions.lock.yaml` relatively:

```sh
cd ~/Projects/smith
smith-imagebuild interactive
```

- `interactive` is the recipe (positional argument): an Ubuntu 26.04 base by digest, Herdr, Claude Code, Codex and mise pulled from pinned URLs and checked with a SHA-256 sum, sshd with minimal capabilities, helper binaries from this repository. The alternative `headless` has neither sshd nor Herdr and serves batch/fake agents.
- `-allow-unpinned-helpers`: the lock file pins the SHA-256 of every helper as the last release built it (`components.smith-helpers`, ADR-0042 D3), and a tree whose helpers changed since then is refused. With this flag the build goes on, and the resulting image carries the label `smith.image.unpinned` with `components.smith-helpers.binaries.<name>` for every helper that differs, so a development build is visible on the image itself. A tree whose helpers match the pins does not need it. Never for a release build.
- `-docker-endpoint` points to `/run/user/1000/docker.sock` by default; `-lock` to `images/versions.lock.yaml`; `-tag` to `smith-runtime:ubuntu-26.04-v1` (from `image.name` and `image.tag` in the lock file).
- `-context-dir` (default `images`) is the directory with the recipes; the positional argument picks `<context-dir>/<recipe>`, and a symlink in a recipe is still an error. `-helpers-dir` (default `bin/linux-amd64`) is the directory with prebuilt helper binaries that go into the image: `smith-session-init`, `smith-connect`, `smith-fake-agent`, `smith-git-credential`. In package mode (a binary from a `.deb`, `.rpm` or `.pkg.tar.zst`; the mode is built in through `internal/paths`, ADR-0017 D2 and D5) the defaults are `/usr/share/smith/images`, `/usr/share/smith/images/versions.lock.yaml` (the package ships the whole `images/` directory as one tree, with the lock inside as in the repository) and `/usr/lib/smith/image`, so an operator with the package builds the image without the source tree and without a Go toolchain.

Helpers: from the source tree, with the default `-helpers-dir`, the builder compiles all four into `bin/linux-amd64` on every build, with the same flags as `task image-helpers`, so the bytes are the same as in a release build from the same tree (output: `helpers: compiling ... from the source tree at <git describe> into bin/linux-amd64`; T-0004). The image therefore always gets the helpers from the tree, and nothing has to be deleted after their code changes. Without Go on PATH the build refuses with instructions. An explicitly given `-helpers-dir` or `-skip-go-build` means prebuilt helpers: when all four are there as regular executables, they are used as they are, without `go build` (output: `helpers: using 4 prebuilt binaries from ...`); if one is missing, `-skip-go-build` refuses, and an explicit directory gets the whole set compiled. In package mode the builder never compiles. A symlink or a file without the execute bit in the helper directory is an error.

The builder sends the build context to the daemon. The first time it takes several minutes because of `apt` and the downloads; it needs network access from the host. At the end it prints the image ID.

Check:

```sh
docker --host unix:///run/user/1000/docker.sock images smith-runtime
docker --host unix:///run/user/1000/docker.sock inspect smith-runtime:ubuntu-26.04-v1 --format '{{json .Config.Labels}}'
smith lock verify
```

The second command shows the labels: the component versions and `smith.image.unpinned`. The third one **is expected to fail** in development: it reports `components.smith-helpers.version` as an unresolved pin. That is the same reason the build needs the flag; once a release writes the pin (next section), it passes.

### Helpers for the package and pins in the lock file

```sh
task image-helpers
task helper-pins
```

- `task image-helpers` builds the four helpers for `linux/amd64` into `dist/image-bin/` with `CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags "-s -w"`; that is the content the package installs into `/usr/lib/smith/image/`. The build is reproducible: the same tree and the same Go give byte-identical files (checked twice in a row, equal `sha256sum`), so the lock file can pin their SHA-256. `IMAGE_BIN=path` changes the destination directory.
- `task helper-pins` (the same as `bin/smith-imagebuild -print-helper-pins -helpers-dir dist/image-bin`) prints a ready `components.smith-helpers` entry for the lock file: `version` and commit from the metadata that `task build` writes into `smith-imagebuild`, `pinned_on`, `source` and a `binaries:` map name -> SHA-256. A release pull request replaces the existing entry in `images/versions.lock.yaml` with it and reviews the diff (`docs/runbooks/release.md`); nothing rewrites the lock automatically. For a `dev` version or a dirty tree the command warns on stderr, because such pins must not go into a release lock.
- When the lock carries pins, every build checks the helpers from `-helpers-dir` against them: a helper with a different hash or without a pin refuses the build (`policy_denied`, exit 6) and names the file and both hashes, before any contact with the daemon. `-allow-unpinned-helpers` still allows the build then, and the `smith.image.unpinned` label lists `components.smith-helpers.binaries.<name>` for every helper that differs, so a development image with changed helpers is visible on the image itself.

## 4. Daemon

In a second terminal, and it keeps running while you test:

```sh
cd ~/Projects/smith
bin/smithd -config ~/.config/smith/config.yaml
```

`-config` is the only required flag (Go `flag` package, a single dash; `--config` works too). `-version` only prints the version.

Expected log at start:

- `WARN control group not found; granting the daemon account operator access (development mode)`: there is no `smith-control` group, so your UID is the operator. Expected in development.
- `reconciled sandboxes=0 orphans=0 operations_failed=0`: the registry is empty.

The daemon is shut down with Ctrl+C (SIGINT), and that is a clean stop: the sandboxes keep running in Docker, and the next start adopts them through reconcile.

If you want the daemon outside a terminal, as a user unit that disappears when you stop it:

```sh
systemd-run --user --unit smithd-dev --same-dir \
  --setenv=SMITH_CONFIG=$HOME/.config/smith/config.yaml \
  $HOME/Projects/smith/bin/smithd
journalctl --user -u smithd-dev -f
systemctl --user stop smithd-dev
```

`--user` creates the unit in your user session without root, `--unit` gives it a name, `--same-dir` keeps the working directory, `--setenv` passes the configuration path. `journalctl --user -u ... -f` follows the log; `systemctl --user stop` stops it.

## 5. Doctor and info

In the first terminal:

```sh
smith doctor
smith info
```

`doctor` checks the host without the daemon: configuration, lock, accounts, subuid, rootless Docker, cgroup v2 delegation, tools, network drivers, sshd, nftables, setup-state, the Herdr client. The exit code is 0 when there is no FAIL; WARN does not fail it.

Expected in development: **14 pass, 9 warn, 0 fail, 1 unsupported.** The nine WARNs are all T2: an unresolved pin for the helpers, the runtime account is the operator's, four Smith accounts do not exist, the aggregate limits are not verified, the nftables rule is not applied, the setup-state does not exist. `AppArmor` is UNSUPPORTED on Arch without the module. Any FAIL is something you need to understand before you continue.

`info` asks the daemon: version, backend, protocol, number of sandboxes. If it cannot connect, check that `smithd` runs and that `control_endpoint` in the config file points to the same socket.

## 6. First sandbox: fake agent

The fake agent is a deterministic agent from this repository that counts into a file and needs no credentials. With it the whole lifecycle is checked before a real provider is turned on.

```sh
smith create demo --agent fake
smith start demo
smith list
smith inspect demo
```

- `create NAME --agent fake`: creates the sandbox identity (UUID, SSH host key), the volumes for `/workspace` and `/home/dev` and the policy; it starts nothing. `--agent` is required (`fake`, `claude` or `codex`). Other flags: `--repo URL` clones into `/workspace`, `--profile` and `--network` change the defaults, `--memory-max`/`--pids-max` may only tighten a limit, `--start` starts right away.
- `start NAME`: brings up the container on the pinned digest, starts the supervisor, sshd and the Herdr server, takes a loopback port, starts the relay, pins the host key through the relay and only then starts the agent in a Herdr pane. `--no-agent` does all that without the agent.
- `list` and `inspect`: `inspect` shows the runtime state, the agent state, `conversation` (the native conversation ID), the access port and host key, the volumes. Remember `conversation`: that is the value that must survive everything that follows.

Then:

```sh
smith logs demo
smith stats
```

`logs` gives a limited stdout/stderr of the runtime with secrets and terminal escape sequences redacted. `stats` gives CPU, memory and process count per sandbox together with the limits; a stopped sandbox shows only the budget.

### SSH access

A key with the default name, so that `ssh-config` works without flags:

```sh
ssh-keygen -t ed25519 -f ~/.ssh/id_ed25519_smith -N "" -C smith-devbox
smith access key add devbox ~/.ssh/id_ed25519_smith.pub --sandbox demo
smith ssh-config
```

- `ssh-keygen -t ed25519` creates an Ed25519 pair, `-f` the path (`~/.ssh/id_ed25519_smith` is the default `IdentityFile` that `ssh-config` writes), `-N ""` no passphrase for the test (for permanent use set a passphrase and use an agent), `-C` a comment.
- `access key add DEVICE KEYFILE --sandbox NAME`: registers the public key under a device name and gives it access to the named sandbox. `--all-sandboxes` gives all current and future ones; `--remote-control` is an operator key for `smith --remote` and never enters a sandbox. The private key does not leave the device.
- `ssh-config`: writes `~/.ssh/smith.conf` with a `Host smith-demo` block (loopback port, `dev` user, pinned host key through `~/.ssh/smith_known_hosts`) and prints the `Include` line.

Add this once to `~/.ssh/config`, at the top:

```
Include ~/.ssh/smith.conf
```

Then:

```sh
smith ssh demo
```

It opens a shell as `dev` in the sandbox through the relay. Inside, check the posture: `id -u` gives 1000, `ls /var/run/docker.sock` does not exist, `cat /proc/self/status | grep -i cap` gives zeros in the masks (A02). `exit` closes only that connection; the agent keeps going.

### Herdr and VS Code

```sh
smith attach demo
```

It refreshes the SSH config, compares the local `herdr` (0.8.2) with the version in the sandbox and, when they match, starts `herdr --remote smith-demo`; when they differ, it falls back to `ssh -tt smith-demo /usr/local/bin/herdr` and says why. `--ssh` forces the SSH variant, `--on-mismatch fail` refuses instead of falling back. It never restarts the agent (A30). In Herdr you see the workspace `smith` with one pane, the agent; there is no shell next to it, you open one yourself in Herdr or through `smith ssh demo`.

```sh
smith code demo
```

It starts `code --remote ssh-remote+smith-demo /workspace`. The first time, VS Code installs its server in the sandbox (that is not a runtime cost). A file change in `/workspace` from VS Code must be visible in `smith ssh demo` and must survive the steps from section 7 (A32 shape).

## 7. Lifecycle that must hold

Every command below is checked with `smith inspect demo`: `conversation` stays the same, only what the command says changes.

```sh
smith agent stop demo      # the agent stops, the container, SSH and Herdr keep running (A36)
smith agent resume demo    # same conversation, same pane
smith pause demo           # the whole runtime frozen: SSH and the agent stand still (A35)
smith unpause demo         # everything continues on the same runtime
smith stop demo            # container stopped, volumes, identity and port stay
smith resume demo          # cold resume: new run, same conversation, same port and host key (A31)
smith stop demo            # always stop before destroy: destroy refuses a live runtime
smith destroy demo         # deletes the runtime, keeps data, grants and identity
smith resume demo          # same workspace, same conversation, new Run ID (A06)
```

After `stop` and after `destroy`, `smith ssh demo` must refuse because the alias is not active; after `resume` the same alias works without changes to the `~/.ssh` files (A24).

## 8. Maintenance: export, import, upgrade, gc

```sh
smith stop demo
smith export demo --out ~/demo.smith
smith import ~/demo.smith --name demo-copy --dry-run
smith import ~/demo.smith --name demo-copy
smith start demo-copy
```

- `export` requires a stopped sandbox (so that nothing writes while the volumes are read) and creates an archive with a manifest and checksums; the secret store, the adapters' auth files and credential files are excluded by path. `--out` is required.
- `import FILE --name NEW` creates a new sandbox with a new ID, new volumes and without SSH grants, but keeps the native conversation ID (A43). `--dry-run` only validates the archive and prints the plan.

Upgrade with a preflight (in detail in `recovery-and-lifecycle.md`, section 4):

```sh
smith upgrade demo
smith upgrade demo --apply
```

Without `--apply` only the table of checks; here the `image` check will be `warn` because the digest is the same, which means the upgrade would only be a restart. With `--apply`: stop, backup export into `~/.local/state/smith/backups/`, re-pin, start, a smoke check that `conversation` is the same. `--image REF` targets another image, `--no-backup` skips the export, `--no-agent` brings the sandbox back without the agent.

```sh
smith gc
smith gc --apply
```

`gc` lists runtimes, volumes and port leases that no live sandbox references; without `--apply` it deletes nothing. The volumes of a live sandbox are never on the list.

Cleanup:

```sh
smith destroy demo-copy --purge
```

`--purge` also deletes the data, the grants and the SSH identity; the command asks you to confirm the sandbox ID (A15). `--yes` skips the confirmation and is meant for scripts.

`smith prune` (ADR-0022) removes all trial sandboxes at once: `smith prune --all` only lists, `smith prune --all --purge --apply` stops everything that runs and deletes them, after a confirmation (`all`) or with `--yes`. In a bound folder without flags it works only on that folder's project. `smith destroy --all --purge` is the same command.

The other operations over all sandboxes have `--all` (ADR-0024), always over the whole host: `smith stop --all` (asks, or `--yes`), `smith resume --all` and `smith start --all` (do not ask), `smith upgrade --all --image REF` (preflight of all, `--apply` one by one). A sandbox the operation does not apply to is listed as `skip`.

## 9. Real Claude

The Claude adapter uses a credential only through an auth profile; nothing from the host is copied into the sandbox and nothing goes into argv or the Docker env (ADR-0010, ADR-0011). In detail in `auth-profiles.md`.

```sh
claude setup-token
smith auth add personal --credential setup-token --account-label "my Claude account"
smith auth check personal
```

- `claude setup-token` (the Claude Code CLI on the host) prints a long-lived subscription token. Copy it; never put it in argv.
- `auth add ALIAS --credential setup-token`: asks for the credential without echo and sends it to the daemon through the control channel; it is written to the secret store with 0700 (`~/.local/state/smith/secrets`). `--account-label` is a declarative label, not proof of identity. For the gateway variant: `--type anthropic-gateway --base-url https://... --model primary=... --model opus=... --model sonnet=... --model haiku=...`. `--secret-stdin` reads the credential from stdin for scripts.
- `auth check ALIAS`: checks that the credential exists and that the profile is usable.

A sandbox gets a profile only through a trusted project and a grant:

```sh
smith project add smith
smith project auth allow smith personal
smith project auth explain smith --agent claude
```

- `project add NAME`: registers a trusted project (repositories go through `--repo` or `--repos-from-path`, see below; `--trust-domain` was removed on 9 September 2026, because nothing used it).
- `project auth allow PROJECT PROFILE`: allows the profile for that project. The agent is derived from the profile type (`claude-subscription` and `anthropic-gateway` serve `claude`; `--agent` is only an override, refused for `git-forge`), and the first grant for an agent becomes the default on its own, which the command prints (`personal: made the project default for claude (first grant for the agent)`). `--default` only moves the default to another granted profile. `revoke PROJECT PROFILE` removes it; if the default was removed and one grant is left, that one becomes the default.
- `explain`: shows how the resolver would decide (CLI override, sandbox override, project default, repo default, global default) and with which code it would refuse.

```sh
smith create work --agent claude --project smith --repo https://github.com/darkodemic/smith.git
smith start work
smith inspect work
smith attach work
```

`--project` ties the sandbox to the project and through that to the allowed profiles. `--repo URL[#REF]` is repeatable and clones into `/workspace/<name>` on the first start, from the sandbox, through the egress proxy (ADR-0015); repositories can also be written on the project (`project add --repo ... --primary NAME` or `--repos-from-path DIR`), so every new sandbox inherits them. `--task TEXT` or `--task-file PATH` hands the agent a task as the first prompt. `--model NAME` picks the model a new conversation in that sandbox starts with; without it `sandbox_defaults.agent_model.<agent>` from the configuration applies, and only then the agent's default. A resumed conversation (`start` after `stop`, cold resume) keeps the model it used last, so a `/model` choice survives a restart (ADR-0018 §8). **In development without the proxy chain the clone fails:** the sandbox has a sealed `resolv.conf` (finding #67) and does not resolve github.com, so `smith inspect` shows the repository as `failed` with a reason, and the sandbox still works. That is why the M10b integration test brings up a real `smith-egress` in the test process; for manual work in development either wire in the proxy chain (`session_proxy: true` and a running `smith-egress`), or clone by hand through `smith ssh`. A private repository also needs a `git-forge` profile with a grant to the project (`docs/runbooks/auth-profiles.md`, section 11). After `start`, `inspect` shows `auth profile: personal` and `conversation` with the new Claude conversation ID, and the Herdr pane has a real `claude` with `--resume` on that ID on every later resume. `smith doctor --auth` checks profiles, grants and sandbox bindings through the daemon.

Claude in the sandbox starts without questions: the `/workspace` folder and every cloned repo are marked as trusted in advance, and the permission mode is `bypassPermissions`, because the sandbox is the boundary (ADR-0010, addendum of 11 September 2026). Agent setup picks a different mode through `claude.permission_mode`. Without agent setup nothing from your `~/.claude` enters the sandbox; agent setup (`smith setup init`, `smith setup push`), described in `docs/runbooks/agent-setup.md`, carries your instructions, skills, agents, hooks and MCP servers into the sandbox.

## 10. What does not work in development and why

- **Gateway and `--remote`:** `smith remote`, `smith --remote home ...` and `herdr --remote` from a laptop need the `smith-gateway` account, the host sshd drop-in and a forced command; all of that is created by `sudo smith install --apply` (batch 2). Until then A19, A20, A21, A37 are part of `not-tested`.
- **Egress restrictions:** `restricted-egress` has neither the nftables rule nor the proxy chain (ADR-0009 adopted, implementation pending), so egress from the sandbox is unrestricted. `no-egress` works as a container without a network.
- **Runtime account:** the daemon runs as you, not as `smith-runtime`; the UID separation that the per-UID nftables relies on does not exist in development.
- **Helper pin:** `components.smith-helpers` holds the pins of the last release (`task helper-pins`, section 3). After a change of a helper, of a module a helper imports or of the Go version, the build works only with `-allow-unpinned-helpers`, until the next release pull request records the pins again.

Whatever of this you check by hand, the result is written to `docs/observations/acceptance-results.yaml` with evidence, and then `task acceptance` regenerates the report. `skipped` and `not-tested` are never `pass`.

## 11. Before a release

The state of the tree is checked with the tasks of `Taskfile.yml`, from the repository root:

```sh
task test              # go test -race ./...
task lint              # golangci-lint
task vuln              # govulncheck over the module (stdlib and dependencies on call paths)
task integration       # T1 group on the development rootless daemon
task acceptance        # regenerates docs/observations/acceptance.md from acceptance-results.yaml
task acceptance-gate   # non-zero exit while any v1 ID is not pass
task bench             # regenerates docs/observations/benchmarks.md
```

`task acceptance-gate` is the yardstick: until it passes, v1 is not declared. What changed goes into `CHANGELOG.md`; the release notes of a tag are that tag's section of the changelog. A change of a tested version is recorded where the version lives: `TestedEngineVersion` and `TestedAPIVersion` in `internal/backend/docker/backend.go` for the Docker engine, `go.mod` and `mise.toml` for Go and the tools, `images/versions.lock.yaml` for the components of the image.
