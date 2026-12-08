<div align="center">

<img src="packaging/desktop/io.github.darkodemic.SmithDesktop.svg" alt="Smith" width="96" height="96">

<h1>Smith</h1>

**Persistent, isolated sandboxes for coding agents, on your own Linux workstation.**

[![CI](https://github.com/darkodemic/smith/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/darkodemic/smith/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/darkodemic/smith?include_prereleases&sort=semver)](https://github.com/darkodemic/smith/releases)
[![Go version](https://img.shields.io/github/go-mod/go-version/darkodemic/smith)](go.mod)
[![License](https://img.shields.io/github/license/darkodemic/smith)](LICENSE)

[Quick start](#quick-start) · [How it works](#how-it-works) · [Documentation](#documentation) · [CLI reference](docs/CLI_CHEATSHEET.md) · [Changelog](CHANGELOG.md)

</div>

---

Smith gives a coding agent a machine of its own. You hand it a repository and a task; the agent works in an isolated sandbox with its own credentials, network policy and resource budget, pushes a branch and opens a pull request. You attach when you want to look, and the sandbox is still there tomorrow, with the same conversation.

```sh
cd ~/Projects/my-repo
smith up --task "fix the flaky test"
```

> [!NOTE]
> Smith is **pre-1.0**. The first public version is 0.2.0, preceded by release candidates (`v0.2.0-rc.N`). It runs on one Linux host, x86-64. See [Project status](#project-status) for what is verified and what is not.

## Why Smith

An agent that works on its own needs to run commands without asking for each one. On your own machine that means it can read your SSH keys, your browser profile and every other repository you have. Smith moves the agent somewhere it can be left alone:

- **The sandbox is the boundary, not the prompt.** Agents start without permission dialogs, because the sandbox, the egress proxy and the resource budget bound what they can do.
- **Credentials stay on the host.** Model and git credentials live in a secret store, are granted per project, and reach a sandbox as root-staged files, never through the container's environment or a command line. The secrets of an agent setup are the one exception by design: they reach the agent's own process environment.
- **The network is closed by default.** A sandbox reaches the internet only through one proxy with a host and port allowlist, and every request is logged with the sandbox's name.
- **Work survives.** A sandbox outlives its container: stop it or reboot the host, and `smith resume` continues the same conversation on the same data. `smith upgrade` moves it to a newer image.

## Features

**Sandboxes**

- Rootless Docker containers by default, or QEMU/KVM virtual machines with their own Docker daemon for work that needs one.
- Each sandbox has its own workspace and home volumes, SSH identity, egress token and cgroup budget.
- Full lifecycle: `create`, `start`, `stop`, `resume`, `pause`, `upgrade`, `export`, `import`, `destroy`.

**Agents**

- Claude Code and Codex, with a claude.ai or ChatGPT subscription login, or a gateway key (the provider's API or a gateway such as LiteLLM).
- Hands-off tasks: `--task` is the agent's first prompt; it clones, works, pushes and opens the pull request.
- Your instructions, skills, hooks and MCP servers in every sandbox, published as versioned agent setups.
- Git through a forge token per project, for GitHub, GitLab or a self-hosted forge; on GitHub and GitLab the sandbox signs its commits and tags with a key of its own.

**Access**

- `smith attach` for the agent's terminal, `smith ssh` for a shell, `smith code` for VS Code Remote-SSH.
- `smith put`, `smith get` and `smith forward` for files and ports, all over an SSH relay with a pinned host key per sandbox.
- Remote workstations: run the same commands from a laptop against a workstation, over an SSH control channel with no listening port.
- An optional desktop application, `smith-desktop`, over the same control channel as the command line.

**Operations**

- `smith install` plans every change to the host, shows the plan with its hash, and applies only what you approved. `smith uninstall` takes it off again.
- A sandbox image built on your machine from a lock file that pins every external component, with a daily refresh for the fast-moving ones.
- `smith doctor` checks the host, the services, the image and the configuration.
- `--json` and `--non-interactive` on every command, for scripts.

## Quick start

### Requirements

- Linux on x86-64 with systemd and nftables.
- Root once, for the install step you approve. Everything else runs as you.
- A Claude or ChatGPT subscription, or an API or gateway key.

`smith install` plans the packages the host still needs (rootless Docker and its helpers) for your distribution; on some distributions you add Docker's package repository first. The reference host runs Arch Linux; the installer also knows Debian, Ubuntu, Fedora, openSUSE and the RHEL family, which have not been tested on clean machines yet. The details per distribution are in [the quickstart runbook](docs/runbooks/quickstart.md).

### Install

A release is a tarball with the binaries already built, so the host needs neither Go nor a checkout. Download `smith-VERSION-linux-amd64.tar.gz` and `SHA256SUMS` from the [Releases page](https://github.com/darkodemic/smith/releases) (`gh release download vVERSION --repo darkodemic/smith` fetches both), then:

```sh
sha256sum -c SHA256SUMS                      # the download is whole
tar -xzf smith-VERSION-linux-amd64.tar.gz    # extracts into smith-VERSION/
cd smith-VERSION
bin/smith install                            # one command; sudo is asked for the root step only
```

Run as yourself at a terminal, `bin/smith install` does the whole installation: the plan, the root step through `sudo` once you approve it, your SSH key and its registration, the sandbox image, and `smith doctor` at the end. Keep the extracted directory; later runs of `bin/smith install`, for example to rebuild the image, are made from it.

> [!IMPORTANT]
> `SHA256SUMS` tells a damaged download from a whole one. It does not prove who published the release: releases are not signed yet.

To install from a checkout instead, see [Building from source](#building-from-source).

### Your first sandbox

```sh
smith auth add claude-work                 # once per account: sign in to claude.ai
smith auth add --type git-forge            # once per forge: a token the agent pushes with
cd ~/Projects/my-repo && smith init        # once per repository: project, grants, folder binding
smith up --task "fix the flaky test"       # a new sandbox (my-repo-1), a new conversation, attached
```

`smith up` carries the folder's git checkouts into the sandbox from their local state, uncommitted changes included, before the agent starts. From there:

```sh
smith list                                 # the project's sandboxes
smith attach 1                             # back to a sandbox; a stopped one is resumed first
smith up review-x                          # a second sandbox next to it; without --task the agent waits
smith fetch 1                              # the agent's commits into refs/remotes/smith-my-repo-1/
smith stop 1                               # data and identities stay
smith destroy 1 --purge                    # remove the sandbox and its data
```

Every command, argument and flag is in the [CLI reference](docs/CLI_CHEATSHEET.md).

## How it works

```mermaid
flowchart LR
    subgraph host["workstation"]
        CLI["smith CLI<br/>your account"]
        D["smithd<br/>runtime account"]
        E["smith-egress<br/>proxy, allowlist, audit log"]
        R["registry<br/>SQLite, secret store"]
        CLI -->|"control socket"| D
        D --> R
    end
    subgraph sb["sandbox: rootless container or VM"]
        I["session init<br/>sshd, terminal, agent"]
        A["agent<br/>Claude Code or Codex"]
        I --> A
    end
    D -->|"backend API"| I
    A -->|"HTTPS through the proxy"| E
    E --> F["git forge, model API"]
    CLI -->|"SSH relay, pinned host key"| I
```

The `smith` command talks to the daemon `smithd` over a Unix socket. The daemon runs under an account of its own, keeps the registry and the secret store, and drives the backend that runs the sandboxes. Nothing in a sandbox can reach the network except through `smith-egress`, and you reach a sandbox only through an SSH relay whose host key is pinned.

| Term | Meaning |
| --- | --- |
| **Workspace** | A trust domain, company or personal, that holds credentials. |
| **Project** | A product: an ordered set of repositories and the credentials it may use. |
| **Sandbox** | One isolated environment with its own data, identity and policy. |
| **Runtime** | The disposable container or virtual machine of a sandbox. |
| **Conversation** | The agent's own session, which survives the runtime. |

[`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) is the full overview, and every decision behind it is recorded as an ADR under [`docs/plans-and-decisions/`](docs/plans-and-decisions/README.md).

## Documentation

| Document | What it is for |
| --- | --- |
| [Quickstart](docs/runbooks/quickstart.md) | The install on one host and the first sandbox, step by step. |
| [CLI reference](docs/CLI_CHEATSHEET.md) | Every `smith` command with its arguments and flags. |
| [Auth profiles](docs/runbooks/auth-profiles.md) | Model and git credentials: adding, granting, rotating, revoking. |
| [Agent setups](docs/runbooks/agent-setup.md) | Your instructions, skills, hooks and MCP servers in every sandbox. |
| [VM backend](docs/runbooks/vm-backend.md) | Sandboxes as QEMU/KVM guests with their own Docker. |
| [Image refresh](docs/runbooks/image-refresh.md) | How the sandbox image follows new releases of the agents. |
| [Recovery and lifecycle](docs/runbooks/recovery-and-lifecycle.md) | Recovery, upgrade, uninstall and a lost device. |
| [Architecture](docs/ARCHITECTURE.md) | The object model, the components and the invariants. |

[`docs/README.md`](docs/README.md) is the index of everything else, including the decisions and the recorded evidence.

## Project status

Smith is developed against official upstream documentation and checked on a real host before something is recorded as done. [`docs/observations/acceptance.md`](docs/observations/acceptance.md) says what is verified, ID by ID, and [`CHANGELOG.md`](CHANGELOG.md) lists what a version holds and what it still lacks. The gaps that matter most today:

- One host, Linux on x86-64. An install on clean machines of distributions other than Arch Linux has not been tested.
- Releases are not signed.
- Versions stay 0.x for now, and a 0.x version may break an upgrade; a break is announced in the changelog.
- The macOS build of the `smith` client and the macOS and Windows builds of the desktop application compile and were never run there.

## Building from source

The toolchain is pinned in `mise.toml` and `go.mod`; the entry points are tasks in `Taskfile.yml`, run with [go-task](https://taskfile.dev). With [mise](https://mise.jdx.dev) installed and activated in the shell:

```sh
mise install          # Go, go-task, the linters and lefthook at the pinned versions
task build            # static binaries into bin/: smith, smithd and the helpers
bin/smith install     # the same install as from a release
```

A source tree whose image helpers changed since the last release is refused by the image step, and the message names the way on: `bin/smith install --allow-unpinned-helpers` builds a development image, which carries a label that says so.

<details>
<summary>The other tasks</summary>

```sh
task hooks            # once per clone: git hooks that run lint and build before a commit, tests and govulncheck before a push
task lint             # golangci-lint
task test             # go test -race ./...
task vuln             # govulncheck
task integration      # integration tests against a development rootless Docker daemon
task desktop-build    # the desktop application, into bin/smith-desktop
task --list           # every task with a one-line description
```

For scripts the install steps stay separate: `smith install --plan`, `sudo smith install --apply --approved <hash>`, `smith install --only client`, `smith install --only image`, `smith doctor`.

</details>

<details>
<summary>Repository map</summary>

| Path | Content |
| --- | --- |
| `cmd/` | `smith`, `smithd`, `smith-egress`, `smith-imagebuild`, in-container and relay helpers |
| `internal/` | the implementation: `sandbox` (lifecycle), `auth` and `project` (credentials and grants), `network/egress` (proxy), `setup` (host planner), `backend/docker`, `agent/*` adapters, `store` (registry) |
| `desktop/` | the desktop application, a Go module of its own |
| `images/` | sandbox image recipes and the component lock file |
| `packaging/` | systemd units and sshd templates the setup planner renders |
| `tests/integration/` | integration tests against the development daemon |
| `tools/` | development tools that ship with nothing |
| `docs/` | specification, architecture, ADRs, runbooks, recorded evidence; [`docs/README.md`](docs/README.md) is the index |

</details>

[`docs/runbooks/dev-quickstart.md`](docs/runbooks/dev-quickstart.md) describes a development setup, and [`docs/runbooks/release.md`](docs/runbooks/release.md) how a release is cut.

## Contributing

Contributions are welcome: bug reports, fixes, documentation and features. [`CONTRIBUTING.md`](CONTRIBUTING.md) says how to build and test, which project rules a change follows, and how it is proposed, reviewed and licensed.

## Security

Smith is a security boundary. Report a vulnerability privately, as [`SECURITY.md`](SECURITY.md) describes, not in a public issue. The same file says what the isolation promises and what is out of scope.

Account rotation between claude.ai logins is off by default. It is in a gray zone of Anthropic's terms of use, and Smith warns when you turn it on; you use it at your own risk.

## License

Copyright 2026 Darko Demić. Smith is licensed under the Apache License, Version 2.0; see [`LICENSE`](LICENSE). Every dependency is under a permissive license (BSD-3-Clause, MIT or Apache-2.0).
