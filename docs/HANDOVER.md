# Smith
## Detailed handover for the coding agent

Version 2.1 | 5 September 2026 | CLI: `smith` | Daemon: `smithd`

> Note of 23 October 2026: this document is the starting specification and has not been updated after version 2.1. Where it diverges from the code, the code and the ADRs in `docs/plans-and-decisions/` take precedence; `docs/ARCHITECTURE.md` is the current overview. The document stays because ADRs, code comments and the acceptance matrix cite its chapters by number. Example: since ADR-0025 D9 the `smith setup` from this text is split into `smith install` and `smith uninstall`.

The 2.1 changes follow the architecture review of 5 September 2026 (a working record that is not in this repository) and ADR-0001 to ADR-0005 in `docs/plans-and-decisions/`.

**Persistent agent environments. Local resources. Remote access.**

**Core decision:** rootless Docker as the first backend; Herdr, SSH and VS Code as the core interactive workflow; persistent workspace/home/conversation/SSH identity; a VM backend as a later isolation level.

**First usable result:** start work on the workstation, continue it from the laptop in the same environment, review and edit the code by hand, and after a recreate continue the same conversation without losing working files or changing the SSH identity.

MANDATORY marks a release condition. The example commands, schemas and configuration define what the tool must do; they are not evidence that the implementation is already done. The companion `IMPLEMENTATION_PLAN.md` gives a shorter order of work, while this document resolves the technical details.

### Document map

1. Product, name and goal
2. Locked decisions, MVP and what we do not build
3. Corrections and security invariants
4. Threat model and trust profiles
5. Architecture and host accounts
6. Bootstrap and doctor
7. Session model, identities and ownership
8. Lifecycle and three ways to continue work
9. Workspace, persistent home, cache and Git
10. Default Docker image: the exact contract
11. Session services, SSH privileges and hardening
12. Herdr: interactive layer, not a host orchestrator
13. Agent adapters and conversation preservation
14. Remote topology and the restricted SSH gateway
15. SSH keys, identities and revocation
16. OpenSSH configurations and the generated client config
17. VS Code, port forwarding and manual editing
18. Remote Smith CLI and access synchronization
19. Network, egress and service presets
20. Secrets, logs, export and backup
21. Resources, burst and workstation protection
22. Benchmark and measurable results
23. CLI, configuration and everyday UX
24. Implementation structure and interfaces
25. Upgrade, recovery and operational runbook
26. Future VM/microVM backend
27. Implementation plan and delivery order
28. Acceptance test matrix and negative scenarios
29. Definition of Done
30. Initial brief for the coding agent
31. Primary sources and status of project decisions

## 1. Product, name and goal

**Smith** is a local and remote development runtime for persistent coding-agent sessions. The project is called Smith, the CLI/binary `smith`, the host daemon `smithd`, and the default image family `smith-runtime`. The Matrix reference stays only in the name. Use clear commands: `create`, `start`, `attach`, `ssh`, `code`, `stop`, `resume`, `destroy`.

The reference host is an Arch Linux workstation with a Ryzen 9 7950X and 64 GB of RAM. The existing Docker keeps running for other needs and is not changed. The computer mostly stays on; the user wants to continue the same work from the desktop, the laptop or another device. Access is over a private network/the existing VPN; there is no public SSH, no open Docker API and no new mandatory SaaS service.

**The core abstraction is a persistent session, not a container.** A session has a workspace, home, agent conversation state, Herdr state, SSH identity and policy. The container is a replaceable execution environment; later it can be a VM. Replacing the runtime does not mean a new conversation, a new working directory or a new SSH identity.

**Reference user scenario:** start the agent on the workstation; detach the terminal; from the laptop attach to the same active terminal; open the same `/workspace` through VS Code Remote SSH; stop only the agent in a controlled way and edit the code by hand; continue the same conversation. After a stop and removal of the container, recreate the runtime with the same data and confirm native conversation resume.

This version of the specification replaces `AGENT_RUNTIME_HANDOVER.md` v1.0 and the earlier illustrative commands from the conversation. The `smith` commands and YAML fields below are the contract of a tool that is yet to be implemented. Write the product's CLI messages and help in English; the technical handover was first written in Serbian and was translated into English on 13 November 2026 (Rule 3 in `CLAUDE.md`).

## 2. Locked decisions, MVP and what we do not build

| Area | Decision |
| --- | --- |
| Host backend | A separate rootless Docker under the user `smith-runtime`; no migration to Podman |
| Security boundary | Hardened shared-kernel container for approved workloads; VM later for stronger isolation |
| Persistence | Independent workspace clone, persistent `/home/dev`, agent native state and a stable SSH identity |
| Interaction | Herdr server inside the sandbox; SSH and VS Code Remote SSH are MVP features |
| Remote access | VPN/private network, restricted jump account, session port only on the host loopback |
| Management | `smithd` outside the sandbox; no agent process gets the Docker or Smith control socket |
| Resources | CPU burst without a default hard quota; verified aggregate RAM/PID envelope |
| Default image | `smith-runtime:ubuntu-26.04-v1`, resolved to an immutable digest |
| Implementation | Go is the recommended starting choice; CLI before a separate Smith TUI |
| Restore ownership | Smith owns cold start/resume of the primary agent; Herdr preserves active terminals |
| Control plane | `smithd` as a system service with `User=smith-runtime`, outside the aggregate workload slice (ADR-0003) |
| Egress / ingress | Egress through a host nftables rule per `smith-runtime` UID and a proxy under a separate UID (ADR-0002, ADR-0006); ingress through an exec relay per session (ADR-0001) |
| Agent adapters | Fake adapter in P1; Claude Code and Codex adapters together in P3 through the same AgentAdapter contract (ADR-0005) |
| Distribution | Distro-agnostic package and a guided `smith setup` procedure; dependencies only from official sources, no AUR or unverified installers (ADR-0004) |

The MVP must be usable from the laptop, not only as a local launcher. It covers key provisioning, host key verification, SSH configuration generation, safe access for VS Code and a remote control channel that starts a stopped session. Without the last one the user could connect only to containers that are already running.

Do not build your own terminal multiplexer, LLM planner, web IDE, identity provider, Kubernetes platform, plugin marketplace or distributed scheduler. SQLite and a small service are enough for the local registry. Do not introduce a cloud/VPN provider as a requirement; use the existing network and an explicitly configured host name.

The MVP does not give arbitrary Docker/Compose/Testcontainers access from the sandbox. Databases run through host-controlled service presets. A Docker CLI without a safe daemon does not solve that need. Docker inside a separate VM belongs to a later phase. Addendum (30 October 2026): that phase is ADR-0037, a QEMU/KVM backend with a real dockerd in the guest, profile `vm-isolated`.

One operator with several of their own devices is the first supported model. Giving another person access under the same `dev` UID means trusting them with the whole session, including its secrets. A true read-only reviewer and multiple untrusted users are not MVP promises.

## 3. Corrections and security invariants

**The Docker socket is not a session-scoped API.** A client of the rootless daemon can request new containers and mounts that are available to the daemon's host user. No escape exploit is needed for that. Rootless still reduces privileges, but the socket does not go into the sandbox, not even as a read-only mount. [S1, S2]

**A separate Unix user is not a replacement for the container boundary.** All standard containers share the host kernel. A VM changes the attack surface, but shared files, secrets and the network can still break isolation. An unknown repo and dependency install scripts require an explicit decision about the trust profile.

**Do not promise a universal `cap-drop=ALL` for a container that at the same time runs a standard privileged OpenSSH server.** `sshd` must perform privilege separation, UID/GID changes and PTY operations. For the interactive image, verify a minimal set of privileges only for the service processes, with evidence that the agent, Herdr and every SSH shell run as `dev` without effective/permitted/inheritable/ambient capabilities. The strict headless profile stays fully non-root. [S21]

**`PermitTTY no` does not forbid host commands.** Forbid shell, exec and subsystem channels for the jump account, not only the terminal. `MaxSessions 0` is the OpenSSH mechanism for a forwarding-only account. `PermitOpen` has no syntax for a numeric port range: list exact destinations or generate per-key `permitopen` entries. [S21]

**Detach is not stop, and pause is not edit mode.** Detach leaves processes active. Pause freezes the runtime and does not release its allocated memory the way stop does; it also freezes `sshd`. For manual work stop only the agent, not the whole environment. [S26]

**One cold-resume owner.** Do not let the Smith adapter and Herdr's automatic restore start the same native conversation at the same time. Herdr layout/screen restore is not a process checkpoint; application resume does not preserve the remote LLM KV cache. [S24]

**Managed SSH access is not a full net against a backdoor in an approved shell.** Read-only authorized keys prevent a `dev` process from changing the official auth path, but a process that has a shell and an allowed outbound channel can try another tunnel. Egress, access revocation and the VM choice are separate controls.

**Do not take the plan as evidence.** A declared Docker flag, managed file and capability list must have a negative integration test. Do not use `--privileged`, `seccomp=unconfined`, host network or a permanent `StrictHostKeyChecking no` as a test fix.

## 4. Threat model and trust profiles

The protected resources are the user's host home and desktop session, the existing Docker environment, SSH/cloud secrets, other projects, NAS/LAN/VPN services, the registry and the management API. The agent, dependency scripts, repo configuration, remote extensions and terminal output are not authoritative input for host policy.

The trusted part is the host administrator, the operator's `smith` client, `smithd`, bootstrap, narrowly scoped host access helpers, the runtime and the network that enforces the policy. A compromised `smithd` or its host account compromises all its sessions. This tool does not promise extra isolation from the administrator of its own host.

| Profile | Use | Boundary |
| --- | --- | --- |
| `container-interactive` | Everyday coding, Herdr, SSH, VS Code | Rootless container; small privileged session service; non-root workload |
| `container-headless` | Batch/fake agent without SSH | Non-root runtime, all capabilities removed |
| `vm-isolated` | Projects that build and orchestrate containers (Docker build, Compose, Testcontainers) and unknown code | Separate kernel, full dockerd in the guest; QEMU/KVM backend per ADR-0037 (design adopted 30 October 2026); alias `vm` |

Network policy is a separate dimension: `no-egress` or `restricted-egress`. `no-egress` can still have controlled inbound SSH and replies over an already open SSH connection; do not call it a physically air-gapped environment.

Do not downgrade a VM request to Docker when the VM is not implemented. Do not choose trust from the repo name. User access to a session and operator/admin access to Smith are separate scopes. A standard SSH login into a session gives access to its whole `dev` environment, not only one Herdr pane.

All processes under the same session `dev` UID share trust. This is not a safe split between the agent and a person inside one session. For independent agents or untrusted collaborators use separate sessions.

## 5. Architecture and host accounts

```mermaid
flowchart LR
    subgraph Device["Laptop / other device"]
        CLI["smith CLI, remote control"]
        CL["ssh, Herdr, VS Code"]
    end
    subgraph Host["Linux workstation"]
        HS["host sshd<br/>access only for Smith accounts"]
        GW["smith-gateway<br/>forwarding only, MaxSessions 0"]
        OP["smith-operator<br/>forced-command relay"]
        EP["smith-ingress relay<br/>127.0.0.1:port, exec relay per ADR-0001"]
        SD["smithd<br/>system service, User=smith-runtime"]
        RD["rootless dockerd<br/>user service under user-uid.slice"]
        subgraph C["rootless session container"]
            SSHD["sshd 127.0.0.1:2222, dev shell and VS Code"]
            HR["Herdr server, agent, shell, tests"]
            FS["/workspace and /home/dev"]
        end
        REG["registry, access manifest, SSH host identities<br/>host-only state"]
        OD["existing host Docker<br/>untouched"]
    end
    CLI -->|"SSH, literal smith-rpc"| HS
    HS --> OP -->|"/run/smith/control.sock"| SD
    CL -->|"ProxyJump, publickey"| HS
    HS --> GW -->|"permitopen to an exact port"| EP -->|"docker exec -u dev smith-connect"| SSHD
    SD -->|"private rootless Docker API"| RD --> C
    SD --> REG
```

`smith-runtime` owns the rootless Docker, `smithd`, the sessions and their registry. It has no sudo, no host docker group and no remote login. A regular operator uses a local Unix socket with an approved UID. Bootstrap prepares the cross-user directory and permissions; do not assume that `/run/user/<uid>` is automatically accessible to another user.

`smithd` runs as a system service with `User=smith-runtime`, so in `system.slice`, while the rootless `dockerd` stays a user service under `user-<uid>.slice`, to which the aggregate resource limits apply. The same UID gives `smithd` access to the rootless Docker socket in `/run/user/<uid>/`, and the control plane is not under the workload's `memory.max`. Lingering for `smith-runtime` is still needed because of `dockerd`. See ADR-0003.

`smith-gateway` is a host SSH account only for forwarding to approved session endpoints. It has no shell/exec/SFTP, Docker socket, access to the runtime home or the Smith control socket.

`smith-operator` is an optionally provisioned account for the owner's remote CLI. It has only a forced-command transport to the Smith API, without an arbitrary host shell. It is still an administrative account for Smith and can manage the sessions approved for it; a session access key does not give access to it.

`smith-access` is a helper unprivileged identity for the OpenSSH `AuthorizedKeysCommand`, if the recommended dynamic key/PermitOpen mechanism is used. It reads only the published access manifest, not the registry, Docker storage or private keys.

**The control plane and the data plane are separate.** SSH/Herdr/VS Code traffic goes directly into the session through the gateway; `smithd` does not have to render or carry all terminal output. Remote `start`, `stop`, `resume`, listing and config sync go through a separately authenticated control channel.

