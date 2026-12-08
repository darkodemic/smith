# Smith: architecture overview

Smith keeps persistent environments for coding agents on one Linux workstation. The agent runs in an isolated sandbox under a separate system account, the conversation survives a daemon restart and a host reboot, and the operator reaches it through a Herdr terminal, SSH or VS Code Remote SSH. What runs inside the sandbox cannot poke around the host; that is the posture everything else starts from.

This document is an overview. The starting specification is `HANDOVER.md` (version 2.1 of 5 September 2026, not updated since; ADRs and code comments cite its chapters), and the reasons for individual decisions are in `plans-and-decisions/ADR-*.md`. Where this text and the spec diverge, the code is the authority.

## 1. Glossary and object model

The word "session" is deliberately not used for our thing, because the agent has its own (ADR-0015).

| Term | What it is | Who creates it |
| --- | --- | --- |
| **workspace** | a company or a personal domain: trust, auth profiles and grants | operator |
| **project** | one product: a set of repositories, a default agent and policy | operator |
| **sandbox** | one instance: an isolation boundary with its own volumes, egress identity, SSH endpoint and budget | operator, through `smith create` |
| **runtime** | the container or microVM the sandbox currently runs in; disposable | `smithd` |
| **conversation** | the agent's native conversation, what continues on resume | agent |
| **subagent** | everything the agent starts inside the conversation | agent |

```mermaid
flowchart TD
    W["workspace: company"] --> P["project: product"]
    P --> S["sandbox: isolation boundary"]
    S --> R["runtime: container or microVM"]
    R --> C["conversation"]
    C --> A["subagents"]
```

A sandbox **outlives** its runtime: `smith destroy` removes the container but keeps the volumes, the identity and the conversation, so `smith start` creates a new runtime over the same data. Workspace and project as objects in the registry do not exist yet; today a project carries only a name, a trust domain and grants, and the set of repositories is a proposal from ADR-0015.

## 2. Host picture

No agent process gets the Docker socket or the Smith control socket. Jobs are split across accounts without a login shell, and the operator enters the control channel through membership in the group `smith-control`.

```mermaid
flowchart LR
    OP["operator (alice)<br/>smith CLI"] -->|"unix socket, SO_PEERCRED"| SD

    subgraph host["host, outside the sandbox"]
        SD["smithd<br/>uid smith-runtime, gid smith-control"]
        EG["smith-egress<br/>uid smith-egress"]
        RL["smith-ingress relay<br/>transient unit per sandbox"]
        NFT["nftables: smith_egress, smith_ssh"]
    end

    subgraph slice["user-956.slice"]
        DD["rootless dockerd"]
        CT["sandbox runtime"]
    end

    SD -->|"private Docker API"| DD
    DD --> CT
    SD --> RL
    RL -->|"loopback port from the pool"| CT
    CT -->|"HTTP_PROXY"| EG
    NFT -.->|"enforces"| CT
```

| Account | UID | Job |
| --- | --- | --- |
| `smith-runtime` | 956 | owner of the rootless dockerd and all runtimes; `smithd` runs under it too |
| `smith-gateway` | 955 | SSH gateway for clients, only `permitopen` to the relay port |
| `smith-operator` | 954 | remote control channel, forced command `smith-control-stdio` |
| `smith-access` | 953 | reads the access manifest for `AuthorizedKeysCommand`, nothing more |
| `smith-egress` | 952 | forward proxy, the only way out |
| group `smith-control` | 951 | who may use the control socket |

## 3. Components

| Program | Runs as | Job |
| --- | --- | --- |
| `smith` | operator | CLI; everything except `install`, `uninstall` and `doctor` goes through the daemon |
| `smithd` | smith-runtime | registry, policy, lifecycle, control socket |
| `smith-egress` | smith-egress | CONNECT and plain HTTP proxy with an allowlist or `public` mode |
| `smith-ingress` | smith-runtime | relay from the host loopback to sshd in the sandbox, one per sandbox |
| `smith-authorized-keys` | smith-access | resolves keys from the published manifest |
| `smith-control-stdio` | smith-operator | forced command that carries the control protocol over SSH |
| `smith-session-init` | dev in the sandbox | supervisor inside the runtime: sshd, Herdr, agent |

