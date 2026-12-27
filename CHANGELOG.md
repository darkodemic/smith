# Changelog

All notable changes to Smith are recorded here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/); versions follow [Semantic Versioning](https://semver.org/). The release notes of a version are its section of this file.

## [Unreleased]

This section describes the first public version, 0.2.0; its release candidates (`v0.2.0-rc.N`) carry it as their notes. Smith was developed in a private repository until December 2026. A version 0.1.0 was tagged there on 11 September 2026 and never published (its section below is kept as a record), so there is no earlier release to compare with, and the list says what the version holds instead of what changed. No earlier installation is an upgrade source (ADR-0043 D9). The decisions behind every item are the ADRs in `docs/plans-and-decisions/`; the complete command surface is `docs/CLI_CHEATSHEET.md`.

### Added

- **Sandboxes.** A sandbox is one isolated environment with its own workspace and home volumes, SSH identity, egress token and resource budget. It outlives its runtime: `smith stop` and `smith resume` continue the same conversation on the same data, the one the agent was last in when `/clear` or `/resume` in Claude Code changed it (ADR-0005). The lifecycle is `smith create`, `start`, `stop`, `resume`, `pause`, `unpause`, `upgrade`, `destroy [--purge]` and `prune`, with `--all` on the lifecycle commands (ADR-0022, ADR-0024), and `smith list`, `inspect`, `stats` and `logs` to look at them. smithd keeps a SQLite registry with an operation journal and a lock per sandbox, and records a stop in which the runtime or a service in it had to be killed as unclean.
- **Projects and `smith up`** (ADR-0012, ADR-0018, ADR-0019). A project is an ordered set of repositories with the credentials it may use. `smith init` or `smith project use` binds a folder to a project; `smith up` in that folder creates and starts the sandbox `<project>-N`, which later commands address by its number. The project's repositories are cloned at the first start, local repositories and plain folders are carried into the sandbox, and `smith fetch` brings the commits home. `--task` and `--task-file` hand the agent its first prompt, so the agent can clone, work, push and open the pull request without a manual step.
- **Two backends.** Sandboxes run as rootless Docker containers by default (the trust profiles `container-headless` and `container-interactive`). With `backends.qemu.enabled` they can run as QEMU/KVM virtual machines (ADR-0037; the profile `vm-isolated`, or `vm` for short, per sandbox or as a project default): a guest of the pinned Ubuntu cloud image with its own Docker daemon behind the session proxy, the sandbox's data shared through virtiofs, and Claude Code, Codex and the terminal taken from a tools generation on the host. `docs/runbooks/vm-backend.md` covers install, use, migration and upkeep.
- **Agents.** Claude Code and Codex, and a deterministic fake agent for tests. Both start in a sandbox without permission dialogs and trusting the workspace (ADR-0010): the sandbox, the egress proxy and the cgroup budget bound the agent, not its prompts. The start model is set per agent in the configuration and per sandbox with `--model`. A managed launch takes its credential route only from what smithd staged: variables a shell start file exports do not reach the agent, and a managed settings file in the image that would override the launch refuses it.
- **Model credentials** (ADR-0011, ADR-0026, ADR-0032). Auth profiles live in a secret store on the host, are granted per project (`smith project auth allow`) and reach a sandbox as root-staged files. The kinds are a claude.ai subscription login, which smithd refreshes and delivers to running agents and whose usage windows `smith usage` shows; a ChatGPT subscription login for Codex (`codex-subscription`); and a gateway key (`anthropic-gateway` for Claude Code; `openai-gateway` for Codex, which is the OpenAI API or a gateway that speaks its Responses API). A gateway profile is one key with a route per protocol (`smith auth route`), so that the same LiteLLM key serves Claude Code and Codex. `smith auth check` validates a profile, and `--probe` asks a gateway for its models. Account rotation between claude.ai logins is off unless a project turns it on, and turning it on prints a warning: it is in a gray zone of Anthropic's terms of use and is used at the operator's own risk.
- **Git** (ADR-0015, ADR-0021, ADR-0035). A `git-forge` profile holds a token for GitHub, GitLab or a generic forge; `smith auth add` guides through creating it, verifies it and tracks its expiry. The token is staged into the sandbox as a file on a tmpfs, read by `smith-git-credential` and a `gh` shim. A profile carries a git identity, and for GitHub and GitLab an SSH signing key: git signs commits and tags with it in the repositories whose remote is on the profile's host, `smith inspect` shows the state per host, and `smith auth set ALIAS --signing|--no-signing` reaches running sandboxes at once. A new tag there is a signed tag and takes a message: `git tag NAME -m MESSAGE` signs (the message may be empty), `git tag NAME` without one is refused by git, and `git tag --no-sign NAME` makes a lightweight tag; a launch tells the agent so.
- **Egress** (ADR-0002, ADR-0006). A sandbox reaches the network only through `smith-egress`: a token per sandbox, a host and port allowlist or a public mode, enforcement by nftables per account, and an audit log that names the sandbox. `smith egress log` shows the hosts a sandbox reached and the requests that were refused, with the reason.
- **Operator access.** `smith ssh`, `smith attach`, `smith code` (VS Code Remote-SSH), `smith forward`, and `smith put` and `smith get` for files (ADR-0016), all through an SSH relay with a pinned host key per sandbox; `smith access` manages device keys and lockdown. The terminal of an interactive sandbox is Herdr TUI or herdr-core (ADR-0038; `terminal.provider`, `--terminal`), and `smith herdr sync|on|off` keeps the sandboxes as machines of the operator's own Herdr clients (ADR-0028).
- **Remote workstations** (ADR-0033). `smith remote add` registers a workstation, and `smith remote use NAME`, `SMITH_REMOTE` or `--remote` choose the one a command runs against; the control channel is an SSH forced command, with no listening port. The `smith` client also builds for macOS (`task client-darwin`).
- **Agent setups** (ADR-0025). `smith setup` collects an operator's agent configuration, publishes it as revisions, binds it to sandboxes, and holds setup secrets and MCP OAuth grants behind a gateway. `docs/runbooks/agent-setup.md` describes it.
- **Export and import.** `smith export` writes a sandbox as one archive of up to 64 GiB and `smith import` restores it, also onto the other backend (`--profile vm`). The archive travels in chunks through a spool; an import refuses an archive with entries that would leave their volume.
- **Images** (ADR-0027). The sandbox image is built in the operator's own rootless Docker daemon from `images/versions.lock.yaml`, which pins the Ubuntu base by digest, the apt snapshot, and Herdr, herdr-core, Claude Code, Codex, mise, gh and Smith's own helper binaries by SHA-256 (`smith lock verify`). A daily refresh moves the fast-moving components within the policy of the lock (`smith image status`, `smith image refresh`), `smith upgrade` brings a sandbox onto the newer image, and `smith gc` removes what no sandbox uses. `docs/runbooks/image-refresh.md` describes it. The image and the VM guest carry Ubuntu's `python3` for the hooks of an agent setup, such as Herdr's Claude Code integration; a project's own Python comes from mise.
- **Install, configuration and diagnostics** (ADR-0004, ADR-0014, ADR-0034). `smith install` is the only path that changes the host: it plans, shows the plan and its hash, and applies only what was approved; `smith uninstall` takes it off again. The configuration is `/etc/smith/config.yaml`, written from a commented template with every value explained, next to a reference file with the defaults of the installed version. `smith doctor` checks the host, the units, the image and the configuration, and `--deep` looks into the image.
- **An interactive command line** (ADR-0020, ADR-0030). Questions for missing input, framed tables, a menu for a bare `smith`, value completion in bash, zsh and fish, and the global `--json` and `--non-interactive` for scripts.
- **A desktop application** (ADR-0041). `smith-desktop` is a graphical client of smithd over the same control channel as `smith`, with the same rights. It is optional and its own Go module: `task desktop-build` builds it from the source tree, and the release tarball does not carry it.
- **Releases** (ADR-0042). A release is a tarball for Linux on x86-64 with the binaries and the image helpers already built, and `SHA256SUMS`; the install from it needs neither Go nor a checkout. The tarball is reproducible, and `docs/runbooks/release.md` describes how a release is cut. `README.md` and `docs/runbooks/quickstart.md` describe the install.

### Known gaps

- Releases are not signed (ADR-0042 D5): `SHA256SUMS` tells a damaged download from a whole one and does not prove who published it.
- One host, Linux on x86-64. The reference host runs Arch Linux; an install on clean machines of the other supported distributions has not been tested (issue #1). The native packages of ADR-0017 are not built by a release.
- An upgrade from one 0.x version to the next keeps what ADR-0043 names, and a 0.x version may break it; a break is announced under "Upgrade notes" at the top of that version's section here.
- A signed commit shows as "Verified" on the forge when the key is on the account and the committer email is one of the account's. That was not checked against a real account yet (issue #13).
- The macOS client compiles and was never run on a Mac (issue #7). The desktop application was run on Linux only; it compiles for macOS and Windows.
- Codex still has checks open on a real host (CDX10 to CDX12, issue #15), and so have two acceptance IDs of the claude.ai login (ACC05 and ACC07, issue #11).
- `docs/observations/acceptance.md` says, ID by ID, what is verified. Some IDs have no result yet (issue #16), and ten findings of the host passes are open (issue #17).

## [0.1.0] - 2026-09-11

This version was tagged in the private repository and never published; the public repository has no tag for it. The section is kept as the record of that cut, in the words of its time: some commands were renamed since (the host setup it calls `smith setup` is `smith install` now), and its list of gaps describes that version, not the present one.

First tagged cut: the hands-off flow works end to end on a real host. An operator registers a git credential and a project, creates a sandbox with a task, and the agent clones, works, pushes and opens the pull request without any manual step in between.

### Added

- Sandbox lifecycle on a rootless Docker backend: `create`, `start`, `stop`, `resume`, `pause`, `unpause`, `destroy [--purge]`, `upgrade`, `export`, `import`, `list`, `inspect`, `stats`, `logs`, with a SQLite registry, an operation journal and per-sandbox locks.
- `smithd` control channel over a Unix socket with SO_PEERCRED authorization, remote control through an SSH forced command (`--remote`).
- `smith setup`: host planner with plan, diff, hash-approved apply, setup-state, drift detection and full uninstall; `smith doctor`.
- Operator access: per-sandbox SSH identity behind a loopback relay, `ssh`, `attach` (Herdr), `code` (VS Code Remote-SSH), `forward`, `ssh-config`, device keys and lockdown.
- Egress proxy `smith-egress`: per-sandbox tokens, host and port allowlist, optional public mode, plain HTTP forwarding, audit log, nftables enforcement per account.
- Auth profiles and trusted projects: `claude-subscription` and `anthropic-gateway` profiles, per-project grants, repo `.smith.yaml` narrowing, manual profile switch, secret store with rotation.
- Agent configuration profiles: isolated default, host import with a bounded collector, sync, diff, rollback, adopt.
- Agents: Claude Code and Codex adapters, deterministic fake agent, first-run seeding, deterministic conversation IDs with resume.
- Sandbox image pipeline: Ubuntu base by digest, Herdr, Claude Code, Codex, mise and gh pinned by SHA-256, `smith image import` into the runtime daemon.
- Git integration (ADR-0015): `git-forge` profile with a guided `auth add` (GitHub template URL, token verification, expiry tracking), sandbox-wide grants, credential staged into the sandbox as a tmpfs file read by `smith-git-credential` and a `gh` shim; project repositories (`--repo`, `--repos-from-path`, `--primary`) cloned at first start; `--task` and `--task-file` handed to the agent as its first prompt.
- File transfer (ADR-0016): `smith put` and `smith get` over SFTP through the existing SSH relay, with path rules, download sanitising and transfer records in `inspect`.
- Default agent model per adapter in the configuration (`sandbox_defaults.agent_model`) and per sandbox (`create --model`).
- Claude starts inside a sandbox trusting its workspace and without permission prompts (ADR-0010 addendum); a profile can choose another permission mode.
- Trust profiles `container-headless` and `container-interactive` with hardened container settings, workspace and home volumes per sandbox, resource limits per sandbox.
- Housekeeping and evidence: `smith gc` for resources no live sandbox references, `smith doctor --auth`, `smith lock verify`, fault injection tests, the runbook for recovery, upgrade, uninstall and a lost device (`docs/runbooks/recovery-and-lifecycle.md`), the acceptance report generated from recorded results (`smith report acceptance`, `docs/observations/acceptance.md`) and a benchmark report (`docs/observations/benchmarks.md`).

### Fixed

- The egress proxy now honours a sandbox token published moments before the sandbox's first request (reload on miss, bounded), so the first-start clone no longer fails with 407.
- A configuration that carries both the legacy `session_defaults` block and a new `sandbox_defaults` block is merged instead of rejected as a duplicate key.

### Security

- Go 1.26.6 (from 1.26.4), 7 September 2026: `govulncheck` reported seven standard library vulnerabilities on paths the code calls (`net/url`, `crypto/tls`, `net/http`, `encoding/asn1`, `os`), all fixed in 1.26.6.

### Known gaps

- `export` and `import` carry the archive inline in one control message and fail above about 750 KB (finding #86); the fix is the chunked transport of ADR-0016 F2.
- File transfer works only for a running interactive sandbox; stopped sandboxes and the headless profile wait for ADR-0016 F2.
- Local repositories as a source (`--repo PATH`) and GitHub App tokens are ADR-0015 P2 and P3.
- Packaging and distribution (native packages, versioned releases) are the next stream (ADR-0017).