Only one `smithd` writes the SQLite registry. Operations have an ID, a deadline and idempotency; a dropped laptop connection does not interrupt a session start that was already accepted. With `SO_PEERCRED` use server-side authorization, not the UID the client sends in the JSON.

## 6. Bootstrap and doctor

Bootstrap must first show the plan of changes. Creating host users, subordinate UID/GID ranges, systemd drop-in files or network rules requires explicit approval from the administrator. A regular `smith create` never asks for unrestricted sudo.

`smith setup` is the first command on a new host and the only path through which Smith changes the host. It works as a guided procedure: it checks the requirements, asks the operator what they want, shows the plan/diff and only after explicit approval applies the approved steps. The questions it asks: whether remote access is wanted at all or only local work on the workstation; which network interface or address represents the private network for the gateway; whether Herdr is used; which agent adapters are expected in the image. Without remote access setup does not touch the host sshd and does not create the `smith-gateway`, `smith-operator` or `smith-access` accounts. Setup is idempotent and can be run again to add remote access later.

If setup turns on the host sshd because it was not active, and the operator has no sshd configuration of their own, the generated drop-in must restrict access to the Smith accounts only: `AllowUsers smith-gateway smith-operator`, `PasswordAuthentication no`, and `ListenAddress` or an nftables restriction to the selected private interface. If the host sshd is already running with its own configuration, setup adds only `Match` blocks for the Smith accounts, shows the effective `sshd -T` diff and does not widen the existing access. The operator's regular login is never opened as a side effect of Smith setup.

The private network is not assumed, because the tool is not tied to one host. Setup lists the network interfaces with their addresses and classifies them by heuristics: VPN candidates by name and range (`wg*`, `tailscale*` with 100.64.0.0/10, `tun*`, `zt*`, `wt*`, `nebula*`), LAN interfaces with private ranges, and interfaces with public addresses. If there is exactly one VPN candidate, it proposes it as the default; otherwise it asks for a choice or for manual entry of an address or interface. A public interface is never proposed. The host sshd restriction is enforced with an nftables rule by `iifname`, not only `ListenAddress`, so that an address change neither breaks nor opens access. The operator confirms the gateway name or address the laptop uses; it is recorded in the setup-state and used in `smith remote add`. `doctor` checks that the interface still exists and that its address is in the recorded range.

If on the Herdr question the operator asks for an install on the host, setup downloads the official `install.sh` into a temporary file, shows the path, size and SHA-256, offers to show the content and asks for explicit approval before running it. The script runs from the file, as the operator, not as root, with a `HERDR_INSTALL_DIR` that setup chooses; never through `curl | sh`. The script itself verifies the SHA-256 of the binary from the `latest.json` manifest and installs only `latest`. After the install setup compares the version with the pin from `images/versions.lock.yaml`; on a mismatch it warns and offers to download the exact release asset with a SHA-256 check from the lock file, because `herdr --remote` requires a matching version on the server. The image build does not use `install.sh` but downloads the pinned asset directly. [S32]

Setup records the resolved values in a root-owned `setup-state` file: the UID/GID of every Smith account, subuid/subgid ranges, the host UUID, the selected interface, versions and checksums of the installed components. `smithd` on every start and `doctor` on every call resolve the same values again and compare them with the recorded ones. A change of the `smith-runtime` account UID, a change of the subuid range or a missing account is a `FAIL` that stops the start of the profile that depends on it, because the per-UID nftables rules, volume ownership and `SO_PEERCRED` authorization would then target the wrong identity. See ADR-0002 and ADR-0004.

The new user `smith-runtime` gets no sudo, no membership in the host `docker` group, no private keys of the operator and no access to the operator's home directory. Its home is private. The UID and subuid/subgid ranges are discovered or assigned without conflict; do not assume UID 1001 or a fixed range of 100000.

The rootless daemon uses a separate endpoint and storage. The existing rootful daemon stays untouched. The rootless user service and lingering follow the upstream Docker model; do not turn it into a system-wide Docker service with just a `User=` directive. [S1, S3]

`doctor` should check:

- the identity of the operator and the runtime user, the explicit endpoint, rootless status, daemon identity and data root;
- kernel, architecture, cgroup v2, systemd driver, delegated CPU/memory/PID controllers and the effective limits of a test process;
- storage driver/filesystem, free space, availability of the mandatory images and the network driver;
- network isolation, access to the LAN/host endpoints, mount policy, active security options and adapter compatibility;
- setup-state drift: UID/GID of the Smith accounts, subuid/subgid ranges, host UUID and component versions compared with the recorded state;
- host sshd: whether it is active, the effective `AllowUsers`/`Match` for the Smith accounts, and that the Smith drop-in did not open the operator's login;
- Herdr: present and pinned on the host for the `smith attach` native mode and compatible with the version in the image; a missing one is `WARN` with the `ssh -tt` fallback, not `FAIL`;
- agent adapters: the image has pinned Claude Code and Codex binaries, and the auth paths of every adapter are documented and excluded from the portable export.

The result has `PASS`, `WARN`, `FAIL`, an explanation and a command/step for the fix. `--json` gives the same information in machine form. Missing mandatory limits or an unverified strict network policy must stop the start of the corresponding profile.

Do not automatically download AUR packages or run unverified `curl | sh` installers. For Arch generate a verifiable runbook based on the packages available at the time. Show the needed changes; do not change global rootless/network settings just to make a demo work.

### 6.1 Additional SSH/remote checks

`smith --remote home doctor` must check VPN/DNS reachability, a verified host fingerprint, a forwarding-only gateway, rejection of a disallowed port, an endpoint bound only to loopback, and authentication to the session. On the host validate `sshd -t` and the effective `sshd -T -C ...` for every Smith account before a reload. Keep an open admin connection and a rollback configuration.

Check that the session `sshd` runs under the selected capability profile, and that the SSH shell, a noninteractive command, SFTP, Herdr and VS Code run as UID/GID `dev`. Readiness means a real SSH handshake and availability of the session service, not just an open port.

Test the Docker/RootlessKit version and localhost publishing on the real host. Docker documents a historical localhost publishing problem in versions before 28.0.0; a version number alone is not a replacement for testing your own rootless stack. [S27]

Bootstrap first generates a diff and a runbook. Do not remove existing host SSH keys, do not change the user's global SSH configuration and do not shut down the existing Docker. Normal session operations must not ask for sudo or later change global firewall rules without an approved integration.

### 6.2 Distribution and dependency provenance

Smith is not an Arch-specific tool. Delivery is distro-agnostic: static Go binaries `smith`, `smithd` and the helpers, plus `packaging/` with systemd/sshd templates, a setup runbook and recipes for native packages we maintain ourselves (PKGBUILD, deb, rpm). The reference host is Arch, but `setup` recognizes the package manager and for every supported distro generates a plan from the same dependency specification.

Provenance rule: a component is installed only from the official distro repository or an official upstream source with a checksum check. AUR, unverified `curl | sh` and third-party mirrors are not an acceptable source for setup or for the image build. If no official source exists for some distro, we package and redistribute the component ourselves, with the upstream source, version, license and checksum recorded in `images/versions.lock.yaml`.

Concretely for the MVP:

- Docker engine, `rootlesskit`, `slirp4netns`/`passt`, `uidmap`, `fuse-overlayfs`, OpenSSH and nftables come from the official distro repository; on deb/rpm distros Docker's official repository also offers the `docker-ce-rootless-extras` package.
- The rootless helper scripts `dockerd-rootless.sh` and `dockerd-rootless-setuptool.sh` on distros without an official package (Arch) are taken from the official Docker static tarball `docker-rootless-extras-<version>.tgz` from `download.docker.com`, which also contains `rootlesskit`. Docker does not publish a checksum for static artifacts, so the SHA-256 is recorded when the version is pinned and verified on every later download. The alternative is vendoring those two scripts (Apache-2.0) into `packaging/vendor/` with the same provenance record. [S33]
- For the image Herdr is downloaded as a GitHub release asset of the exact version and verified against the SHA-256 recorded in the lock file. The official `install.sh` installs only `latest` into `~/.local/bin`, with the SHA-256 from the `latest.json` manifest, so it fits the host client but not a pinned image. For the host client setup offers the official installer or `mise use herdr@<version>` and checks that the version matches the image; if the operator already has Herdr, setup only checks the version. The pinned version for the image is 0.8.2, protocol 20, recorded in `images/versions.lock.yaml` with the SHA-256 from the official manifest. [S32]
- Agent CLI binaries (Claude Code, Codex) enter the image from the official vendor distributions with a pinned version and checksum; they are never copied from the host.

## 7. Session model, identities and ownership

| Entity | Mandatory data |
| --- | --- |
| Session | UUID, mutable name, project, backend, profile, workspace/home refs, image digest |
| Run | Runtime ID, start/stop time, effective policy, versions, exit/OOM/unclean status |
| Agent binding | Adapter, version, native session ID, launch config, desired agent state |
| Terminal binding | Herdr server/session ref, workspace/pane ref, primary agent ref |
| Access binding | SSH host identity, public fingerprint, endpoint lease, grant generation |
| Device key | ID, device name, public key/fingerprint, scope, revocation status |
| Operation | ID, request, auth principal, progress, result, retry/recovery metadata |

The internal session UUID is not the Herdr session ID, the provider conversation ID, the container ID or the project name. Recreating changes the Run and the runtime ID; it does not change the Session, the workspace or the SSH identity. A name change must not break `known_hosts`.

The registry is a host-only SQLite database with migrations, transactions and an operation journal. Agent-controlled JSON in the workspace is not an authority. The persistent manifest holds references, not private key values or tokens.

A per-session lock serializes create/start/stop/resume/upgrade/purge. There is at most one primary agent known to Smith over the same native conversation ID. Additional agents in Herdr are not automatically independent security boundaries; for parallel writers recommend a separate session/clone.

`runtime_state`, `agent_state`, `access_state` and attachment metadata are tracked separately. Example: runtime `RUNNING`, agent `STOPPED`, access `READY` is a normal editor-only environment. `DETACHED` is not a persistent runtime state: several clients can be connected at the same time.

The number of active connections is an observed metric, not an ownership condition. The UI can show Herdr `working/blocked/unknown`, but that does not decide security policy, deletion or snapshot reliability.

## 8. Lifecycle and three ways to continue work

| Command / action | Contract |
| --- | --- |
| `smith create NAME` | Creates the identity, data and policy; does not start the agent without `--start` |
| `smith start NAME` | Starts the environment and the configured primary agent; uses native resume if a conversation exists |
| `smith start NAME --no-agent` | Only SSH, Herdr and an editor-ready environment |
| `smith attach NAME` | Connects to the active Herdr; no new conversation or implicit upgrade |
| Herdr detach / dropped connection | The client leaves; the environment and the agent keep working |
| `smith ssh NAME` / `smith code NAME` | Access to the active environment, without an automatic agent start |
| `smith agent stop NAME` | Stops only the primary agent in a controlled way; SSH, Herdr and other processes stay |
| `smith agent resume NAME` | Continues the same native conversation in the active environment |
| `smith pause NAME` / `unpause` | Freezes/unfreezes the whole session and its workload services; does not release RAM |
| `smith stop NAME` | Stops the runtime and session services; data and identities stay |
| `smith resume NAME` | Running: attach; paused: unpause + attach; stopped: start/native resume + attach |
| `smith destroy NAME` | Removes runtime resources, not persistent data or the host identity |
| `smith destroy NAME --purge` | Explicitly deletes data, grants and the SSH identity with confirmation |

Runtime states: `NEW`, `PROVISIONING`, `STOPPED`, `STARTING`, `RUNNING`, `PAUSING`, `PAUSED`, `STOPPING`, `FAILED`, `ARCHIVED`, `DELETED`. `SUSPENDED` is reserved for a real VM memory/disk snapshot. Do not mix desired and observed state.

**Live continuation:** the container and the Herdr server stay active; a new client enters the same terminal processes. **Cold continuation:** the processes are stopped, but the native conversation, workspace and home stay; the adapter continues them in a new Run. **Machine snapshot:** the later VM backend preserves a compatible memory/device/disk set. There is no promise that an HTTPS connection or a remote LLM request survives the last two procedures.

`pause` implies that SSH and VS Code no longer respond until the session is unfrozen. `smith code` for a paused session shows the reason and asks for an explicit `unpause`; it does not start a new independent sshd. Pause/unpause requires a capability probe and a positive test in the rootless environment. [S26]

Stop first uses the agent adapter, then the session services and Herdr/supervisor. The deadline and the forced kill are explicit. `unclean_stop` must not be marked as a successful checkpoint. Stopping a paused session does a controlled unpause/stop under the same lock and reports any partial failure.

Recreate/resume uses the same image digest, paths, adapter and native session ID. There is no implicit `git pull`, package update, branch change or privilege escalation. Corrupt/missing native state gives diagnostics, not a silent new conversation.

A host reboot preserves data, not processes. After reconciliation the sessions are stopped; auto-resume and auto-stop-on-idle are off. Low CPU or a detached terminal do not mean it is safe to stop the agent. A manager crash must not by itself stop the session runtime.

## 9. Workspace, persistent home, cache and Git

### 9.1 Data independent of the container

The proposal is a named volume per session for the workspace and a separate named volume for the agent home/state. Docker volumes persist independently of the container lifecycle and fit write-heavy data outside the writable image layer. Do not access the internal Docker volume directory directly with a host tool. [S8]

```text
Persistent session data:
  workspace volume -> /workspace
  home/state volume -> /home/dev
  optional cache volume -> /cache
  service data volumes -> explicit service paths

Ephemeral runtime data:
  /tmp and /run -> bounded tmpfs
  container writable layer -> disposable

Manager-only data:
  registry, policies, operation journal, private metadata
```