Backends: rootless Docker is the only real one, plus `fake` for tests. The profile `vm-isolated` exists as a value but both the policy and the Docker backend explicitly refuse it; it never falls back to a container. A QEMU/KVM backend for that profile is being built per ADR-0037 (design adopted on 30 October 2026).

## 4. Three paths through the system

### 4.1 Control path

```mermaid
sequenceDiagram
    participant CLI as smith
    participant SD as smithd
    participant ST as registry (SQLite)
    participant BE as rootless Docker
    CLI->>SD: sandbox.create / start / stop
    SD->>SD: authorization by SO_PEERCRED and group
    SD->>ST: lock, operation journal, record
    SD->>BE: provision, mount volumes, start
    SD-->>CLI: progress, then result
```

The registry is the authority, not the state the agent writes in the workspace. Every operation goes through a per-sandbox lock and is written to the operation journal, so an interrupted operation leaves a trace.

### 4.2 Entering the sandbox

```mermaid
flowchart LR
    C["client: terminal, VS Code"] -->|"SSH, private network"| G["host sshd<br/>smith-gateway, permitopen"]
    G --> R["relay 127.0.0.1:22100-22999"]
    R --> S["sshd in the sandbox<br/>pinned host key"]
```

The sandbox endpoint never listens on a LAN address, only on the host loopback. The relay is a transient unit in the user manager of the account `smith-runtime`, so a `smithd` restart does not drop live connections (ADR-0001, ADR-0008).

Files travel over the same SSH channel: `smith put` and `smith get` drive `sftp` through the sandbox alias, with path rules on the CLI side and a metadata record in the registry (ADR-0016). Code comes in another way: the project's repositories are cloned **from the sandbox**, through the egress proxy, at the first start; the git token arrives as a staged tmpfs file `/run/smith-git/credential` that `smithd` writes through exec before the clone and before the agent, and the `smith-git-credential` helper and the `gh` shim read it (ADR-0015). Nothing from the operator's disk is mounted.

### 4.3 Going out to the network

```mermaid
flowchart LR
    A["process in the sandbox"] -->|"HTTP_PROXY with a token"| P["pasta: 10.0.2.2"]
    P --> E["smith-egress on the host loopback"]
    E -->|"allowlist or public mode"| I["internet"]
    A -.->|"everything else"| D["nftables: drop"]
```

The sandbox has no DNS: its `/etc/resolv.conf` points at its own loopback and fails within milliseconds, and the proxy resolves names. The per-sandbox token is an audit identifier, not a credential: it says who asked, it opens nothing the allowlist would not give anyone. Private, loopback and metadata addresses are refused in both modes. Every decision goes to the proxy's audit log; `smith egress log NAME` shows a sandbox's records, refusals with their reason.

## 5. Lifecycle

```mermaid
stateDiagram-v2
    [*] --> NEW
    NEW --> PROVISIONING: create
    PROVISIONING --> STOPPED
    STOPPED --> STARTING: start
    STARTING --> RUNNING
    RUNNING --> PAUSING: pause
    PAUSING --> PAUSED
    PAUSED --> RUNNING: unpause
    RUNNING --> STOPPING: stop
    STOPPING --> STOPPED
    STOPPED --> STOPPED: destroy (runtime removed, data stays)
    STOPPED --> DELETED: destroy --purge
    FAILED --> DELETED: destroy --purge
    RUNNING --> FAILED: fail
    FAILED --> STARTING: start
    FAILED --> STOPPED: recover
```

`ARCHIVED` exists in the transition table (`RuntimeMachine`), but no command produces it today: `destroy` without `--purge` removes the runtime and leaves the sandbox in `STOPPED`, `--purge` deletes it. Every runtime state write goes through the table (`transitionRuntime`); the only direct write is observational, in reconcile. The table also has `abort` (a start whose preflight failed goes back to STOPPED, a pause the backend refuses to RUNNING) and `vanished` (the runtime is gone, the sandbox is STOPPED from any state); `stop` is accepted from PROVISIONING, PAUSING and STOPPING too. Agent and access state are written the same way through their own tables (`AgentMachine`, `AccessMachine`): a launch failure before the process exists records FAILED from any state, a stop that a busy agent refuses returns RUNNING, every start provisions access again (T-0017).

