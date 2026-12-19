# Implementation milestones and checkpoints

Version 1.3 of 22 September 2026, shortened to a legend in November 2026 | Status: milestones M0 to M14 are implemented, except M12.3 to M12.5 (packaging was paused on 23 September 2026); v1 is not declared, because the acceptance gate of M9 is open (`docs/observations/acceptance.md`)

This document is the legend for the milestone IDs (`M3`, `M8a`, `M12.2`, `M14c`) and the checkpoint numbers that test names, code comments, the acceptance results, ADRs and observations use. For every milestone it says what the ID stands for, which document is the authority and at which checkpoint it was delivered. The milestones break phases P0 to P4 of `docs/IMPLEMENTATION_PLAN.md` into deliverables; M10 to M14 were added after the first delivery.

The checkpoint numbering ends with checkpoint 84 (11 October 2026). Later work is described in the ADRs and in the dated plans of this folder, which use steps and slices of their own.

Revisions: 1.1 (6 September 2026) folded in the three specification streams from `docs/specs/` and added M7.5, M8a and M8b; 1.2 (9 September 2026) added M10 and M11; 1.3 (22 September 2026) added M12. M13 and M14 were added with ADR-0018 and ADR-0025.

## 1. Terms

| Term | Meaning |
| --- | --- |
| Test tiers | T0 unit, always; T1 integration on the development rootless daemon; T2 host-gated, after root changes on the reference host. Skipped is reported with a reason and never counts as pass (ADR-0007) |
| Checkpoint | The end of a unit of work: `task lint test vuln` (go-task, ADR-0023), integration if the daemon is available, a code review over the diff, fixes, a record of what was done with the evidence and the open risks, a local commit. The numbered list is in section 7 |
| Dev backend | Rootless Docker under the operator's account as a user service, from the official static tarball; used only for development integration tests (ADR-0007) |

## 2. Order and dependencies

```mermaid
flowchart LR
    M0["M0 Foundation"] --> M1["M1 Store and domain"] --> M2["M2 Docker backend and P0 spikes"] --> M3["M3 smithd, CLI, fake agent<br/>P1 gate"]
    M3 --> M4["M4 setup and doctor"] --> M5["M5 access, ingress relay, interactive image"] --> M6["M6 egress proxy and nftables"]
    M6 --> M7["M7 Herdr and real adapters"] --> M75["M7.5 preparations<br/>ADR-0009..0012"] --> M8["M8 remote control<br/>P3 gate"]
    M8 --> M8A["M8a auth profiles and project grants<br/>AP0-AP5, v1"] --> M8B["M8b agent configuration profiles<br/>C0-C5, v1"] --> M9["M9 stabilization and export<br/>P4, MVP/v1"]
    M9 --> BY["Post-MVP: BY0-BY5<br/>OpenCode and BYO API"]
    M2 -.->|"needs packages and dev daemon"| H1["Host batch 1: packages"]
    M5 -.->|"gateway and nft tests"| H2["Host batch 2: install on the host"]
    M6 -.-> H2
    M75 -.->|"pasta/slirp spike"| ADR9["ADR-0009 egress from the sandbox"]
    ADR9 -.->|"gateway path"| M8A
```

M10 to M14 followed M9 in number order; M10 and M11 are independent of each other, and M13 was built while M12.3 and later were paused.

## 3. Milestones

Entries before 8 September 2026 used the word session for what ADR-0015 calls a sandbox; the `smith setup` of M4 to M13 has been `smith install` and `smith uninstall` since M14a. For M0 to M9 the plan named handover v2.1 and ADR-0001 to ADR-0012 as the authority as a whole; the Authority column lists the ones that cover the subject of the milestone.