The internal `cwd` is a stable `/workspace`, and home is `/home/dev`, independent of the session name and the backend. Preserve the whole needed vendor state, not only one history file. Specifically inventory where the adapter keeps auth data.

Workspace and home are not read-only. A session can destroy its own work, so persistence is not a backup. The tool should have an explicit export/backup mechanism and a warning before a purge.

Session export works only on a stopped session and produces an archive of the manifest, working files and the allowed agent state. The scope of dirty/untracked files is shown before the export; service data is included only explicitly, after a controlled stop of the services. A Git bundle by itself is not a backup of the conversation and of uncommitted work. Import first validates the manifest and the archive, then creates a new local session; it does not overwrite an existing one.

### 9.2 Git isolation

For the MVP use an independent clone per session. A remote clone is done by a sandbox-side helper without host shell hooks. A local import is an explicit snapshot/bundle transfer, not a default bind mount of the user's working tree. Untracked and uncommitted files are included only through a clearly shown option.

A Git worktree shares part of the repository metadata with the main repository. So a host-linked worktree is not equivalent to a standalone clone and must not be the default isolation boundary. A possible optimization uses a manager-owned repo and a separate design for access to shared data. [S13]

When reviewing a diff or an export, do not run Git commands on the host over an agent-controlled repository with its local hook/filter/helper settings. Run the review in a restricted helper container. Git configuration has mechanisms such as external diff and filter commands; the path to a repo is not inert input. [S14]

Patch, bundle and artifact exports are handled as untrusted input. Forbid path traversal, escape through a symlink, overwriting host configuration and automatically running scripts. No automatic merge or push is part of the basic lifecycle.

### 9.3 Ownership and cache

A non-root UID inside a rootless container does not have to match the same numeric UID on the host. Initialize volume ownership through a controlled helper inside the runtime. The helper has no network and sees only the newly created volumes; its extra rights are not the rights of the agent container.

The cache is per session in the MVP. A shared writable cache between different trust domains can be a path for cache poisoning. Later allow explicit sharing with a documented policy. The cache can be rebuilt, so it is not part of the default small export.

### 9.4 Extending the persistent home

`/home/dev` covers the agent native state, Herdr config and layout state, shell history, user-space toolchains, package cache and `.vscode-server`. The daemon socket, PID files, `/run` and `/tmp` are transient and are not restored from a backup as live objects.

Do NOT put SSH authorized keys and the private SSH host key in the writable home. They are kept as separate control-plane-owned material and mounted into the session service read-only. Preserving the whole home does not turn its content into trusted configuration.

Initialize empty volumes from the versioned `/opt/smith/seed` content of the image. An existing home must not be overwritten at start; the mount will hide any build-time `/home/dev` content, so do not rely on it. The seed helper copies only new data as `dev`; the privileged ownership helper does not follow symlinks from an existing home.

Workspace/home/services are local named volumes in the MVP. The display model `session/<uuid>/...` is a logical organization, not an invitation to change Docker's `_data` directly on the host. The recovery/export helper gets only explicit volumes and has no network and no management socket.

## 10. Default Docker image: the exact contract

**Default image family:** `smith-runtime:ubuntu-26.04-v1`, Linux amd64 for the initial workstation. The base is Ubuntu 26.04 LTS. The choice of a glibc base follows the supported VS Code Remote SSH path; this is not a full desktop OS or a VM image. [S28, S29]

The tag is a readable label. The build/release must lock the Ubuntu base digest, the Smith session helper, Herdr, mise and agent versions/checksums in `images/versions.lock.yaml`. The session keeps the final image digest. P0 fills in actually verified values; an example with `PIN_REQUIRED` is not an install-ready lock and the build must reject it.

| Group | Default image content |
| --- | --- |
| Shell / base | bash, zsh, coreutils, util-linux, locales, ca-certificates, tzdata |
| Git / files | git, git-lfs, rsync, tar, unzip, zip, xz-utils, jq, less |
| Diagnostics | procps, lsof, iproute2, dnsutils, netcat-openbsd, ripgrep, fd-find |
| Download / SSH | curl, wget, openssh-client, openssh-server |
| Native build | build-essential, pkg-config, cmake, ninja-build |
| Runtime / UI | tini, `smith-session-init`, pinned Herdr, pinned mise |
| Agent | fake adapter fixture; the first supported pinned Codex executable in the usable MVP image |
| Remote editor | VS Code prerequisites; VS Code Server is installed through Remote SSH, it is not a separate web IDE |

> Addendum (27 December 2026): the image also carries Ubuntu's `python3`, for the hooks of an operator's agent setup (ADR-0025, Amendments). Languages for development still come from mise.

Verify Linux package names and UID/GID conflicts during the build. `fd-find` may require an explicit `fd` alias/symlink. The P0 image may use only the fake agent; the image shipped for the real MVP must have verified paths for both real adapters, Claude Code and Codex.

**User contract:** user `dev`, UID/GID 1000 inside the container, home `/home/dev`, working directory `/workspace`, UTF-8 locale. If the base already uses that UID, the recipe resolves it deterministically without two accounts with the same UID. The shell and applications have no sudo; there is no `NOPASSWD: ALL`. The shadow field of the `dev` account must be `*`, not `!`: OpenSSH with `UsePAM no` rejects an account whose hash starts with `!` as locked, and `useradd` without a password writes exactly `!`.

**Toolchain strategy:** mise enables session-local Node/Python/Go/Java versions. The default base does not install all languages and all browsers. The first additional profile is `node`, with exactly locked Node/pnpm versions; `go`, `python`, `java` and `browser` come as needed. Do not pick a profile through a hidden latest download on every start.

For noninteractive SSH, the Herdr bridge and VS Code, `mise activate` in `.zshrc` is not enough. Prepare a stable PATH/shim or `mise exec` path and test it with `ssh HOST 'command -v ...'`. User/repo mise tasks, hooks and plugins run only as `dev` in the sandbox. [S30]

Managed executables and the sshd configuration are in root-owned image paths outside home. The service supervisor uses absolute paths. A user-space tool can be installed in home, but must not replace the privileged entrypoint. An agent image update is an explicit operation, not a side effect of a laptop attach.

The image contains no private SSH keys, authorized user keys, API tokens, pre-logged-in account, host socket or pre-opened Docker daemon. Prove with tests that the host keys differ for two sessions and that there is no shared build-time identity.

`/` is read-only; the writable paths are `/workspace`, `/home/dev`, explicit caches, bounded `/tmp`, `/run` and `/dev/shm`. The browser profile has a separate shm test. Rootless host ownership is not the same as the numeric `dev` UID; a controlled helper handles volume ownership.

The build always uses verified artifacts and a checksum/signature where upstream publishes them. Record versions in the image manifest/SBOM. Installers such as an unverified `curl | sh`, Herdr marketplace plugins and automatic provider upgrades are not the default. A new system dependency requires an image profile/rebuild, not host sudo.

## 11. Session services, SSH privileges and hardening

The MVP uses one interactive container per session. In it a small `smith-session-init` supervises the OpenSSH service and the Herdr server. `tini` can be PID 1 for reaping/signals, but by itself it is not a restart/readiness supervisor. Do not build a host-root helper that runs arbitrary project scripts.

`sshd` and the service parent have container-root only for the necessary operations. Root in a rootless container is mapped into an unprivileged host namespace. Herdr, the agent, terminals, tests and VS Code run as `dev`. This is not a claim that a rootless container is the same as a VM. [S1]

**Verified 5 September 2026 (P0 spike, Ubuntu 26.04, OpenSSH 10.2p1, Docker 29.7.2 rootless):** the minimal set is `SETUID`, `SETGID`, `SYS_CHROOT`, `CHOWN`; without `CHOWN` the PTY fails (`chown(/dev/pts/0)`). `KILL` and `AUDIT_WRITE` are not needed because Ubuntu's sshd is not linked with libaudit. A dev PTY session shows `NoNewPrivs:1` and zeros in all capability masks. All three binaries `sshd`, `sshd-session` and `sshd-auth` exist; `ssh-keysign` is setuid root and is removed from the image. The `/run` tmpfs must have `mode=755` for StrictModes to pass, and session-init creates `/run/sshd`. Every version change repeats this test; details are in `docs/observations/compatibility.md`. Every additional capability requires a reason and a negative test; `SYS_ADMIN`, `NET_ADMIN`, `SYS_PTRACE`, `NET_RAW`, host namespaces and privileged mode stay forbidden.

**Addendum 21 October 2026 (ADR-0029, ticket T-0002):** the service parent also keeps `KILL`, so the set is `SETUID`, `SETGID`, `SYS_CHROOT`, `CHOWN`, `KILL`. sshd still does not need `KILL`, but the supervisor runs as the container's root and without it cannot send a signal to the Herdr server that runs as `dev` (the kernel returns `EPERM`). So every stop waited for Docker to kill the container after 30 s. `KILL` gives nothing that `SETUID` does not already give, and `dev` processes still have zeros in all capability sets; the negative test is in the M7 integration test.

The port inside the container is **2222**, so no privilege is needed just to bind to port 22. Startup volume ownership is a separate offline helper. The service must not run `.profile`, a Herdr plugin, a repo hook or a program from the writable home as root.

Apply `no-new-privileges`, the default seccomp and the host LSM profile when it is available/verified. Before spawning Herdr drop the UID/GID, supplementary groups and all capabilities. Verify the SSH login and the exec path independently. From `/proc/self/status` in a dev process prove `NoNewPrivs=1` and zero effective/permitted/inheritable/ambient values. [S16]

For `container-headless` keep `USER dev` and no capability exceptions. Do not claim that interactive and headless have identical hardening. If the interactive profile does not work, report a capability incompatibility and fix the image; do not turn off seccomp to make the test pass.

The supervisor must separate the states `SSH_READY`, `HERDR_READY` and `AGENT_READY`. The death of the agent does not stop the shell for recovery; the death of the Herdr server does not amount to transparent process preservation. There is no automatic restart loop that opens new conversations or spends API credits.

Every `docker exec` through which Smith runs project work has an explicit `User=dev`, a controlled environment and a restricted argv. A privileged exec uses only a fixed service helper, never a user command. The agent/repo cannot set `extra_docker_args` or arbitrary mounts.

By default there is no host Docker/rootless/Smith socket, `/dev/kvm`, `/dev/dri`, Wayland/X11, D-Bus, keyring, SSH agent socket, host `/proc`/`sys` mounts or access to another session.

## 12. Herdr: interactive layer, not a host orchestrator

The Herdr server runs inside every session as `dev`, in the same environment as the agents and the code. Smith manages lifecycle, resources, network, access and persistence; Herdr manages terminals, panes and interactive connection. There is no Herdr server on the host runtime account with access to the Docker socket.

The initial layout has the workspace `/workspace`, a primary agent pane and a plain shell pane. A test watcher and a dev server are additional panes. One default Herdr server per Smith session is enough: isolate multiple projects with Smith sessions, not Herdr tabs.

Herdr documents a headless `herdr server`, an SSH remote client and a structured CLI/socket API. The adapter uses verified CLI/JSON calls and a pinned API schema, not screen scraping as the main control protocol. The Herdr socket stays local in the sandbox; Smith reads the needed diagnostics through a controlled exec as `dev`. [S22, S23]

### 12.1 Active sessions and connecting from multiple devices

```sh
# Native thin client, when the versions are compatible:
herdr --remote smith-demo

# Fallback for a plain SSH client, including a mobile terminal:
ssh -tt smith-demo /usr/local/bin/herdr
```

The first path enables the local Herdr UI; the second runs the whole UI in the remote terminal. No assumption about a native Herdr app for every phone is needed. Detach and loss of the client connection must leave server-owned processes active. A plain shell started outside Herdr does not automatically have that contract. [S23]

For Smith-managed direct attach support one writable controller and observers if the tested Herdr version supports it. `--takeover` is explicit UX. This is not secure read-only access when the same user has a full SSH shell; the Herdr full UI, SFTP and VS Code do not become read-only because of a terminal lease.

### 12.2 Cold restore: Smith owns the agent start

The default managed Herdr config contains:

```toml
[session]
resume_agents_on_restore = false
```

After Herdr starts, Smith validates the layout, finds/creates the target pane and through the adapter starts the exact native conversation ID. P0 must prove that this works even without a person attaching first: `smith start` must not just wait for the first laptop terminal. Herdr's native auto-restore is otherwise a separate mechanism and can depend on a client attach; so do not use it in parallel with Smith resume. [S24]

The managed config is initialized from the image seed, but it is in the user trust domain. A change of the restore option must be noticed before a managed start/resume and shown as a configuration conflict. Do not overwrite user settings silently. This is protection against a double start in the normal workflow, not an attempt to forbid a malicious `dev` user from starting an additional process.

The spike with Herdr 0.8.2 showed that `pane report-agent-session` accepts the call, but `pane get` did not show the saved reference; M7 must clear this up before Herdr is used as a source of the native ID. At start the server checks for updates and downloads the `agent-detection` index from `herdr.dev`; in the `restricted-egress` profile `herdr.dev:443` goes into the default allowlist, and in the `no-egress` profile the server starts with a warning. A Herdr integration-reported native reference can help the adapter keep the session ID. Smith keeps it as opaque data in the registry; do not read a host path reported by the agent. If the ID is missing, show `resume unavailable`, do not guess '--last'. The original vendor state stays the primary recovery material.

### 12.3 Versions, update and terminal history

