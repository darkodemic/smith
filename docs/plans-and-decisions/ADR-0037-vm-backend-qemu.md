# ADR-0037: VM backend for sandboxes: QEMU/KVM, passt, virtiofs, no Docker on the host

Status: ADOPTED as a design (30 October 2026, operator: "QEMU instead of Firecracker is fine", "Go the way you proposed. virtiofs and qcow2", Docker-free guest build: "I agree. You can add the addendum and start the spike"); spike S1 to S7 run the same day on the development host, all points confirmed (`docs/observations/compatibility.md` section 10), open items D3 to D5 closed below; on 5 November 2026 the operator reviewed and accepted the ADR and all addenda ("I accept all of it") and decided: D7 only for VM, Docker in the guest from Docker's official apt repo (Docker CE), the profile gets the alias `vm`; implemented in seven slices by 8 November 2026 (section 8), T2 passed on the reference host on 13 November 2026 (`docs/observations/compatibility.md` section 10.4), VM18 (uninstall on the reference host) not tested yet | Date: 30 October 2026 | Related: handover chapters 2, 3, 4, 10, 11, 19, 21 and 26, plan P5 (`docs/IMPLEMENTATION_PLAN.md`), ADR-0001 (ingress relay), ADR-0002 (egress by UID), ADR-0003 (`smithd` and the aggregate slice), ADR-0004 (dependency provenance), ADR-0006 and ADR-0009 (proxy and how it is reached), ADR-0007 (test levels), ADR-0013 (image import), ADR-0014 (uninstall), ADR-0016 (file transfer), ADR-0017 (packaging), ADR-0027 (pins and refresh), ADR-0029 (capability of the service parent), `internal/backend/backend.go`, `tests/spikes/11-vm-qemu/`

## 1. Context

Today Smith has one real backend, rootless Docker under the `smith-runtime` account (handover 2), and one reserved profile `vm-isolated` that the policy and the Docker backend explicitly refuse without a fallback (`internal/sandbox/policy.go`, `internal/backend/docker/hostconfig.go`). Handover chapter 26 and plan P5 say that the VM backend comes later, that the ADR chooses between Firecracker and a minimal QEMU/KVM after a spike, and that snapshot and dynamic memory come as separate capabilities after that.

**The reason the backend is being built now is not stronger isolation, but a fuller environment.** Some projects are built so that a large part of the work goes through `docker build` or orchestration of several containers (Compose, Testcontainers). A container sandbox cannot do that: the agent has no Docker socket (handover 3), the MVP gives no Docker or Compose from the sandbox, and databases go through host service presets (handover 2). A Docker CLI without a safe daemon does not solve the need, and handing over the host socket breaks it. A guest with its own kernel and its own dockerd is the only complete solution; stronger isolation comes with it as a consequence, not as a goal.

Facts that determined the choice (verified on 30 October 2026 on the development host, Arch Linux, kernel 7.2.11, Ryzen 9 7950X, 61 GiB RAM):