Three states are kept separately and that is deliberate: runtime state, agent state and access state. Runtime `RUNNING`, agent `STOPPED`, access `READY` is a normal editor-only sandbox. The number of open connections is an observed metric, not an ownership condition.

## 6. Where state lives

| What | Where | Owner |
| --- | --- | --- |
| registry, journal, locks | `/var/lib/smith/registry.sqlite` | smith-runtime |
| identities, access manifest, secrets, blobs | `/var/lib/smith/{identities,access,secrets,blobs}` | smith-runtime, with a group per purpose |
| sandbox workspace, home, cache | Docker volumes with the sandbox label | smith-runtime |
| egress tokens | `/run/smith/egress-tokens`, setgid smith-egress | smith-runtime writes, smith-egress reads |
| egress audit log | `/var/log/smith/egress-audit.jsonl` and its rotations; the directory is 2750 with the setgid bit, files 0640 | smith-egress writes, smithd reads through the group smith-control for `smith egress log` (ADR-0006, addendum of 23 November 2026) |
| MCP gateway socket (ADR-0025 D10) | `/run/smith/egress-tokens/mcp-gateway.sock`, 0660 | smithd listens, smith-egress connects for `http://mcp.smith.internal/NAME` |
| agent setup revisions and OAuth grants | `/var/lib/smith/setups/`, the `agent_setup*` tables in the registry, tokens in the secret store | smith-runtime |
| configuration and allowlist | `/etc/smith/` | root, see the ADR-0004 addendum |
| setup-state and installation manifest | `/var/lib/smith-setup/setup-state.json` (root-only directory) | root |

## 7. Invariants that must hold

- From the sandbox there is no Docker socket, no control socket, no writing on the host.
- Egress from the sandbox exists only through the proxy; nftables drops everything else, including the relay ports of other sandboxes.
- A secret does not go into argv, into the container's `Config.Env`, into the journal or into Herdr text. The agent's credential arrives in its process environment, not in the container environment.
- Isolation exists between sandboxes, never inside one: everything inside shares files, credentials, network and fate.
- Root is needed exactly once, for `smith install --apply` after a reviewed and hashed plan.
- The agent never decides about security: what it writes in the workspace is not an authority.
- Claude Code's managed settings in the image (`/etc/claude-code/`) are part of the trust boundary: they sit above the snapshot smithd pins, so the launch reads them before starting and refuses a key that would override the pin (T-0026); they get into the image only from the repository, and `smith doctor` compares the digest of the file in the image with the copy from the repository and with `--deep` checks that there are no drop-in files next to it (T-0025).

## 8. What is not there yet

- The `vm-isolated` profile: declared, refused, without a fallback to a container; QEMU/KVM backend being built (ADR-0037).
- A local repository as a source (`--repo PATH`, the sandbox as a git remote over SSH) and GitHub App tokens: P2 and P3 from ADR-0015.
- Workspace as a full object in the registry: P3 from ADR-0015.
- File transfer for a stopped sandbox: the rest of F2 from ADR-0016 (`export` and `import` moved to chunked transfers on 30 November 2026, finding #86).

## 9. Where to go next

| Topic | Source |
| --- | --- |
| starting specification (version 2.1, not updated since) | `HANDOVER.md` |
| entering the sandbox and the relay | ADR-0001, ADR-0008 |
| egress and proxy | ADR-0002, ADR-0006, ADR-0009 |
| where smithd runs | ADR-0003 |
| distribution, setup, configuration | ADR-0004, ADR-0013, ADR-0014 |
| agent adapters and auth | ADR-0005, ADR-0010, ADR-0011, ADR-0012 |
| glossary and how repositories come in | ADR-0015 |
| day-to-day work | `runbooks/quickstart.md`, `CLI_CHEATSHEET.md` |