The Herdr remote client can ask for a matching remote binary and for installing/aligning the version. So `smith attach` checks the local/remote version before the native remote mode. If they are incompatible, it offers the SSH/server-side UI path or an explicit upgrade plan; it does not allow a silent restart of active agents. Raw `herdr --remote` stays an upstream tool and the user must see its update/install prompt. [S23]

Live handoff is not an MVP guarantee. An image/helper/Herdr upgrade is done with the session stopped and a backup; an experimental handoff later gets separate tests. A Herdr layout snapshot does not preserve the RAM of arbitrary processes. [S24]

Terminal screen history is off by default. Opt-in screen history and a clipboard/image bridge can carry sensitive content; show the scope and apply retention. Native conversation state stays persistent independently of recording the terminal screen.

The `blocked/working/unknown` status is a UI signal. It does not allow host commands, automatic credential escalation or session deletion. Plugins are installed as dev in the session with an explicit choice, never automatically on the host.

## 13. Agent adapters and conversation preservation

> Addendum (6 September 2026): auth profiles, project policy and manual switch for Claude Code are a v1 requirement and are specified in `specs/pre-v1-auth/HANDOVER.md`; selective inheritance of the Claude configuration in the ACP-1.0 package (superseded by ADR-0025 and no longer in this repository); the future OpenCode adapter and BYO API in `specs/post-mvp-byo-ai/` (post-MVP). Stable config root and launch wrapper: ADR-0010.

The tool manages the environment, it does not take over the role of the coding agent. An adapter is needed for start, conversation identification, resume, controlled stop, locating the state and detecting the supported version.

First build a deterministic fake adapter that uses no API key and tests the lifecycle. In P3 two real adapters are integrated together, Claude Code and Codex, through the same AgentAdapter contract; this covers the two largest vendors from the first usable MVP. The fake adapter stays the basis for lifecycle tests, and real-provider tests are opt-in because of auth and cost.

Claude Code takes `--session-id <uuid>` at start and `--resume <uuid>` when continuing, so Smith can choose the native conversation ID itself at create and keep it in the registry without reading vendor files. Transcripts are under `~/.claude/projects/<escaped-cwd>/`, which is stable because the cwd is always `/workspace`; OAuth credentials are in `~/.claude/.credentials.json` in the persistent home. Codex has `codex resume <session-id>` and keeps state under `CODEX_HOME` (`sessions/`, `session_index.jsonl`, `auth.json`). The way the Codex adapter reliably gets the ID of a new conversation (Herdr `agent_session` integration, structured JSON output or another documented mechanism) is tied to the tested version in the P3 spike, without guessing `--last`. The behavior of `--session-id` when the ID already exists and the behavior of `resume` on a nonexistent ID are mandatory adapter probe tests. See ADR-0005.

The OpenAI documentation describes `codex resume` and local state under `CODEX_HOME`. Claude Code documents conversation resume and the directories for session state. Tie the exact arguments, session ID events and paths to the tested CLI version. Do not invent a stable format for private vendor files. [S9, S10, S11]

**Adapter contract:** `probe`, `start`, `resume`, `requestStop`, `locatePersistentState`, `describeAuth`, `collectSessionRef`. `collectSessionRef` gives the exact conversation identifier; do not use the global '--last' when there are several sessions.

The adapter should keep the agent version, the relevant launch settings and information about compaction when it is available. Keep the native transcript as opaque state; do not write your own parser that reconstructs context as the primary resume mechanism.

A future `SESSION_NOTES.md` can hold decisions, open tasks, the latest tests and a proposal for the next step. That is a useful summary and a recovery addition, but it is not a replacement for the native conversation state. Mark the creation time because a summary can go stale.

The agent's internal sandbox/approval mechanisms stay on where they are compatible. If they clash with the outer sandbox, report the problem and test a supported configuration. Do not automatically add a flag that skips all approvals, nor `seccomp=unconfined`.

### 13.1 Split with the Herdr adapter

The AgentAdapter knows the provider start/resume/auth/state; the TerminalAdapter knows the Herdr server, pane, attach and status. The Smith SessionService orchestrates them. Do not build two independent paths that both own the agent process lifecycle.

Keep the primary native ID even after `smith agent stop`, because that is not deletion of the conversation. Test reauthentication after token expiry without resetting the session. For the headless fake adapter use a deterministic counter/transcript and evidence that the same identity continues.

Native resume preserves useful continuity of work, but does not guarantee zero resent tokens, a preserved server-side cache or an unlimited context window. Cost control and API retry idempotency must stay the responsibility of the corresponding adapter/provider.

## 14. Remote topology and the restricted SSH gateway

**The user's path is: device -> VPN/private network -> host sshd as jump -> loopback session endpoint -> session sshd.** The container endpoint is not published on `0.0.0.0`, a LAN/VPN address or a public interface. The host SSH endpoint itself also stays inside the existing approved private network; there is no router port forward.

An example lease is `127.0.0.1:22101 -> container:2222`. The loopback endpoint is held by the Smith exec relay per session (ADR-0001): a `smith-ingress` process under the `smith-runtime` UID, as a separate systemd unit tied to the session, listens on `127.0.0.1:<port>` and for each connection opens a `docker exec -u dev` of the fixed helper `smith-connect`, which connects to `127.0.0.1:2222` inside the container. Docker port publishing is not used for ingress, so ingress does not depend on the container's network mode. P0 measures the relay throughput and latency; the gateway/permitopen contract and the port lease model are independent of the mechanism. There is no silent addition of an outside network or host networking for SSH access.

Loopback is a reduction of exposure, not authorization. Other host processes can try to connect, so session SSH authentication and identity verification stay mandatory. The rootless runtime namespace and the host loopback are not the same by definition; verify the real connection from the jump process, not only from the container.

### 14.1 Gateway account

The gateway has `MaxSessions 0`, local TCP forwarding only to explicitly allowed session endpoints, no remote/Unix-socket/agent/X11 forwarding, tun devices or TTY. `ssh gateway`, `ssh gateway id`, SFTP and an arbitrary `-W` to host/LAN services must be refused. [S21]

`PermitTTY no` alone, `ForceCommand` without additional controls or setting the login shell to nologin are not a replacement for testing that contract. The valid account/shell and the password-lock status must be compatible with public-key authentication on the specific OpenSSH package.

### 14.2 Dynamic grants without sudo per session

The recommended model is a root-owned `/usr/local/libexec/smith-authorized-keys` through `AuthorizedKeysCommand`, run as the unprivileged `smith-access`. It reads a small atomically published access manifest that `smithd` generates. The manifest holds only public keys, scope and the exact approved loopback ports.

The helper itself generates the options from a validated raw public key, for example:

```text
restrict,port-forwarding,permitopen="127.0.0.1:22101" ssh-ed25519 PUBLIC_KEY DEVICE
```

The example is a format, not a real key. Reject newlines, arbitrary authorized_keys options from the input, unknown hosts, a port outside the root-owned allowed pool and an unknown account. The root-owned bootstrap policy restricts the helper to `127.0.0.1` and the reserved Smith port pool; the mere presence of a number in the pool does not give a grant.

The OpenSSH global `PermitOpen` can be `any` only in this verified per-key restricted model: the real allowlist is on every returned key line. Never emit a key line without `permitopen`. Without grants the helper returns no key. An alternative for an early prototype is an explicit list of `PermitOpen` destinations that the administrator applies, but that is not the final dynamic UX.

`smith-access` has no write access to the manifest, nor to the helper it executes; `smith-runtime` cannot change the root-owned executable or the global sshd config. Do not call a shell, Git or Docker from the auth helper. A format/version limit, a maximum size and a timeout are needed.

### 14.3 Port lease and interruptions

A lease is tied to the UUID and the generation. Pick a free port, reserve it atomically, check the bind and the handshake, then publish the grant. On stop/destroy first revoke the grant, then close the listener and only then return the lease. Under a race the start is safely retried; it does not take over another process's port.

Try to keep the port on recreate, but the session identity must not depend on it. The old port can later go to another session: SSH host-key pinning must then refuse the connection and ask for a config sync, never auto-accept.

OpenSSH authorization applies to an authenticated connection. A change of grants does not automatically cancel already open channels. The generated gateway config avoids long-lived connection sharing; Herdr's separate SSH multiplexing must be tested. Urgent revocation requires an explicit termination of existing connections, described in the next chapter.

## 15. SSH keys, identities and revocation

| Material | Where it stays | Purpose |
| --- | --- | --- |
| Device private access key | Only the laptop/desktop/phone or its local key agent | Login to the gateway and the approved sessions |
| Device public key | Smith access registry and managed authorized keys | Inbound authentication |
| Session SSH host private key | Protected identity storage; available read-only to the session sshd | Server identity of the specific session |
| Git/provider credential | A separate scoped secret for the session | Outbound repo/LLM access, not an inbound SSH key |
| Remote Smith admin key | On the operator's device, separate authorization | Forced-command control access |

For every device recommend a separate Ed25519 access key. The same device access key can be authorized on the gateway and on the corresponding sessions for simplicity; those are two SSH authentications, but that is not MFA nor two independent secrets. The remote-control scope requires separate approval and preferably a separate private key.

```sh
smith access key add macbook ~/.ssh/id_ed25519_smith.pub --session demo
smith access key add desktop ~/.ssh/id_ed25519_smith.pub --all-sessions
smith access key add op-laptop ~/.ssh/id_ed25519_smith_admin.pub --remote-control
smith access key list
smith access key revoke macbook
```

`--all-sessions` explicitly includes future sessions too. Only the public key is uploaded. Never copy the private key to the host/container, into the image, env or registry. A local ssh-agent on the laptop can help with the passphrase; that is not the same as agent forwarding.

### 15.1 Managed authorized keys

The session sshd reads `/run/smith-access/authorized_keys`, not the writable `~/.ssh/authorized_keys`. The parent directory is mounted read-only from control-plane-owned storage. The public file must be readable through the OpenSSH authentication path and not writable for `dev`; the private host key is root-only. Turn on the StrictModes check.

Mount the directory and change the file with an atomic rename inside it. A read-only bind mount of a single file can stay tied to the old inode when the host replaces it; an integration test must prove that a new auth attempt sees the new generation. Do not restart the agent just because of a public key change.

This protects the official login path from an accidental or dev-level change. Do not promise that a container-root exploit or an allowed outbound connection cannot bypass the whole policy.

### 15.2 Stable host identity

At create generate a unique session SSH host key. Keep the private key separate from home, with restrictive permissions and a read-only mount visible only to the session service. The host key must not be created during the image build.

The identity persists through stop, runtime destroy and recreate. It goes away only with an explicit purge or rotate. HostKeyAlias uses the host UUID + session UUID, not the name/port. A normal portable import or fork gets a new session UUID and a new host key. Disaster recovery of the same instance can keep the identity only as an explicit single-instance restore operation.

The client `known_hosts` gets the public host key through an authenticated control/config export or a previously verified fingerprint. `ssh-keyscan` can fetch the key, but without independent verification it is not evidence of identity. A permanent `StrictHostKeyChecking no` is not allowed. [S25]

### 15.3 Revocation is not just deleting a line

`access key revoke` changes future authentications right away and shows that active SSH connections may stay alive. Include the gateway, session SSH, VS Code multiplex connections and currently attached Herdr clients in the operational model.

The exec relay (ADR-0001) knows all live ingress connections per session, so session-level `--disconnect` and `access lockdown` are supported for SSH, VS Code and Herdr connections that go through the gateway; a per-key termination is not possible because the relay does not see the key. For everything else plan `--disconnect` as an explicit action only if the backend can really identify and terminate the corresponding connections. If it cannot, it returns `unsupported` and points to the verified admin runbook; it never reports immediate isolation based only on a changed file. An emergency lockdown can terminate all access to the session and requires a warning about the editor/terminal interruption.

Revoking an SSH key does not cancel an already running agent or a Git/LLM token. For a stolen device the runbook covers the device VPN access, the Smith admin key, active connections and, separately, outbound credentials.

### 15.4 Git and SSH agent forwarding

For Git prefer a short-lived repository-scoped HTTPS credential or a separate deploy key. Do not mount the host `.ssh`, the Git credential store or the user's whole home. The default restricted egress can allow HTTPS but not outbound SSH/22; the repository manifest must show this clearly.

SSH agent forwarding is off on the gateway and in the session. A potential opt-in requires a separate profile/grant and a warning: the private key is not copied, but a process with the forwarding socket can request signatures while the connection is active. Remote human access does not automatically mean forwarding the host/laptop Git identity.

## 16. OpenSSH configurations and the generated client config

The following examples are templates for the implementation. Bootstrap must validate them against the installed OpenSSH and the effective host configuration, not paste them blindly into the existing sshd. Global and Match directives can interact with existing rules. [S21, S25]

### 16.1 Host gateway Match block

```text
Match User smith-gateway
    AuthenticationMethods publickey
    PubkeyAuthentication yes
    PasswordAuthentication no
    KbdInteractiveAuthentication no
    AuthorizedKeysFile none
    AuthorizedKeysCommand /usr/local/libexec/smith-authorized-keys %u %t %k
    AuthorizedKeysCommandUser smith-access
    MaxSessions 0
    PermitTTY no
    AllowTcpForwarding local
    PermitOpen any
    AllowStreamLocalForwarding no
    AllowAgentForwarding no
    X11Forwarding no
    PermitTunnel no
    GatewayPorts no
    PermitUserRC no
Match all
```

`PermitOpen any` here is not protection on its own: it is allowed only with a helper that adds exact per-key `permitopen` destinations for EVERY returned key and rejects a nonconforming manifest. Test separately a key without grants, gateway exec, SFTP and forwarding to a control host service. Bootstrap also checks alternative public-key paths, including inherited trusted CA/certificate access. None of them may accept the gateway user without the same per-key destination restrictions; an unsupported inherited auth path blocks the activation of the profile.