- `/dev/kvm` exists (`root:kvm`, 0666 by the Arch udev rule), `kvm_amd` is loaded, `/dev/vhost-vsock` is `root:kvm` 0666 (the same Arch udev rule); other distributions give it as 0660 to the `kvm` group. The `smith-runtime` account is not a member of the `kvm` group.
- In the official Arch repos (`extra`): `qemu-base` and `qemu-system-x86` 11.1.2, `qemu-img` 11.1.2, `passt` 2026_10_02, `virtiofsd` 1.14.0, `cloud-utils` 0.34, `firecracker` 1.17.0, `guestfs-tools` 1.56, `debootstrap` 1.0.145, `ubuntu-keyring`. Not in the official repos: `cloud-hypervisor`, `mmdebstrap`. For Ubuntu and Fedora (tier 1 per ADR-0017) QEMU, passt and virtiofsd exist in the official repos; Firecracker is not in Ubuntu (verify during implementation, before `setup` gets a package list per distribution).
- Firecracker does not boot the distro kernel from the rootfs but needs a special guest kernel as a separate artifact, has no virtiofs (only block devices), and its network is a tap device. All three properties matter for this case (see D1).
- The egress policy (ADR-0002) is the nftables rule `meta skuid <smith-runtime-uid>` in the `output` hook: it applies to sockets opened by a process of that UID, not to packets forwarded from a tap interface.
- `smithd` runs as a system service (ADR-0003); the aggregate limits sit on the `user-<uid>.slice` of the `smith-runtime` account. A process that `smithd` starts as a child stays in `system.slice`, outside that limit.
- The official Ubuntu cloud image for 26.04 (`cloud-images.ubuntu.com/releases/26.04/release/`, serial `release`) is 859 MB, with `SHA256SUMS` and `SHA256SUMS.gpg`; the same Ubuntu 26.04 is the base of the container image (`images/versions.lock.yaml`), with the apt snapshot `20261024T000000Z` (T-0023).
- virtiofsd 1.14 (verified on 30 October after the install): the binary is not on the PATH, Arch puts it in `/usr/lib/virtiofsd`, Fedora in `/usr/libexec/virtiofsd`, so the `backends.qemu` configuration carries the path. UID mapping without a user namespace goes through `--translate-uid <type>:<source base>:<target base>:<count>` with the types `guest` (guest to host) and `host` (host to guest), one for each direction, the same for `--translate-gid`; `--sandbox` has the values `namespace`, `chroot` and `none`.
- The refresh of fast components (ADR-0027) downloads binaries with its own Go fetcher through `smith-egress` (`internal/imagerefresh/fetch.go`); Docker only takes part in building the layer. The proxy, therefore, does not make Docker a requirement of the pipeline.
- Backend abstraction: `Backend` has 10 required methods and 17 optional capabilities; the Docker backend implements 7 optional ones, of which `VolumeInitializer`, `VolumeArchiver` and `VolumeFileAccess` work through helper containers, and `gc`, `import`, `export`, `imagerefresh` and `imageimport` use a type assertion on those capabilities.

## 2. Decision

### D1. The VMM is QEMU/KVM; network passt; shared files virtiofs

One VM backend, `internal/backend/qemu`, with QEMU (`qemu-system-x86_64`, KVM acceleration), passt as user-mode networking and virtiofsd for shared directories. Firecracker is rejected (section 4). Reasons, by weight:

1. **Provenance (ADR-0004).** QEMU, passt and virtiofsd are in the official repos of all three tier 1 distributions. For Ubuntu we would have to redistribute Firecracker ourselves and also pin and maintain a guest kernel as a new component alongside it.
2. **Kernel from the rootfs.** The guest must have a real dockerd: overlayfs, cgroups v2, nftables, a large writable disk. The Ubuntu `linux-virtual` kernel from the same apt snapshot as the rest of the guest boots directly (`-kernel`, `-initrd`) or through the cloud image's bootloader; there is no third kernel version in the system.
3. **virtiofs.** `/workspace` and `/home/dev` stay directories on the host, so `put`, `get`, `export`, `import` and gc work without the guest's help (D3). Firecracker does not have this.
4. **ADR-0002 holds unchanged.** passt opens ordinary host sockets under the process UID, like pasta for rootless Docker, so the per-UID rule is still the only enforcement point. Tap would need `CAP_NET_ADMIN` at creation and a new rule set per interface.
5. Where Firecracker leads, a boot of about 125 ms and memory snapshot, does not decide for a dev VM that comes up once per `start`; QEMU has `savevm` and migration to a file when snapshot comes up (handover 26.2).

Nested virtualization is not needed: dockerd in the guest does not need KVM.

### D2. The guest is built without Docker on the host: a build boot over the official cloud image

The guest image is made by booting a temporary VM over the official Ubuntu cloud image, installing packages and Smith components through cloud-init (NoCloud seed, `cloud-localds`), and shutting it down; the disk that remains is the guest rootfs. This is how Packer works; the build runs in the same kernel and userland the guest will run in, and the tools are exactly those the backend needs anyway (QEMU, passt, `qemu-img`, `cloud-utils`). No root on the host, no Docker, no libguestfs appliance.

