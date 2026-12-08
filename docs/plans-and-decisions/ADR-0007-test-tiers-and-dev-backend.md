# ADR-0007: Test tiers and the development rootless backend

Status: ADOPTED and implemented | Date: 5 September 2026 | Applies to handover chapters 6, 28, 29 and the milestone plan

## Context

The production backend is rootless Docker under the dedicated account `smith-runtime`, and the gateway, `smith-operator` and nftables require root changes on the host. The implementation is carried out autonomously and must not wait for root at every step, and the specification forbids counting a skipped test as a pass.

## Decision

Three test tiers with an explicit status in the acceptance report:

- **T0 unit.** Always runs. No network, Docker or root.
- **T1 development integration.** Runs when a rootless daemon named through `SMITH_TEST_DOCKER_HOST` is available. In development this is a rootless `dockerd` under the operator's account, installed as a systemd user service with the official `dockerd-rootless-setuptool.sh` from the static tarball. The code treats the endpoint and the expected daemon UID as configuration, so the same tests later run against the `smith-runtime` daemon. Gateway and forced-command semantics are tested against a test sshd instance that the test starts as the operator on a high loopback port, with the operator as the stand-in account.
- **T2 host-gated.** Runs only after `smith setup --apply`: dedicated accounts, the real gateway and operator account, host sshd drop-in, nftables rule, aggregate limits over `user-<uid>.slice`. Until then these tests are `skipped` with the reason `host setup not applied`.

The acceptance report lists the tier, versions and status for every A test. Skipped never becomes pass; the MVP is declared with an explicit list of the T2 items that are waiting.

## Consequences

- The operator's account gets a rootless Docker user service for development only; no limits are set on the operator's slice. The mechanics of the aggregate limits are tested against a temporary `systemd-run --user --slice` scope, and the real application in T2.
- The operator's rootful Docker is not used even for tests; the A01 test uses it only as a negative endpoint that must be rejected.
- Everything T1 cannot prove must be listed in the checkpoint record as open, not as done.

## Addendum, 30 October 2026 (VM backend, ADR-0037)

T1 gets a branch for the QEMU backend: it runs when `/dev/kvm` can be opened, when `qemu-system-x86_64`, `passt` and `virtiofsd` are on PATH and when a built guest image exists (`SMITH_TEST_VM_IMAGE`); otherwise these tests are `skipped` with the reason `vm backend prerequisites missing`. The development host and the reference host are the same machine with KVM, so the T1 VM branch can start right away. T2 adds: `smith-runtime` in the `kvm` group, the QEMU unit under `user-<uid>.slice`, A11 from the guest. The spike scripts are in `tests/spikes/11-vm-qemu/`.

## Addendum, 23 November 2026 (command name)

`smith setup --apply` in the T2 tier is today's `smith install --apply` (ADR-0025 D9).
