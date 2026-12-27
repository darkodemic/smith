# Plans and decisions

This folder holds the decisions behind Smith and the documents that explain them: the ADRs (one decision each, kept up to date through addenda), the implementation plans that are still open or that define an acceptance series, the legend of the milestone and checkpoint numbers that code and tests cite, and the register of findings from the reference host. Finished implementation plans whose content is in an ADR and in the code, the reviews that led to groups of ADRs, and the per-checkpoint progress log are not here: they were working records, and where a document mentions one it says so. Work that has not started is tracked in GitHub Issues.

Where to look outside this folder: the one-page architecture overview is `docs/ARCHITECTURE.md`. The starting specification is `docs/HANDOVER.md` (version 2.1, not updated after 5 September 2026; the code and the ADRs take precedence where they differ), and its operational order is `docs/IMPLEMENTATION_PLAN.md`. Specification streams that complement the handover are in `../specs/`. Recorded evidence (spikes, checks on the reference host, the acceptance report) is in `docs/observations/`, runbooks in `docs/runbooks/`. Pinned component versions are in `images/versions.lock.yaml`.

## Decisions by topic

Every ADR appears once under its main topic; "see also" lines point at decisions that belong to another topic and matter here too. A marker in italics says that a decision is proposed, postponed or partly replaced; without a marker it is adopted. The marker is the ADR's own status line as of 23 November 2026, which stays the authority.

### Host layout, sandbox backends and isolation

- [ADR-0003](ADR-0003-smithd-placement.md): `smithd` runs as a system service outside the aggregate workload slice.
- [ADR-0029](ADR-0029-supervisor-kill-capability.md): the service parent of the interactive profile keeps `KILL`, so the supervisor can stop a terminal server that runs as `dev`.
- [ADR-0037](ADR-0037-vm-backend-qemu.md): a second sandbox backend, a QEMU/KVM guest with passt, virtiofs and its own Docker, chosen per profile (`vm`).

### Network egress

- [ADR-0002](ADR-0002-egress-enforcement-uid.md): egress is enforced on the host by an nftables rule per UID, with a drift check.
- [ADR-0006](ADR-0006-egress-proxy.md): an own proxy, `smith-egress`, instead of Squid or tinyproxy.
- [ADR-0009](ADR-0009-egress-proxy-reachability.md): how a rootless sandbox reaches the proxy: pasta or slirp with host loopback, restricted by nftables per UID.

### Sessions, terminal and remote access

- [ADR-0001](ADR-0001-session-ingress.md): ingress through an exec relay per sandbox instead of Docker port publishing.
- [ADR-0008](ADR-0008-relay-launch.md): how the relay is started in production: a transient systemd unit of the runtime account (option B).
- [ADR-0028](ADR-0028-herdr-machines.md): sandboxes as saved Herdr machines; the `smith` client reconciles the profiles.
- [ADR-0038](ADR-0038-herdr-core-terminal-provider.md): herdr-core as a second terminal provider next to Herdr TUI, chosen per installation, project or sandbox.
- [ADR-0033](ADR-0033-default-remote-on-device.md): a default remote on a device (`smith remote use`, `SMITH_REMOTE`).

### Agents and their configuration

- [ADR-0005](ADR-0005-agent-adapters.md): the Claude Code and Codex adapters are delivered together.
- [ADR-0010](ADR-0010-claude-config-root-and-launch-wrapper.md): a stable Claude config root in the sandbox and a launch wrapper that carries only a launch ID; the agents start without prompts.
- [ADR-0025](ADR-0025-agent-setup-sync.md): the agent setup (skills, instructions, settings keys, MCP) synchronized from the host as revisions and mounted read-only; OAuth MCP through a gateway in smithd.

### Auth profiles, secrets and subscription login