Determinism is the same as for the container image: a pinned cloud image serial with SHA-256 and a GPG signature (`SHA256SUMS.gpg`, the Ubuntu cloud image key with a pinned fingerprint in the lock), the same `apt_snapshot` from `images/versions.lock.yaml`, components with the existing URLs and checksums. The Docker build is not bit-exact today either, so that is not promised here.

The guest recipe is `images/vm/` (cloud-init `user-data` and scripts), next to `images/interactive/`. The apt package list and the component list are not duplicated by hand: they come from one source (`versions.lock.yaml` for components, a shared package list) that `smith-imagebuild` renders both into Dockerfile `ARG`s and into cloud-init. Only the install steps that are different by nature are duplicated (systemd instead of tini, a real sshd, dockerd in the guest).

What the guest contains on top of the container contract (handover 10): systemd as init, `smith-session-init` as a guest systemd service, `dockerd`, BuildKit and Compose from Docker's official apt repo (`download.docker.com`, packages `docker-ce`, `docker-ce-cli`, `containerd.io`, `docker-buildx-plugin`, `docker-compose-plugin`), with a pinned version and the fingerprint of the repo's GPG key in the lock, per ADR-0004 §2 (operator, 5 November 2026; the alternative Ubuntu `docker.io` is older and needs a separate `docker-buildx` package), a guest agent for vsock (D4), `cloud-init` disabled after the build. The `dev` account UID 1000 GID 1000 without `sudo`, as in the container; the `dev` group is created before any package, because otherwise the `docker` group takes GID 1000 (spike, run 1); `dev` is a member of the `docker` group in the guest, because the guest is one trust domain (handover 26.3). The spike used Ubuntu `docker.io` 29.1.3, which has no BuildKit without the `docker-buildx` package; Docker CE brings buildx and compose as plugin packages.

The artifact is `rootfs.qcow2` with a manifest (versions, checksums, `apt_snapshot`, base serial), in a directory per digest under `/var/lib/smith/images/vm/<digest>/`; the guest boots through its own bootloader, as in the spike, so there are no `vmlinuz` and `initrd` artifacts (implementation plan P2, operator 5 November 2026; direct kernel boot stays a possible optimization). `smith image import` for VM is a copy of those files through the existing chunk transport (ADR-0013), not `docker load`.

### D3. Data: virtiofs for `/workspace` and `/home/dev`, qcow2 for Docker in the guest

| What | Where on the host | How in the guest | Lifetime |
| --- | --- | --- | --- |
| `/workspace` | `/var/lib/smith/sandboxes/<id>/workspace/` | virtiofs tag `workspace` | like a named volume today: survives `stop` and `destroy`, deleted by `--purge` |
| `/home/dev` | `/var/lib/smith/sandboxes/<id>/home/` | virtiofs tag `home` | the same |
| `/var/lib/docker` and build cache | `/var/lib/smith/sandboxes/<id>/docker.qcow2` (thin, upper bound from the configuration) | virtio-blk, ext4 | survives `stop`, deleted by `--purge`; `smith gc` may trim it when the VM is off |
| rootfs | `images/vm/<digest>/rootfs.qcow2` | qcow2 overlay per runtime over a read-only base | runtime: created in `Provision`, gone in `DestroyRuntime` |

The Docker disk also carries containerd's root (amended 13 November 2026 after T2): Docker 29 keeps image content and snapshots in the containerd image store under `/var/lib/containerd`, so `smith-session-init` binds the disk's `smith-containerd` directory over that path before dockerd starts; with only `/var/lib/docker` on the disk every image was lost with the run's root overlay.

The hybrid is a conscious compromise: Docker's overlay2 does not work over virtiofs, so `/var/lib/docker` must be on a block device, while workspace and home stay on the host so that host-side operations work without the guest. The alternative "everything in block images" is cleaner for a future snapshot, but `put`, `get` and `export` would depend on a live guest or on libguestfs; it is rejected (section 4).

