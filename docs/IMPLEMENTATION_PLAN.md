# Smith
## Implementation plan for the coding agent

Version 2.1 | 5 September 2026 | CLI `smith` | Host daemon `smithd`

> Note of 23 November 2026: this is the starting plan of 5 September 2026 and has not been updated since. It stays because the phase names P0 to P5 and their gates are defined here; the state of the work is in `docs/plans-and-decisions/IMPLEMENTATION_MILESTONES.md`, which also holds the index of the checkpoints of the progress file this plan asks for (the file itself is removed).

Authoritative specification: `HANDOVER.md`. This document is the implementation order and an overview of the release gates; it does not change the detailed security, SSH or lifecycle contract from the handover. The detailed breakdown into milestones with tests and checkpoints is in `plans-and-decisions/IMPLEMENTATION_MILESTONES.md`.

## 1. What we deliver

A persistent coding environment on the user's Linux workstation, with a rootless Docker backend, Herdr terminals, access over SSH and VS Code Remote SSH. The same workspace, home, agent conversation and SSH identity survive when the container is replaced. The laptop is a client, and the work runs on the workstation.

The project name is Smith. Only `smith` carries the Matrix reference; the commands stay `create/start/attach/ssh/code/stop/resume`. Do not introduce symbolic names for ordinary operations.

## 2. Locked project decisions

| Area | Decision |
| --- | --- |
| Backend | Dedicated `smith-runtime` user + a separate rootless Docker; the existing Docker stays untouched |
| Control plane | `smithd` outside the sandbox, as a system service with `User=smith-runtime` outside the aggregate slice (ADR-0003); the agent has no Docker or Smith socket |
| Persistent data | Independent clone, `/workspace`, `/home/dev`, provider state and session SSH identity |
| Terminal UI | Herdr server inside the session; no terminal multiplexer of our own |
| Remote | Private network/VPN, forwarding-only gateway, session endpoint on the host loopback; host sshd limited to Smith accounts when setup enables it; ingress through an exec relay per session (ADR-0001) |
| Editor | VS Code Remote SSH into the same session; not a host-shell or host Dev Containers workflow |
| Image | `smith-runtime:ubuntu-26.04-v1`; exact digest and versions locked before release |
| Egress | Host nftables rule by the `smith-runtime` UID and a proxy under a separate UID (ADR-0002); the proxy is our own CONNECT-only `smith-egress` (ADR-0006) |
| Adapters | Fake in P1; Claude Code and Codex together in P3 (ADR-0005) |
| Distribution | Distro-agnostic; `smith setup` guided procedure; official sources only, no AUR (ADR-0004) |
| Lifecycle | Smith is the only owner of the managed cold resume; Herdr keeps live terminals |
| Resources | CPU burst without a default hard quota; verified aggregate memory/PID limits |
| Later | One VM backend, and only then memory resize and machine snapshots |

## 3. Phases and exit criteria

### P0 - Risks and compatibility before the big implementation

**Work:** review the repo and the host without changes. Build an environment report, a doctor skeleton and small evidence tests for six risks: cgroup enforcement; sshd privilege separation and the dev UID; exec relay ingress (ADR-0001) with throughput and latency measurement; the UID-based egress rule (ADR-0002); Herdr headless start/single-resume; VS Code through the gateway. Validate dynamic per-key gateway grants and the known_hosts bootstrap.

**Artifacts:** `docs/observations/environment.md`, `docs/observations/compatibility.md`, `images/versions.lock.yaml`, short ADRs in `docs/plans-and-decisions/` and a bootstrap plan/diff. The exact Herdr/provider/Ubuntu digest is checked, not made up.

**Gate:** it is known what actually works on the chosen versions; the rootless daemon identity and resource enforcement are verified; no fallback to privileged, host networking or a disabled SSH check.

**First task:** a test that refuses a rootful/ambient Docker endpoint before any resource is created.

### P1 - Session core with a fake agent

**Work:** CLI/daemon, `smith setup` skeleton (plan/diff, setup-state, drift check), SQLite with migrations and an operation journal, per-session locks, named volumes, a seed/ownership helper, the rootless backend and the session supervisor. Implement create/start/list/inspect/stop/destroy/resume. The fake agent keeps a deterministic native ID and a counter/transcript without an API key.

**Gate:** stop -> remove runtime -> recreate -> resume keeps the same fake conversation and workspace. Two sessions do not share writable data. A manager restart does not kill the existing runtime. Untrusted commands do not run on the host.

**Demo:** prove A01-A08, A12-A18 in the relevant fake-adapter scope. That is a technical slice, not a finished MVP.

### P2 - SSH, keys and VS Code

**Work:** a setup step for remote access (a question whether it is wanted, enabling host sshd limited to Smith accounts, gateway/operator/access accounts), the default interactive image, the `dev` user, session sshd :2222, per-session host identity, a read-only auth directory, port lease, the `smith-ingress` relay with the `smith-connect` helper and the limited gateway. Add public-key add/list/revoke, SSH config/known_hosts export, `smith ssh`, `smith code`, `smith forward` and `start --no-agent`. Establish the restricted/no-egress policy with tested inbound SSH: an nftables rule by UID (ADR-0002) and the `smith-egress` proxy with an allowlist (ADR-0006).

