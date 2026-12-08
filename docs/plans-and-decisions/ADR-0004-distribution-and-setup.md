# ADR-0004: Distro-agnostic distribution, `smith setup` and dependency provenance

Status: ADOPTED and implemented; decision 1 (native package recipes) is replaced by ADR-0017 D3, the command is `smith install` since ADR-0025 D9, the Herdr client version rule is ADR-0027 D1 | Date: 5 September 2026 | Applies to handover chapters 6, 6.2, 10, 24

## Context

The reference host is Arch, but the tool is not Arch-specific. On this host the host sshd is disabled, Herdr is not installed, and `docker-rootless-extras` exists only in the AUR. The operator wants as few external vendors as possible and no source that is not official.

## Decisions

1. **Delivery.** Static Go binaries `smith`, `smithd` and helpers; `packaging/` with systemd/sshd templates, a setup runbook and recipes for native packages we maintain ourselves (PKGBUILD, deb, rpm). Setup detects the package manager and generates a plan from the same dependency specification.
2. **Provenance.** A component is installed only from the official distro repository or from an official upstream source with a checksum check. The AUR, unchecked `curl | sh` and third-party mirrors are not acceptable. Where no official source exists for a distro, we package and redistribute the component ourselves, with the upstream source, version, license and checksum recorded in `images/versions.lock.yaml`.
3. **Rootless Docker.** Engine, `rootlesskit`, `slirp4netns`/`passt`, `uidmap`, `fuse-overlayfs` from the distro repository. The scripts `dockerd-rootless.sh` and `dockerd-rootless-setuptool.sh` on deb/rpm come from Docker's official package `docker-ce-rootless-extras`; on Arch from the official static tarball `docker-rootless-extras-<version>.tgz` from `download.docker.com` (it also contains `rootlesskit`). Docker does not publish checksums for static artifacts, so the SHA-256 is recorded at pinning time and checked on every download. The effort is small: two shell scripts plus one binary file.
4. **Herdr.** The image gets the GitHub release asset of an exact version, checked against the SHA-256 recorded in the lock file. The official `install.sh` installs only `latest` with the SHA-256 from `latest.json`, so it is acceptable for the host client, not for the image. For the host client, setup offers the official installer or `mise use herdr@<version>`, or only checks the version if Herdr already exists. A missing Herdr on the host is a `WARN` with an `ssh -tt` fallback.
5. **`smith setup`.** The first command on a new host and the only way Smith changes the host. A guided procedure: requirements check, questions to the operator, plan/diff, explicit approval, apply, setup-state record. Idempotent; it can be run again to add remote access later.
6. **Setup questions.** Whether remote access is wanted or only local work; which interface/address is the private network; whether Herdr is used; which adapters are expected in the image. Without remote access, setup does not touch the host sshd and does not create `smith-gateway`, `smith-operator`, `smith-access`.
7. **Host sshd.** If setup enables it and the operator has no own configuration, a drop-in restricts access to the Smith accounts: `AllowUsers smith-gateway smith-operator`, `PasswordAuthentication no`, `ListenAddress` or an nftables restriction to the private interface. If sshd already runs, setup adds only `Match` blocks and shows the `sshd -T` diff. The operator's login is never opened as a side effect.
8. **Setup-state and drift.** A root-owned file with the UID/GID of the Smith accounts, subuid/subgid ranges, host UUID, interface, versions and checksums. `smithd` start and `doctor` compare them and report drift as `FAIL` for dependent profiles (see ADR-0002).

## Consequences

- The handover gets chapter 6.2 and changes in 6, 10, 24; the plan gets setup steps in P1 and P2.
- For local development the operator installs Herdr themselves; setup only checks the version.
- A separate P0 decision on the egress proxy software is needed, under the same provenance rule.

## Addendum, 5 September 2026

- **Private network discovery.** Setup lists interfaces with addresses and classifies them: VPN candidates by name and range (`wg*`, `tailscale*` with 100.64.0.0/10, `tun*`, `zt*`, `wt*`, `nebula*`), LAN interfaces with private ranges, interfaces with public addresses. Exactly one VPN candidate is proposed as the default; otherwise setup asks for a choice or manual input. A public interface is never proposed. The host sshd restriction is an nftables rule by `iifname`, not only `ListenAddress`, so that an address change neither breaks nor opens access. The operator confirms the gateway name or address the laptop uses; it is recorded in setup-state and used in `smith remote add`. `doctor` checks that the interface exists and that its address is in the recorded range.
- **Installing Herdr on the host.** On a yes answer, setup downloads the official `install.sh` to a temporary file, shows the path, size and SHA-256, offers to show the content and asks for explicit approval. The script runs from the file, as the operator, not as root, with a `HERDR_INSTALL_DIR` that setup picks; never `curl | sh`. The script itself checks the binary's SHA-256 from `latest.json` and installs only `latest`. After the install, setup compares the version with the pin from `images/versions.lock.yaml`; on a mismatch it warns and offers to download the exact release asset with a SHA-256 check from the lock file. The image build does not use `install.sh`; it downloads the pinned asset directly.
- **Pin.** Herdr 0.9.5, protocol 22, recorded in `images/versions.lock.yaml` with the SHA-256 from the official manifest; all four assets (linux x86_64 and aarch64, macOS x86_64 and aarch64) were downloaded and checked on 20 October 2026. Previous pins: 0.9.3, protocol 22 (11 October 2026), and the first, 0.8.2, protocol 20 (5 September 2026).
- **Egress tokens.** Setup creates `/run/smith/egress-tokens` (or a `RuntimeDirectory` with the same semantics) as `smith-runtime:smith-egress` `0750`; `smith-egress.service` must start after `smithd.service` so that `ReadOnlyPaths` sees the directory (ADR-0002 addendum).