virtiofsd runs per share, as a process under `smith-runtime`, without root, with `--sandbox namespace` (confirmed in spike S2 as an ordinary user). Ownership: the directories on the host belong to `smith-runtime`, the guest sees them as `dev` UID 1000 through `--translate-uid map:1000:<smith-runtime-uid>:1` and `--translate-gid map:1000:<smith-runtime-gid>:1` (the account's uid and primary gid from the account database, which its user manager gives the virtiofsd units; not the daemon's effective gid, which `Group=smith-control` in `smithd.service` sets to another group, T2 finding of 13 November 2026); every other guest ID is squashed to the same host ID (`squash-guest:0:<uid>:1000` and `squash-guest:1001:<uid>:64535`, the same for GID), because an unprivileged virtiofsd cannot assign someone else's ID and without this file creation fails with `EPERM` (spike, run 1). The tools share is `--readonly`. `VolumeInitializer`, `VolumeArchiver` and `VolumeFileAccess` get implementations that work directly on those directories, without helper containers; the interfaces do not change.

### D4. Network and ingress: passt, vsock relay, the same proxy contract

- **Egress.** Every runtime has its own passt process (`--socket`, QEMU `-netdev stream` or `-netdev passt`, the spike chooses). passt runs under `smith-runtime`, so the ADR-0002 rule covers the guest and all containers in it without a single new line. The guest gets `HTTP_PROXY`/`HTTPS_PROXY=http://session:<token>@<gateway>:<port>` and `NO_PROXY` as a container does today (ADR-0009), through the session's launch document; dockerd in the guest gets the same proxy through its systemd drop-in, and build containers inherit it through Docker's `proxies` config of the `dev` account. passt must not copy the host's addressing (by default it gives the guest the host's LAN address and gateway, spike S4): the backend gives it a fixed private address, netmask and gateway (`--address`, `--netmask`, `--gateway`, without copying routes and addresses), so the gateway is a Smith constant that `smithd` writes into the guest's proxy URL, like `10.0.2.2` with RootlessKit; that the gateway maps to the host loopback was measured (S4, HTTP 200 in about 1 ms). Both QEMU forms work (S7): the built-in `-netdev passt` and `-netdev stream` to a passt socket; the implementation chooses the built-in one if it accepts the addressing options, otherwise `stream`. Applications that do not respect the proxy have no way out; that is the same desired behavior as today. `no-egress` is a guest without a network card. The guest gets no resolver (passt `--dns none`, amended 13 November 2026 after T2): the ADR-0002 rule drops the runtime account's DNS like any other direct traffic, so a forwarded resolver (`--dns-forward`, as first implemented) only made every lookup in the guest wait 45 s for a timeout; names are resolved by smith-egress on `CONNECT`, as for containers (handover A11).
- **Ingress.** The `smith-ingress` relay stays the only way in (ADR-0001). Instead of `docker exec ... smith-connect` the relay opens a vsock connection (`vhost-vsock`, a CID per runtime) to a bridge in the guest's `smith-session-init` that connects to `127.0.0.1:2222`. The daemon's control channel goes over the same bridge: the backend's `Executor` is SSH as root through vsock, with a key per runtime that the guest sshd accepts only for root and without forwarding (implementation plan P1, operator 5 November 2026). The guest sshd listens only on the guest loopback; no guest port is on the host loopback, so audit, `access lockdown --disconnect` and `no-egress` work as today. vsock is confirmed from an unprivileged process (spike S3, `/dev/vhost-vsock` in the `kvm` group); the fallback passt forward is not needed and is not implemented.
- **Device access.** `smith-runtime` becomes a member of the `kvm` group (`/dev/kvm`, `/dev/vhost-vsock`); `setup` does this in the `accounts` step and records it in setup-state, uninstall removes it through `@if-member` (T-0030). `/dev/net/tun` is not needed.

### D5. Resources and the place in the cgroup hierarchy

