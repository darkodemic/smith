# ADR-0008: How the per-session ingress relay is started in production

Status: ADOPTED (option B), 7 September 2026; implemented | Proposal date: 6 September 2026. | Applies to ADR-0001 and handover chapters 5, 14, 24

## Context

ADR-0001 says that the `smith-ingress` relay runs per session under the `smith-runtime` UID as a separate unit, so that a `smithd` restart does not drop live SSH, VS Code and Herdr connections. Checkpoint 3 (M5) wired the relay into `SessionService` through the `RelayLauncher` interface. The only implementation is `ProcessRelayLauncher`: `smithd` starts `smith-ingress` as a detached process (`setsid`, stdio into `relay.log`, PID in `relay.pid`, a ready file) with the full argv (`--session`, `--container`, `--listen`, `--docker-endpoint`, `--expected-uid`, ...). The relay survives a daemon restart; at start, reconcile starts it again if it is dead. That is proven by a T1 test on the dev daemon.

In parallel there is `packaging/systemd/smith-ingress@.service`, a template system unit with `User=smith-runtime` and `ExecStart=smith-ingress --config /etc/smith/config.yaml --session %i`, which obliges the relay to read the registry and find the container itself. The two approaches are not aligned and neither is confirmed under the real `smith-runtime` account.

## Options

**A. A detached process from `smithd` (current state).** `smithd` is a parent that disowns the child at once; supervision is a PID file plus `kill(pid, 0)`; the log is a file per session.

**B. A transient user unit through `systemd-run --user`.** `smithd` (which runs as `smith-runtime`) calls `systemd-run --user --unit smith-ingress-<session> --collect --property=MemoryMax=256M ... smith-ingress <same argv>`. The unit lives in the user manager of the `smith-runtime` account, which must exist anyway because of the rootless `dockerd` (linger is in batch 2). Supervision is `systemctl --user is-active`, the log is `journalctl --user -u`, stopping is `systemctl --user stop`.

**C. The system template unit `smith-ingress@.service` (the existing file).** Starting it needs privilege over the system manager; `smithd` as `smith-runtime` would need a polkit rule or a sudoers entry, and the relay would have to resolve the container from the registry itself.

## Comparison

| Criterion | A. Detached process | B. `systemd-run --user` | C. System template unit |
| --- | --- | --- | --- |
| Survives a `smithd` restart | Yes (proven by T1) | Yes | Yes |
| Who supervises the relay | `smithd` through the PID file; after a relay crash there is no restart until reconcile | systemd user manager; `Restart=on-failure` possible through a property | systemd |
| Logs | a file per session in the state dir | journald (`--user`) | journald |
| Resource limits (`MemoryMax`, `TasksMax`) | no, only what it inherits | yes, through properties | yes |
| Privileges to start it | none extra | none extra; needs only the `XDG_RUNTIME_DIR`/user bus of the `smith-runtime` account, which exists anyway because of rootless Docker | root or polkit/sudo; widens `smithd`'s privileges |
| Dependency on systemd | none; does it work on a dev account without a user manager? It works everywhere | needs a user manager (`loginctl enable-linger smith-runtime`, already in batch 2); dev tests on the operator's account have one | needs system unit files and a root installation |
| Complexity | lowest | low: one more `exec`, the argv the same as in A | highest: the relay reads the registry, a unit is generated per session or the template resolves everything from `--session` |
| Clean shutdown when the host shuts down | depends on `smithd`'s cgroup; `KillMode` can kill it together with the daemon | clean, as a separate unit | clean |

## Proposal

Option B for production, with A as a fallback when the user manager is not available (dev tests in containers without systemd, CI). The argv stays the same in both implementations, so `smith-ingress` does not have to read the registry. `RelayLauncher` gets a second implementation, `SystemdRunRelayLauncher`, which picks the unit by session UUID, passes `MemoryMax=256M`, `TasksMax=512`, `Restart=on-failure` and `--collect`, and `Alive`/`Stop`/`Disconnect` go through `systemctl --user` and `systemctl --user kill --signal=HUP`. `smithd` picks the launcher by whether `XDG_RUNTIME_DIR/systemd/private` exists for its own UID. The template `smith-ingress@.service` is removed from packaging, and `smith setup --plan` and `doctor` check linger and the user manager of the `smith-runtime` account.

## What stays the same

The relay is still one process per session, under the `smith-runtime` UID, with a loopback listener, a connection limit, half-close semantics, audit and the SIGHUP lockdown. The session-level `--disconnect` and the reconcile logic from M5 do not depend on the launcher.

## Consequences if the proposal is adopted

- M8/T2: implementation of `SystemdRunRelayLauncher` and a test under the real `smith-runtime` account after batch 2; the T1 test stays on `ProcessRelayLauncher`.
- Packaging: deletion of `smith-ingress@.service` and its entry in `internal/setup/plan.go`; `doctor` gets a user manager check.
- Documentation: handover chapter 14 and ADR-0001 get a note that the "separate unit" is a transient user unit.