| ID | What it stands for | Authority | Delivered |
| --- | --- | --- | --- |
| M0 | Foundation: module layout, build and lint tasks, the config loader and validator, the lock file loader that refuses `PIN_REQUIRED` for a build, the error model (`category`, `message`, `remediation`, `operation_id`), versioned JSON output | handover chapter 24 | checkpoint 1 |
| M1 | Store and domain: SQLite with migrations, the entities of handover chapter 7, the operation journal with an idempotency key, the per-sandbox lock, the state machines for runtime, agent and access state, policy merge, the service over a fake backend | handover chapter 7 | checkpoint 1 |
| M2 | Docker backend and the P0 spikes: an explicit rootless endpoint with an identity check, per-sandbox volumes with labels, the volume init helper, `ExecAsDev`, the headless image; spikes for cgroup limits, sshd under dropped capabilities, relay throughput, Herdr headless and nftables rule generation, recorded in `docs/observations/compatibility.md` | ADR-0001, ADR-0002, ADR-0007 | checkpoint 1 |
| M3 | `smithd`, the CLI and the fake agent, P1 gate: the control socket with `SO_PEERCRED` authorization, JSON-lines RPC, asynchronous operations with reconciliation at start, the lifecycle commands, the `smith-session-init` supervisor, the fake adapter | ADR-0003 | checkpoint 2 (findings of its code review: checkpoints 5 and 22) |
| M4 | Setup and doctor: the dependency specification per distribution, plan and diff, apply only as root and only for approved steps, the setup-state file with a drift check, the questions to the operator, `doctor` with `PASS`/`WARN`/`FAIL` | ADR-0004 | checkpoint 1; `smith setup --uninstall` at checkpoint 23 (ADR-0014) |
| M5 | Access, ingress relay and interactive image, the core of P2: the sandbox SSH host identity, device keys, the grant manifest, the `smith-authorized-keys` helper, port leases, the `smith-ingress` relay and `smith-connect`, the interactive image, `smith access key`, `smith ssh`, `smith code`, `smith forward`, `smith ssh-config` | ADR-0001, ADR-0008 | checkpoint 3; on the reference host from checkpoint 34 |
| M6 | Egress proxy and nftables: `smith-egress` with the allowlist, the resolve-then-check-then-dial rule, the per-sandbox token, the audit log, the nftables table by UID, `no-egress` as `--network none` | ADR-0002, ADR-0006 | checkpoint 1; wired into sandboxes at checkpoint 40 (ADR-0009) |
| M7 | Herdr and the real adapters: the terminal provider (server, workspace, agent pane, launch command), `smith attach`, `smith agent stop/resume`, the Claude Code and Codex adapters, pause and unpause, Herdr pinned in the image | ADR-0005 | checkpoint 4 |
| M7.5 | Preparations for auth, ACP and BYO (P1 to P8 of the review of the new specifications of 6 September 2026, which is not in this repository): the Claude config root, the launch wrapper with a staging directory, the split of container and launch environment, sensitive control methods, `allow_private`, the optional adapter interfaces, the reserved acceptance ID space, the spike for ADR-0009 | ADR-0009, ADR-0010, ADR-0011, ADR-0012 | checkpoint 6 |
| M8 | Remote control, P3 gate: `smith-control-stdio` behind a forced command, the operator role, `smith remote add/sync`, `smith --remote NAME ...` over SSH, remote doctor; device keys get the `remote-control` scope (finding A5-2, section 8) | handover chapter 18 | checkpoint 7 |
| M8a | Auth profiles, project grants and the manual switch, steps AP0 to AP5: `internal/auth` (AuthProfile, Route, SecretStore, resolver), `internal/project` (trusted Project, grants), `.smith.yaml` schema 1, the Claude launch with `claude-subscription` and `anthropic-gateway`, `smith agent switch` as a transaction; tests C01 to C48 | `docs/specs/pre-v1-auth/`, ADR-0011, ADR-0012 | checkpoints 8 to 11; AP5 (real-provider evidence) stayed pending |
| M8b | Agent configuration profiles (ACP-1.0), steps C0 to C5: `internal/agentconfig`, capture on the client, revisions, materialization, diff and sync, `smith agent-config`; tests ACP-T001 to ACP-T055 | the ACP-1.0 specification package (no longer in this repository), ADR-0010 | checkpoints 12 to 16; removed from the code at checkpoint 82 and replaced by M14 |
| M9 | Stabilization, P4: `export` and `import`, `gc --dry-run`, `stats`, bounded `logs`, the upgrade flow with preflight, backup and a smoke resume, fault injection tests, the runbooks, the benchmark report, the acceptance report generator | handover chapters 20, 22, 25 and 28 | checkpoints 17 to 21; delivered as `v0.1.0` on 11 September 2026. Its gate, an acceptance report in which every v1 ID passes, is not met |
| M10 | Git integration, the hands-off flow from a task to a pull request | ADR-0015 (revision of 9 September 2026) | checkpoint 58; T2 evidence on 11 September 2026 |
| M10a | The credential and the tools: the `git-forge` profile type, `smith auth add --type git-forge` with a GitHub template URL, a push access check per repository, delivery of the credential into the sandbox through `smith-session-init git-credential stage`, the `smith-git-credential` helper, `gh` pinned in the image | ADR-0015 Decision 2 | checkpoint 58 (CLI simplified at checkpoint 59) |
| M10b | Repositories and the task: `--repo URL[#REF]` on the project and on `create`, `workspace init` clones as `dev` through the proxy before the agent starts, `--task` and `--task-file` handed to the adapter as the first prompt | ADR-0015 Decisions 1 and 3 | checkpoint 58 |
| M11 | File transfer into and out of the sandbox, F1: `smith put` and `smith get` over SFTP through the managed SSH alias, with a record of transfer metadata in the registry. F2 in part since 30 November 2026: blob upload and download with `export` and `import` on them (finding #86 closed); `put` and `get` for a stopped sandbox are open | ADR-0016 | checkpoint 58 |
| M12 | Packaging and distribution | ADR-0017 | M12.1 and M12.2 delivered, the rest paused (section 6) |
| M12.1 | Pre-packaging: `internal/paths` through `-ldflags`, package mode, the split of the unit templates into a static part and a host drop-in, `smith-imagebuild` without the source tree, new `doctor` checks | ADR-0017 D1, D2, D5 | checkpoint 64 |
| M12.2 | nfpm recipes for the packages `smith` and `smith-host`, three rpm outputs, five dependency families in `deps.go`, `doctor` checks for package mode | ADR-0017 D7, D9, D10 | checkpoint 65 |
| M12.3 | Verification: CI builds the packages and runs the package linters, a manual pass per tier 1 distribution on virtual machines, the acceptance series P01 to P08 | ADR-0017 D7, D8, addendum of 19 December 2026 | not done |
| M12.4 | Release channel: the packages in the GitHub Release of a tag, with a build attestation for every file (no project GPG key and no `SHA256SUMS.asc` since 19 December 2026) | ADR-0017 D4, D6, addendum of 19 December 2026; ADR-0042 | not done; the Release from a tag and the changelog per tag exist since ADR-0042 |
| M12.5 | Hosted build services added one at a time (Open Build Service, Copr, Launchpad PPA, the AUR); own repositories are no longer the expected step | ADR-0017 D4, addendum of 19 December 2026 | not done |
| M13 | Project context, `smith up` and a shorter setup | ADR-0018 | checkpoint 67 |
| M13a | Project context and the daily flow: `smith project use`, per-project defaults, the name `<project>-<n>`, `smith up`, `smith init`, commands without a name or with a number, `smith list` with a filter, `attach` resumes a stopped sandbox | ADR-0018 D1 to D7 | checkpoint 67 |
| M13b | Setup and accounts: `setup --client` offers key registration, one `smith setup` as the operator with `sudo` only for the host, `auth add --set-default` | ADR-0018 D8 to D10 | checkpoint 67 |
| M13c | A local repository through `smith up`: every checkout of a bound folder goes over the SSH alias before the agent starts, `smith fetch N` brings the work back, `smith destroy --purge` protects work that was not fetched | ADR-0019 (implements ADR-0015 P2) | checkpoint 69 |
| M13d | A folder without git, and untracked files by default (`--no-untracked`); `smith fetch N` writes `<folder>.smith-<sandbox>/` | ADR-0019 section 9 | checkpoint 70 |
| M13e | The CLI output look: `internal/cliout/ui`, global `--color`, `-v`, `-q`; `--json` unchanged | ADR-0020 | checkpoint 70 |
| M13f | Git identity in the sandbox, from the git-forge profile, the host or the checkout | ADR-0021 | checkpoint 71 |
| M13g | Bulk sandbox cleanup: `smith prune` | ADR-0022 | checkpoint 74 |
| M13h | `--all` on the lifecycle commands | ADR-0024 | checkpoint 76 |
| M14 | Agent setup synchronized from the host; replaces M8b for all new work | ADR-0025; `2026-10-11-agent-setup-implementation.md` (steps, deviations, the SET acceptance series) | checkpoints 78 to 84 |
| M14a | `smith setup` splits into `smith install` and `smith uninstall`; internal names and state files stay | ADR-0025 D9 | checkpoint 78 |
| M14b | Manifest, capture and revisions: the manifest on the client, capture with change tracking, content-addressed transfer, immutable revisions in smithd, the `smith setup` group | ADR-0025 D1 to D3, D6 | checkpoint 79 |
| M14c | Materialization and mount: `live/` and `rev/<id>/` in smithd's state, the read-only mount `/opt/smith/setup`, home-relative mapping, binding a sandbox to a setup | ADR-0025 D4, D8 | checkpoint 80 |
| M14d | The Claude launch (`--add-dir`, `--mcp-config`, `--plugin-dir`, settings keys, secrets from the SecretStore) and the exit of ACP-1.0; the acceptance series SET replaces the ACP IDs | ADR-0025 D5, D6 | checkpoints 81 and 82 |
| M14e | The OAuth MCP gateway: the grant in Smith, the gateway in smithd behind `smith-egress` as `mcp.smith.internal`, a per-sandbox bearer, a tool allowlist | ADR-0025 D10 | checkpoint 84 |
| M14f | Codex: `$CODEX_HOME/AGENTS.md` as a link into the mount, skills from `~/.agents/skills`, MCP through `-c` at start | ADR-0025 D11 | checkpoint 83 |
| BY0 to BY5 | Post-MVP: OpenCode and BYO API, tests BYO01 to BYO56. Started by a separate decision after v1; only the preparations of M7.5 are done | `docs/specs/post-mvp-byo-ai/` | not started |

`M14g` is not a milestone of this plan. The name is used by the integration test `TestIntegrationM14gCodexLoginReachesTheSandbox`, which `2026-10-27-codex-completion.md` lists as the evidence for CDX06 and CDX09.

## 4. Host changes and when they were needed

ADRs, runbooks and observations refer to these as batch 1 and batch 2.

- **Host batch 1**, root, before M2: the packages `rootlesskit`, `slirp4netns`, `passt`, `fuse-overlayfs` from the official Arch repository. Without them the rootless daemon cannot start.
- **Host batch 2**, root, before the T2 tests of M5, M6 and M8: what the install plan generates. That is the accounts `smith-runtime`, `smith-gateway`, `smith-operator`, `smith-access` and `smith-egress` without a shell and password, the subuid and subgid ranges, linger and rootless Docker for `smith-runtime`, the systemd units, the host sshd drop-in limited to the Smith accounts and the nftables table `smith_egress`. First applied on the reference host on 7 September 2026 (checkpoint 32).

## 5. What the milestones did not cover

As of revision 1.3: the P5 VM backend (designed later in ADR-0037 and implemented under `2026-11-05-vm-backend-implementation.md`), a Smith dashboard or TUI, other trust domains in the same sandbox, a Windows client, a Compose subset, a per-sandbox egress allowlist (the MVP has one global allowlist with a token only for audit), OpenCode and BYO API (post-MVP), an encrypted SecretStore backend (ADR-0011), automatic account fallback on 429, an own OAuth client.

## 6. Operator decisions recorded between checkpoints

- **21 September 2026, Herdr stays the interactive layer.** A proposal to drop Herdr from the default image and replace it with a tmux provider, with Herdr as opt-in, was refused as the wrong direction: Herdr works, it is proven on the host and it is more practical. Nested Herdr (finding #49) is accepted as a known property: attach is done from a new terminal window or tab, not from a Herdr pane. `herdr.dev:443` stays in the default allowlist.
- **23 September 2026, packaging paused.** The operator builds more features and UX changes before packaging continues. The refactoring packaging needs (M12.1, M12.2) is finished; the rest (M12.3 CI and a manual pass per distribution, M12.4 release) does not touch application code. New code stays packageable by following ADR-0017, section "Rules for new code while packaging is paused". Left for later: the operator's test of the unit split on the reference host, M12.3, M12.4 and a runbook for installing from a package.

## 7. Checkpoint index

One row per checkpoint, in the words of the record written at the time. Numbers after `#` are findings in `2026-09-06-t2-pass-findings.md`.

| Checkpoint | Date | Subject |
| --- | --- | --- |
| 0 | 2026-09-05 | plan and decisions |
| 1 | 2026-09-06 | M0, M1, M2, M4, M6 and the P0 spikes integrated |
| 2 | 2026-09-06 | M3, P1 gate proven on the dev rootless daemon |
| 3 | 2026-09-06 | M5 core, SSH access through the relay proven on the dev daemon |
| 4 | 2026-09-06 | M7 Herdr provider, agent in a pane, pause/unpause, attach |
| 5 | 2026-09-06 | findings taken over from the unfinished M3 code review |
| 6 | 2026-09-06 | M7.5 preparations for auth, ACP and BYO; ADR-0009 measured |
| 7 | 2026-09-06 | M8 remote control through the operator's forced command, P3 gate on the dev daemon |
| 8 | 2026-09-06 | M8a AP0 and AP1, the auth domain without inference |
| 9 | 2026-09-06 | M8a AP2, Claude launch with a Smith-managed credential |
| 10 | 2026-09-06 | M8a AP3, transactional `smith agent switch` |
| 11 | 2026-09-06 | M8a AP4, doctor, redaction at the channel boundary, runbook |
| 12 | 2026-09-06 | M8b C0 and C1, ACP types, resolver and profile registry |
| 13 | 2026-09-06 | M8b C2, safe client capture and publish |
| 14 | 2026-09-06 | M8b C3, materializing a profile into the session and the launch binding |
| 15 | 2026-09-06 | M8b C4, diff and transactional config sync |
| 16 | 2026-09-06 | M8b C5, config profile with the real Claude on the dev daemon |
| 17 | 2026-09-06 | M9 part one, acceptance report, gc and logs |
| 18 | 2026-09-06 | M9 session export and import, recovery runbook |
| 19 | 2026-09-06 | M9 `smith stats` |
| 20 | 2026-09-06 | M9 upgrade flow and benchmark report |
| 21 | 2026-09-06 | M9 closed on the implementation side |
| 22 | 2026-09-06 | the remaining backlog from checkpoint 5 |
| 23 | 2026-09-06 | `smith setup --uninstall` (ADR-0014) |
| 24 | 2026-09-06 | configuration schema set back to 1 |
| 25 | 2026-09-06 | ADR-0013 reshaped and implemented: lock file, `smith image import`, restart on re-apply, `setup --client`; a plan without a shell |
| 26 | 2026-09-06 | the first T2 pass, findings #1-#4 |
| 27 | 2026-09-07 | the first `--apply` on the reference host failed at the `sshd` step; findings #5-#8 |
| 28 | 2026-09-07 | detailed code review before continuing the T2 pass, findings #10-#29 |
| 29 | 2026-09-07 | second round of code review, the lifecycle under production accounts and security, findings #30-#38 |
| 30 | 2026-09-07 | ADR-0008 adopted as option B, the relay is a transient unit; diagnostics of a refused apply (#39, #40) |
| 31 | 2026-09-07 | `rootless-docker` step fixed, Docker's setuptool wants the client next to itself (#41) |
| 32 | 2026-09-07 | the first successful apply on the reference host; doctor fixed so that it does not fake a FAIL (#42, #43) |
| 33 | 2026-09-07 | CLI usage errors are no longer "internal" (#44) |
| 34 | 2026-09-07 | the first session on the reference host; the egress rule was dropping the daemon's handshake with the relay (#45) |
| 35 | 2026-09-07 | the first session works through all three ingresses; `--client` owns a fenced `Include` and recognizes a key in the agent (#46, #47) |
| 36 | 2026-09-07 | `smith attach` from a local Herdr pane (#49) |
| 37 | 2026-09-07 | evidence on the host, a `smithd` restart does not bring down live connections |
| 38 | 2026-09-07 | fake agent lifecycle on the reference host, T2 evidence for A06 and A36 |
| 39 | 2026-09-07 | key in a password manager and the client commands (#52) |
| 40 | 2026-09-07 | ADR-0009 wired in, the session gets a proxy and a token (#53) |
| 41 | 2026-09-07 | two findings from the first apply of ADR-0009 (#54, #55, #56 open) |
| 42 | 2026-09-07 | the proxy environment reaches ssh sessions; a pinned image survives a tag move (#58, #59, #60) |
| 43 | 2026-09-08 | `smith upgrade` proven on the host; egress posture proven; 407 at the proxy (#62, #63, #64) |
| 44 | 2026-09-08 | the egress chain works from the session to Anthropic (401); relay line keyed by gid too (#65) |
| 45 | 2026-09-08 | #65 proven on the host; re-apply no longer shuts sessions down (#66) |
| 46 | 2026-09-08 | A11 proven on the host; re-apply leaves the session running |
| 47 | 2026-09-08 | DNS in the session fails right away; egress mode `public` with a ceiling (#67, #68) |
| 48 | 2026-09-08 | plain HTTP forward in the proxy, off by default (#69) |
| 49 | 2026-09-08 | `smith ssh` for a nonexistent session says it does not exist (#70); a race in the proxy test |
| 50 | 2026-09-08 | the `plain_http` switch removed, the port is the decision (#71) |
| 51 | 2026-09-08 | the first reboot of the reference host, A08 and #32 proven |
| 52 | 2026-09-08 | the credential prompt says what is pasted (#72); repo in the session is not implemented (#73, open) |
| 53 | 2026-09-08 | ADR-0015 proposal, repositories entering the session and git credentials (#73) |
| 54 | 2026-09-08 | session renamed to sandbox, without a change in behavior (ADR-0015) |
| 55 | 2026-09-08 | architecture overview as a separate document |
| 56 | 2026-09-08 | three fixes from the first real Claude pass (#75, #77, #78) |
| 57 | 2026-09-09 | ADR-0015 revised, the hands-off flow as P1 |
| 58 | 2026-09-09 | M10 git integration and M11 file transfer implemented (ADR-0015 P1, ADR-0016 F1) |
| 59 | 2026-09-09 | `auth add --type git-forge` simplified at the operator's request |
| 60 | 2026-09-09 | three fixes from the first manual test of the git integration (#87, grant grammar, token scope) |
| 61 | 2026-09-11 | Claude in the sandbox starts without the trust dialog and without permission questions (ADR-0010 addendum) |
| 62 | 2026-09-11 | default agent model in the configuration and per sandbox |
| 63 | 2026-09-11 | an old and a new block of the same key in the configuration are merged (#88) |
| 64 | 2026-09-22 | M12.1 pre-packaging, install paths, package mode, unit split, imagebuild without the source tree (ADR-0017 D1, D2, D5) |
| 65 | 2026-09-22 | M12.2 nfpm recipes for `smith` and `smith-host`, five dependency families, new doctor checks (ADR-0017 D7, D9, D10) |
| 66 | 2026-09-23 | doctor checks the operator's rootless daemon for image builds (ADR-0017 D5) |
| 67 | 2026-09-23 | M13 project context, `smith up`, `smith init`, one `smith setup` (ADR-0018 D1 to D10) |
| 68 | 2026-09-23 | setup does not skip the apply after a new build; lock from the source tree |
| 69 | 2026-09-27 | M13c local repository through `smith up`, `smith fetch`, guard at purge (ADR-0019, ADR-0015 P2) |
| 70 | 2026-10-10 | M13d folder without git and untracked by default, M13e CLI output look (ADR-0019 section 9, ADR-0020) |
| 71 | 2026-10-11 | M13f git identity in the sandbox (ADR-0021) |
| 72 | 2026-10-11 | Opus 5.5 as the default model; a resumed conversation keeps its model (ADR-0018 §8) |
| 73 | 2026-10-11 | setup waits for smithd to finish reconciling |
| 74 | 2026-10-11 | M13g bulk sandbox cleanup (ADR-0022) |
| 75 | 2026-10-11 | go-task instead of make (ADR-0023) |
| 76 | 2026-10-11 | M13h `--all` on lifecycle commands (ADR-0024) |
| 77 | 2026-10-11 | Go 1.27.2 |
| 78 | 2026-10-11 | M14a `smith install` and `smith uninstall` (ADR-0025 D9) |
| 79 | 2026-10-11 | M14b manifest, capture and agent setup revisions (ADR-0025 D1 to D3, D6) |
| 80 | 2026-10-11 | M14c materialization, mount and binding a sandbox to a setup (ADR-0025 D4, D8) |
| 81 | 2026-10-11 | M14d, part one: setup in the Claude launch, secrets and refresh of running sandboxes (ADR-0025 D5, D6, D10 preparation) |
| 82 | 2026-10-11 | M14d, part two: ACP-1.0 goes away (ADR-0025 section 5) |
| 83 | 2026-10-11 | M14f agent setup for Codex (ADR-0025 D11) |
| 84 | 2026-10-11 | M14e OAuth MCP gateway (ADR-0025 D10) |

## 8. Findings of the M3 code review that other documents cite

Checkpoint 5 verified the candidates of the code review of M3 against the code; checkpoint 22 worked through the ones that were deferred. Their IDs carry the area and a number (`A1`, `A2`, `A5`, `B`, `C`, `S`, `E`, `R`). These are the ones cited outside the checkpoint record:

| ID | Finding | Outcome |
| --- | --- | --- |
| A1-3 | The egress token chain was not wired: no credentials for `dockerd` and no proxy environment in the sandbox | Deferred at checkpoint 5 as a design question; decided in ADR-0009 and wired for sandboxes at checkpoint 40 (finding #53), without a token for `dockerd`, because ADR-0013 removed pulls |
| A2-1 | `destroy` trusted the registry, which may lag behind the runtime | Fixed at checkpoint 5: `destroy` first checks by inspection that the runtime is not running and returns a conflict instead of killing a live container |
| A2-4 | An idempotency key matched any operation | Fixed at checkpoint 5: a key applies only to the same kind of operation and the same sandbox |
| A2-6 | Locks of a previous daemon instance stayed | Fixed at checkpoint 5: at start the daemon deletes all locks of the previous instance (`Service.Startup`); the RPC reconcile does not do that |
| A2-7 | The journal was not written when the request context was cancelled | Fixed at checkpoint 5 |
| A5-2 | The `smith-authorized-keys` helper did not return keys for `smith-operator`, so remote control could not authenticate | Resolved in M8 through the `remote-control` key scope |
| A5-8 | The error text goes to the remote client in full | Left as a decision at checkpoint 5: the remote operator is the owner, but messages should be redacted before sending |

## 9. Open risks of the checkpoint record that no other document carries

The record of each checkpoint listed its open risks. Most were closed by later checkpoints, or live on in an ADR, a ticket, the findings register or an acceptance ID. These four were found in no other document when the record was removed in November 2026. They are quoted as written on the day and were not rechecked against the code.

| Checkpoint | Open risk as recorded |
| --- | --- |
| 20 (M9 upgrade flow, 6 September 2026) | A daemon crash between the repin and the start leaves a stopped sandbox already repinned to the new image, so the next `smith start` runs without a smoke check |
| 69 and 70 (M13c and M13d, 27 September and 10 October 2026) | `stop` and `destroy` have no SSH flags, so the check for unfetched work before `smith stop` uses the default SSH paths, which ssh resolves from passwd; in an environment with another `HOME` it leaves the sandbox unchecked (purge then needs `smith fetch`) |
| 79 (M14b, 11 October 2026) | Several devices that publish the same setup: the last push wins, and a device publishes only when its files change |
| 81 (M14d, 11 October 2026) | Home links and settings are refreshed without the sandbox lock, so a race with a `stop` at the same moment is left for the next start |