Every runtime is a transient systemd unit in the user manager of the `smith-runtime` account (`systemd-run --user` over the bus `/run/user/<uid>/bus`, which exists because of lingering), inside `user-<uid>.slice`, and therefore under the aggregate limits from handover 21 and ADR-0003, next to `dockerd`. The unit carries QEMU, its passt and the virtiofsd processes, with `MemoryMax` = guest RAM plus a margin, `TasksMax` and the sandbox labels in `Description`. The usage measure is the unit's `memory.current`, not the process RSS: virtiofsd maps the same memfd as QEMU, so RSS and PSS double count (spike S6). Measured for a 4 GiB guest after a package install: cgroup 2.9 GiB, of which about 2.1 GiB touched guest memory, under 150 MiB the VMM and helper processes, the rest host page cache over the qcow2 files; the disks therefore use `cache=none` (the guest already caches), and the margin is fixed after that measurement during implementation, initial value 512 MiB. A `smithd` restart does not touch the units; `ListRuntimes` finds them through the user manager and the QMP socket per runtime, as it finds relays through `/proc` today.

The sandbox's `--memory-max` becomes the guest RAM size; without it the guest gets `backends.qemu.default_memory` (8 GiB, amended 13 November 2026: the container default of 40 GiB is a ceiling, and as guest RAM it would be held by one sandbox), never more than `resources.sandbox_defaults.memory_max`; the number of vCPUs is `backends.qemu.default_cpus` for every VM sandbox (amended 26 November 2026: the first text named a new flag `--cpus` with a default from `sandbox_defaults`; it was not built and is not part of this decision any more, see the note of that day at the end). No balloon and no hotplug in the first version: `inspect` shows the configured memory and the actual RSS of the unit separately (handover 26.1). The unit's `memory.max` is not lowered below the configured guest RAM.

### D6. Lifecycle through QMP, without `SUSPENDED`

| Backend method | QEMU backend |
| --- | --- |
| `Provision` | overlay qcow2 over the rootfs, `docker.qcow2` if it does not exist, a seed with the session identity (host keys, control key, proxy env) as a read-only virtiofs share (plan P3), assignment of a CID and a QMP socket; the VM is not started |
| `Start` | transient unit with QEMU, passt, virtiofsd; waits for the vsock agent and sshd through the relay, like the handshake through the relay today |
| `Stop` graceful | QMP `system_powerdown`, wait up to the grace period, then QMP `quit`; `Stop` kill = `quit` at once |
| `Pause`/`Unpause` | QMP `stop`/`cont`; the same semantics as Docker pause (also freezes sshd, handover 3) |
| `Inspect` | QMP `query-status` plus the unit state |
| `DestroyRuntime` | deletes the overlay, the seed, the QMP socket; never `workspace`, `home` or `docker.qcow2` |
| `DestroyVolumes` | deletes those three, only from the purge path |

`system_powerdown` until the QEMU process exits takes 2 s on an Ubuntu guest (spike S6). `SUSPENDED`, memory snapshot and dynamic memory stay reserved for a later decision; handover 26.1 and 26.2 do not change.

### D7. Fast components through a tools generation on the host, not through a rebuild

Claude Code, Codex and Herdr do not go into the guest rootfs. They live in a generation on the host, `/var/lib/smith/tools/<gen>/`, which the guest gets as a read-only virtiofs share at `/opt/smith-tools` with links in the PATH (`/usr/local/bin/claude` in the guest is a link to `/opt/smith-tools/claude`, so the ADR-0028 launcher stays as it is). Refresh (ADR-0027) for VM is: the existing fetcher downloads and checks the binaries into a new generation, atomically switches the `current` link, and the guest sees it at the next `start`. Generations are cleaned up by the same parent rules and minute boundary as layers today (T-0003). The rootfs is rebuilt only when the base, the `apt_snapshot` or the slow packages change, like a full build today.

For VM this is simpler than a layer and needs no Docker. The scope is VM only (operator, 5 November 2026): the container image keeps the refresh layer from ADR-0027.

### D8. Profile, configuration and moving from containers