## Decision, 7 September 2026.

The operator chose **option B**. Implemented:

- `SystemdRunRelayLauncher` (`internal/session/relay_systemd.go`): the relay starts as a transient unit `smith-ingress-<session-uuid>.service` in the user manager of the runtime account, with `MemoryMax=256M`, `TasksMax=512`, `Restart=on-failure`, `NoNewPrivileges=yes` and `--collect`. The log stays a file in the session directory (`StandardOutput=append:`), because that is the path the runbooks and error messages point to, and the operator cannot read the runtime account's journal without switching to that account.
- The relay's identity is **the unit, not the PID**. That is also why B solves a problem A could not: `Restart=on-failure` changes the main PID, and the relay is still the relay of that session. The PID is still recorded, but only for display.
- The `smith-ingress` argv is factored out into `relayArgs`, so both launchers start the relay the same way by construction. `smith-ingress` does not read the registry and does not know which launcher started it.
- `DetectRelayLauncher` picks the launcher at daemon start: a transient unit when the runtime account's `$XDG_RUNTIME_DIR/systemd/private` exists and `systemd-run` and `systemctl` are present, otherwise a detached process. The choice is written to the log with the reason. Option A stays a fallback, not a lower tier for production but for environments without a user manager (integration tests, containers without systemd).
- `smithd.service` **keeps** `KillMode=process`, because it protects that fallback: when the relays are children of the daemon, a restart would otherwise drop them.
- `doctor` gets the check `relay-launcher`: PASS when the user manager and linger are active, FAIL when the manager runs without linger (then the manager and all relays die with the account's last session), WARN when the manager does not run and the relays fall back to detached processes. A new host fact is `UserManager` per account, because the operator cannot look into `/run/user/<uid>`, which is 0700.
- The template `smith-ingress@.service` was removed from `internal/setup/templates/` and `packaging/systemd/`, as option B foresees. Uninstall still stops and deletes it on hosts that got it from an older installation.

What remains to be proven on the host after batch 2: that a `systemd-run --machine`-less call from `smithd` really sees the runtime account's user bus, and that the relay survives `systemctl restart smithd`. Unit tests cover the shape of the call and all state transitions, but not the real systemd.

## Addendum, 7 September 2026. (temporary measure before the decision)

The code review before the T2 pass showed that option A, as it was packaged, does **not** keep the promise of ADR-0001. `smithd.service` had no `KillMode=`, and systemd's default `control-group` stops all processes in the unit's cgroup. `setsid` detaches the session, not the cgroup, so every `systemctl restart smithd`, every crash restart and every `--apply` that replaced the binary dropped all relays and with them the live SSH, VS Code and Herdr connections. The row in the table above ("Clean shutdown ... `KillMode` can kill it together with the daemon") was correct, but it was not a theoretical note, it was the actual state.

The following was applied, without changing the decision proposed here:

- `smithd.service` (the template and the packaging copy) gets `KillMode=process`, so a daemon restart leaves the relays alive; `Reconcile` takes them back through `/proc`. The test `TestSmithdUnitKeepsRelaysAliveAcrossARestart` pins that. The distribution's `sshd.service` uses the same pattern.
- A consequence to know: the relays still share `MemoryMax=1G` with the daemon, systemd prints "Found left-over process ... in control group" at the next start, and `systemctl stop smithd` leaves the relays running (uninstall catches them through `@stop-runtime-containers` and `@terminate-user`). Option B solves that because the relay gets its own unit and its own limits.
- `smith-ingress@.service` is **no longer installed** (`internal/setup/plan.go`). The unit as written cannot start: `smith-ingress` does not take `--config`, and a static unit cannot know the container ID. The file stays in the repository and in `packaging/` with a "NOT INSTALLED" header as a starting point for option C, so the decision stays open. Uninstall still stops and deletes it on hosts that got it from an older installation.

This was written before the decision. `KillMode=process` is still in the unit, but now as protection of the fallback to option A, not as a temporary measure.

## Terminology note (8 September 2026.)

The word **session** in this document means what since ADR-0015 is called a **sandbox**: one isolated environment with its own volumes and boundary, in which one runtime runs (a container or a microVM). The text was not rewritten, because it describes the decision as it was made; the glossary is fixed in ADR-0015.

## Addendum, 23 November 2026 (current path, host evidence)

The launcher is in `internal/sandbox/relay_systemd.go` since the package `internal/session` was renamed (ADR-0015, Decision 0). The two points the Decision section left to be proven on the host were proven on the reference host on 7 September 2026: the relay runs as a transient unit in the runtime account's user manager, and it survived `systemctl restart smithd` as the same process (`2026-09-06-t2-pass-findings.md`, second round, and finding #40). `smith setup --plan` in the Proposal is today's `smith install` (ADR-0025 D9). A VM sandbox gets the same relay unit, started with `--vsock-cid` in place of the container arguments (ADR-0001, addendum of 30 October 2026).