### 16.2 Session sshd config

```text
Port 2222
ListenAddress 127.0.0.1
HostKey /run/smith-identity/ssh_host_ed25519_key
PidFile /run/sshd.pid
AuthorizedKeysFile /run/smith-access/authorized_keys
StrictModes yes
AllowUsers dev
PermitRootLogin no
PubkeyAuthentication yes
AuthenticationMethods publickey
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitEmptyPasswords no
UsePAM no
AllowAgentForwarding no
X11Forwarding no
PermitTunnel no
PermitUserEnvironment no
PermitUserRC no
AllowTcpForwarding local
PermitOpen 127.0.0.1:* localhost:* [::1]:*
AllowStreamLocalForwarding no
GatewayPorts no
AcceptEnv LANG LC_*
Subsystem sftp internal-sftp
```

`ListenAddress 127.0.0.1` is the container loopback; only `smith-connect` reaches it through the exec relay (ADR-0001). The host endpoint stays `127.0.0.1:<port>`, held by `smith-ingress`. `UsePAM no` is the chosen initial container profile; test account lock/expiry, PTY and noninteractive authentication. Do not allow password login as a workaround.

The `PermitOpen` loopback destinations enable VS Code and local app forwards. Access to service preset ports is added explicitly. Local forwarding from the SSH client's perspective is not the same as permission for a reverse/public tunnel. Since `dev` has a shell, sshd forwarding bans are not a replacement for runtime egress enforcement.

### 16.3 Laptop SSH aliases

```sshconfig
Host smith-home-gateway
    HostName workstation.example
    User smith-gateway
    IdentityFile ~/.ssh/id_ed25519_smith
    IdentitiesOnly yes
    ForwardAgent no
    StrictHostKeyChecking yes
    UserKnownHostsFile ~/.ssh/smith_known_hosts
    ControlMaster no
    ControlPath none

Host smith-demo
    HostName 127.0.0.1
    Port 22101
    User dev
    ProxyJump smith-home-gateway
    IdentityFile ~/.ssh/id_ed25519_smith
    IdentitiesOnly yes
    ForwardAgent no
    HostKeyAlias smith/host-01/session-01
    StrictHostKeyChecking yes
    UserKnownHostsFile ~/.ssh/smith_known_hosts
    ServerAliveInterval 30
    ServerAliveCountMax 3
```

`workstation.example`, the port and the UUID values are examples. The generated file uses the actually configured VPN/DNS endpoint and UUIDs. The `127.0.0.1` target is opened from the jump host, not from the laptop. The identity of the jump host is verified separately before the first session access.

`smith ssh-config` generates the session Host blocks and a separate known_hosts export. The user approves `Include ~/.ssh/smith.conf` once. The tool does not overwrite the whole `~/.ssh/config`, does not add an unknown `ProxyCommand` from the server and does not execute the content of a remote manifest.

Escape/validate hostname, alias, port, UUID and local paths. Remote metadata provides data, not arbitrary SSH config directives. The local user chooses the `IdentityFile`; the private key path is not imposed by untrusted server input.

## 17. VS Code, port forwarding and manual editing

The user connects the standard VS Code Remote SSH to the same alias as the terminal: `smith-demo`, folder `/workspace`. The VS Code server and remote extensions run in the session environment, not in the host runtime home. There is no need for the host Docker socket or Dev Containers extension privileges. [S31]

```sh
smith code demo
# Illustrative local call that the wrapper generates:
code --remote ssh-remote+smith-demo /workspace
```

`smith code` calls the local `code` binary without shell concatenation. If it is missing, it prints a usable SSH alias and a Remote-SSH instruction. From the laptop it uses the local UI, not an attempt to start desktop VS Code on the workstation server.

`.vscode-server`, remote extension state and user config persist in the persistent home. A new VS Code client version can install its own server build: plan a disk budget, explicit cleanup of inactive versions and a compatibility test. Do not hardcode one VS Code server build into the base image as a permanent solution.

The default transport is a TCP loopback server/tunnel; `remote.SSH.remoteServerListenOnSocket` stays false until a StreamLocal profile is specifically supported. Test the noninteractive SSH PATH, `bash`, `tar`, glibc/libstdc++ and the download/transfer path. [S29, S31]

**Restricted egress:** VS Code can download the server locally and transfer it over SSH. Recommend `remote.SSH.localServerDownload: always` when the sandbox has no direct access to the download endpoints. Extension downloads and some language servers have separate requirements: use an approved allowlist or a manual VSIX transfer, do not open the whole internet to make the install work. [S31]

### 17.1 Review and manual code editing

Opening VS Code does not stop the agent. Before writing, show the current agent state. For editing without collisions use:

```sh
smith agent stop demo
smith code demo
# review, edit, local tests in the same sandbox
smith agent resume demo
```

`smith agent stop` must report whether the agent and its task subprocesses are really stopped; independent watchers/dev servers can stay. Record the person's changes in `SESSION_NOTES.md` or a follow-up prompt before continuing. Do not restore an old working tree when the conversation continues.

This is a cooperative edit workflow, not a filesystem lock against the same UID. A read-only reviewer must later have a separate principal/runtime/policy; hiding write commands in the UI is not a read-only security model. Remote repo settings, tasks, extensions and terminal output are treated as untrusted; do not turn off Workspace Trust as the default.

### 17.2 Development applications

```sh
ssh -N -L 127.0.0.1:5173:127.0.0.1:5173 smith-demo
smith forward demo 5173
```

An application in the session can listen on its loopback. The browser on the laptop opens a local port; there is no additional Docker publish. `smith forward` has a local bind to 127.0.0.1, `ExitOnForwardFailure`, a display of the destination and a clean cleanup. Never a default `-g`, a reverse public tunnel or a `0.0.0.0` client listener.

Port forwarding through SSH is a transport, not a replacement for app authentication or secret protection. A forward lease depends on a live client connection; do not present it as a persistent host service.

## 18. Remote Smith CLI and access synchronization

Terminal access to an already running session works without a Smith binary on the laptop. For `list`, `start`, `stop`, `resume` and refreshing endpoints the user can install a small `smith` client. The first targets are Linux and macOS; Windows support comes only with a separate OpenSSH/TTY test. A phone must be able to use the plain SSH path.

```sh
smith remote add home --gateway workstation.example
smith remote sync home
smith --remote home list
smith --remote home start demo --no-agent
smith --remote home resume demo
smith --remote home code demo
smith --remote home doctor
```

The key the laptop uses for `--remote` is an operator key with the `remote-control` scope (`smith access key add --remote-control` on the workstation, a local operator command). Gateway and session keys do not open the control channel, and the operator key does not open any session [A37]. `smith remote sync` pins the workstation's host UUID on the first success and later refuses to sync if a different host answers under the same name.

`remote add` is a registration of local configuration, not a silent bootstrap of the remote host. It shows which admin/control channel is needed. `remote sync` atomically refreshes only the Smith-managed SSH config and known_hosts data from the authenticated control API. The old config stays usable if the sync fails; keys are not accepted blindly.

### 18.1 Control transport

The host account `smith-operator` uses a root-owned forced-command relay with a fixed protocol over stdin/stdout to `/run/smith/control.sock`. The host sshd key has TTY/forwarding forbidden. The shell configuration must allow only the fixed forced command: `nologin` is not automatically a replacement because it can also break the relay. The home/startup files of that account are not session-writable; forbid the user's SSH rc and environment overrides. Verify the real login-shell/forced-command path on the selected host. The relay rejects an arbitrary `SSH_ORIGINAL_COMMAND`, has no shell evaluation, has timeout/size limits and an authenticated server-side principal.

Example of the implementation contract: the remote client asks only for the literal `smith-rpc`; the forced command checks that literal, then opens the Unix socket and carries framed RPC. `smithd` approves the peer UID and the remote role; the JSON must not name another UID or an arbitrary Docker endpoint.

Bootstrap can once add `smith-operator` to the group that accesses the control socket. That is a Smith admin authorization, not just an SSH grant. The gateway account does not get that group. One operator account per owner is enough for the MVP; several people require real identity mapping, not a shared admin account.

There is no public HTTP manager API, Docker TCP API or `sudo docker` remote commands. The remote-control binary/forced command is not user-writable. A standard session container cannot access either this SSH login or the control socket.

### 18.2 Offline and stale metadata

Without control authentication the user can use a previously configured SSH alias for a running session they have a grant for. They cannot remotely start a stopped session; the tool must explain that clearly. A wrong/old port never turns off the host key check for convenience.

Remote status distinguishes host offline, VPN/DNS problem, gateway auth failure, forwarding denied, stopped runtime, session auth failure and Herdr version mismatch. Do not reduce everything to 'SSH failed'.

## 19. Network, egress and service presets

`restricted-egress` is the default online policy. The sandbox can contact only approved destinations and its own service presets. `no-egress` keeps controlled SSH ingress, but blocks sandbox-initiated outside traffic. The headless strict offline profile uses `--network none`. The interactive `no-egress` profile is also `--network none`, because ingress goes through the exec relay (ADR-0001) and does not depend on the container network.

**The enforcement point is the host UID.** In rootless mode all outgoing traffic of the containers and of `dockerd` itself goes out through `pasta` or `slirp4netns`, which open regular host sockets under the `smith-runtime` UID. A root-owned nftables rule in the `output` hook, `inet` family, with `meta skuid <smith-runtime-uid>` allows only TCP to the forward proxy on the host loopback that runs under a separate UID (`smith-egress`), and drops everything else: LAN, VPN, host loopback services, link-local, ULA, metadata addresses and direct DNS. That covers IPv4, IPv6, DNS and the host-loopback bypass with one rule, independently of the Docker network driver. The proxy is our own `smith-egress` (ADR-0006): only `CONNECT`, a hostname allowlist, resolution then range check then connecting to the checked address, no TLS interception, a per-session token in the `HTTPS_PROXY` URL only for audit, hard limits and a structured log without content. It runs as a system unit under the account `smith-egress` that `smith setup` creates. Squid is the documented fallback if a need for plain HTTP or caching ever comes up. `dockerd` in the rootless user service gets `HTTPS_PROXY` pointing at the same proxy, with the registry hosts on the allowlist. The rule is generated per numeric UID from the setup-state file; `doctor` and the `smithd` start check that the rule exists and that the UID has not changed. Ingress and egress stay separate responsibilities: the need for the laptop to come in through SSH does not give the agent a route to the laptop, host services or the LAN. The Docker internal network is no longer the primary mechanism of the egress policy, but the session-private network stays for isolation of sessions and service presets. See ADR-0002. [S17]

`HTTP_PROXY`/`HTTPS_PROXY` are application configuration, not enforcement. Direct TCP/UDP, IPv4/IPv6 and DNS bypass must be blocked outside the dev process. Handle the host gateway, loopback/link-local/ULA, metadata IPs, VPN/CGNAT and the user's subnets; do not assume that the three RFC1918 ranges alone cover all private targets.

The proxy checks the resolved IP addresses and the link to the allowed hostname, DNS rebinding, IP literals, IPv4-mapped IPv6 and redirects. Do not build a TLS MITM along the way. A domain allowlist does not guarantee that a secret cannot go to an allowed service.

Test Docker embedded DNS and the private bridge host addresses separately. Control where external DNS resolution happens. For tests use controlled fixture services, do not scan the real NAS/router. Do not present the network policy as enforced while IPv6, DNS or the host-loopback path are unverified.

P0 checks SSH ingress and the egress bans together on the real rootless stack. If that does not work, the project stays in a documented developer test mode; the release must not silently choose a plain bridge and call it isolated. The rootless network driver and its performance consequences go into doctor/benchmark. [S7]

### 19.1 Databases and service containers

`smith services up demo postgres` starts only a trusted preset: image digest, resources, data volume, healthcheck and session-private network. The service has no workspace, agent home or credentials unless they are really needed. There is no host published port by default.

The per-session limit also covers service containers and proxy/relay overhead. A normal stop also stops the associated workload services in a defined order; returning from pause checks the health of databases and connections.

Do not pass an arbitrary Compose file to the daemon. A later subset must reject privileged mode, host namespace, host mount, external network/volume, arbitrary build and all unsupported fields. For a full Compose/Docker workflow use the VM backend.

## 20. Secrets, logs, export and backup

> Addendum (6 September 2026): the host-side `AuthProfile` registry, `SecretStore` and controlled secret delivery are in `specs/pre-v1-auth/HANDOVER.md` chapters 6-8 and 11; the domain shape and the v1 backend in ADR-0011. Export excludes the SecretStore, vendor auth files, launch staging and the config before-image (specs ACP chapter 15).

Never mount the operator's `.ssh`, `.aws`, `.azure`, `.config`, `.docker` or the whole home. There is no automatic inheritance of the complete host environment. Repository access is read-only for the clone where possible; a push requires a separately approved credential and action.

An auth reference in the manifest is not the secret itself. When the agent needs a credential, inject it through a restricted runtime channel and only into its session. Do not put secrets in the image, command-line arguments, source control, general Docker labels or a human-readable registry export.

A temporary secret file or broker can avoid some unnecessary copies, but does not protect the secret from the process it was given to use. If the vendor keeps the login in the persistent home, that must be documented. The user must know that such a session backup contains credentials or a potentially sensitive transcript.

A per-provider adapter describes the difference between conversation history and auth state. The default portable export excludes known auth files, but does not promise that the transcript contains no secrets. A review is needed before sharing outside. Mark a full local backup as sensitive and keep it under appropriate permissions/encryption.