- The profile keeps the canonical name `vm-isolated`, already reserved in the code, the configuration (`sandbox_defaults.profile`) and handover 4, and gets the alias `vm` (operator, 5 November 2026): the CLI `--profile vm` and the config value `vm` are normalized to `vm-isolated`, `inspect` and `list` show the canonical name; the cheatsheet is updated in the same commit (rule 2). The description changes to "separate kernel, full Docker and Compose in the guest, for projects that build and orchestrate containers and for unknown code". There is no fallback to a container when the backend is not installed (handover 4 stays).
- `config.yaml` gets a `backends.qemu` section (enabled, binary paths, default vCPU, `docker.qcow2` limit); `doctor` checks the packages, the `kvm` group, the devices and the guest image when the backend is enabled.
- Moving an existing sandbox from a container to a VM is `smith export` then `smith import --profile vm-isolated` (ADR-0016, handover 26.3): cold, explicit, with no promise about live processes. Docker named volumes are not shared with the VM.
- The first implementation slice targets a host that has both backends; `install` still sets up rootless Docker. A host with only the VM backend needs the `rootless-docker` and `image` steps to become conditional on the enabled backends; that is a later slice, the design does not prevent it.

```mermaid
flowchart LR
  subgraph host["Host, account smith-runtime"]
    smithd["smithd (system.slice)"]
    relay["smith-ingress relay<br/>127.0.0.1:lease port"]
    subgraph unit["transient unit in user-uid.slice"]
      qemu["qemu-system-x86_64<br/>KVM, QMP"]
      passt["passt"]
      vfs["virtiofsd x3<br/>workspace, home, tools"]
    end
    data["/var/lib/smith/sandboxes/id/<br/>workspace, home, docker.qcow2"]
    tools["/var/lib/smith/tools/gen/"]
    egress["smith-egress<br/>127.0.0.1:proxy port"]
    nft["nftables: meta skuid smith-runtime"]
  end
  subgraph guest["Guest: Ubuntu 26.04, systemd"]
    agent["vsock agent -> 127.0.0.1:2222"]
    sshd["sshd (loopback)"]
    dockerd["dockerd + compose"]
    dev["dev: Herdr, Claude, Codex, VS Code server"]
  end
  smithd -- "systemd-run --user, QMP" --> unit
  relay -- "vsock CID" --> agent --> sshd
  vfs --- data
  vfs --- tools
  qemu -- "virtio-net" --> passt -- "HTTPS_PROXY" --> egress
  passt -. "everything else" .-> nft
  dockerd -- "proxy env" --> passt
```

## 3. Consequences

Positive:

- Projects that build and orchestrate containers get a real Docker in the sandbox, and still no agent process sees the host Docker socket.
- The session contract, SSH alias, Herdr, VS Code, auth and git profiles, `put`/`get`, export and import stay the same over both backends; the service code changes capability implementations, not interfaces.
- Egress, ingress and the aggregate limits stay on the same mechanisms (UID rule, relay, slice), so `doctor` and the T2 tests are extended, not rewritten.
- The guest pipeline does not depend on Docker; refresh without a rebuild.

Negative:

- Two kinds of image to maintain: a Dockerfile and a cloud-init recipe, two build paths in T1, even if from shared lists.
- A larger footprint per sandbox: guest RAM is reserved once the guest touches it, the rootfs and `docker.qcow2` take gigabytes; `gc` and `inspect` must show that.
- New host dependencies and membership in the `kvm` group; `setup`, `doctor`, uninstall and packaging get steps.
- Service presets (handover 19) make no sense in the VM profile; they stay for containers.

Risks:

- virtiofsd without root passed the spike (S2) with the operator's identity mapping; mapping to a `smith-runtime` UID that is not the UID of the process that creates the files is checked in T2.
- vsock access from an unprivileged process passed the spike (S3) on Arch; if a tier 1 distribution provides `/dev/vhost-vsock` differently, `setup` adds a udev rule.
- Boot time and the VMM's RSS decide whether `start` is acceptable in daily work; the spike measures, the goal is under 10 s to sshd with a warm cache.
- The Ubuntu cloud image changes its serial; the lock pins the serial and checksum, `install` builds a new image when the pin changes, as it does today for `base`.

## 4. Alternatives considered