**Gate:** the laptop connects only to an approved session; the gateway refuses shell, exec, SFTP and an unapproved port; the Smith sshd drop-in does not open the operator's login. VS Code changes the same workspace as dev. No user private key is copied. New authentications see atomically updated grants. A wrong host key is refused. A session-level `--disconnect` through the relay breaks that session's live connections (A39).

**Demo:** two sessions, two device public keys, approved and forbidden access, a VS Code edit and client-local port forwarding. Cover A19-A28, A32-A34, A39-A44 per the handover.

### P3 - Herdr, a real agent and remote lifecycle: MVP

**Work:** Herdr terminal adapter, server/pane readiness, attach/detach and version preflight. Turn off managed Herdr native auto-restore while Smith starts the exact conversation ID. Integrate the Claude Code and Codex adapters and scoped auth. Add agent-only stop/resume, pause/unpause where supported, forced-command remote control, remote sync and detailed errors.

**Gate:** the same work can be started on the desktop, continued on the laptop, reviewed in VS Code and continued in the same native conversation after a cold recreate. An authorized remote CLI can start a stopped session; a session key does not give admin access.

**Demo:** the complete workflow from the next chapter, A29-A31 and A35-A38, with the other relevant A01-A44 tests. A Herdr version mismatch does not restart active work. `start --no-agent` really does not start the agent.

### P4 - Stabilization for daily work

**Work:** backup/import/export, image/provider upgrades, fault injection, revoked-device runbook, stats, bounded logs, cache cleanup and a benchmark report. A separate Smith dashboard only after the CLI and Herdr workflow are stable.

**Gate:** recovery, update and uninstall have verified procedures; destructive commands do not delete persistent state without an explicit purge. The release documentation lists the tested versions and remaining limitations, without a false 'enforced' status.

### P5 - One VM backend

**Work:** an ADR picks Firecracker or a minimal QEMU/KVM. The same session/SSH/Herdr contract, per-VM disk/network and guest Docker; then VM snapshot and dynamic memory as separate capabilities.

**Gate:** a VM request does not fall back to Docker, a snapshot keeps a consistent memory/device/disk set, and the aggregate limits cover the VM processes too. The Docker-to-VM move is an explicit cold procedure, not a promised live migration.

> Addendum (30 October 2026): ADR-0037 picks QEMU/KVM with passt and virtiofs, a guest without Docker on the host; the reason is full Docker and Compose in the sandbox. Snapshot and dynamic memory stay separate, later capabilities; the gate stays as written.

## 4. Reference end-to-end demo

```sh
# On the workstation:
smith setup
smith doctor
smith create demo --repo <approved-repository-url> --agent claude
# or: --agent codex
smith access key add macbook ~/.ssh/id_ed25519_smith.pub --session demo
smith start demo
smith attach demo
# Detach: the agent and Herdr stay active.

# On the laptop after bootstrap and host identity verification:
smith remote sync home
smith --remote home list
herdr --remote smith-demo
smith --remote home agent stop demo
smith --remote home code demo
# Edit and test the code in /workspace by hand.
smith --remote home agent resume demo

# Cold persistence evidence:
smith --remote home stop demo
smith --remote home destroy demo
smith --remote home resume demo
```

Expected: the same workspace, the same native conversation ID and the same SSH host identity, but a new runtime/Run ID. The last command goes through the control channel because the session sshd was not running. No agent call on the host, no Docker socket in the sandbox, and no explaining the project again because a local transcript was lost.

`herdr --remote` is used only after the version check; without a compatible local Herdr the fallback is `ssh -tt smith-demo /usr/local/bin/herdr`.

## 5. Main risks and required decisions

**sshd versus a strict non-root profile:** the interactive runtime has a small service capability exception that must be proven. The agent, Herdr, VS Code and all login/exec paths must stay dev without capabilities. The headless profile stays non-root with cap-drop ALL.

**Two restore owners:** Smith native resume and Herdr auto-restore must not start two copies of the same agent. Check headless start without a first manual attach, and invalid native state without a silent new conversation.

**Gateway grants and active connections:** MaxSessions 0 and exact per-key permitopen destinations, not just PermitTTY no. Revoking new authentications does not immediately shut down old SSH/VS Code/Herdr connections.

**Egress and remote SSH:** no-egress does not mean network-none when SSH has to work. Test ingress and outbound bans together; a human's VPN access does not give the agent LAN access.

**Resume and image changes:** the same data path is not enough. Pin the image/provider versions, the native conversation ID and the SSH identity, with a backup before home state migrations.

## 6. Definition of Done and working rules

The detailed A01-A44 matrix is in chapter 28 of the handover. Every result states the version, the profile and `pass/fail/skipped/unsupported`. A fake test is not vendor resume evidence; a config flag is not security enforcement evidence.

The source delivery covers code, tests, image recipes and the lock, the bootstrap diff, systemd/sshd templates, the config schema, quickstart, threat model, recovery/update/uninstall and benchmark commands. Host admin changes need approval; ordinary session operations do not need sudo.

After every slice update the short progress file `docs/plans-and-decisions/PROGRESS.md`: what was done, evidence/test output, open risks and the next concrete step. The priorities are preserving data and trust boundaries, a reliable lifecycle, remote access and native resume, resource enforcement, UX, then VM/snapshot.

**Start right away:** the P0 environment/endpoint check and the P1 fake-agent persistence test. Do not wait for decisions on a logo, a separate TUI or a future VM runtime.
