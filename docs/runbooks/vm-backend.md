# Runbook: VM backend (sandbox as a QEMU/KVM guest with its own Docker)

Date: 8 November 2026 | Applies to ADR-0037 (D1 to D8), plan `docs/plans-and-decisions/2026-11-05-vm-backend-implementation.md` and the addenda to ADR-0001, 0002, 0003, 0004, 0007, 0009, 0013, 0014, 0016, 0017, 0027.

The profile `vm-isolated` (alias `vm`) runs a sandbox as a virtual machine with its own kernel and a `dockerd` in the guest. It is meant for projects that build and orchestrate containers (`docker build`, `docker compose`) and for unknown code. The container profiles stay as they are; one `smithd` runs both backends (ADR-0037 D8).

## 1. What the host needs

- KVM: `/dev/kvm` and `/dev/vhost-vsock` (module `vhost_vsock`). Both are `root:kvm`; the `smith-runtime` account becomes a member of the `kvm` group through `smith install`.
- Packages per family (`smith install --plan` prints them in the `packages` step; the nfpm packages declare them as `recommends`): Arch `qemu-base qemu-img virtiofsd passt cdrtools`; Debian and Ubuntu `qemu-system-x86 qemu-utils virtiofsd passt genisoimage`; Fedora `qemu-kvm-core qemu-img virtiofsd passt genisoimage`; openSUSE `qemu-x86 qemu-tools virtiofsd passt xorriso`; RHEL family `qemu-kvm qemu-img virtiofsd passt genisoimage`.
- Disk: the guest image is about 1.6 GB per version, the Docker disk of each VM sandbox is a thin qcow2 up to `backends.qemu.docker_disk_max` (64 GiB by default), plus the share directories `workspace` and `home`.
- After a kernel update: reboot before the first guest. A running kernel without its modules on disk cannot load `vhost_vsock`; the `smith doctor` row `VM backend: devices` names this.

## 2. Enabling

1. In `/etc/smith/config.yaml`:

   ```yaml
   backends:
     qemu:
       enabled: true
       # binary: /usr/bin/qemu-system-x86_64
       # virtiofsd: /usr/lib/virtiofsd        # /usr/libexec/virtiofsd on Fedora
       # passt: /usr/bin/passt
       # default_cpus: 4
       # default_memory: 8GiB
       # docker_disk_max: 64GiB
       # memory_margin: 512MiB
   ```