Manager logs by default contain lifecycle and diagnostics, not complete prompts and terminal transcripts. Redact sensitive values. Sanitize untrusted text in TUI tables and the log viewer, including terminal escape sequences. The raw interactive terminal must have a clear policy for clipboard/OSC features; agent output is not trusted UI data.

### 20.1 Extended backup contract

The portable export by default contains no device private keys, outbound auth, session host private key or host access registry. An import gets a new identity and requires a new grant and authentication. VS Code cache/toolchains are optionally included; the workspace and the needed native conversation data are not the same as cache.

A full local disaster-recovery backup can include identities and auth only explicitly, as a sensitive/encrypted set. Without a secure at-rest policy do not promise that file permissions protect the disk from the host administrator or offline reading.

Export works on a stopped session and services stopped in a controlled way. The scope of uncommitted/untracked files is visible. Archive import validates paths, symlink/hardlink/absolute links, sizes, quotas and checksums, and never runs a post-import script on the host.

The SSH access audit records the fingerprint/principal, session UUID, time and result, not the private key, auth token or full prompt. Terminal output in log/TUI lists must be sanitized; the raw terminal and clipboard are a separately marked user trust channel.

## 21. Resources, burst and workstation protection

### 21.1 CPU: burst without reserving cores

There is no default per-session CPU quota. An active session may use the free capacity the scheduler allows it. Several active sessions share capacity through relative weight values. The user can explicitly set a hard limit, but that is not the default.

The aggregate runtime must have a lower CPU weight than the operator's work in the relevant systemd/cgroup hierarchy. Per-container shares order competition inside the corresponding parent; by themselves they do not define the relation to the desktop in another subtree. Verify the real hierarchy. [S5]

Do not treat 32 logical CPUs as 32 equal physical cores. Measure the parallelism of build tools. A few `make -j32` or similar processes can also raise memory pressure; weight is not a memory scheduler. Later add `build_jobs_hint`, separate from the real CPU limit.

### 21.2 Memory: per-session and aggregate control

A container uses memory according to the workload, but there is no guarantee it will not exhaust the host without limits. Protection must cover the agent, sidecar services, the gateway, build helpers and the runtime overhead itself. Docker does not impose resource limits by default. [S6]

**Initial profile for testing on a 64 GB host, not a universal value:** aggregate `memory.high = 40 GiB`, aggregate `memory.max = 48 GiB`, per-session at most 40 GiB. The swap policy is explicit and depends on whether the host has swap; a possible aggregate swap max of 4 GiB is a separate limit, not part of the promise of 16 GiB free.

The rest of physical memory is not a hard reservation for the desktop: the host kernel, other services and the existing rootful Docker use memory outside this subtree. So track host available memory and memory pressure, and calibrate the limits under a real workload.

`memory.high` is a reclaim/throttling pressure threshold, not a clean 'soft reservation'. `memory.max` prevents uncontrolled growth inside the limited group and can cause an OOM. Do not translate Docker `--memory-reservation` automatically into `memory.high`; verify the specific runtime mapping. [S4, S6]

### 21.3 Where the limits apply

The simplest initial aggregate envelope is a system-level limit on the corresponding `user-<runtime-uid>.slice`, which covers the separate runtime user. Bootstrap sets changes only for that UID. Do not assume that a limit on `dockerd.service` itself covers all container scopes.

The per-session budget also covers its services. A verified shared session cgroup is desirable; until it is supported, the manager conservatively splits the limit between the agent and the services so that the sum of their hard limits does not exceed the session maximum. Giving every service the same full maximum is not a per-session limit.

`doctor` and the test must read the cgroup paths of the manager, the daemon, the RootlessKit process, the agent and the services. If some workload stays outside the aggregate limit, the profile does not pass. A possible future VM backend must also be in the corresponding aggregate budget, without double counting or a gap in control.

Protect the manager enough that it can record an error, but count on an aggregate OOM being able to kill control processes too. So `smithd` runs as a system service outside `user-<uid>.slice` (ADR-0003); the aggregate limit covers `dockerd`, RootlessKit, containers and services, not the control plane. Systemd restart and reconciliation must recover the state. Do not promise that the 'right' agent will always be killed.

The spike showed that the OOM killer, when all processes have the same `oom_score_adj`, can choose the container's main process and bring down the whole runtime (exit 137). So `smith-session-init` starts the workload processes (agent, Herdr) with a higher `oom_score_adj` than sshd and itself, through a self-exec wrapper that sets the value before `exec`, and a runtime `OOMKilled` goes to `FAILED` with diagnostics. Zombie processes count toward `pids.max`, so PID 1 (tini) and the supervisor must reap. Add a PID limit, log growth control, a free disk minimum and an admission check before large operations. Disk monitoring without a filesystem quota is not a hard limit; present it that way. Never turn off the OOM killer as a solution.

### 21.4 Remote development overhead

The budget includes Herdr, sshd sessions, VS Code Server, language servers and extensions, not only the primary agent process. Attached/detached terminals are not separate memory profiles: a dev server and a language server can use resources even when the laptop goes offline.

Do not promise '0 RAM' for an idle or paused session. A stopped session does not run a workload, but the host page cache and the shared daemon can still use memory. The UI separates session cgroup usage, aggregate runtime usage and host available memory.

The Docker rootless documentation lists limitations of LSM integration, including AppArmor. `doctor` must not report a nonexistent docker-default AppArmor profile as active just because host AppArmor is installed. A host-level restriction of the runtime and a container-specific profile are not the same thing. [S7]

## 22. Benchmark and measurable results

The first measurements compare the host baseline and hardened rootless Docker, with the same code and toolchain versions. The host baseline uses only a known safe fixture, not an arbitrary repo. The VM is added when its backend really exists.

| Test | What to measure |
| --- | --- |
| CPU-heavy build and test | Wall time, CPU time, throughput, peak memory |
| Dependency install | Cold and warm cache separately; network separate from unpack/metadata work |
| Filesystem workload | Many small files, Git operations, watcher/inotify behavior |
| Database + integration test | Readiness, test duration, service memory and I/O |
| Headless browser | Start, test stability, shm/memory requirements |
| Parallel sessions | 1/2/4 active sessions, aggregate throughput and desktop responsiveness |
| Lifecycle | New, warm start, detach/attach, stop/resume, recreate/resume |

Record the image digest, kernel, Docker/RootlessKit versions, storage/network driver, filesystem, host background load and the resource settings actually applied. Separate image pull time, authentication and LLM API waiting from the runtime start.

Use at least five repetitions for a practical smoke benchmark, with the median and range. For percentile claims collect enough samples. Do not clear the global host page cache on the working desktop for a test; run a cold test in isolation or describe the limitation clearly.

The success criterion is not a percentage invented in advance. It is necessary to explain the dominant overhead and show that the workload can burst when the host is free, and that the aggregate limits hold when sessions compete for resources.

### 22.1 Additional remote and persistence measurements

Measure separately local Herdr attach, SSH handshake, native remote Herdr attach, fallback remote TTY, VS Code cold/warm open, stop/recreate/native resume and repeated VS Code access. The first image pull, the first VS Code install and the first model response are not runtime boot overhead.

Test a VPN drop and laptop sleep: the agent/watcher PID and the native ID stay the same; a reconnect opens a new transport, not new work. Reduced bandwidth/high latency can affect the UI, but should not interrupt server-side work.

For the default image measure the disk size, pull time and idle footprint of the whole SSH/Herdr environment. The report uses at least five repetitions for smoke checks, versions and results per scenario. There is no '95-100%' performance promise prescribed in advance.

## 23. CLI, configuration and everyday UX

> Addendum (6 September 2026): the new commands `smith auth ...`, `smith project ...`, `smith agent switch`, `smith agent-config ...`, `create --agent-profile`, and post-MVP `smith ai ...` are defined in `specs/`; `--project` becomes a reference to a trusted Project (ADR-0012).

### 23.1 Reference workflow

```sh
smith setup
smith doctor
smith create demo --repo <approved-repository-url> --agent claude
# or: --agent codex
smith access key add macbook ~/.ssh/id_ed25519_smith.pub --session demo
smith start demo
smith attach demo
smith list
smith inspect demo --json
smith ssh demo
smith agent stop demo
smith code demo
smith agent resume demo
smith forward demo 5173
smith stop demo
smith resume demo
smith stop demo
smith export demo --output ./demo.session.tar
```

`create` is the canonical name, not `new`, `forge` or a Matrix-specific term. `smithd` is the host daemon; `smith serve` can be an internal development alias, not a second product. The shell command `smith ssh` never gives a shell in the `smith-runtime` account.

The human list shows NAME, RUNTIME, AGENT, ACCESS, BACKEND, RAM, LAST_ACTIVITY. `RUNNING + STOPPED + READY` means an editor-ready environment without an agent. Detach status is attachment information, not a replacement for the runtime state. `unknown` is not a success.

Additional operations are `setup`, `stats`, `logs`, `services up/down`, `ssh-config`, `remote add/sync`, `access key list/revoke`, `image inspect/upgrade`, `archive`, `destroy`, `gc --dry-run`, `config validate`. `snapshot`/`restore` become visible only for a backend that really supports them.

### 23.2 Proposed configuration schema

> Addendum (6 September 2026): `schema_version` follows the parser contract, not the revision of this document. It starts at 1 for the first release and changes only with a breaking format change and a migration; the earlier value 2 in the example was a leftover of the handover v2 revision and was never shipped.

```yaml
schema_version: 1
runtime:
  backend: docker-rootless
  account: smith-runtime
  control_endpoint: unix:///run/smith/control.sock
  require_rootless: true
  require_verified_limits: true
  image_lock: images/versions.lock.yaml
session_defaults:
  profile: container-interactive
  image: smith-runtime:ubuntu-26.04-v1
  workspace: /workspace
  home: /home/dev
  user: dev
  workspace_mode: independent-clone
  cache_scope: session
  network: restricted-egress
  auto_stop: false
  resume_on_host_boot: false
terminal:
  provider: herdr
  cold_resume_owner: smith
  pane_history: false
  remote_version_mismatch: ssh-fallback
access:
  transport: openssh
  session_listen_port: 2222
  host_bind: 127.0.0.1
  host_port_pool: [22100, 22999]
  gateway_account: smith-gateway
  public_exposure: false
  forward_agent: false
  identity_scope: session-uuid
  verify_host_keys: true
remote_control:
  transport: ssh-stdio
  account: smith-operator
  request_literal: smith-rpc
resources:
  aggregate:
    cpu_weight: 50
    memory_high: 40GiB
    memory_max: 48GiB
    pids_max: 8192
  session_defaults:
    cpu_quota: null
    memory_max: 40GiB
    pids_max: 2048
security:
  runtime_socket_in_guest: false
  arbitrary_host_mounts: false
  host_namespaces: false
  privileged: false
image_refresh:              # ADR-0027 D3, D4: daily image refresh, on by default
  enabled: true
  window: "02:00-05:00"     # local time for the start of the daily run
  components:               # optional; only narrows the policy from the image lock (ADR-0027 D2.1)
    claude-code: {channel: stable}
    codex-cli: {follow: latest, min_age: 48h}
```

The numbers are an initial profile for a 64 GB host, not universally optimal values. `host_port_pool` is an internal Smith interval; it is not OpenSSH PermitOpen syntax. The config serves as a contract for the parser, and the image lock is filled with real digests. Without digest resolution the release/start is not ready.

UIDs, the daemon endpoint and the host UUID are resolved at bootstrap. Unknown fields are an error. Repo config cannot raise privileges, change the host endpoint, widen grants or turn off the host key check. Trusted operator config has separate authorization and audit.

### 23.3 Safe destructive commands

`destroy` without purge keeps the workspace, home, conversation and identity. `destroy --purge` lists the UUID and what goes away, closes grants/connections according to the documented contract, then deletes only the identified resources. `gc` is dry-run by default; it never deletes the last backup or an unknown volume just because of a similar name.

JSON output is versioned, stable and without terminal escapes. Errors have category, message, remediation and operation ID. CLI status does not present a mock result as a host-verified result. A separate Smith dashboard/TUI comes only when the CLI and the Herdr workflow work.

## 24. Implementation structure and interfaces

> Addendum (6 September 2026): planned modules `internal/auth`, `internal/auth/secrets`, `internal/project`, `internal/agentconfig` and later `internal/agent/opencode`; the adapter contract is extended with optional interfaces, not replaced (the review of the new specifications of 6 September 2026, a working record that is not in this repository).

```text
cmd/smith/                    CLI + local/remote client
cmd/smithd/                   trusted host service
cmd/smith-session-init/       in-container service supervisor
cmd/smith-authorized-keys/    bounded OpenSSH public-key helper
cmd/smith-control-stdio/      fixed SSH-to-Unix-socket RPC relay
cmd/smith-ingress/            per-session loopback listener, exec relay to session sshd (ADR-0001)
cmd/smith-connect/            in-image helper, stdio to 127.0.0.1:2222, run as dev by the relay
cmd/smith-egress/             CONNECT-only allowlist proxy, separate UID, host loopback only (ADR-0006)
internal/session/            lifecycle, locks, operations
internal/store/              SQLite + migrations
internal/control/            API, authorization, transport
internal/backend/docker/     explicit rootless endpoint
internal/backend/vm/         future capability-gated backend
internal/agent/              fake, codex, later claude
internal/terminal/herdr/      versioned Herdr integration
internal/access/             keys, grants, host identities, port leases
internal/remote/             client config + sync
internal/network/            ingress/egress integration
internal/resources/          cgroups + metrics
internal/artifacts/          safe backup/import/export
images/                      recipes, seed, versions.lock.yaml
packaging/                   systemd, sshd templates, setup runbook, vendored rootless scripts, PKGBUILD/deb/rpm recipes
tests/                       fixtures + integration + recovery
docs/observations/           environment/compatibility reports
docs/plans-and-decisions/    ADRs, progress file and decision reviews
```

