# ADR-0001: Session ingress mechanism (port publishing versus exec relay)

Status: ADOPTED, option B exec relay; implemented | Date: 5 September 2026 | Applies to handover chapters 5, 14, 15.3, 16.2, 19, 24, 28

## Context

The gateway account forwards an authenticated laptop connection to `127.0.0.1:<session-port>` on the host. It is open how that loopback endpoint reaches `sshd :2222` inside the rootless container. Handover v2.0 planned Docker port publishing and admitted that rootless publishing on an internal network might not work; the relay was the fallback. The gateway contract (`permitopen` to the exact port, a port lease per UUID and generation) is the same in both options.

## Options

**A. Docker port publishing.** `docker run -p 127.0.0.1:<port>:2222`. In rootless mode the RootlessKit port driver listens on the host loopback and forwards into the rootless netns, where Docker DNAT routes to the container. The session sshd listens on `0.0.0.0:2222` in the container namespace.

**B. Smith exec relay.** Per session a small host process `smith-ingress` runs (UID `smith-runtime`, a separate systemd unit tied to the session lifecycle) that listens on `127.0.0.1:<port>`. For each connection it opens `docker exec -u dev <container> /usr/local/libexec/smith-connect 127.0.0.1 2222` and joins stdin/stdout with the TCP connection. The session sshd listens only on the container loopback.

**B2. Relay through `setns`.** Like B, but the relay enters the rootless userns and the container netns and opens TCP to `127.0.0.1:2222` directly, without `dockerd` in the data path. More complex for the Go runtime; a candidate for a later optimization, not for P0.

## Comparison

| Criterion | A. Port publishing | B. Exec relay |
| --- | --- | --- |
| Code in the data path | No Smith code; upstream RootlessKit and Docker | Two small Smith programs: `smith-ingress` on the host and `smith-connect` in the image |
| Dependency on the network mode | Needs a network with publishing; `--network none` is not possible; internal network + publishing in rootless mode is an unverified path | Independent of the network; works with `--network none` too |
| `no-egress` interactive profile | Internal network plus firewall evidence; remains the riskiest P0 spike | The container has no interface except loopback; A11 and A21 become trivial |
| Performance | One userspace hop (RootlessKit) | Extra hops: relay, `dockerd` exec API, containerd shim; must be measured |
| Resilience to a `dockerd` restart | All connections drop | All connections drop; the same |
| Resilience to a `smithd` restart | No impact | No impact if the relay is a separate unit; if it is inside `smithd`, connections drop. Hence a separate unit |
| Revoking live connections (A39) | No mechanism; relies on an admin runbook | The relay knows all live connections per session; `access lockdown` and session-level `--disconnect` become supported. Per-key disconnect is still not possible because the relay does not see the key |
| Audit | Docker/RootlessKit do not record connections per session | The relay records open/close per session with the time, without content |
| Visibility in the container | Nothing extra | One `smith-connect` process per connection, as `dev`; counts toward the PID limit; `dev` can kill it, which affects only its own session |
| Session sshd `ListenAddress` | `0.0.0.0` in the container namespace | `127.0.0.1`; a smaller surface if a network is ever added |
| Complexity to understand | Standard Docker model | Needs an explanation in the documentation; not an unusual pattern (`ProxyCommand docker exec`) |
| Risk of a wrong implementation | Low | Medium: the relay must handle half-close correctly, propagate EOF and limit the number of connections |

## Decision

On 5 September 2026 the operator chose option B. P0 still measures the VS Code server transfer, `git clone` over SFTP and a continuous stream on the order of 1 GiB through the relay, and records the results in `docs/observations/compatibility.md`; that is a validation of the implementation, not a reopening of the decision. If the measurement shows unacceptable latency or throughput, a new ADR is written with concrete numbers, rather than a silent return to port publishing.

## Consequences

- Handover: chapter 14 describes the relay as the mechanism; 16.2 changes `ListenAddress` to `127.0.0.1`; 19 gives the interactive `no-egress` profile `--network none`; 15.3 and A39 get a supported session-level `--disconnect`; 24 gets `cmd/smith-ingress/` and `cmd/smith-connect/`.
- The relay is a separate systemd unit per session under the `smith-runtime` UID, not part of `smithd`, so that a daemon restart does not break live connections.
- `smith-connect` is a root-owned helper on a read-only path in the image; it runs as `dev`; one process per connection counts toward the session PID limit.
- The relay must propagate half-close and EOF correctly, limit the number of concurrent connections per session and record open/close without content.
- Option B2 (`setns` without `dockerd` in the data path) stays recorded as a later optimization if measurements justify it.

## Terminology note (8 September 2026)

The word **session** in this document means what since ADR-0015 is called a **sandbox**: one isolated environment with its own volumes and boundary, in which one runtime runs (a container or a microVM). The text was not rewritten, because it describes the decision as it was made; the vocabulary is fixed in ADR-0015.

## Addendum, 30 October 2026 (VM backend, ADR-0037)

The relay remains the only ingress for the VM backend too (ADR-0037 D4). For a QEMU backend runtime, instead of `docker exec -u dev <container> smith-connect 127.0.0.1 2222` the relay opens a vsock connection (`vhost-vsock`, a CID per runtime) to a small guest service that connects to `127.0.0.1:2222`. The guest sshd listens only on the guest loopback; no guest port is on the host loopback, so per-session audit, `access lockdown --disconnect` and `no-egress` (a guest without a network card) work the same as with a container. Fallback path, if vsock does not pass spike S3: passt forwards the lease port to guest `2222`, with the relay in front. Option B2 (`setns`) makes no sense for a VM.

## Addendum, 23 November 2026 (current names)

The "separate systemd unit per session" in the Consequences is a transient unit in the user manager of the `smith-runtime` account, with a detached process as the fallback on a host without that manager (ADR-0008, `internal/sandbox/relay_systemd.go`). The session-level disconnect is `smith access disconnect NAME` and `smith access key revoke DEVICE --disconnect`; no command is called `access lockdown`. For the VM backend the vsock path is the one that was built (`smith-ingress --vsock-cid`, `internal/ingress/vsock.go`); the passt fallback was not.