## Addendum, 8 September 2026 (why `config.yaml` is root-owned in `/etc`)

The operator's question: is there a reason for the configuration to need root to change, on a machine where he is the administrator. There are reasons, and they are not just convention.

**The file declares state that root enforces.** From it `setup` renders the accounts and their UIDs, the nftables table, the `user-<uid>.slice` limits, the sshd drop-in and the units. All of these are root-owned artifacts. If the declaration sat at a lower privilege level than the enforcement, a change would silently split the two: the file would claim one thing and the kernel would enforce another, until the next `--apply`.

**A ceiling that the one it limits may change is not a ceiling.** `egress.mode` is explicitly a ceiling that the per-sandbox choice must not exceed (ADR-0006), and `resources` and `access.identity_scope` are of the same kind. The operator is the side being limited at the moment a sandbox is created, so he cannot also move the limit without a second step.

**It is a second lock behind the operator's account.** Code that gains the operator's privileges, whether through a compromised tool the operator runs locally or through any other path, still has to pass through a `sudo` that a human approves in order to widen the policy.

**And it costs nothing in daily work.** `smithd` does not reread the configuration while running: a change takes effect only after `systemctl restart smithd`, which needs root anyway. So file ownership adds no step that does not already exist. Of the client commands, only `setup` and `doctor` read the configuration; everything else asks the daemon.

The cost is real and has already bitten us: finding #54, where a change before apply left the old daemon in a restart loop. That is why parse errors name the version mismatch, and old key names are translated with a warning in `doctor` (ADR-0015).

If the ergonomics get in the way, the answer is not to loosen this file but to add a layer above it: an operator file in `~/.config/smith/` that may only **narrow** what `/etc` allows, never widen it. This is the same pattern that already exists between the ceiling, the default value and the per-sandbox choice. Today that path exists only as either-or: `/etc` wins when it exists, and `smithd` always reads it.


## Addendum, 20 October 2026 (the Herdr client does not have to match the pin)

Since Herdr 0.9.0 (endpoint generation 1) the local client attaches natively to a server of a different version, and a version difference alone neither changes nor restarts the server (herdr.dev/docs/persistence-remote, verified 20 October 2026). So `smith attach`, `doctor` and `smith install` no longer require an exact version: the same version and any two versions from 0.9.0 up are compatible. Offering the pinned release instead of the installed client remains only for a client that cannot attach natively. The decision is ADR-0027 D1.

## Addendum, 30 October 2026 (VM backend, ADR-0037)

New host dependencies of the VM backend, all from the distro repo per decision 2: `qemu-system-x86` (Arch `qemu-base`), `qemu-img`, `passt`, `virtiofsd` and `cloud-utils` (guest build). Verified 30 October 2026: on Arch all in `extra`; for Ubuntu and Fedora verify the names during implementation. The `smith-runtime` account becomes a member of the `kvm` group (`/dev/kvm`, `/dev/vhost-vsock`) in the `accounts` step, recorded in setup-state for the drift check. The guest base is the official Ubuntu cloud image whose checksum list is signed by the Ubuntu key; the serial, SHA-256 and key fingerprint go into `images/versions.lock.yaml`. Docker in the guest comes from Docker's official apt repo (`download.docker.com`, Docker CE) with a pinned version and the GPG key fingerprint in the lock, which is "an official upstream source with a check" from decision 2 (operator, 5 November 2026). Firecracker was rejected also because of this rule: it is not in the Ubuntu repos and needs a separate guest kernel (ADR-0037 section 4).

## Addendum, 23 November 2026 (what later decisions changed)

- **Command name.** `smith setup` in this document is the host installation. Since ADR-0025 D9 it is `smith install`, with `smith uninstall` for the removal (ADR-0014); `smith setup` now manages agent setups.
- **Decision 1.** Hand-written native recipes (PKGBUILD, deb, rpm) are not maintained: the packages are built with nfpm from one input per package (ADR-0017 D3 and D9, `packaging/nfpm/`).
- **Decision 8.** What `smithd` and `doctor` compare with the setup-state is narrower than written here; the current check is in ADR-0002, section "Drift check".
