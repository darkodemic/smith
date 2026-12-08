# ADR-0029: The service parent of the interactive profile keeps `KILL`

Status: ADOPTED (21 October 2026, the operator chose "CAP_KILL" over a signal through the `dev` identity; D2 was part of the same question); implemented in code the same day per ticket T-0002; D1 verified on the reference host on 22 October (stop about 1 s, exit code 0), D2 on 23 October on the full build made after T-0003 (ticket T-0002) | Date: 21 October 2026 | Last change: 23 November 2026 (status brought up to date) | Related: handover chap. 11 (capability set of the interactive profile), `docs/observations/compatibility.md` spike 1, ticket T-0002 (`docs/tickets/README.md`), `internal/sandbox/policy.go` (`InteractiveServiceCapabilities`), `internal/sessioninit/supervisor.go` (`Shutdown`)

## 1. Context

Every `smith stop` of an interactive sandbox on the reference host took about 30 s, even when the agent was idle (ticket T-0002). The ticket suspected the agent's grace period. The measurement does not confirm that.

Measurement on 21 October 2026 on the reference host: smith v0.1.0-70-g4e9dc98, Docker 29.9.1 rootless, image `7635b5a6a46f`, Claude Code 2.1.304, Herdr 0.9.5, trial sandbox `smith-test-1` (project `smith-test`, without a setup).

| Step | Time | Evidence |
| --- | --- | --- |
| `smith agent stop` | 0.66 s, clean stop | Claude exits on a single SIGTERM. The PID from the launch handle is Claude's process (`ps` in the sandbox). |
| `smith stop` | 30 s | run `exit_code: 137`, `unclean_stop: false` |
| Log of that stop | SIGTERM around 16:28:42Z | `service ignored stop signal; killing service=herdr` at 16:29:02.25Z (the supervisor's 20 s grace), `stopped_at` 16:29:12.38Z (the backend's 30 s grace), no `Received signal 15` from sshd |
| SIGTERM to the Herdr group sent as `dev` | under 50 ms | `herdr-server.log`: the panes get SIGHUP, then `herdr exiting ... outcome="completed"` |
| `smith stop` when Herdr is already not running | 0.19 s | run `exit_code: 0`, sshd: `Received signal 15; terminating.` |

Process state in the sandbox (`/proc/<pid>/status`):

- `tini` (PID 1) and `smith-session-init` (PID 7): `Uid 0`, `CapEff` and `CapBnd` `00000000000400c1`, which is CHOWN, SETGID, SETUID and SYS_CHROOT. `KILL` is not in the set. `NoNewPrivs: 1`.
- `herdr server` (PID 53): `Uid 1000`. `SigCgt` `0x4443`, so Herdr catches SIGTERM and shuts down cleanly on it.

Cause: the supervisor runs as the container's root and stops services with `syscall.Kill(-pgid, SIGTERM)`. Herdr runs as `dev`. The kernel lets a signal through only when the sender's uid matches the receiver's uid, or when the sender has `CAP_KILL` in the receiver's user namespace (kill(2)). Without `KILL` the call returns `EPERM`. The supervisor discarded the error (`_ =`). So Herdr never got the signal, and the SIGKILL after 20 s did not get through either. The supervisor then waited without a limit for Herdr to exit. sshd never got SIGTERM, so after its 30 s Docker killed the whole container (137).

The P0 spike from 5 September (compatibility.md, spike 1) checked `KILL` only for sshd (exec, PTY, SFTP) and concluded it was not needed. For sshd that still holds. The supervisor did not stop Herdr back then, so the spike could not have checked that path.

## 2. Decision

### D1. `KILL` goes into the capability set of the service parent

`InteractiveServiceCapabilities` becomes `SETUID, SETGID, SYS_CHROOT, CHOWN, KILL`. `KILL` has been in the backend's allowlist (`serviceCapabilityAllowlist`) from the start, so the backend does not change.

Reason: the supervisor must stop the services it started itself under the `dev` identity (Herdr, and the agent when the supervisor runs it).

Why this is safe:

- Only the container's root processes have `KILL`: `tini`, `smith-session-init`, the sshd listener, `sshd-session [priv]` and Smith's helpers that smithd runs as root through `docker exec` (`agent stage`/`unstage`, `git-credential`, `workspace init`). All of them already have `SETUID`, so they can become `dev` and send the same signal. `KILL` gives them nothing they do not already have. `SupervisorLauncher.Kill` does not set a user, so in the interactive profile it would now succeed where it used to get `EPERM`. That launcher is not used for interactive sandboxes; `TerminalLauncher` signals the agent in the pane as `dev`.
- It applies only in the container's user namespace (rootless, root is mapped to an unprivileged host account), and the PID namespace sees no host process.
- `dev` processes still have zeros in the effective, permitted, inheritable and ambient sets and `NoNewPrivs: 1`. The switch from uid 0 to 1000 clears permitted and effective, and without file capabilities and with `no-new-privileges` nothing brings them back. `KILL` appears only in the bounding set, and that can only restrict.

Negative test, as handover 11 requires for every additional capability: the M7 integration test checks that the agent process in the Herdr pane has zeros in all sets and `NoNewPrivs: 1`, and that the container's root (PID 1) has exactly five capabilities (`CapPrm` and `CapEff` `00000000000400e1`) with empty `CapInh` and `CapAmb`. The unit test `TestInteractiveRuntimeKeepsKillForTheSupervisor` pins the list.

