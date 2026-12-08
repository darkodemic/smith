# VM backend: implementation plan (ADR-0037)

- **Status:** DONE except VM18: all seven slices are implemented (5 to 8 November 2026) and the T2 pass on the reference host passed on 13 November 2026; VM18 (uninstall with VM sandboxes) is `not-tested`, left for a later test by the operator's decision.
- **Date:** 5 November 2026, shortened in November 2026
- **Related:** ADR-0037 (VM backend, QEMU/KVM) and its addenda in ADR-0001, 0002, 0003, 0004, 0006, 0007, 0009, 0013, 0014, 0016, 0017, 0027, 0029; `docs/observations/compatibility.md` section 10 (spike 11, the T1 tests and the T2 pass in 10.4); `docs/runbooks/vm-backend.md`

This document keeps the plan decisions P1 to P5 that refine ADR-0037, the slices with their outcome, the data model and the definition of the acceptance range VM (section 9, which `internal/acceptance/matrix.yaml` names as its source). The table of code facts of 5 November 2026, the per-slice task lists and the day-by-day record of the T2 pass were removed; the code, ADR-0037 and `docs/observations/compatibility.md` carry them. Section numbers are those of the original plan.

## 2. Plan decisions (they refine ADR-0037, they do not change it)

The operator accepted P1, P2 and P3 and put the acceptance range `VM` into scope `v1` on 5 November 2026: the VM backend is a condition for v1.

- **P1. The channel for execution in the guest is OpenSSH as root through vsock, not an own protocol.** The QEMU backend `Executor` opens an SSH session to the guest sshd through vsock. The control channel key is generated per runtime in `Provision`; the private part stays in the runtime state directory, the public part goes into the seed (P3). Guest sshd allows root only with that key, without forwarding. A command for `dev` runs through `smith-session-init vm exec`; the root allowlist of the container executor carries over unchanged. Why: it reuses the sshd the guest has anyway, the daemon already has an SSH client, and the trust is the same as the Docker socket today (whoever has the key is root in the guest, and the guest is one trust domain). An own guest agent with a JSON protocol over vsock would be more code and more surface.
- **P2. The guest boots through its own bootloader; no kernel extraction.** The guest image artifact is only `rootfs.qcow2` plus `manifest.json`; `vmlinuz` and `initrd` from the first text of ADR-0037 D2 are dropped, because extracting them would need mounting the image on the host. Direct kernel boot remains a possible later optimization. ADR-0037 D2 was corrected the same day.
- **P3. The session seed is a read-only virtiofs share, not an ISO.** `Provision` creates `/var/lib/smith/sandboxes/<id>/seed/` with `session.json` (sandbox ID, run ID, hostname, proxy environment, sshd port), the session sshd host keys and the control channel public key. The guest gets it as the virtiofs tag `seed`; `smith-session-init` reads it at start. cloud-init is used only when building the image.
- **P4. `smith-session-init` in the guest is a systemd service and holds the vsock bridge.** The same binary as in the container, in the mode `smith-session-init vm` as `smith-session.service`: it reads the seed, writes the sshd configuration and host keys, starts sshd on `127.0.0.1:2222`, Herdr and the agent, and opens a vsock listener on port 2222 that connects each connection to `127.0.0.1:2222`. The relay (dev) and the control channel (root) both go through that bridge; sshd tells them apart by key. Shutdown: QMP `system_powerdown` makes systemd send SIGTERM to the service, which stops the agent, Herdr and sshd in the same order as in the container.
- **P5. Two backends in one daemon, choice by profile.** The daemon holds a `backend.Set` (Docker, optionally QEMU, fake in tests) and chooses by the sandbox profile; the registry has a column `sandboxes.backend`, because a sandbox profile does not change after creation and reconciliation after a restart must know which backend to ask. Image and refresh operations of the container image stay on the Docker backend; the QEMU backend has its own image store and its own part in `gc`. The backend is enabled with `backends.qemu.enabled` in `config.yaml`; `runtime.backend: docker-rootless` stays as it is.

## 3. Slices

Each slice left the product correct with `backends.qemu` disabled.

```mermaid
flowchart LR
  s1["1 Two backends<br/>and profile"] --> s2["2 Guest image:<br/>recipe, build, import"]
  s1 --> s3["3 QEMU backend<br/>core"]
  s2 --> s3
  s3 --> s4["4 Setup, doctor,<br/>uninstall, packages"]
  s3 --> s5["5 Ingress, access,<br/>Herdr, VS Code"]
  s5 --> s6["6 Tools generation<br/>and refresh"]
  s5 --> s7["7 Export/import,<br/>runbook, acceptance"]
```