- [ADR-0011](ADR-0011-auth-domain-and-secret-store.md): the auth domain: AuthProfile separate from Route, a SecretStore interface with a 0700 file backend for v1.
- [ADR-0012](ADR-0012-trusted-project.md): a trusted Project entity with grants on stable IDs instead of a label.
- [ADR-0026](ADR-0026-subscription-login-usage-and-rotation.md): the Claude subscription with a full profile: login on the client, refresh only in smithd, a usage overview, rotation of accounts per project.
- [ADR-0032](ADR-0032-codex-auth-profiles-and-routes.md): auth profiles for Codex: one profile with a route per protocol, a ChatGPT login and an OpenAI key, delivery as `auth.json`. *(proposed; D1, the route per protocol, is adopted)*

### Git, repositories and files

- [ADR-0015](ADR-0015-workspace-ingress-and-git-auth.md): the vocabulary workspace, project, sandbox; how a repository gets into the sandbox and how git auth is solved (`git-forge` profile, `--repo`, `--task`).
- [ADR-0019](ADR-0019-local-repository-through-smith-up.md): a local repository or folder goes into the sandbox through `smith up` and comes back with `smith fetch`.
- [ADR-0021](ADR-0021-git-identity-in-sandboxes.md): the git commit identity in the sandbox: from the git-forge profile, shared per project, or from the host.
- [ADR-0035](ADR-0035-commit-signing-in-sandboxes.md): commit signing with an SSH signing key per git-forge profile. *(implemented; the check against a real forge account is open)*
- [ADR-0016](ADR-0016-sandbox-file-transfer.md): file transfer into and out of the sandbox: `smith put` and `smith get` over SFTP.

### Images and pinned components

- [ADR-0027](ADR-0027-fast-moving-component-pins.md): pins for the fast-moving components (Claude Code, Codex, Herdr) with a tracking policy; `smith image refresh` resolves, verifies signatures, builds and tests daily.
- See also: ADR-0013 (the lock file and `smith image import`), ADR-0037 (the guest image and the tools generation of the VM backend), ADR-0038 (herdr-core as a refreshed component).

### CLI and the daily flow

