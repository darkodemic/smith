# ADR-0003: `smithd` as a system service outside the aggregate workload slice

Status: ADOPTED and implemented | Date: 5 September 2026 | Applies to handover chapters 5, 21.3, 25

## Context

The aggregate memory/CPU/PID limits are applied to `user-<smith-runtime-uid>.slice`, under which the rootless `dockerd` runs as a user service. Handover v2.0 did not fix where `smithd` lives and warned that an aggregate OOM could also kill the control processes.

## Decision

`smithd.service` is a system unit with `User=smith-runtime`, so it is in `system.slice`, outside `user-<uid>.slice`. The rootless `dockerd` stays a user service per the upstream model, with lingering for `smith-runtime`. The same UID gives `smithd` access to `/run/user/<uid>/docker.sock`; `smithd` waits for and checks the availability of that socket at start, because a system unit cannot formally depend on a unit inside the user manager. The control socket `/run/smith/control.sock` is created by systemd `RuntimeDirectory` with group `smith-control` and mode `0770`; the operator and `smith-operator` are members of that group, `smith-gateway` is not.

## Consequences

- The aggregate limit covers `dockerd`, RootlessKit, containers and service presets, not the control plane.
- `smithd` gets its own modest `MemoryMax` and a negative `OOMScoreAdjust` in the system slice, so it is not the first victim of host pressure.
- The A09/A10 tests additionally check that the cgroup path of `smithd` is not under `user-<uid>.slice`, and that the paths of `dockerd`, RootlessKit and every container are under it.
- Reconciliation after a `smithd` restart stays as in chapter 25: live runtimes are not shut down.

## Addendum, 30 October 2026 (VM backend, ADR-0037)

The VMM is not a child of `smithd`. Every VM runtime is a transient unit in the user manager of the `smith-runtime` account (`systemd-run --user` through `/run/user/<uid>/bus`, which exists because of lingering), inside `user-<uid>.slice`, so the aggregate limit covers QEMU, passt and virtiofsd the same way it covers `dockerd` and containers (ADR-0037 D5). The unit carries its own `MemoryMax` (guest RAM plus a margin) and `TasksMax`. A `smithd` restart does not touch the units; reconciliation finds them through the user manager and the QMP socket per runtime. A09/A10 get a check that the cgroup path of the QEMU process is under `user-<uid>.slice`.

## Addendum, 23 November 2026 (modes of the runtime directory and the socket)

The mode `0770` in the Decision no longer holds. The runtime directory `/run/smith` is `0751` (`RuntimeDirectoryMode` in `internal/setup/templates/smithd.service`), so that `smith-egress` can reach the token directory under it (ADR-0009), and the control socket itself is `0660`, owner `smith-runtime`, group `smith-control`. Who is in that group is unchanged.