When it takes effect: smithd creates the container at every start and resume (a new run, a new container), so existing sandboxes get `KILL` at the first start or resume after the new smithd is installed. The image does not need to be rebuilt.

### D2. The supervisor does not swallow a signal error and does not wait without a limit

`Shutdown` in `smith-session-init`:

- A signal the kernel refuses (anything except `ESRCH`, when the group no longer exists) is logged as an error (`service cannot be signalled; leaving it to the runtime teardown`). The supervisor then moves on to the next service at once, without waiting for the grace period, because waiting does not help there.
- After SIGKILL it waits at most 5 s (`service did not exit after SIGKILL; continuing the shutdown`), then continues.

What the supervisor cannot stop is left to the end of the runtime: when `tini` exits, the kernel kills all remaining processes of the PID namespace. sshd still shuts down cleanly then, and the stop takes a second instead of 30 s.

D2 is defense in depth. It covers an image with a new `smith-session-init` under an old smithd, and any future service that could not receive a signal. It takes effect with a new image (`smith-session-init` is in the image), so after a build or refresh and `smith upgrade`.

## 3. Consequences

Positive:

- Stopping an interactive sandbox takes about a second instead of 30 s. On the reference host 0.19 s was measured when Herdr was no longer running, and the agent stop takes 0.66 s.
- `smith upgrade --all` after an image refresh no longer adds 30 s per sandbox.
- Herdr shuts down cleanly: the panes get SIGHUP, and Herdr ends with `app.shutdown`. Before, Herdr and the panes died from SIGKILL when Docker killed the container.
- The run of an interactive sandbox after a stop has exit code 0 instead of 137.

Negative:

- One more capability in the set. Handover 11 and compatibility.md may no longer claim that `KILL` is not needed, so they were amended.

Risks:

- None known. If some root process of the container ever ran untrusted code, `KILL` would give it nothing that `SETUID` does not already give.

## 4. Alternatives considered

- **Signal through the `dev` identity, without a new capability.** For each signal the supervisor would start a short helper process with the service's credentials (it already has `SETUID`). Rejected: it works only with a new `smith-session-init` in the image, so after a rebuild and a `smith upgrade` of every sandbox. A fork can fail when the pids limit is full (2048), and then the 30 s would come back. And it adds code for the same effect.
- **`herdr server stop` as `dev` instead of a signal.** Rejected: tied to Herdr, also needs a fork, and does not cover the agent as a service.
- **A shorter backend grace (`StopGrace`).** Rejected: it only shortens the wait, and Herdr still dies from SIGKILL without a clean shutdown.
- **A shorter `AgentStopGrace`.** Rejected: the measurement shows the agent is not the cause. Claude exits in under a second.

## 5. Out of scope

- A run with exit code 137 (a runtime the backend killed after the grace period) is recorded as `unclean_stop: false`. A stop is recorded as unclean only when the agent, access or the backend return an error. Whether a killed runtime should count as an unclean stop is a separate question, opened as ticket T-0012. Resolved on 26 October 2026 (T-0012): exit code 128 or higher, a negative code and an OOM kill mean `unclean_stop: true`, and `smith stop` says so with a note; code 0 stays a clean stop. The rule is "killed by a signal", not "different from 0", because after SIGTERM the supervisor always exits with 0, even when it had to kill a service itself, and returns 1 only when the preparation at start fails. Addendum 26 October 2026 (T-0029): after a shutdown in which a service did not stop on its signal (ignored it and was killed, did not exit even after SIGKILL, or could not be signalled), the supervisor exits with code 3 (`sessioninit.ExitServiceKilled`), smithd records that code as `unclean_stop: true` too, and the `smith stop` note names the cause; it applies from the first full build with the new `smith-session-init`.
- `smith-session-init` in the headless profile runs as `dev`, like the agent, so the problem does not exist there.

## 6. Where we are and what comes next

- 21 October 2026: D1 and D2 implemented in code, with unit tests (supervisor: refused SIGTERM, refused SIGKILL, accepted SIGKILL without an exit; the interactive runtime spec carries exactly five capabilities) and the M7 integration test (a cold stop in under 10 s, exit code 0, no supervisor warnings in the log, zeros in the agent's capability sets).
- 22 October 2026, the reference host (`v0.1.0-86-g5863435`): D1 verified. `smith stop` of a sandbox with a Claude agent takes 0.99 s on the old and 1.52 s on the new image, always with exit code 0 and without supervisor warnings. The container has `CapEff 00000000000400e1`. `smith upgrade --apply` with a smoke resume takes 3.5 s. Details are in ticket T-0002, section "Outcome".
- 26 October 2026: T-0029: an unclean shutdown inside the runtime shows as exit code 3 and `unclean_stop: true`; in the image on the reference host from the first full build after the next `smith install`.
- Next: D2 is not yet in the image on the reference host, because `smith install` has not rebuilt a full build since the `smith-session-init` change (ticket T-0003). The check comes after the first new full build.
- 23 November 2026 (record brought up to date): that check was done on 23 October 2026, on the full build `smith install` made after T-0003, which carries the new `smith-session-init` (ticket T-0002). The `Next` line above is closed.

## Addendum, 30 October 2026 (VM backend, ADR-0037)

Does not apply in the VM backend's guest: there sshd and the service parent run with standard privileges under systemd, because the trust boundary is the VM, not the process capability set (ADR-0037 D2). `InteractiveServiceCapabilities` and D1/D2 of this ADR stay for the container interactive profile.