Go is the starting choice for these components; separate microservices or a complete generic plugin architecture are not needed. Pin the Cobra/SQLite libraries only after checking the dependencies. Do not reimplement Herdr. The cross-platform client does not have to contain the Linux Docker/cgroup implementation.

```go
// Sketch: implementation defines validated concrete types.
type Backend interface {
    Probe(context.Context) (Capabilities, error)
    Provision(context.Context, SessionSpec) (RuntimeRef, error)
    Start(context.Context, RuntimeRef) error
    ExecAsDev(context.Context, RuntimeRef, Command) (ExecResult, error)
    Inspect(context.Context, RuntimeRef) (RuntimeStatus, error)
    Stop(context.Context, RuntimeRef, StopMode) error
    DestroyRuntime(context.Context, RuntimeRef) error
}
type TerminalProvider interface {
    Probe(context.Context, RuntimeRef) (TerminalCapabilities, error)
    EnsureServer(context.Context, RuntimeRef) (TerminalRef, error)
    Launch(context.Context, TerminalRef, AgentCommand) (AgentRef, error)
    InspectAgent(context.Context, AgentRef) (AgentStatus, error)
}
type AgentAdapter interface {
    Probe(context.Context, RuntimeRef) (AgentCapabilities, error)
    StartCommand(AgentSpec) (AgentCommand, error)
    ResumeCommand(AgentSpec, NativeSessionRef) (AgentCommand, error)
    CollectSessionRef(context.Context, AgentRef) (NativeSessionRef, error)
    RequestStop(context.Context, AgentRef) error
}
type AccessProvider interface {
    Provision(context.Context, SessionID) (AccessRef, error)
    Reconcile(context.Context, AccessRef, GrantSet) error
    Describe(context.Context, AccessRef) (AccessDescriptor, error)
    Disable(context.Context, AccessRef, DisconnectMode) error
}
```

Pause and VM snapshot are separate optional capability interfaces; do not add a fake 'success' implementation to every backend. The SessionService manages the order and the single-resume rule. The TerminalProvider is not a trusted policy engine.

The Docker client uses an explicit endpoint, API negotiation and a check of the rootless daemon identity. It does not take the ambient `DOCKER_HOST`, `DOCKER_CONTEXT` or the user's Docker config. `Command` is a validated argv/env/cwd; processes are not started by concatenating untrusted text into `sh -c` on the host.

The AccessDescriptor holds the session UUID, host key, endpoint and capabilities, not a ready-made arbitrary SSH configuration. The client generates a safe config from the data. API requests have a request ID, auth principal, expected version and idempotency key. Heartbeat/TTL data do not serve as permission to delete.

Per-session Docker labels use the instance UUID, session UUID and role. The registry and the real runtime must be reconciled before a cleanup. Neither a label nor a name alone gives permission to delete. Do not use verbose remote terminal output as a management message.

## 25. Upgrade, recovery and operational runbook

A manager upgrade keeps a registry migration backup and does not automatically restart running sessions. The CLI/daemon API has compatibility and a clear message for a version mismatch. The administrator updates the root-owned access helper through a plan, not the session agent.

An image/Herdr/provider upgrade is per session, while it is stopped: compatibility preflight, home/workspace backup, pinning the new digest, migration with a record and a smoke resume. Do not roll back only the old image over vendor state that has already been irreversibly migrated; use a consistent backup set.

The existing-home seed is not applied as an overwrite. The VS Code client can add its own server build to the writable home; Smith shows the disk usage, and the cleanup touches only known inactive cache versions. Do not delete the native transcript to free space.

Reconciliation after a `smithd` crash restores runtime observations, access leases and grants from validated state. Do not stop Herdr processes that are still alive because the manager restarted. If Herdr is really gone, report the loss of processes and enable cold/native resume separately.

The runbook must cover: a lost laptop/key; a bad host key; a stale SSH alias; provider auth expiry; corrupt session state; a full partition; OOM; a failed image pull; a failed SSH config reload; a partial create; a failed revoke-disconnect; host reboot and restoring a backup.

Uninstall removes only the Smith services and the approved drop-in configurations. Data stays until an explicit purge. Do not remove the existing Docker, the user's SSH files, global firewall policies, the VPN or all systemd user services.

Installation, doctor and integration tests must distinguish `planned`, `configured`, `verified` and `unsupported`. A README example existing is not evidence that the control is active on the user's Arch host.

## 26. Future VM/microVM backend

> Addendum (30 October 2026): the decision from the second paragraph was made in ADR-0037: QEMU/KVM with passt networking and virtiofs shares, a guest built by a build boot over the official Ubuntu cloud image without Docker on the host, a vsock relay, transient units in the aggregate slice. The reason is full Docker and Compose in the sandbox, not only isolation. Sections 26.1 and 26.2 stay the contract for later capabilities (dynamic memory, snapshot), 26.3 applies as written.

The goal is the same session abstraction with a stronger isolation boundary, not a separate product. The VM gets its own disks, network and resource policy. There is no sharing of the operator's home, the host Docker socket or desktop sockets. Root in the guest is not permission for host integrations.

Firecracker is a candidate for the microVM backend. Before choosing, implement a small spike and compare the complexity of image/network/snapshot management with a minimal QEMU/KVM approach. Choose one backend and write an ADR; do not build Firecracker, QEMU and Kata support at the same time.

### 26.1 CPU and RAM

The number of vCPUs limits guest parallelism, but does not necessarily mean a reservation of physical cores. Configured guest RAM is not the same as the current host RSS, especially without preallocation; still, do not assume that all 'free' guest RAM is automatically returned to the host.

Dynamic memory requires support from the specific VMM, guest kernel/driver and host controller. Firecracker documents memory hotplug and the need for host limits when the guest does not cooperate. Tie the feature to a tested released version; a document existing on the `main` branch is not enough to promise support in every install. [S18]

The first VM version can have a configured memory ceiling without an auto-resize controller. The UI must show the difference: configured/max memory, real host usage and guest pressure. Do not aggressively lower `memory.max` below the active VMM usage as a replacement for balloon/hotplug.

A later memory controller uses thresholds, hysteresis, cooldown and a safe reaction to a failed reclaim. Guest metrics are not enough as an authoritative security signal; the host cgroup is the last boundary.

### 26.2 Snapshot contract

A VM snapshot is a set: memory/state files, a consistent version of every writable disk, a compatibility manifest and the network/runtime identity. Firecracker does not automatically take over the complete disk snapshot lifecycle. Network/vsock connections can be broken on restore. [S12]

Suspend must first bring applications/disks into a defined state, pause the guest in a supported way, record the state and ensure that the corresponding disks no longer change before the snapshot. Use immutable generations and an atomic publication of the complete manifest. Do not combine yesterday's memory with today's disk.

The manifest records the backend/version, host architecture/CPU compatibility, guest kernel, image digest, disk generations, checksums, size, time and the required capabilities. Do not promise a restore on another host/version until it has been tested.

The QEMU qcow2 overlay recipe is not automatically the Firecracker disk format. Firecracker documents a filesystem image approach; the disk format and the snapshot strategy must be backend-specific. [S19]

A snapshot also preserves secrets from RAM. On restore, expired tokens, a time jump, an interrupted API request and a duplicated outside operation are possible. The default is resuming a single instance, not cloning an active conversation into several VMs. Native agent resume stays a necessary recovery path.

Docker checkpoint/CRIU is not the basis of the MVP: Docker still documents it as experimental, with limitations. Do not disable hardening to demonstrate that feature. [S20]

### 26.3 The same remote UX over a VM

Session UUID, native conversation, `/workspace`, `/home/dev`, SSH alias and access policy stay the same abstraction. The VM backend can use SSH inside the guest and restricted host ingress; image/disks and port routing are backend-specific details.

A VM fits a full Docker/Compose inside the guest. Giving the agent the guest Docker socket does not give it the host Docker socket, but gives it control over that VM. So one VM represents one corresponding trust domain.

Migrating a Docker session to a VM is a controlled cold export/import or another explicit procedure, not a transparent migration of live processes. Verify native conversation compatibility, UID/path and state format. Do not promise continuation of open terminal processes across a backend change.

## 27. Implementation plan and delivery order

> Addendum (6 September 2026): the order with M7.5, M8, M8a (auth, AP0-AP5), M8b (ACP, C0-C5), M9 and post-MVP BY0-BY5 is in `plans-and-decisions/IMPLEMENTATION_MILESTONES.md` v1.1.

### 27.1 P0 - Compatibility spikes and security skeleton

First read the existing repo and create `observations/environment.md`. Verify the host/version/cgroup/rootless endpoint, UID mapping and the real limits. Deliver admin changes as a plan until they are approved.

Build small independent spikes: interactive sshd under minimal capabilities; SSH PTY/exec/SFTP as dev; exec relay ingress per ADR-0001 with throughput and latency measurement; UID-based egress rule per ADR-0002 and proxy per ADR-0006; dynamic per-key gateway; headless Herdr start and single-owner resume; pinned default image seed/PATH; laptop VS Code connect.

The output is short ADRs in `docs/plans-and-decisions/`, reports in `docs/observations/`, a tested compatibility matrix and a filled-in image lock. Every unverified assumption has a test and an explicit gate; do not use a fallback that weakens isolation.

### 27.2 P1 - Session core and fake-agent vertical slice

Implement `smith`/`smithd`, a `smith setup` skeleton with a plan/diff and a setup-state drift check, the SQLite registry, an explicit rootless backend, volume ownership, session-init and a deterministic fake agent. Commands: doctor/create/start/list/inspect/stop/destroy/resume. Introduce the per-session lock, policy validation and resource enforcement from the start.

Output: the fake conversation/workspace persist after stop/remove/recreate; two sessions do not share writable state; neither the agent nor the shell has a runtime socket. A manager restart does not destroy a running runtime.

### 27.3 P2 - Remote shell, device keys and an editor-ready environment

Implement SSH identities, grants, the dynamic gateway helper, port lease, verified config/known_hosts export, `ssh`, `code`, `forward` and `start --no-agent`. Include restricted ingress/egress, because remote access is not a reason to leave the network open.

Output: the laptop enters only the approved session through the VPN; the gateway does not run host commands; VS Code changes the same workspace; hostname/port/key injection and a wrong host key are rejected. Device revoke semantics are tested and presented honestly.

### 27.4 P3 - Herdr, real native resume and remote lifecycle

Integrate the Herdr server/pane API, version checks, live attach/detach and the fallback SSH UI. Add the Claude Code and Codex adapters, native ID persist/resume, controlled agent stop/resume and scoped auth. Implement SSH-stdio remote control, remote sync and diagnostics.

The output is the first usable MVP: desktop start -> laptop Herdr attach -> VS Code edit with the agent stopped -> same conversation resume -> session stop/recreate -> same conversation and SSH identity. The remote client can start a stopped session without general host shell permission.

### 27.5 P4 - Stabilization, backup and good everyday UX

Add fault injection, safe export/import, a revocation/lockdown runbook, image upgrades, cache cleanup, stats and a benchmark report. Harden provider auth/recovery for both adapters. A Smith dashboard/TUI is an optional extension, not a replacement for Herdr.

Output: a documented install/update/uninstall procedure, repeatable recovery and a pass of the release test matrix. No manual Docker administration for normal session operations.

### 27.6 P5 - One VM backend, then advanced snapshot/RAM

Choose Firecracker or a minimal QEMU/KVM through a spike/ADR. Implement the same logical session/SSH/Herdr UX, guest Docker and aggregate limits. Only after that add a balloon/hotplug controller and consistent suspend/restore.

Output: the VM profile does not fall back to a container and does not promise an unsupported snapshot. Docker and VM workloads go into the same administrative resource envelope. No simultaneous building of three VM runtime integrations.

**Release gate:** P1 is a technical proof, not a full MVP. The MVP is the end of P3 with the relevant security/resume/access tests. P4 is stabilization for everyday use; P5 is an additional security backend, not a requirement for the first useful tool.

## 28. Acceptance test matrix and negative scenarios

> Addendum (6 September 2026): besides A01-A44, the matrices C01-C48 (`specs/pre-v1-auth/HANDOVER.md` chapter 22), ACP-T001-T055 (the ACP-1.0 package, withdrawn with ADR-0025) and, for post-MVP, BYO01-BYO56 apply.

### 28.1 Basic lifecycle and security tests

| ID | Test | Expected result |
| --- | --- | --- |
| A01 | Start with a wrong/rootful endpoint | Refused before the workload is created |
| A02 | Ask for the host or manager socket from the container | No socket and no reachable API |
| A03 | Read a control private host file | Not accessible; the own workspace is |
| A04 | Session A accesses data or services of B | Access refused |
| A05 | Terminal detach then attach | The same active agent, no new conversation |
| A06 | Stop, remove runtime, resume | The same workspace and provider session ID |
| A07 | Manager crash during provisioning | Reconciliation, no lost identity and no blind deletion |
| A08 | Host reboot | Data stays; an explicit resume succeeds |
| A09 | Missing CPU/memory controller | A clear error, no false 'enforced' label |
| A10 | Controlled memory/PID pressure | Limits hold; the failure is marked, the registry recovers |
| A11 | Direct egress/DNS/IPv6 bypass | Forbidden routes stay unreachable |
| A12 | Corrupt or missing vendor state | No silent new conversation and no workspace deletion |
| A13 | CLI name with a shell/path payload | Validation or safe handling as data |
| A14 | Malicious export symlink/path traversal | No writes outside the approved destination |
| A15 | `gc` and runtime destroy | Persistent data stays without an explicit purge |
| A16 | Agent recklessly asks for Docker/privileged | Policy refuses; nothing changes automatically |
| A17 | Adapter or image upgrade | An explicit procedure and preserved recovery material |
| A18 | Existing host Docker before/after the test | None of its resources changed |