| Alternative | Why it was rejected |
| --- | --- |
| Firecracker | Not in the Ubuntu repos (ADR-0004), needs a separate guest kernel, no virtiofs, tap needs `CAP_NET_ADMIN` and new nftables rules. Its advantages (boot, snapshot) do not decide for a dev VM. |
| Cloud Hypervisor | Not in the official Arch repos. |
| Kata or gVisor under Docker | A different runtime under the same daemon, but the agent still needs dockerd in the sandbox; Kata in rootless Docker is not a supported path, gVisor does not give a full kernel for dockerd. |
| Docker-in-Docker in a container | Needs a privileged container or rootless-in-rootless with fuse-overlayfs; breaks the hardening from handover 3 and 11. |
| Guest from the Dockerfile (`docker export` then tar into ext4) | Works, but ties the VM backend to rootless Docker on the host and leaves refresh as a rebuild; the operator asks that Docker not be a requirement. Stays as a path if the cloud-init recipe shows problems. |
| `virt-customize` (libguestfs) instead of a build boot | Works without root, but pulls in the libguestfs appliance; fallback for D2. |
| `debootstrap`/`mmdebstrap` | `debootstrap` needs root or fakechroot; `mmdebstrap` is not in the official Arch repos. |
| Everything in block images (no virtiofs) | Cleaner for snapshot, but host-side `put`, `get`, `export` would depend on the guest or on libguestfs. |
| Tap network with per-interface rules | A new enforcement point next to ADR-0002, `CAP_NET_ADMIN` at creation, a root-owned tap per runtime. |
| VMM as a child of `smithd` | Outside the aggregate limits (ADR-0003), dies with a daemon restart. |

## 5. Out of scope

Memory snapshot and `SUSPENDED`, memory balloon and hotplug (handover 26.1, 26.2), nested virtualization, GPU passthrough, a host with only the VM backend (conditional setup steps), moving the container refresh to a tools generation, a Docker Hub or registry mirror in the guest, a per-sandbox egress allowlist.

## 6. Addenda to other documents

Addenda added the same day, each pointing to this ADR: ADR-0001 (vsock relay), ADR-0002 (passt under the UID, tap forbidden), ADR-0003 (transient units in the user manager), ADR-0004 (packages and the `kvm` group), ADR-0006 and ADR-0009 (same token and gateway, spike), ADR-0007 (T1 VM branch), ADR-0013 (import of files by digest), ADR-0014 (uninstall steps), ADR-0016 (host directories, export/import move), ADR-0017 (`recommends`), ADR-0027 (tools generation), ADR-0029 (does not apply in the guest), handover 4 and 26, plan P5, `docs/ARCHITECTURE.md`, `IMPLEMENTATION_MILESTONES.md`.

## 7. Spike before implementation

Scripts in `tests/spikes/11-vm-qemu/`, run by the operator on the development host, the result goes into `docs/observations/compatibility.md` as a new section. No step needs root; the packages `qemu-base`, `qemu-img`, `virtiofsd`, `cloud-utils`, `cdrtools` and `socat` are installed from the official repos before the spike.

| # | Question | Evidence |
| --- | --- | --- |
| S1 | Does the official cloud image pass the GPG and SHA-256 check and boot under KVM as an unprivileged user | `01-fetch-image.sh`, `02-boot.sh`: time to sshd, to the end of cloud-init |
| S2 | virtiofsd without root: sandbox mode, UID mapping of the host owner to `dev` 1000, a write from the guest visible on the host with the expected owner | `02-boot.sh` check of the `workspace` share |
| S3 | vsock from an unprivileged process to a guest service, ssh through a vsock ProxyCommand | `02-boot.sh`, `socat` in the guest and on the host |
| S4 | The passt gateway address reaches a host loopback service (like ADR-0009 spike 7), and not the LAN | `02-boot.sh`, `http.server` on the host |
| S5 | `docker build` and `docker compose up` work in the guest, the build cache survives a VM restart | `02-boot.sh`, `docker.qcow2` |
| S6 | RSS of QEMU, passt and virtiofsd against the configured guest RAM; `system_powerdown` until shutdown | `02-boot.sh` measurements |
| S7 | QEMU `-netdev passt` (built-in start) against `-netdev stream` to a manually started passt | `02-boot.sh` option `NETDEV` |

Run on 30 October 2026 in four runs, results and observations in `docs/observations/compatibility.md` section 10; all points confirmed, and D3, D4 and D5 above were completed with the measured values. Guest boot to `multi-user.target` 7.7 to 8.0 s, `docker build` 1.7 s with cache, `compose up` of two services 4.5 s, the cache survives a VM restart.