| Slice | What it delivered | Implemented |
| --- | --- | --- |
| 1 | `backend.Set` and the choice by profile, the column `sandboxes.backend`, the `backends.qemu` config block, the profile `vm-isolated` with the alias `vm`, `--profile` on `up` and `project set` | 5 November 2026 |
| 2 | The guest image: the recipe `images/vm/` (cloud-config, guest `sshd_config`, `smith-session.service`), the lock entries `image.vm.base` and `components.docker-ce`, `smith-imagebuild vm` (a build boot over the official Ubuntu cloud image, without Docker on the host), `smith image import --vm`, `task image-vm` | 5 November 2026 |
| 3 | The QEMU backend core: `internal/vsock`, `internal/vmseed`, `internal/backend/qemu` (units per share, passt and QEMU in a transient slice with `MemoryMax`, the executor as root SSH through vsock, volumes over host directories, QMP for inspect, pause and stop, statistics from the slice cgroup), `smith-session-init vm`, `smith-ingress --vsock-cid` | 5 November 2026; T1 evidence 6 November 2026 |
| 4 | Setup, doctor, uninstall and packages, all conditional on `backends.qemu.enabled`: the VM packages per distribution family, `smith-runtime` in the group `kvm`, the directories `sandboxes/`, `images/vm/` and `tools/`, the guest image in the `smith install` image phase, the uninstall step that stops the guests, the doctor rows `vm-*`, the VM packages as `recommends` in nfpm | 7 November 2026 |
| 5 | Ingress and access: the operator path (`smith ssh`, `code`, `attach`, `put`, `get`) turned out to be backend-neutral and was not changed; new are the proxy for the SSH login, for `dockerd` in the guest and for the guest docker client | 7 November 2026 |
| 6 | The tools generation: `internal/toolsgen` builds a generation with `claude`, `codex` and `herdr` under `/var/lib/smith/tools/`, the image refresh builds it after the container layer, the guest shares it at `/opt/smith-tools` and keeps its generation while it runs | 7 November 2026 |
| 7 | `smith import --profile vm`, `smith gc` over guest images, tools generations and Docker disks, the `vm` row in `inspect`, the acceptance range VM, the runbook `docs/runbooks/vm-backend.md` | 8 November 2026 |

The T2 pass on the reference host (13 November 2026) found five defects that no T1 test had seen, all fixed the same day: the QEMU probe opened `/dev/kvm` inside the hardened `smithd.service`; the policy used the container image reference for the VM profile; the virtiofsd units mapped to the daemon's group instead of the runtime account's primary group; `dockerd` in the guest started before the proxy drop-in was written and the guest had the host's resolvers; and the containerd image store was not on the Docker disk, so images did not survive a restart. The record is in `docs/observations/compatibility.md` section 10.4. Three points of that pass were decided by the operator and implemented: `backends.qemu.default_memory` (8 GiB) is the guest RAM without `--memory-max`; the doctor row `vm-image` warns when the stored image's inputs differ from the recipe; the guest is named after the sandbox. Cleaning up after the pass found one more: `smith gc` kept every earlier build of the guest image, because it matched the tag alone; an earlier build of a tag is now marked as shadowed and collected unless a sandbox pins it or a run was provisioned from it.

## 4. Data model

| Place | Content |
| --- | --- |
| `/var/lib/smith/sandboxes/<id>/workspace/`, `home/` | virtiofs shares; owner `smith-runtime`, the guest sees `dev` (map) |
| `/var/lib/smith/sandboxes/<id>/docker.qcow2` | thin disk, `docker_disk_max` |
| `/var/lib/smith/sandboxes/<id>/seed/` | P3; rewritten in every `Provision` |
| `/var/lib/smith/sandboxes/<id>/runtime/<run>/` | overlay qcow2, QMP socket, passt socket, control key, serial log; deleted by `DestroyRuntime` |
| `/var/lib/smith/images/vm/<digest>/` | `rootfs.qcow2`, `manifest.json`, home `seed/` |
| `/var/lib/smith/tools/<gen>/`, `tools/current` | tools generation |
| registry | `sandboxes.backend`, `sandboxes.cpus`; `runtimes` gets `cid` and `unit` |

## 7. Risks