- [ADR-0018](ADR-0018-project-context-and-smith-up.md): the project context from the active folder, per-project defaults, `smith up`, `smith init`.
- [ADR-0020](ADR-0020-cli-output-design.md): the CLI output design: a shared renderer, steps with symbols, colors only on a terminal, `-v` and `-q`, `--json` unchanged.
- [ADR-0030](ADR-0030-interactive-cli-and-output-formatting.md): an interactive prompt when a required input is missing on a terminal, tables with a frame, relative times.
- [ADR-0022](ADR-0022-bulk-sandbox-prune.md): `smith prune`, bulk cleanup of sandboxes with an explicit scope and a dry run.
- [ADR-0024](ADR-0024-bulk-lifecycle-all.md): `--all` on the lifecycle commands.
- [ADR-0031](ADR-0031-smith-tui.md): `smith tui`, a fleet view of the sandboxes in the terminal. *(proposed, postponed)*
- [ADR-0041](ADR-0041-desktop-application.md): `smith-desktop`, a graphical client of the control API: Wails v3 with a web frontend, a client core shared with the CLI. *(proposed and implemented for Linux on the operator's word, awaiting review; macOS and Windows compile and were not run)*

### Install, uninstall, configuration, packaging and distribution

- [ADR-0004](ADR-0004-distribution-and-setup.md): distro-agnostic delivery, a guided install, dependencies only from official sources. *(decision 1, native package recipes, is replaced by ADR-0017 D3)*
- [ADR-0013](ADR-0013-first-run-generation-and-dev-setup.md): what the install generates instead of the operator; no development mode.
- [ADR-0014](ADR-0014-uninstall.md): full removal of Smith from the host: an install manifest, inverse steps, data kept without `--purge-data`.
- [ADR-0017](ADR-0017-packaging-and-distribution.md): packaging and distribution: nfpm packages, `internal/paths`, GitHub Releases, tiers of supported distributions. *(packaging is paused; verification and the release channel have not started; decided on 19 December 2026: a build attestation instead of a GPG key, the tier 1 passes on virtual machines, hosted build services after GitHub Releases; 20 December 2026: a release candidate tag has a package version)*
- [ADR-0034](ADR-0034-documented-explicit-config.md): `config.yaml` from a commented template with explicit values, and `config.reference.yaml`.
- [ADR-0040](ADR-0040-smith-directory-names.md): the directories on the host and on a client device are named `smith`; no migration from the earlier name. *(proposed)*
- [ADR-0042](ADR-0042-release-pipeline.md): the release pipeline in its minimal form: a tag publishes a tarball with checksums, and the image helpers are pinned. *(proposed)*
- [ADR-0043](ADR-0043-upgrades-between-0x-versions.md): upgrades between 0.x versions: the upgrade from the release before keeps the registry, the sandboxes and the configuration, and a release that breaks it says so under "Upgrade notes" in the changelog.
- See also: ADR-0025 D9 (`smith install` and `smith uninstall` as two commands).

### Development process, tests and CI

- [ADR-0007](ADR-0007-test-tiers-and-dev-backend.md): the test tiers T0, T1, T2 and the development rootless backend.
- [ADR-0023](ADR-0023-go-task-instead-of-make.md): go-task instead of make for build, test and release.
- [ADR-0036](ADR-0036-git-hooks-lefthook.md): git hooks through lefthook: build and lint before a commit, tests and govulncheck before a push.
- [ADR-0039](ADR-0039-ci-pins-and-secret-scan.md): CI with tool versions from `mise.toml`, actions by commit SHA, Dependabot and a gitleaks scan. *(proposed)*

## All documents

The complete list, in the order the documents were added.

| Document | Status | Topic |
| --- | --- | --- |
| `ADR-0001-session-ingress.md` | ADOPTED and implemented | Exec relay per session instead of Docker port publishing |
| `ADR-0002-egress-enforcement-uid.md` | ADOPTED and implemented | Host nftables rule per UID and drift check |
| `ADR-0003-smithd-placement.md` | ADOPTED and implemented | `smithd` as a system service outside the aggregate slice |
| `ADR-0004-distribution-and-setup.md` | ADOPTED and implemented; decision 1 (native package recipes) replaced by ADR-0017 D3 | Distro-agnostic delivery, `smith setup`, dependency origin |
| `ADR-0005-agent-adapters.md` | ADOPTED and implemented | Claude Code and Codex together in P3; how Smith knows the conversation a resume continues |
| `ADR-0006-egress-proxy.md` | ADOPTED and implemented; extended by ADR-0025 D10 and ADR-0026 D6 and D7; the audit log is read with `smith egress log` since 23 November 2026 | Own CONNECT-only `smith-egress` instead of Squid or tinyproxy |
| `ADR-0007-test-tiers-and-dev-backend.md` | ADOPTED and implemented | Test tiers T0/T1/T2 and a development rootless backend under the operator's account |
| `IMPLEMENTATION_MILESTONES.md` | LEGEND; M0 to M14 implemented except M12.3 to M12.5 (packaging paused), v1 not declared | Legend of the milestone IDs M0 to M14 (what each stands for, its authority, the checkpoint that delivered it), the checkpoint index 0 to 84, the two operator decisions recorded between checkpoints, the host batches, the M3 review findings that other documents cite |
| `ADR-0008-relay-launch.md` | ADOPTED (option B) and implemented | Launching the per-session relay in production (detached process or `systemd-run --user`) |
| `2026-09-06-t2-pass-findings.md` | OPEN REGISTER: findings #1 to #98; #9, #48, #56, #74, #76, #79, #84, #96 and #98 open | Register of the findings from running Smith on the reference host, by number: what was found, how it ended, the status; code comments, tests, ADRs, tickets and runbooks cite the numbers |
| `ADR-0009-egress-proxy-reachability.md` | ADOPTED and implemented | Reaching the egress proxy from a rootless session: pasta or slirp with host loopback plus nftables per UID |
| `ADR-0010-claude-config-root-and-launch-wrapper.md` | ADOPTED and implemented; addenda for Claude and Codex without prompts | `CLAUDE_CONFIG_DIR=/home/dev/.smith/claude` and a Herdr launch wrapper with a launch ID |
| `ADR-0011-auth-domain-and-secret-store.md` | ADOPTED and implemented; profile types added by ADR-0015, ADR-0026 and ADR-0032 | AuthProfile separate from Route, SecretStore interface with a 0700 file backend for v1 |
| `ADR-0012-trusted-project.md` | ADOPTED and implemented | Trusted Project entity instead of a label, grants on stable IDs |
| `ADR-0013-first-run-generation-and-dev-setup.md` | ADOPTED and implemented; amended with ADR-0027 and for `smith install` | `--dev` is not done; setup installs the lock file, `smith image import` carries the image into the `smith-runtime` account's daemon, re-apply restarts replaced binaries, `setup --client` creates the operator's key |
| `ADR-0014-uninstall.md` | ADOPTED and implemented, with addenda | `smith setup --uninstall`: install manifest in setup-state, inverse steps in a fixed order, data is kept without `--purge-data` |
| `ADR-0015-workspace-ingress-and-git-auth.md` | ACCEPTED; phases P1 and P2 implemented, P3 not | Vocabulary workspace/project/sandbox; hands-off flow as P1: `git-forge` profile with a template URL, delivery through a staged file, `--repo URL`, `--task`; local transfer P2 with a recommendation |
| `ADR-0016-sandbox-file-transfer.md` | ADOPTED and implemented; F2 in part (blob transfers, export and import on them, finding #86 closed, 30 November 2026), `put` and `get` for a stopped sandbox not | File transfer into and out of the sandbox: `smith put` and `smith get`, SFTP through the existing SSH for a running sandbox, chunk protocol for a stopped one; fix for finding #86 |
| `ADR-0017-packaging-and-distribution.md` | ADOPTED; M12.1 and M12.2 implemented, packaging paused since 23 September 2026; D4, D6 and D7 amended on 19 December 2026; the package version of a release candidate added on 20 December 2026 | The package carries binaries and static units, `setup` writes the host drop-in; `internal/paths` with `-ldflags`; nfpm; GitHub Releases, then hosted build services; the package carries the image build input; a build attestation, no GPG key; tiers of supported distributions; linters in CI, the full flow by hand on virtual machines |
| `ADR-0018-project-context-and-smith-up.md` | ADOPTED and implemented; amended in sections 8 to 12 | Project from the active folder (`project use`), per-project defaults, numeric names, `smith up` always a new sandbox, `smith init`, a single `smith setup` (sudo only for host, key, image), first auth profile as default |
| `ADR-0019-local-repository-through-smith-up.md` | ADOPTED and implemented; addendum of 10 October 2026 | A local repository without `origin` in the sandbox through `smith up`: git push over the SSH alias (ADR-0015 P2, candidate A), the content that is transferred, return through `smith fetch` |
| `ADR-0020-cli-output-design.md` | ADOPTED and implemented; extended by ADR-0030 | CLI output design: shared renderer, steps with symbols, colors only on a terminal (`NO_COLOR`, `--color`), visible prompts and notes, spinner and progress bar on a terminal, compact output, `-v`/`-q`, `--json` unchanged |
| `ADR-0021-git-identity-in-sandboxes.md` | ADOPTED and implemented | Git commit identity in the sandbox: from the git-forge profile (`auth add --git-name/--git-email`, `auth set`) for repositories on the profile's host, otherwise the shared identity of the project profile, otherwise the operator's from the bound folder; smithd writes `~/.config/git/config` on every start |
| `ADR-0022-bulk-sandbox-prune.md` | ADOPTED and implemented | `smith prune`: bulk cleanup of sandboxes of a project or the whole host (`--all`); scope always explicit, dry run without `--apply`, stop then destroy per sandbox, protection of work with `--purge`, confirmation, continuing after one fails; client only, daemon unchanged |
| `ADR-0023-go-task-instead-of-make.md` | ADOPTED and implemented | `Taskfile.yml` (go-task) instead of a `Makefile`: the same tasks under the same names, override by argument (`task packages RELEASE=1`), go-task pinned in `mise.toml`; the packages of both tools are byte-identical |
| `ADR-0024-bulk-lifecycle-all.md` | ADOPTED and implemented | `--all` on `start`, `stop`, `resume`, `pause`, `unpause`, `upgrade`, `agent stop`, `agent resume` and `destroy`: always the whole host, excludes `NAME\|N`; skip rules from the daemon; confirmation only for commands that interrupt agents or delete; the same path as a single command; `destroy --all` is `prune --all --apply`; client only |
| `ADR-0025-agent-setup-sync.md` | ADOPTED and implemented; for Codex two checks of D11 remain | Agent setup synced from the host: a named setup from a manifest on the client, `sync` and `snapshot` modes, read-only revision mount, Claude through `--add-dir`, `--mcp-config` and settings keys, OAuth MCP through the Smith gateway, Codex after a spike; `smith setup` splits into `smith install` and `smith uninstall` |
| `ADR-0026-subscription-login-usage-and-rotation.md` | ADOPTED and implemented; rotation off by default since 13 November 2026; ACC05 and ACC07 not tested | Claude subscription with a full profile: login through Anthropic's flow on the client, smithd alone refreshes, the sandbox gets only the access token; usage overview per window, statistics through OTel, limit signal from hooks, auto-rotation per project |
| `ADR-0027-fast-moving-component-pins.md` | ADOPTED and implemented | Pins of components that change often: `smith attach` compares Herdr compatibility (same version or both 0.9.0+) instead of the exact version, the lock gets a tracking policy (Claude `stable`, Codex stable releases, Herdr while it is generation 1), `smith image refresh` resolves, verifies signatures, builds and runs a smoke test on the host, daily and on by default |
| `ADR-0028-herdr-machines.md` | ADOPTED and implemented; covers herdr-core sandboxes too (ADR-0038 D8) | Sandboxes as saved Herdr machines: the `smith` client reconciles `herdr machine` profiles with sandboxes (adds, enables, disables, deletes), the target is the alias `smith-<name>`, the label is the sandbox name, `smith herdr sync|on|off`, without hooks and without smithd |
| `2026-10-11-agent-setup-implementation.md` | DONE (11 October 2026); SET 21 of 21 pass | Implementation of ADR-0025 in six steps (M14a to M14f): what each step delivered, where the implementation left the plan, known limitations, and the definition of the acceptance series SET01 to SET21 |
| `ADR-0029-supervisor-kill-capability.md` | ADOPTED and implemented | The service parent of the interactive profile keeps `KILL`, so the supervisor can stop Herdr running as `dev` (stop 30 s -> about 1 s, ticket T-0002); the supervisor records a refused signal and does not wait without a limit |
| `2026-10-22-subscription-login-implementation.md` | IN PROGRESS: all five steps implemented and verified on the reference host; ACC05 and ACC07 not tested (v1 blockers, T-0006) | Implementation of ADR-0026 in five steps: what is done, what is open, the limitations that remain, and the definition of the acceptance series ACC01 to ACC13 |
| `ADR-0030-interactive-cli-and-output-formatting.md` | ADOPTED and implemented | Interactive CLI next to flags: a prompt (choice, multiple choice, input) only when a required input is missing on a terminal, own package over `x/term`, global `--non-interactive`, groups in help, value completion, `smith` without arguments; tables with a line and the terminal width, relative times, compact output after changes, `inspect` by sections; `--json` and output off a terminal unchanged |
| `ADR-0031-smith-tui.md` | PROPOSED, postponed on 26 October 2026; nothing implemented | `smith tui`: overview of the sandbox fleet and lifecycle in the terminal, in the same binary, through the same control API; directly to smithd for simple calls, handing the terminal to the CLI for attach, `up`, `fetch`, `auth add`; polling every 2 s; Bubble Tea v2 only in the client; not a replacement for Herdr or the CLI |
| `2026-10-22-code-review.md` | FIXED (state per finding in section 10); no state recorded for C10 = B12 and for 22 improvement proposals of section 6 | Review of the whole code of 22 October 2026: 3 P0 findings, 12 P1, 28 P2, 34 P3, mismatches between documentation and code, improvements by impact, what was checked and holds, and the state of every finding after the fixes; code comments, tickets and the changelog cite its finding IDs |
| `2026-10-27-codex-completion.md` | IN PROGRESS: steps 1 to 4 implemented, CDX01 to CDX09 pass; step 5 (the check on the reference host, CDX10 to CDX12) open | Completing the Codex adapter: the gaps and the steps that closed them, the spike questions S1 to S9, the operator's answers Q1 to Q4, the definition of the acceptance series CDX01 to CDX12 and how to continue |
| `ADR-0032-codex-auth-profiles-and-routes.md` | PROPOSED; D1 adopted; D2 to D6 implemented, await the operator's adoption | Auth profiles for Codex: one profile = one key with a route per protocol (`anthropic-messages` for Claude Code, `openai-responses` for Codex), `codex-subscription` and an OpenAI key as a gateway route, delivery as `$CODEX_HOME/auth.json`, probe and egress, Codex through LiteLLM |
| `2026-11-05-vm-backend-implementation.md` | DONE except VM18 (uninstall with VM sandboxes, not tested) | Implementation of ADR-0037 in seven slices: the plan decisions P1 to P5, what each slice delivered, the data model, the risks, and the definition of the acceptance range VM01 to VM20 |
| `ADR-0036-git-hooks-lefthook.md` | ADOPTED and implemented | Git hooks through lefthook, pinned in `mise.toml`: before a commit `go build`, `task lint`, `go mod tidy -diff` and the `CLAUDE.md`/`AGENTS.md` mirror; before a push `task test` and `task vuln`; installed once per clone, worktrees share the hooks, a branch without `lefthook.yml` passes; `LEFTHOOK=0` or `--no-verify` leaves CI as the gate |
| `ADR-0037-vm-backend-qemu.md` | ADOPTED and implemented; VM18 (uninstall) not tested yet | VM backend for sandboxes: QEMU/KVM, passt, virtiofs for `/workspace` and `/home/dev`, qcow2 for Docker in the guest, vsock relay, transient units in the aggregate slice; the guest is built with a build boot over the official Ubuntu cloud image without Docker on the host; fast-moving components through the tools generation; the reason is full Docker and Compose in the sandbox |
| `ADR-0038-herdr-core-terminal-provider.md` | ACCEPTED and implemented; checked on the reference host (S4) | herdr-core (`hc`) as a second terminal provider next to Herdr TUI: the adapter `internal/terminal/herdrcore`, the supervisor runs `herdr-core serve` and stops it with `server stop` before any signal, the adapter trusts only the core the supervisor started, the agent is the program of its own terminal started from the launch wrapper's argv, herdr-core as a pinned fast-moving component, seven slices |
| `ADR-0033-default-remote-on-device.md` | ADOPTED and implemented; the check on the reference host is pending | Default remote on a device: `smith remote use NAME|local`, `SMITH_REMOTE`, `current` in `remotes.yaml`; order flag > variable > file > local as for the project in ADR-0018; announcement in the header and the host name in confirmation prompts; the same behavior as a typed `--remote`; TAB completion for `--remote` |
| `ADR-0034-documented-explicit-config.md` | ADOPTED and implemented | `config.yaml` from a commented template, all values explicit except `sandbox_defaults.image`; `config.reference.yaml` rewritten on every install; `pane_history`, `remote_version_mismatch`, `sandbox_listen_port` removed (old files pass); doctor lists deviations from the defaults; codex defaults to `gpt-6.1-sol` |
| `ADR-0035-commit-signing-in-sandboxes.md` | ADOPTED; implemented (slice 1 on 30 October 2026, slices 2 and 3 on 3 December 2026); the check against a real forge account is open | Commit signing in the sandbox: an SSH signing key per git-forge profile, generated and stored by Smith, registered at the forge, staged into the sandbox next to the token and used by git for the repositories of the profile's host |
| `ADR-0039-ci-pins-and-secret-scan.md` | PROPOSED; implemented, awaits the operator's review | CI pinned and hardened: tool versions only from `mise.toml` through `jdx/mise-action`, every action by commit SHA, Dependabot for the actions and the Go modules, `task secrets` (gitleaks over the git history, allowlist in `.gitleaks.toml`), the same commands as the git hooks including `go mod tidy -diff` and the `CLAUDE.md`/`AGENTS.md` mirror, `contents: read` and no secrets |
| `ADR-0040-smith-directory-names.md` | PROPOSED; implemented, the upgrade of the reference host is not done | The earlier name leaves the host and client directories (`/etc/smith`, `/var/lib/smith`, `/var/lib/smith-setup`, `/run/smith`, `/var/log/smith`, `~/.config/smith`, `~/.local/state/smith`, `~/.cache/smith`), the fence markers, the host identifier and the documents (`docs/HANDOVER.md`, `docs/IMPLEMENTATION_PLAN.md`); one constant for the name where a path is built from parts; no migration and no code that knows the earlier name, the upgrade is an uninstall with the old build and an install with the new one |
| `ADR-0041-desktop-application.md` | PROPOSED and implemented for Linux on the operator's word, awaiting the operator's review (26 November 2026): the client core, the application with eight screens and the `smith-desktop` package are built; questions 3 and 5 to 8 are open and were built on their recommendations; no run on macOS or Windows | A desktop application for configuration and the fleet view: the candidates compared (Wails v3, Tauri 2, Electron, Flutter, Fyne, Gio, Qt, a local web UI) with versions and measurements of 26 November 2026; proposed are Wails v3 with a web frontend, the client flows extracted from `cmd/smith` into `internal/client`, a separate binary `smith-desktop` in its own module, no listening port, Linux first, then macOS and Windows as clients of a remote; eight questions for the operator, three answered |
| `2026-11-26-desktop-application-implementation.md` | APPROVED (26 November 2026); every slice is done as far as a Linux machine goes, each reviewed by a subagent; D6 and D7 need a Mac and a Windows machine for their runs | Implementation plan for ADR-0041: the state of `cmd/smith` by area, plan decisions P1 to P11 (spike first, the client core as the non-interactive form of each flow, one reporter interface, vertical slices, polling on the Go side, own screen types, separate checks for the desktop module, pins, the frontend stack with routes defined in code, the core's own view types, a shared test harness with a daemon in the process), the layout, the slices S, C0 to C8 and D1 to D7 with their done criteria, the frontend interface, the tests and the acceptance range DSK01 to DSK18 |
| `ADR-0042-release-pipeline.md` | PROPOSED; slices 1 and 2 (the tarball, `task release`, the release workflow) implemented, slice 3 pins the helpers and describes the release install; the first release is the tag `v0.2.0-rc.1` | Release pipeline, minimal form: a tag on `main` publishes `smith-VERSION-linux-amd64.tar.gz` and `SHA256SUMS`; the tarball is a build tree without the sources, installed with `bin/smith install` without Go; the helper pins enter the lock in the release pull request and are verified at the tag; packages, signing and attestation stay with ADR-0017 |
| `ADR-0043-upgrades-between-0x-versions.md` | ADOPTED; a rule for the releases from 0.2.0 on, nothing to implement | Upgrades between 0.x versions: the supported upgrade is from the release before (`smith install` over it, then `smith upgrade --all`); it keeps the registry, the secrets, the sandboxes and `config.yaml`; a break is allowed before 1.0 and is announced under "Upgrade notes" in the changelog with the steps and what is lost; `smithd` runs the images of the release before; the upgrade is checked before each release; no downgrade |