## 8. Where we are and what comes next

30 October 2026: design adopted, ADR and addenda written in the worktree `.worktrees/vm-backend` (branch `feat/vm-backend`); the operator installed the packages, spike S1 to S7 run and recorded, D3 to D5 closed. Implementation plan `2026-11-05-vm-backend-implementation.md` written and adopted on 5 November 2026 (seven slices, decisions P1 to P5). Next: a docs-only PR, then slice 1.

6 and 7 November 2026: slices 1 to 3 merged into `main`; the T1 test on a real guest passed on 6 November (`docs/observations/compatibility.md` section 10.1). Slice 4 (setup, doctor, uninstall, packages) implemented on 7 November: packages per family, membership of `smith-runtime` in `kvm` through `@if-group`, the directories `sandboxes/`, `images/vm/` and `tools/`, the guest image through the `smith install` image phase, doctor rows `vm-*`, `@stop-runtime-vms` in uninstall, VM packages as `recommends` in the nfpm recipes. Slice 5 (access through the daemon, proxy for Docker in the guest) and slice 6 (tools generation, `internal/toolsgen`, refresh builds and prunes generations, the guest shares the resolved generation) implemented on 7 November with T1 evidence (`compatibility.md` 10.2 and 10.3). Slice 7 (import `--profile vm`, gc over the VM stores, `inspect`, acceptance range VM01 to VM20, runbook `docs/runbooks/vm-backend.md`) implemented on 8 November: the code of all slices is on `main`; T2 on the reference host and dogfooding wait for the operator.

13 November 2026: `main` pushed. T2 on the reference host found that the daemon's hardened unit (`PrivateDevices=yes`, no `AF_VSOCK` in `RestrictAddressFamilies=`) and the QEMU backend did not fit: the device probe moved into a unit of the runtime account's user manager and the host drop-in adds `AF_VSOCK` when the backend is enabled (plan document, "Where we are"). The hardening of the daemon unit stays as it is; the daemon never opens the devices itself. Four more findings followed the same day (guest image reference, share gid, guest egress and DNS, containerd's root and the docker client proxy across a restart), all fixed; T2 then passed end to end on the reference host (`docs/observations/compatibility.md` section 10.4). Left: VM18 (uninstall) and the operator's decisions named in the plan document.

22 November 2026 (ADR-0038 D9, the herdr-core terminal in a VM sandbox): D7's tools generation carries herdr-core as a fourth component, the guest image links `/usr/local/bin/herdr-core` into `/opt/smith-tools` with `hc` as a link to it, and its manifest names the terminal servers the guest can run (`terminals`). The session document gains `terminal`, written only for a terminal other than Herdr TUI, and the guest supervisor reads it. The backend refuses a herdr-core sandbox on a guest image or a tools generation that cannot run it. The guest image has one more input, so `smith install` builds it again.

23 November 2026: the `--cpus` flag of D5 is not implemented; a VM sandbox gets `backends.qemu.default_cpus`.

26 November 2026 (issue #50): the `--cpus` flag is taken out of D5. One value for the host, `backends.qemu.default_cpus`, has been enough on the reference host, and a flag per sandbox is a change of the CLI surface that can come later without breaking anything. D5 and the comment in the configuration template say so now; VM18, the other half of that issue, is still open.

26 November 2026 (issue #67): the install gives the VM backend its first tools generation. Until now only a refresh built one (D7), and the install ran a refresh only after it imported a new container image, when the daily refresh was on. Switching the backend on at a host whose container image was current, or with the daily refresh off, ended the install with the `doctor` row `VM backend: tools generation` failing and VM sandboxes without an agent. The image phase now asks `smithd` after the guest image and, when there is no generation, runs a refresh with `tools_only`: it resolves and verifies the releases as every refresh does, builds the generation, and leaves the container image, its tag and the refresh record alone. `image_refresh.enabled` does not gate it, because the first generation is what makes a VM sandbox usable, not an update. A failure does not fail the install; `smith image refresh` is left for the operator. `tools_only` is a parameter of the control API only, `smith image refresh` has no flag for it.