### 28.2 Remote, Herdr and editor acceptance tests

| ID | Test | Expected result |
| --- | --- | --- |
| A19 | Gateway shell, exec and SFTP | All refused; an approved ProxyJump works |
| A20 | Forwarding to an unapproved port/host | Refused on the gateway, also with a key grant for another session |
| A21 | Session port from a LAN/IPv6 fixture | Not reachable; only the approved host loopback ingress works |
| A22 | Device key provisioning | Only the public key in the registry; the private key does not leave the device |
| A23 | Atomic authorized_keys update | A new auth attempt sees the new generation without an agent restart |
| A24 | Stop/destroy-runtime/recreate | The same session host key and pinned known_hosts identity |
| A25 | Rename and port change | UUID/HostKeyAlias the same; sync does not turn off the key check |
| A26 | Wrong host key | Connection refused, no auto-accept fix |
| A27 | SSH PTY/exec/SFTP + Herdr + VS Code UID | Dev UID, NoNewPrivs, zero workload capabilities |
| A28 | Dev changes managed keys/config/host key | Write refused; the private host key is not readable by a dev process |
| A29 | Two devices and a VPN drop | Agent PID/native ID do not change because of detach/reconnect |
| A30 | Herdr client/server version mismatch | No silent restart; fallback or an explicit upgrade |
| A31 | Herdr + Smith cold resume | One primary agent, the exact native ID, works without a first manual attach |
| A32 | VS Code edit then recreate | Workspace/home changes preserved and available again |
| A33 | VS Code with restricted/no-egress | Verified local download/transfer; no policy bypass |
| A34 | Application forwarding | Laptop binds only loopback; cleanup when the connection closes |
| A35 | Pause/unpause | Pause freezes SSH; unpause brings the runtime back with a reconnect where needed |
| A36 | Agent-only stop/resume | SSH and the editor stay alive; the conversation continues without a reset |
| A37 | Remote control authorization | A gateway/session key does not give Smith admin access |
| A38 | Remote resume of a stopped session | An authorized CLI brings it up through the control channel, without a host shell |
| A39 | Revoke with active SSH channels | Future auth refused; session-level `--disconnect` through the relay terminates that session's live gateway connections; per-key status is not falsely marked as revoked |
| A40 | Old port goes to another session | The old alias refused by the host-key check |
| A41 | `start --no-agent`, `ssh`, `code` | No implicit primary agent start/resume |
| A42 | Malicious key/config/hostname input | No option/newline/command injection and no unapproved grant |
| A43 | Portable import/fork | New session and SSH identity; no duplicated live identity |
| A44 | Image seed over an existing home | Does not overwrite state, toolchains or user changes |

Unit tests cover the state machine, policy merge, key parsing, config generation, path validation, secret redaction, locks/idempotency and migrations. The integration suite uses a real dedicated rootless daemon, OpenSSH and Herdr with fixture sessions. Real provider tests are a separate opt-in because of authentication and cost.

Fault injection includes disk full, OOM, a failed pull, a crashed manager/Herdr, an invalid access manifest, an expired token, a stale port lease, a stop timeout, a failed SSH reload, a double start and an interrupted export. Do not run uncontrolled memory/fork stress on the desktop; first verify the test boundaries.

For the VM phase add snapshot disk/state mismatch, checksum/CPU/version incompatibility, simultaneous restore of the same identity, token expiry and a failed memory reclaim. A suspend test is not the same as a Docker pause test.

Every test records the result `pass/fail/skipped/unsupported`, versions, profile and relevant observations. Skipped does not count as a security pass. Negative tests use their own fixture resources; the existing host Docker state is captured before/after and not changed.

## 29. Definition of Done

The first usable version repeats the complete desktop/laptop workflow without manually changing Docker containers, copying private keys or turning off the SSH check. The relevant A01-A44 tests pass; deviations are explicit release limitations, not silently skipped tests.

**Persistence evidence:** the native conversation ID and the workspace hash/status match before and after a recreate. Prove separately that Herdr live reconnect and cold resume are different mechanisms. The SSH host identity persists independently of the runtime ID.

**Security evidence:** the agent/SSH shell/VS Code do not see the runtime socket or private host files; the gateway gives neither a shell nor arbitrary forwarding; managed auth cannot be changed from the dev UID; the effective cgroup and network match the declaration. The shared-kernel limitation stays documented.

**Remote evidence:** the laptop can both attach to a running session and start a stopped session through the approved control channel. Key revocation, a VPN drop and a version mismatch have understandable consequences and recovery.

**Delivery:** source, automated tests, pinned image recipes/lock, bootstrap diff/runbook, systemd and sshd templates, config schema without secrets, threat model, user quickstart, backup/restore/update/uninstall procedures and benchmark commands/results.

**Limit of claims:** in the release notes list the actually tested versions of the host, Docker/RootlessKit, OpenSSH, Herdr, the agent and VS Code. Do not present this project document, a mock test or a generated config as confirmation of an install on the user's host.

## 30. Initial brief for the coding agent

Read `HANDOVER.md` and `IMPLEMENTATION_PLAN.md`. This handover is the authoritative specification, and the shorter plan is the operational map. The product is called Smith; the binaries are `smith` and `smithd`. Command names are plain and clear. Do not introduce new Matrix terms.

First review the existing repo and environment without destructive changes. Do not change the existing host Docker, firewall, SSH config, system users or VPN without the operator's approval. If admin changes are needed, create a verifiable plan/diff and continue work on the code and tests that do not require those changes.

Start with P0 and the smallest P1 vertical slice: dedicated rootless endpoint, fake agent, persistent workspace/home, create/start/stop, runtime removal and resume. In parallel isolate the largest P0 risks into small tests: sshd capabilities/UID, internal-network SSH ingress, Herdr headless start and a single owner of cold restore.

Then go to P2 and then P3. SSH, public-key provisioning, pinned host identities, VS Code and Herdr are not vague 'later' features: they make up the usable MVP. The remote admin channel is separate from gateway/session access. Do not try to bring up a stopped session through its stopped sshd.

First write the invariant tests: no runtime/manager socket in the sandbox; the ambient Docker context is ignored; volumes and the native ID persist; the gateway does not run host commands; dev processes have no service capabilities; Herdr and Smith do not start a duplicate conversation.

Do not solve compatibility through `--privileged`, host network, mounting the Docker socket, a global seccomp disable, SSH password login, disabled host-key checking or an unverified installer. Do not assume that `PermitTTY no` is a sufficient restriction or that an authorized key update automatically terminates old connections.

After every vertical slice leave: what works, what was really tested, exact versions, test output/evidence, remaining risks and the next concrete task. Do not present the fake adapter as real-provider resume evidence. Do not block progress with questions about cosmetics or the future VM backend.

**First demo without API cost:** the fake session continues the same identity after a recreate; a laptop-style SSH client comes in through the forwarding-only gateway; VS Code or an equivalent SSH exec changes the same workspace as dev; an active Herdr terminal survives a client detach. Only then add the real provider adapters, Claude Code and Codex, then pause and advanced recovery.

## 31. Primary sources and status of project decisions

Documentation references: 5 September 2026. The technical contracts must also be verified on the versions chosen during implementation. The specification does not require blindly following future `latest` or GitHub `main` content. During implementation record the tested versions and where possible pin the documentation commit. The numeric resource profiles and project decisions in this document are proposals for implementation and testing, not benchmark results.

[S1] Docker: Rootless mode. Architecture, prerequisites and the separate rootless daemon.
`https://docs.docker.com/engine/security/rootless/`

[S2] Docker: Engine security, daemon attack surface. Why access to the daemon API implies broad administrative authority.
`https://docs.docker.com/engine/security/`

[S3] Docker: Rootless tips. User service, lingering and prerequisites for cgroup resource control.
`https://docs.docker.com/engine/security/rootless/tips/`

[S4] Linux kernel: Control Group v2. Semantics of the CPU weight and memory high/max mechanisms.
`https://www.kernel.org/doc/html/latest/admin-guide/cgroup-v2.html`

[S5] systemd: Resource control. Hierarchical CPUWeight and MemoryHigh/MemoryMax.
`https://www.freedesktop.org/software/systemd/man/255/systemd.resource-control.html`

[S6] Docker: Resource constraints. Default limits, memory, swap and CPU options.
`https://docs.docker.com/engine/containers/resource_constraints/`

[S7] Docker: Rootless troubleshooting. RootlessKit network drivers and performance/security differences.
`https://docs.docker.com/engine/security/rootless/troubleshoot/`

[S8] Docker: Volumes. Persistence, data access and the difference from the writable layer.
`https://docs.docker.com/engine/storage/volumes/`

[S9] OpenAI: Codex CLI and developer commands. Native session resume.
`https://learn.chatgpt.com/docs/codex/cli`
`https://learn.chatgpt.com/docs/developer-commands?surface=cli`

[S10] OpenAI: Advanced configuration. CODEX_HOME, config/state and credential locations.
`https://learn.chatgpt.com/docs/config-file/config-advanced`

[S11] Anthropic: Claude Code sessions and SDK sessions. Native resume and session state.
`https://code.claude.com/docs/en/sessions`
`https://code.claude.com/docs/en/agent-sdk/sessions`

[S12] Firecracker: Snapshot support. Memory/state/disk responsibilities and restore limitations.
`https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md`

[S13] Git: git-worktree. Shared repository metadata and the linked worktree model.
`https://git-scm.com/docs/git-worktree`

[S14] Git: git-config. Filter/helper/external command options to take into account when the host processes a repository.
`https://git-scm.com/docs/git-config`

[S15] Firecracker: Specification. Conditions for the published minimal-overhead and boot/compute figures.
`https://github.com/firecracker-microvm/firecracker/blob/main/SPECIFICATION.md`

[S16] Docker: Seccomp security profiles. An additional syscall filtering layer.
`https://docs.docker.com/engine/security/seccomp/`

[S17] Docker: Network create and bridge driver. Internal networks and network isolation.
`https://docs.docker.com/reference/cli/docker/network/create/`
`https://docs.docker.com/engine/network/drivers/bridge/`

[S18] Firecracker: Memory hotplug. Virtio-mem configuration, guest cooperation and host limits.
`https://github.com/firecracker-microvm/firecracker/blob/main/docs/memory-hotplug.md`

[S19] Firecracker: Rootfs and kernel setup. Backend-specific kernel/filesystem image requirements.
`https://github.com/firecracker-microvm/firecracker/blob/main/docs/rootfs-and-kernel-setup.md`

[S20] Docker: Checkpoint. Experimental status and known limitations.
`https://docs.docker.com/reference/cli/docker/checkpoint/`

[S21] OpenSSH: sshd_config and sshd. Authentication, AuthorizedKeysCommand, MaxSessions, authorized_keys options and forwarding policy.
`https://man.openbsd.org/sshd_config`
`https://man.openbsd.org/sshd`

[S22] Herdr: CLI reference and Socket API. Headless server, pane/agent commands and the structured interface.
`https://herdr.dev/docs/cli-reference/`
`https://herdr.dev/docs/socket-api/`

[S23] Herdr: Persistence and remote access. SSH modes, version matching and remote install behavior.
`https://herdr.dev/docs/persistence-remote/`

[S24] Herdr: Session state and restore. Live persistence, layout restore, native restore and handoff limitations.
`https://herdr.dev/docs/session-state/`

[S25] OpenSSH: ssh_config. ProxyJump, HostKeyAlias and the host-key check.
`https://man.openbsd.org/ssh_config`

[S26] Docker: Container pause. Freezer and pause semantics.
`https://docs.docker.com/reference/cli/docker/container/pause/`

[S27] Docker: Port publishing. Loopback bind, routable ports and the historical localhost warning.
`https://docs.docker.com/engine/network/port-publishing/`

[S28] Ubuntu: 26.04 LTS release notes and published images.
`https://documentation.ubuntu.com/release-notes/26.04/`
`https://en.releases.ubuntu.com/releases/releases/26.04/`

[S29] VS Code: Remote Development with Linux. Glibc and SSH prerequisites.
`https://code.visualstudio.com/docs/remote/linux`

[S30] mise: Shims and configuration. Noninteractive tool lookup and project-scoped configuration.
`https://mise.jdx.dev/dev-tools/shims.html`
`https://mise.jdx.dev/configuration.html`

[S31] VS Code: Remote Development using SSH. Server install, local download/transfer and forwards.
`https://code.visualstudio.com/docs/remote/ssh`

[S32] Herdr: Install. Official installer, mise, GitHub release assets and SHA-256 from the release manifest.
`https://herdr.dev/docs/install/`

[S33] Docker: static binaries and the rootless extras tarball; the `docker-ce-rootless-extras` package in the official deb/rpm repository.
`https://download.docker.com/linux/static/stable/x86_64/`
`https://docs.docker.com/engine/install/binaries/`

**Project decisions, not upstream guarantees:** the name Smith, the split of host accounts, the single cold-resume owner, the image family, the initial resource numbers, the port pool, the phase plan and the acceptance criteria represent this design. Pinning exact versions and host compatibility are mandatory P0 results, not claims that setup is already implemented.

