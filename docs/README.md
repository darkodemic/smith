# Documentation

The documents of Smith, sorted by who reads them. The install and the first sandbox are in the [`README.md`](../README.md) of the repository; this page says where everything else is.

## Using Smith

| Document | What it is for |
| --- | --- |
| [`runbooks/quickstart.md`](runbooks/quickstart.md) | The install on one host and the first sandbox, step by step, with what to check after each step. |
| [`CLI_CHEATSHEET.md`](CLI_CHEATSHEET.md) | Every `smith` command with its arguments and flags. |
| [`runbooks/auth-profiles.md`](runbooks/auth-profiles.md) | Model credentials: adding a profile, rotation, disabling and revoking one. |
| [`runbooks/agent-setup.md`](runbooks/agent-setup.md) | Your instructions, skills, agents, hooks and MCP servers in every sandbox. |
| [`runbooks/vm-backend.md`](runbooks/vm-backend.md) | A sandbox as a QEMU/KVM guest instead of a container. |
| [`runbooks/image-refresh.md`](runbooks/image-refresh.md) | How the sandbox image follows new releases of the agents and the terminal. |
| [`runbooks/recovery-and-lifecycle.md`](runbooks/recovery-and-lifecycle.md) | Recovery, upgrade, uninstall and a lost device. |
| [`ARCHITECTURE.md`](ARCHITECTURE.md) | The overview: the object model, the host picture, the components, where state lives and the invariants that must hold. |

## Working on Smith

| Document | What it is for |
| --- | --- |
| [`../CONTRIBUTING.md`](../CONTRIBUTING.md) | How a change gets in: the setup, the git hooks, the project rules and the pull request. |
| [`runbooks/dev-quickstart.md`](runbooks/dev-quickstart.md) | A development setup on one host. |
| [`runbooks/release.md`](runbooks/release.md) | How a release is cut. |
| [`plans-and-decisions/`](plans-and-decisions/README.md) | The decisions (ADRs), indexed by topic. Code comments cite them by number. |

## The record

These documents say why the code is the way it is and what was checked. Code comments, tests and the acceptance report cite them, which is why they are kept.

| Document | What it holds |
| --- | --- |
| [`plans-and-decisions/`](plans-and-decisions/README.md) | Besides the ADRs: the implementation plans that define an acceptance series, the legend of the milestone and checkpoint numbers ([`IMPLEMENTATION_MILESTONES.md`](plans-and-decisions/IMPLEMENTATION_MILESTONES.md)), the register of findings from the reference host and the code review of October 2026. |
| [`observations/acceptance.md`](observations/acceptance.md) | The acceptance report: what is verified, ID by ID. It is generated from `observations/acceptance-results.yaml` with `task acceptance`. |
| [`observations/`](observations/) | The rest of the recorded evidence: spikes, checks on the reference host, the compatibility report, the benchmark and the environment of the reference host. |
| [`tickets/README.md`](tickets/README.md) | The closed index of the tickets T-0001 to T-0034, which code and documents still cite. New work is a GitHub issue. |

## The starting specification

Smith was built from a written specification. It was not updated after September 2026, and where it differs from the code, the code and the ADRs are right. It stays because the ADRs cite its chapters and because it defines acceptance series.

| Document | What it holds |
| --- | --- |
| [`HANDOVER.md`](HANDOVER.md) | The starting specification, version 2.1 of 5 September 2026. |
| [`IMPLEMENTATION_PLAN.md`](IMPLEMENTATION_PLAN.md) | The starting plan: the phases P0 to P5 and their gates. |
| [`specs/`](specs/README.md) | The additions to the specification: auth profiles (implemented), and OpenCode with your own AI API (planned, not built). |

## What is not here

The working records of the development are not in this repository: implementation diaries, reviews written before a group of decisions, plans whose content is in an ADR and in the code, and a specification that was replaced before release. Where a document mentions one of them, it says that the record is not here.