2. `smith install`, as the operator and without `sudo` (the orchestrator shows the plan and calls `sudo` itself for the root step): the `packages` step adds the VM packages, `accounts` puts `smith-runtime` into `kvm` (guarded by `@if-group kvm`, because the group comes with the QEMU package), `directories` creates `sandboxes/`, `images/vm/` and `tools/` under `/var/lib/smith`. Enabling the backend changes the plan, so `--reapply` is refused ("the plan changed since it was reviewed") and the plan is reviewed again; `--reapply` is for a later rebuild that changes nothing but the binaries.
3. Guest image: `smith install --only image`, after the container image, also builds the guest image (`smith-imagebuild vm`: a build boot of the official Ubuntu cloud image under KVM as your account, one to ten minutes, depending on apt downloads) and imports it into the daemon's store. By hand: `task image-vm` then `smith image import --vm dist/images/vm/<tag>`.
4. `sudo systemctl restart smithd.service` (the install of step 2 already restarts it when it replaced the binary or rewrote the host drop-in): at start the daemon also checks the QEMU backend: the programs, the user manager of the runtime account, and that this account can open `/dev/kvm` and `/dev/vhost-vsock` from a unit of that manager (the daemon's own unit hides the devices with `PrivateDevices=yes`). `smith info` prints `backend qemu`.
5. The first tools generation (Claude Code, Codex, Herdr, herdr-core) for the guests (section 5): the image phase of step 3 builds it when `smithd` has none, with a refresh that leaves the container image alone, so it does not depend on the daily refresh being on. If it fails, the install goes on and names `smith image refresh` as the command that is left.
6. `smith doctor`: the rows `VM backend: host programs`, `devices`, `kvm group`, `smithd`, `guest image` and `tools generation` must be PASS (`kvm group` is WARN on Arch where the devices are 0666).

## 3. Working with a VM sandbox

```sh
smith create NAME --profile vm            # or smith up NAME --profile vm
smith project set PROJECT --profile vm    # the project's default profile
smith start NAME
smith ssh NAME                            # through the relay, like a container
smith attach NAME                         # Herdr from the tools generation
smith code NAME                           # VS Code Remote-SSH
smith put NAME ./dir /workspace/dir       # sftp through the relay
smith inspect NAME                        # vm row: RAM, vCPU, tools generation, Docker disk on the host
```

Without `--image` a VM sandbox starts from the guest image that belongs to `sandbox_defaults.image`: the same name and tag with the `-vm` suffix (`smith-runtime-vm:ubuntu-26.04-v1` for the default), the one the image phase of `smith install` builds; `smith create NAME --profile vm --image REF` names another guest image by tag or digest. A `sandbox_defaults.image` pinned to a digest has no guest counterpart, and a VM create then needs `--image`.

```sh
smith stats NAME                          # memory.current and pids from the guest's slice
```

In the guest: `docker`, `docker compose`, `docker buildx` work as `dev` (member of the `docker` group), `dockerd` keeps its data on the sandbox's own Docker disk, which survives `stop`/`start`: the disk is mounted at `/var/lib/docker`, and containerd's root `/var/lib/containerd`, where Docker 29 keeps image content and snapshots, is bound to the directory `smith-containerd` on the same disk. Egress goes through smith-egress as in a container: `HTTPS_PROXY` is in the login, in `dockerd` (`docker info` prints `HTTP Proxy` and `HTTPS Proxy`) and in `~/.docker/config.json` (`proxies.default`, set again at every start because the proxy token belongs to the run; the rest of the file is yours), so build and run containers inherit it. The gateway `10.0.2.2` is the host loopback through passt. The guest has no DNS resolver on purpose: the host drops the runtime account's DNS like any other direct traffic, names are resolved by the proxy, and a lookup outside the proxy fails at once. An application that does not honor the proxy has no egress.

The guest's RAM is `--memory-max` of `smith create` or `smith up`, at most `resources.sandbox_defaults.memory_max`, and `backends.qemu.default_memory` (8 GiB) without it: unlike a container's limit it is memory the guest holds, and a guest gives nothing back while it runs. vCPU is `backends.qemu.default_cpus`; the guest's slice carries `MemoryMax` = RAM + `memory_margin`. The memory the host sees is the slice's `memory.current` (`smith stats`), not the QEMU RSS.

What differs from a container:

- There is no `cache` volume: the Docker disk is the cache.
- A file that belongs to root in the guest belongs to `smith-runtime` on the host (rootless virtiofsd squash); `export` cannot reconstruct guest IDs other than `dev`.
- Herdr, herdr-core, Claude Code and Codex are not in the guest image but in the tools generation on the host (section 5); a new generation arrives on the next `start`.
- A VM sandbox takes `--terminal herdr-core` like a container one (ADR-0038 D9). It needs a guest image built since the guest carried the herdr-core links (`smith install` builds it again when its inputs changed) and a tools generation with herdr-core (`smith image refresh`); a create or start without one of them is refused and names which.
- `pause` stops the vCPUs through QMP; the guest's network does not respond during that time.

## 4. Moving a container sandbox to a VM

```sh
smith stop NAME
smith export NAME --out NAME.tar            # without --include-cache
smith import NAME.tar --name NAME-vm --profile vm
smith start NAME-vm
```

An import with a different profile takes the new profile's default image (the exported image ref belongs to another backend) and warns about the change; it refuses an archive with a `cache` volume. Workspace, home and the conversation identity carry over as usual (ADR-0016). The old sandbox stays until you destroy it.

## 5. Tools generation and refresh

Claude Code, Codex, Herdr and herdr-core live in `/var/lib/smith/tools/<generation>/` with `manifest.json`; the `current` link names the generation that new runs get. The guest sees it read-only at `/opt/smith-tools`, and `/usr/local/bin/claude`, `codex` and `herdr` in the guest are links there. `smith image refresh` (and the daily refresh) resolves and checks the releases as for the container image (ADR-0027: Anthropic's signature, sigstore for Codex, a sum for Herdr), builds a generation and switches `current`; `smith image status` prints `vm tools`. `smith install` builds the first generation itself when there is none (step 5 of section 2). A guest keeps the generation it was started with while it runs; prune keeps `current`, the generations of live guests and one previous one.

## 6. Maintenance

- `smith gc` lists and, with `--apply`, removes: guest images that no sandbox pins, no run uses and that are not `sandbox_defaults.image` (a tag names its newest build, so an earlier build under the same tag, which every image rebuild leaves behind, is removed too); tools generations other than `current`, the live ones and one previous one; it compacts the Docker disks of stopped guests (`qemu-img convert`, then a file swap; a running guest is skipped). `Kept` explains what stays and why.
- Size of the VM data: `du -sh /var/lib/smith/sandboxes /var/lib/smith/images/vm /var/lib/smith/tools`.
- `smith uninstall` first shuts down the guests (QMP `system_powerdown`, then `smith-vm.slice`), removes the `kvm` membership and, without `--purge-data`, leaves the VM data in place and names it.

## 7. When something does not work

| Symptom | Cause | What to do |
| --- | --- | --- |
| `doctor`: `VM backend: devices` FAIL, `/lib/modules/<running kernel>` does not exist | kernel updated after boot | reboot into the installed kernel |
| `doctor`: `VM backend: smithd` FAIL "runs without the VM backend" | daemon started before the configuration change, or an older build | `sudo systemctl restart smithd.service` |
| `smith doctor`: `VM backend: guest image` WARN "built from other inputs", or a VM start that times out after `smithd` was updated | the stored guest image predates this build; the daemon and the image are one contract | `smith install --only image` (`--allow-unpinned-helpers` in a development tree), then recreate the VM sandboxes or `smith upgrade` them |
| `smithd` does not start after enabling | the QEMU probe fails (program, device, `kvm` group, the account's user manager); the journal line `daemon start refused` carries the reason | `journalctl -u smithd.service`; `smith install` (it also writes the host drop-in with `AF_VSOCK`); `loginctl enable-linger smith-runtime`; after a kernel update, reboot |
| `smith up`/`exec` on a VM sandbox fails with "address family not supported" | `smithd.service` runs without the host drop-in of this build (`RestrictAddressFamilies=AF_VSOCK` under `/etc/systemd/system/smithd.service.d/`) | `smith install` (as the operator; it writes the drop-in and restarts `smithd`) |
| `start` passes, the control channel does not respond | the guest did not boot | `smith logs NAME` gives the serial console and the QEMU log from `sandboxes/<id>/vm/runs/<run>/`; SeaBIOS messages do not go to the serial port, QMP `screendump` on the run's `qmp.sock` gives a screenshot |
| `docker` in the guest: `permission denied` on the socket | `dev` is not in the `docker` group (older guest image) | `smith install --only image` builds a new image; the sandbox gets the new image through `smith upgrade` |
| no `claude` in the guest | no tools generation | `smith image refresh`; `doctor` row `tools generation` |
| `smith up` stops at "transferring" with `signing failed ... communication with agent failed` | the SSH agent waited for an authorization of the Smith key that nobody answered | unlock the agent, run `ssh -F ~/.ssh/smith.conf smith-NAME true` once and approve the prompt, then `smith up` again (after `smith stop NAME && smith destroy NAME --purge --yes --discard-unfetched`) |
| the guest does not see the network | passt did not start or egress was refused | `net.log` and `passt.log` in the run directory; `sudo smith doctor` for nftables |
| `docker pull` in the guest fails with `lookup ... i/o timeout` or `no such host` | the running `dockerd` has no proxy (`docker info` shows none): a guest image older than 13 November 2026 started it before the drop-in | rebuild the guest image (`smith install --only image --allow-unpinned-helpers`), recreate the sandbox; in a running guest `sudo systemctl restart docker.service` is not available to `dev`, so `smith stop` and `smith start` |