- `cache=none` needs the host file system to support O_DIRECT over qcow2 (ext4, xfs and btrfs without `nodatacow` problems are fine; btrfs with CoW over qcow2 is slow).
- Rootless virtiofsd maps all unmapped IDs to `smith-runtime`; a file that belongs to root in the guest loses its owner on the host. For workspace and home that is acceptable (a named volume through subuid does the same); for `export` the IDs from the guest cannot be reconstructed.
- The two image recipes (Dockerfile and cloud-config) can drift apart; `ComputeInputs` and a shared package list reduce the risk, they do not remove it.

## 9. Acceptance range VM (v1)

Range `VM01` to `VM20` in `internal/acceptance/matrix.yaml`, scope `v1` (operator, 5 November 2026). T1-level evidence is the VM branch of the integration tests (ADR-0007 addendum; it is skipped with a reason without `SMITH_TEST_VM_IMAGE` or without an openable `/dev/kvm`), T2 is the reference host after an install with `backends.qemu.enabled: true`. The results are in `docs/observations/acceptance-results.yaml`.

| ID | What is checked | Level |
| --- | --- | --- |
| VM01 | Profile `vm-isolated` with alias `vm`: CLI and config normalize, `create` records backend `qemu`, `inspect` and `list` show the canonical name | T0, T1 |
| VM02 | Two backends in one daemon: `vm-isolated` rejected without `backends.qemu.enabled`, accepted with it, the container profile unchanged | T0 |
| VM03 | The guest image is built without Docker on the host from the official Ubuntu cloud image with a signed `SHA256SUMS`, Docker CE from Docker's apt repo, `manifest.json` with the inputs digest | T1 (build boot) |
| VM04 | `smith image import --vm` and the `smith install` image phase place the image in the daemon store; `image.status` finds it | T0, T1 |
| VM05 | The guest boots through its own bootloader and the control channel answers in less than 10 s after `start` | T1 |
| VM06 | The control channel is root SSH through vsock with a per-run key; commands run as `dev` with the workload environment, root only for the helper allowlist | T1 |
| VM07 | `/workspace` and `/home/dev` are virtiofs shares of host directories with id mapping: the host sees what the guest writes and the other way around, `dev` does not read the host private key | T1 |
| VM08 | `dockerd` in the guest on its own qcow2 disk, `dev` in group `docker`, the disk survives `stop`/`start` | T1 |
| VM09 | `docker build` and `docker compose` with Docker CE in the guest, the build cache survives a restart | T2 (dogfooding) |
| VM10 | The session egress proxy reaches the SSH login, `dockerd` and the guest docker client (fixed passt addressing, gateway `10.0.2.2`) | T1 |
| VM11 | Egress of the guest and of the container in it goes only through smith-egress (ADR-0002 per-UID rule), direct egress rejected (A11 from the guest) | T2 |
| VM12 | Ingress relay through vsock (`smith-ingress --vsock-cid`), SSH as `dev` with a pinned host key through the published port | T1 |
| VM13 | The `smith put`/`get` path: the guest sftp subsystem through the relay | T1 |
| VM14 | Pause and resume through QMP, statistics from the slice cgroup, `MemoryMax` = RAM + margin | T1 |
| VM15 | Clean shutdown (ACPI `system_powerdown`) within the grace period; a new `start` keeps the workspace and the Docker disk | T1 |
| VM16 | `destroy` and `purge` leave no units, sockets or directories | T1 |
| VM17 | `smith install` with `backends.qemu.enabled`: packages, `smith-runtime` membership in `kvm`, directories, guest image; `doctor` rows `vm-*` PASS | T2 |
| VM18 | `smith uninstall` stops the guests, removes the membership in `kvm` and names the VM data it keeps without `--purge-data` | T2 |
| VM19 | Tools generation: refresh builds a generation, the guest shares it at `/opt/smith-tools` and keeps it while it runs, the new one arrives at the next start, prune keeps the live ones | T1, T2 (real resolution) |
| VM20 | Move and maintenance: `smith import --profile vm` (without a cache volume), `smith gc` over guest images, tools generations and Docker disks, `inspect` shows RAM, vCPU, generation and disk | T0 |

## What is open

VM18 is the one VM item still `not-tested`: `smith uninstall` on a host with VM sandboxes (the guests are stopped, the membership in `kvm` is removed, the VM data that stays without `--purge-data` is named). It needs an uninstall of the reference host and is left for a later test by the operator's decision.
