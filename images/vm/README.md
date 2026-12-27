# smith-runtime VM guest image

The guest of the VM backend (ADR-0037 D2), built only through the image pipeline
(`smith-imagebuild vm`). The pipeline reads the version lock (`images/versions.lock.yaml`),
refuses `PIN_REQUIRED` entries, downloads the official Ubuntu cloud image the lock pins under
`image.vm.base` (its `SHA256SUMS` must carry a valid signature by the embedded Ubuntu cloud image
key, `keys/ubuntu-cloud-image-signing-key.asc`, whose fingerprint the lock pins too), renders
`user-data.tmpl` from the lock, and boots the image once under QEMU/KVM with that cloud-config
and a second ISO (label `smithctx`) that carries the Smith helper binaries (`bin/`), the home seed
(`seed/home-dev`, shared with the interactive recipe), `sshd_config`, Claude Code's managed
settings (shared with the interactive recipe) and `smith-session.service`. The guest installs
packages from the lock's apt snapshot and Docker CE from Docker's apt repository (key
`keys/docker-apt.asc`, version `components.docker-ce`), copies the Smith files to root-owned
paths, disables cloud-init and its own sshd, removes its host keys and powers off. The disk it
leaves is flattened into `rootfs.qcow2`; `manifest.json` next to it records the inputs (the same
`smith.image.inputs` digests the container image carries as labels), the base serial, the apt
snapshot and the component versions, and the home seed is copied beside them for the host-side
volume init.

Contract, the same as the interactive image where the VM does not change it:

- `dev` is the single UID 1000 account with GID 1000, no sudo, no password (shadow field `*`,
  never the `!` cloud-init's `lock_passwd` writes, which sshd with `UsePAM no` refuses as a locked
  account); it is a member of `docker`, because the guest is one trust domain (handover 26.3).
- `dockerd` runs in the guest on the `smith-docker` labelled disk (`/var/lib/docker`); the host
  Docker socket never enters the guest.
- The session `sshd` reads `/etc/smith/sshd_config` and listens on the guest loopback only; `dev`
  logs in with the session's authorized keys, `root` only with the per-runtime control key the
  seed share carries (plan P1). The distribution's `ssh.service` is disabled.
- `/workspace`, `/home/dev`, `/opt/smith-tools` (read-only) and `/run/smith-seed` (read-only)
  are virtiofs shares from the host (ADR-0037 D3, D7); `fstab` mounts them `nofail`.
- Claude Code, Codex (with its code-mode host), Herdr and herdr-core are links under
  `/usr/local/bin` into `/opt/smith-tools`, and `hc` is a link to `herdr-core` as in the container
  image; mise and gh are installed from their pinned releases, and Ubuntu's `python3` is there
  for agent hooks, as in the container image. The manifest's `terminals` names
  the terminal servers the guest can run (ADR-0038 D9); an image built before the field existed
  runs Herdr TUI only.
- `smith-session-init` and the other helpers live under `/usr/local/libexec`;
  `smith-session.service` starts the session (enabled when its vm mode lands, plan slice 3).
- cloud-init is disabled (`/etc/cloud/cloud-init.disabled`) and the build's host keys are
  removed: every sandbox gets its identity from its seed share.

The artefact is a directory: `rootfs.qcow2`, `manifest.json`, `seed/`. `smith image import --vm DIR`
streams it to smithd, which keeps it under `<state_dir>/images/vm/<digest>/`.
