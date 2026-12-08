# Compatibility report: P0 spikes on the dev rootless daemon

Date: 5 and 6 September 2026 | Host: the reference host | Run by: implementer (fork agent) | Scripts: `tests/spikes/`, image recipes: `images/spikes/`

All spikes were run only against the development rootless daemon under the operator's account (ADR-0007, T1 tier). The rootful daemon was not used. No spike used `--privileged`, host network, `seccomp=unconfined` or password SSH login. The spike images are not production images; they serve only as evidence.

## 1. Environment

| Item | Value |
| --- | --- |
| Docker | 29.7.2 rootless, `unix:///run/user/1000/docker.sock`, RootlessKit 3.1.0, `--net=slirp4netns --port-driver=builtin --disable-host-loopback`, slirp4netns 1.3.5, storage `overlayfs`, cgroup driver systemd, cgroup v2 |
| Kernel / host OpenSSH | Linux 7.2.2-arch1-1; OpenSSH 10.5p1 (host, not used in the spikes) |
| Base image | `ubuntu:26.04` digest `sha256:2260313b31c8c011cd2eebe728008efac1b3982be73eb71348ea2648d2c0e09b`, linux/amd64; contains the account `ubuntu` with UID 1000, which the recipe must remove |
| OpenSSH in the image | `OpenSSH_10.2p1 Ubuntu-2ubuntu3.6, OpenSSL 3.5.5`; binaries `/usr/sbin/sshd`, `/usr/lib/openssh/sshd-session`, `/usr/lib/openssh/sshd-auth`; **not linked with libaudit**; `/usr/lib/openssh/ssh-keysign` is setuid root |
| Herdr | 0.8.2, protocol 20, asset `herdr-linux-x86_64` from the GitHub release, SHA-256 from `images/versions.lock.yaml` confirmed at build |
| Helper image | `alpine:3.22` with `socat` for spikes 3 and 6 |

## 2. Spike 1: sshd under a minimal capability set

Script: `tests/spikes/01-sshd-caps.sh`; image: `images/spikes/sshd/` (Ubuntu 26.04, `openssh-server`, account `dev` UID/GID 1000 with shadow field `*`, sshd_config per handover 16.2 with `ListenAddress 0.0.0.0` only because of publishing in the spike). Container: `--cap-drop ALL --security-opt no-new-privileges --read-only --tmpfs /run:rw,noexec,nosuid,size=16m,mode=755 --tmpfs /tmp`. The client pins the host key from the container in a temporary known_hosts; host key checking is not turned off.

| Capability set | noninteractive exec | PTY login | SFTP (internal-sftp) | Note |
| --- | --- | --- | --- | --- |
| `SETUID,SETGID,SYS_CHROOT` | pass | **fail** | pass | sshd log: `chown(/dev/pts/0, 1000, 5) failed: Operation not permitted` |
| `SETUID,SETGID,SYS_CHROOT,CHOWN` | pass | pass | pass | **minimal set** |
| `+KILL` | pass | pass | pass | not needed for sshd; the supervisor needs it, see the note below |
| `+AUDIT_WRITE` | pass | pass | pass | not needed; Ubuntu sshd has no libaudit |

From a PTY session as `dev`: `NoNewPrivs: 1`, `CapInh/CapPrm/CapEff/CapAmb: 0000000000000000`, `uid=1000(dev) gid=1000(dev) groups=1000(dev)`.

Additional findings:

- Shadow field `!` (image `smith-spike-sshd-locked`): login refused, sshd log `User dev not allowed because account is locked`, client `Permission denied (publickey)`. The field `*` works. Confirms handover 10.
- Docker `--tmpfs /run` without `mode=` gives `755 root` in this version, so `StrictModes` passes; an explicit `mode=755` stays the recommendation because StrictModes refuses a world-writable parent directory.
- `/run/sshd` (the privsep directory) and `/run/smith-identity`, `/run/smith-access` are created by the entrypoint before start; with a read-only root, `usermod` at runtime is not possible, which is what we want.
- `syslogin_perform_logout: logout() returned an error` is a harmless warning (no utmp); it can be removed with a `--tmpfs` for `/var/run` or ignored.
- `ssh-keysign` is setuid root in the package; `no-new-privileges` neutralizes it, and the production recipe should remove it or drop the setuid bit.

Result: **pass**. The minimal set for the interactive profile is `SETUID, SETGID, SYS_CHROOT, CHOWN`.

Note of 21 October 2026 (ADR-0029, ticket T-0002): this spike checked only sshd. The supervisor (`smith-session-init`, the container root) stops the Herdr server that runs as `dev`, and without `KILL` the kernel refuses that signal (`EPERM`). Every stop of an interactive sandbox therefore took 30 s and ended with exit code 137. The measurement on the reference host is in ADR-0029, section 1. Since then the interactive profile set is `SETUID, SETGID, SYS_CHROOT, CHOWN, KILL`.

## 3. Spike 2: cgroup enforcement in rootless mode

Script: `tests/spikes/02-cgroup.sh`. Container `--init --memory 256m --memory-swap 256m --pids-limit 64 --cpu-shares 512`.

| Check | Result |
| --- | --- |
| In the container | `memory.max=268435456`, `memory.swap.max=0`, `pids.max=64`, `cpu.weight=59`, `cpu.max=max 100000` |
| Host cgroup path | `/user.slice/user-1000.slice/user@1000.service/user.slice/docker-<id>.scope`; the same values visible from the host |
| `--cpu-shares` mapping | 512 -> `cpu.weight=59`, 1024 -> `cpu.weight=100`; nonlinear, not the linear formula from older runc versions |
| `memory.oom.group` | 0 (Docker does not set it) |
| OOM | allocating ~300 MiB: exec rc 137, `OOMKilled=true`. Kernel log: first `sh` (the allocator) was killed, then `tr` invoked the OOM killer again, which killed `sleep`, the container's main process; the container exited with 137. In one of three attempts the main process survived. All processes in the container have `oom_score_adj=200` |
| PID limit | `bash: fork: retry: Resource temporarily unavailable`; `pids.events max` grows; enforced |
| Zombie processes | without `--init` exited sleepers stay zombies under `sleep` as PID 1 and **count toward `pids.max`**; an exec after that fails with `Resource temporarily unavailable` |

Result: **pass** for enforcement. Consequences: session-init must reap zombies (tini or its own reaper) and give workload processes (agent, Herdr panes, builds) a higher `oom_score_adj` than sshd and itself, because otherwise the choice of OOM victim can hit a service process and bring down the whole runtime. An `OOMKilled` exit must be `FAILED` with a diagnosis, not an `unclean_stop` that looks like success.

## 4. Spike 3: exec relay against port publishing

Script: `tests/spikes/03-relay-throughput.py`; image `images/spikes/stream/` (`socat` stream of 1 GiB and echo on the container loopback). Five repetitions, median (min-max).

| Measurement | Exec relay (`docker exec -i ... socat`) | Port publishing (`-p 127.0.0.1:0:<port>`) |
| --- | --- | --- |
| Stream 1 GiB | **222.6 MB/s** (220.6-225.4) | 232.7 MB/s (232.2-234.4) |
| Connection setup | **27.3 ms** (26.7-28.7) | 0.8 ms (0.6-1.0) |
| Echo RTT on an established connection | 0.1 ms | 0.1 ms |

`--network none` container: has `lo` with `127.0.0.1/8` and `::1/128`; a `docker exec` relay to the echo service on `127.0.0.1:2223` works (`through-relay`); egress to `1.1.1.1:443` gives `Network unreachable`.

Result: **pass** for ADR-0001. The relay costs about 4% throughput and about 27 ms per connection (spawning `docker exec`), which is below the SSH handshake; per-packet latency is the same. The `no-egress` interactive profile as `--network none` is proven.

## 5. Spike 4: identity of outgoing traffic

Script: `tests/spikes/04-egress-identity.sh`. A container on the default bridge network holds a TCP connection to `1.1.1.1:443`.

| View | Observation |
| --- | --- |
| In the container | `172.17.0.2:36018 -> 1.1.1.1:443 ESTABLISHED` |
| On the host (`ss -tnp`) | `192.168.1.10:33026 -> 1.1.1.1:443 users:(("slirp4netns",pid=...,fd=7))` |
| Owner | `slirp4netns`, UID 1000 (`alice`), cgroup `/user.slice/user-1000.slice/user@1000.service/app.slice/docker.service` |
| slirp4netns options | `--mtu 65520 --disable-host-loopback --enable-seccomp` |

Result: **pass** for the ADR-0002 assumption: all container egress is an ordinary host socket under the UID of the rootless user, so a `meta skuid` rule catches everything. On the dev account the operator's processes share the same UID (the browser had a connection to the same port), which confirms that production must have a dedicated `smith-runtime` UID; the enforcement test stays T2.

## 6. Spike 5: Herdr 0.8.2 headless

Script: `tests/spikes/05-herdr-headless.sh`; image `images/spikes/herdr/` (asset downloaded from GitHub, SHA-256 from the lock file checked in the build, managed config `[session] resume_agents_on_restore = false`). Server started as `dev` with `HOME=/home/dev TERM=xterm-256color` in `/workspace`, without any attach.

| Command (0.8.2) | Result |
| --- | --- |
| `herdr config check` | `config: ok`; unknown keys are reported (`unknown config key ...; ignoring`) and can be used to detect a managed config conflict |
| `herdr server` | the headless server runs without a client; `capabilities.detached_server_daemon=true` |
| `herdr status server --json` | `{"status":"running","version":"0.8.2","protocol":20,"socket":"/home/dev/.config/herdr/herdr.sock",...}` |
| Sockets and log | `~/.config/herdr/herdr.sock` (API), `herdr-client.sock`, `herdr-server.log`, `session.json` (persisted every ~5 s) |
| `herdr session list` | table: `default running /home/dev/.config/herdr <socket>` |
| `herdr workspace create --cwd /workspace --label smith` | JSON with `root_pane.pane_id="w1:p1"` (shell in `/workspace`) |
| `herdr pane list` | JSON `result.panes[].pane_id` |
| `herdr pane run <pane_id> '<command line>'` | types the command line into the pane's shell; quoting is the caller's job, one argument is safest |
| `herdr pane read <pane_id>` | the content of the pane's screen |
| `herdr pane process-info --pane <pane_id>` | JSON with the foreground process (`pid`, `argv`, `cwd`) |
| `herdr pane split <pane_id> --direction right --cwd <dir>` | new pane `w1:p2` |
| `herdr agent start <name> --kind <claude\|codex\|...> --pane <id>` | needs a pane at an interactive shell prompt; waits for agent detection (timeout 30 s default) |
| `herdr pane report-agent-session <pane_id> --source <id> --agent <label> --agent-session-id <id>` | command accepted without output, but `pane get` did not show `agent_session`; the semantics (`--seq`, `--agent-session-path`) are left for M7 |
| `herdr api schema` / `--json` | protocol 20, schema_version 1 |
| `HERDR_SOCKET_PATH` | does not change `session list` (it reads the config directory) |
| `herdr server stop` | the server stops; **the processes in the panes are killed** (`sleep 300` gone) |

Network behavior of the server: at start it runs an update check (`update.check.start`) and downloads agent detection manifests from `https://herdr.dev/agent-detection/index.toml`; an HTTPS connection to a Cloudflare address was made. In a `--network none` container the server still starts, with `WARN agent detection manifest update failed`. No config key to turn off the update check was found in 0.8.2 (`auto_update` in the sections `session`, `update`, `updates`, `server` is unknown).

Result: **pass** for headless start and the single-owner resume precondition (native restore off, `agent list` empty, nothing starts by itself). Open for M7: the `report-agent-session` semantics and the egress rule for `herdr.dev`.

## 7. Spike 6: port publishing on an internal network

Script: `tests/spikes/06-internal-publish.sh`. `docker network create --internal`, container with `-p 127.0.0.1:0:8080`.

| Check | Result |
| --- | --- |
| `docker port` | **empty**: the port is not published |
| Egress from the internal network | `Network unreachable` |
| Network | `Internal=true`, gateway `172.18.0.1` |

Result: **unsupported** in rootless 29.7.2. Publishing on an internal network does not work, so the exec relay from ADR-0001 was necessary, not just desirable.

## 8. Spike 7 and 8: reaching the host loopback from the session (ADR-0009)

Date: 6 September 2026. Scripts: `tests/spikes/07-host-loopback-drivers.sh` (RootlessKit namespace directly, without Docker) and `tests/spikes/08-pasta-dockerd.sh` (a temporary rootless `dockerd` with the pasta driver in a scratch directory; the dev daemon was not changed). An HTTP server on the host's `127.0.0.1` serves 256 MiB; a `curl` download is measured from the namespace.

| Variant | Gateway | Host loopback from the namespace | Throughput (3 measurements) |
| --- | --- | --- | --- |
| pasta, host loopback allowed | `10.0.2.2` | reachable (HTTP 200) | 3.56, 3.67, 3.68 GB/s |
| pasta `--disable-host-loopback` | `10.0.2.2` | unreachable; the connection hangs until timeout (drop) | n/a |
| slirp4netns, host loopback allowed | `10.0.2.2` | reachable (HTTP 200) | 3.00, 2.95, 2.97 GB/s |
| slirp4netns `--disable-host-loopback` | `10.0.2.2` | unreachable; `connection refused` right away | n/a |
| Docker 29.7.2 rootless + pasta, host loopback allowed | bridge `172.17.0.1`, host loopback via `10.0.2.2` | the container reaches `10.0.2.2:<port>` (HTTP 200); `172.17.0.1:<port>` refuses (the bridge gateway is not the host) | 64 MiB under 1 s (busybox `date` without ms) |

Observations:

- The gateway address is `10.0.2.2` in both variants because RootlessKit configures both drivers with the same `--cidr 10.0.2.0/24`; the container reaches it through the default route of the RootlessKit namespace, not through the Docker bridge gateway. So `smithd` can use `10.0.2.2:<proxy_port>` as the proxy address, with a check in `doctor` that the RootlessKit CIDR has not changed.
- The namespace's own `127.0.0.1` never leads to the host, not even when host loopback is allowed.
- The pasta driver in RootlessKit 3.1.0 is marked as experimental. With the default `DOCKERD_ROOTLESS_ROOTLESSKIT_DETACH_NETNS=true` pasta fails at daemon start (`Couldn't switch to pasta namespaces: Invalid argument`, pasta 2026_07_28, rootlesskit 3.1.0, Docker 29.7.2). With `DETACH_NETNS=false` the daemon works, the container gets a network and reaches the host loopback. The cost: without detach-netns there is no speedup of `docker pull/build` through the host namespace, which does not matter for the `smith-runtime` daemon because pulls go through the proxy.
- pasta is about 20% faster than slirp4netns on the loopback path; both speeds are far above WAN capacity, so throughput is not a selection criterion.
- The security part (the nftables rule that allows the `smith-runtime` UID only the proxy port, and the confirmation that other host loopback services are not reachable when the rule is applied) stays T2 after batch 2, because it needs a dedicated UID and root to apply the rule.

## 9. Consequences for the ADRs and the plan

- **ADR-0001 confirmed.** The relay is the only path for ingress into a network-isolated container; the cost is ~4% throughput and ~27 ms per connection. The relay implementation must use a unidirectional stream where needed and limit the number of concurrent `docker exec` processes per session.
- **ADR-0002 confirmed** with one caveat: the `meta skuid` rule only makes sense with a dedicated `smith-runtime` UID, because all processes of the same user share the UID. RootlessKit already sets `--disable-host-loopback`, which is an additional protection, not a replacement.
- **Handover 11 / M5 image:** the minimal capability set for sshd is `SETUID, SETGID, SYS_CHROOT, CHOWN`; `KILL` and `AUDIT_WRITE` are not needed by sshd on Ubuntu 26.04 (`KILL` was still added on 21 October 2026 because of the supervisor, ADR-0029). The recipe must remove the base account `ubuntu` (UID 1000), set shadow `*`, drop setuid from `ssh-keysign`, mount `/run` as tmpfs with `mode=755` and create `/run/sshd` before start.
- **Handover 21.3 / M3 session-init:** the OOM killer chooses its victim by `oom_score_adj` and can bring down the main process; session-init gives the workload a higher `oom_score_adj` than the services, reaps zombies and reports `OOMKilled` as `FAILED`. The Docker `--cpu-shares` mapping to `cpu.weight` is nonlinear; doctor reads the actual value from the cgroup file instead of deriving it.
- **M7 Herdr:** the commands from the table are the tested contract for 0.8.2; the server also works without egress, but the `restricted-egress` allowlist has to decide whether `herdr.dev` goes in (update check and manifests) or the warning is accepted; the death of the server kills the pane processes, which confirms that cold resume is Smith's job; `report-agent-session` needs a spike before the adapter relies on Herdr as the source of the native ID.
- **Lock file:** the `ubuntu:26.04` digest `sha256:2260313b31c8c011cd2eebe728008efac1b3982be73eb71348ea2648d2c0e09b` is verified and can replace `PIN_REQUIRED` for `image.base.digest`; OpenSSH in the image is 10.2p1, which should be recorded in the release notes.
- **ADR-0009 measured:** both drivers give the gateway `10.0.2.2` and reach the host loopback when RootlessKit allows it; pasta works with Docker 29.7 rootless only with `DETACH_NETNS=false`, otherwise it fails at start. Decision B (pasta) stays with that condition, A (slirp4netns) is the fallback; `smith setup` writes both env keys, `doctor` checks the driver, the CIDR and the nftables rule.
- **Plan:** no change to the milestone order. The spike scripts stay in `tests/spikes/` as reproducible evidence and the basis for the T1 acceptance tests A11, A21, A27.

## 10. Spike 11 (ADR-0037): a QEMU/KVM guest as an unprivileged user

Date: 30 October 2026 | Host: the reference host (Arch Linux, kernel 7.2.11, Ryzen 9 7950X, 61 GiB) | Run by: implementer, as the operator (without root, without the `smith-runtime` account) | Scripts: `tests/spikes/11-vm-qemu/00-prereq.sh`, `01-fetch-image.sh`, `02-boot.sh` | Packages from `extra`: `qemu-base` and `qemu-img` 11.1.2, `passt` 2026_10_02, `virtiofsd` 1.14.0 (binary `/usr/lib/virtiofsd`, not on PATH), `cloud-utils` 0.34, `socat`

Guest: the official Ubuntu 26.04 cloud image (`ubuntu-26.04-server-cloudimg-amd64.img`, 859 MB, `SHA256SUMS` signed with the key `D2EB 4462 6FDD C30B 513D 5BB7 1A5D 6C4C 7DB8 7C81`, checked in a scratch GnuPG home), guest kernel `7.0.0-38-generic`, `Ubuntu 26.04.1 LTS`. cloud-init (NoCloud seed) creates the account `dev` UID 1000 GID 1000 without the default `ubuntu` account, installs `docker.io` 29.1.3, `docker-buildx`, `docker-compose-v2` and `socat`, formats the second disk as `/var/lib/docker`, mounts two virtiofs shares and brings up a `socat` bridge from vsock 5000 to sshd. Four runs: (1) the first form of the script, (2) fixed GID and deferred files, `-netdev stream` to a manually started passt, a new Docker disk, (3) QEMU built-in `-netdev passt`, the same Docker disk, (4) as 2, inside `systemd-run --user --scope -p MemoryAccounting=yes`.

| # | Question (ADR-0037 §7) | Result |
| --- | --- | --- |
| S1 | Provenance and boot without root | GPG and SHA-256 pass. KVM works as the operator (`/dev/kvm` 0666). Guest time from the serial log: cloud-init `modules:final` (after `multi-user.target` and `ssh.service`) at 7.7 to 8.0 s; cloud-init finished with packages installed at 19.2 to 23.1 s. First ssh through vsock at 21.8 to 25.8 s from the QEMU start, because the bridge waits for `socat` to be installed; with the agent in the image about 8 s is expected. |
| S2 | virtiofsd without root | `--sandbox namespace` works as an ordinary user. `--translate-uid map:1000:<host>:1` plus `squash-guest:0:<host>:1000` and `squash-guest:1001:<host>:64535` (the same for GID): a file that `dev` writes is seen on the host as owned by the operator, a file the guest root writes too (squash); in the guest both are 1000:1000. A read-only share refuses writes (`Read-only file system`). Without the squash mapping (run 1) creating a file with an unmapped GID fails with `Operation not permitted`, because an unprivileged virtiofsd cannot `chown` to a foreign ID: every ID outside the map must be squashed or forbidden. |
| S3 | vsock from an unprivileged process | `-device vhost-vsock-pci,guest-cid=N` works as the operator (`/dev/vhost-vsock` 0666 on Arch, `root:kvm`); `ssh -o ProxyCommand="socat - VSOCK-CONNECT:CID:5000"` works in all four runs. The fallback passt forward was not needed. |
| S4 | The passt gateway reaches the host loopback | By default passt copies the host address and route: the guest gets `192.168.1.10/24` (the host's LAN address), gateway `192.168.1.1`. `curl http://192.168.1.1:<port>` from the guest hits `python3 -m http.server` on the host `127.0.0.1` (HTTP 200, 0.7 to 2.9 ms). Direct egress to the internet works because the operator has no per-UID rule; T2 with `smith-runtime` must refuse it. |
| S5 | Docker in the guest | `dockerd` 29.1.3 on `/dev/vdb` ext4. `docker build` plus `run` 2.8 s cold, 1.7 s with cache; `compose up` of two services (one from a build, one from the registry) 6.2 s cold, 4.5 s with cache, both `running`. After a VM restart with the same `docker.qcow2` the cache is there (`Images 3 12.9MB`, `Build Cache 4 12.79MB`); the disk takes 15 MiB on the host. Ubuntu `docker.io` has no BuildKit without the `docker-buildx` package. |
| S6 | Footprint on the host and shutdown | Guest 4 GiB, 4 vCPU. QEMU RSS 2095 to 2180 MiB, passt 19 to 31 MiB, virtiofsd reports RSS and PSS about equal to QEMU's because it maps the same memfd, so RSS and PSS are not the measure. The measure is the cgroup: the scope with QEMU, passt, two virtiofsd and the script's helper processes has `memory.current` 2898 MiB, `memory.peak` 2899 MiB, 76 PIDs; the difference of about 750 MiB from the QEMU RSS is the host page cache over the qcow2 files (reading the 859 MB base and writes), which is also charged to the cgroup. QMP `system_powerdown` until the QEMU process exits: 2.0 s in all four runs. |
| S7 | `-netdev passt` against `-netdev stream` | Both work on QEMU 11.1.2. With the built-in netdev QEMU starts and stops passt itself (no pid file for us), with `stream` we start passt ourselves and see its process. The same network and the same gateway. |
| D5 | Transient unit in the user manager | `systemd-run --user --scope -p MemoryAccounting=yes -p MemoryMax=6G` as the operator: QEMU, passt and virtiofsd end up in `user-1000.slice/user@1000.service/app.slice/smith-spike11-scope.scope`, `memory.current` can be read, the limit is applied. The same form applies to the `smith-runtime` user manager. |

Observations:

- The guest GID contract must be set before any package creates a group: in run 1 the `docker` group took GID 1000, and `dev` got 1001. In the guest recipe (`images/vm/`) the group `dev` GID 1000 comes before everything else, the same as in the Dockerfile.
- cloud-init `write_files` with `owner: dev` before the account exists silently does not write the file; `defer: true` moves it after the account is created.
- passt addressing must not copy the host: a guest with the host's LAN address is confusing in logs and audit, and depends on the host. The backend gives passt a fixed private address, mask and gateway (`--address`, `--netmask`, `--gateway`, without copying routes and addresses), so the gateway is a Smith constant that `smithd` writes into the guest's `HTTPS_PROXY`, like `10.0.2.2` with RootlessKit.
- For the unit's `MemoryMax` two items count besides guest RAM: the VMM and helper processes (under 150 MiB together) and the host page cache over the disk images. The second is reduced with `cache=none` (O_DIRECT, the guest already caches) in the `-drive` options; this is measured during implementation before the margin is fixed.
- Boot to sshd in about 8 s with a cold cloud image; a guest image with packages already installed and without cloud-init will be faster, the goal from ADR-0037 (under 10 s) is already reached here.

Consequences for ADR-0037: D3 gets concrete virtiofsd options (`--sandbox namespace`, `map` for `dev`, `squash-guest` for the other IDs); D4 keeps vsock as the only ingress path (the fallback goes away) and gets fixed passt addressing; D5 gets a measure (cgroup, not RSS) and `cache=none` as an item for implementation; D6 confirmed (powerdown 2 s); D2 gets two recipe items (GID before packages, `docker-buildx`).


### 10.1 T1 test of the VM backend (ADR-0037 slice 3)

Date: 6 November 2026 | Host: the reference host (Arch Linux, kernel 7.2.14 after a reboot, QEMU 11.1.3, passt 2026_10_02, virtiofsd 1.14.0, SeaBIOS 1.17.0) | Run by: implementer, as the operator under their own user manager | Test: `tests/integration/vm_test.go` (`SMITH_TEST_VM_IMAGE=dist/images/vm/slice3`), guest image `smith-runtime-vm:ubuntu-26.04-v1` from `smith-imagebuild vm` the same day.

Result: two clean passes in a row of 14 s each. The control channel (root SSH through vsock) answers 8 s after `Start`; slice `memory.current` 1.1 to 1.2 GiB for a 2 GiB guest with `dockerd` (limit `MemoryMax` 2.5 GiB); 63 to 73 PIDs in the slice (QEMU, passt, six virtiofsd); `system_powerdown` to the end of the QEMU unit 4 s; after destroy and purge there are no `smith-vm-*` units, no sockets under `XDG_RUNTIME_DIR/smith-vm` and no sandbox directories.

Findings and fixes, in the order the test found them:

| # | Finding | Cause | Fix |
| --- | --- | --- | --- |
| 1 | The guest "runs" (QMP `running`, KVM on), but the serial console is empty and the CPU at zero; a VGA screen capture through QMP `screendump`: SeaBIOS `Boot failed: not a bootable disk`, iPXE, `No bootable device`. | The Docker disk is an explicit `-device virtio-blk-pci` and takes an earlier PCI slot than the implicit `-drive if=virtio` root disk; without `bootindex` SeaBIOS boots only the first disk (legacy order), and that one is empty. The spike and the build boot had the root disk first, so they did not see the problem. | Root disk as `-drive if=none,id=root` plus `-device virtio-blk-pci,drive=root,bootindex=0`. |
| 2 | After the test, active slices `smith-vm-7a1b2c3d.slice`, `smith-vm-7a1b2c3d-4e5f.slice` and so on per UUID segment remain. | systemd nests slices at every dash in the name. | The slice is named `smith-vm-<id without dashes>.slice`, under a shared `smith-vm.slice`. |
| 3 | `id` through the control channel returns empty stdout, exit code 127: `runuser: command not found`; and even if it found it, the command would inherit `HOME=/root` and root's PATH from the ssh session. | The guest's root ssh session has a PATH without `/usr/sbin`; `runuser` is the wrong layer anyway, because container commands get an explicit `WorkloadEnv` environment. | A new mode `smith-session-init vm exec [--cwd DIR] [--env K=V]... -- ARGV`: from the seed document it builds the same `WorkloadEnv` environment (HOME, PATH, LANG, proxy, `GIT_TERMINAL_PROMPT`), drops to the account's uid/gid with the supplementary groups from the guest's account database and `exec`s the command; the `Executor` sends only that. Verified: uid 1000 with the `docker` group, cwd, exit codes 7 and 127, stdin, `Permission denied` on the host private key. |
| 4 | `docker info` as `dev`: `permission denied ... /var/run/docker.sock`. | Dropping privileges with empty supplementary groups (as in the container, where `dev` has no groups), so the membership in the `docker` group from the recipe applies neither to `vm exec` nor to the supervisor's workload processes. | `Config.Groups` from the guest's account database (`os/user`), the supervisor gives them to the `Credential` of the workload processes, `vm exec` sets them before `setuid`; the container stays without groups. |
| 5 | SSH as `dev` through the vsock relay path: `no supported methods remain`; sshd log: `User dev not allowed because account is locked`. | cloud-init `lock_passwd: true` writes `!` into the shadow field, and sshd with `UsePAM no` treats an account with `!` as locked; the container Dockerfile solves the same with `usermod -p '*' dev`. | The guest recipe (`runcmd`) sets the shadow field to `*` and checks it. |
| 6 | The test cuts off its own output (`head -c 40`) before `Permission denied`. | A bug in the test. | `head -c 200`. |

Observations:

- Diagnosis without a console: QMP `screendump` gives a PPM capture of the VGA screen even on a `-display none` machine; that was the only way to the SeaBIOS messages, which do not go to the serial port. Worth a step in the VM backend runbook.
- `SMITH_TEST_VM_STATE` keeps the state directory and the guest when the test fails (`run.json`, `serial.log`, `qemu.log`, `fs-*.log`, `passt.log`, the control key), so the guest can be inspected through `ssh -o ProxyCommand="socat - VSOCK-CONNECT:<cid>:2222" -i <run>/control_key root@vm`.
- The guest build boot took 1 min 11 s the same day (10 min 54 s on 5 November), the difference is the speed of the apt downloads from the snapshot server.
- A running kernel without the `vhost_vsock` module (after `pacman -Syu` without a reboot) gives `ENODEV` on `/dev/vhost-vsock`; `doctor` in slice 4 checks this explicitly, with a message that a reboot is needed.

### 10.2 T1 test of the path through the daemon (ADR-0037 slice 5)

Date: 7 November 2026 | Host: the reference host (kernel 7.2.14, QEMU 11.1.3, the operator's rootless Docker 29.9.2 as the development daemon) | Test: `tests/integration/vm_daemon_test.go` (`SMITH_TEST_DOCKER_HOST` and `SMITH_TEST_VM_IMAGE`), harness with a real in-process `smithd`, the QEMU backend from the configuration and the `smith-ingress` relay as a separate process.

Result: pass in 39 s (of which about 10 s guest boot and relay handshake per start, two starts); two clean passes in a row together with the backend test (10.1), with no leftover units, sockets, QEMU or relay processes. Path checked: `sandbox.create` with the alias `vm`, `sandbox.start` (guest, seed, relay with `--vsock-cid`, access binding READY), exec as `dev` with the group `docker`, SSH through the relay port with a pinned host key, proxy in the login, in the `dockerd` environment and in `~/.docker/config.json`, the sftp subsystem, the ban on reading the host key, `stop` and a new `start` with the same workspace and Docker disk.

Findings and fixes:

| # | Finding | Cause | Fix |
| --- | --- | --- | --- |
| 1 | `sandbox.create` fails: `sandbox and run ids are required`. | On `create` the daemon calls `EnsureVolumesDetailed` and `InitVolumes` with a spec without a run id (the run is created only at `start`), and QEMU `validateSpec` required a run id for all calls. | `validateSpec` requires only the sandbox id; `Provision` requires the run id. |
| 2 | `HTTPS_PROXY` is missing from the guest's SSH login, although it is in the seed. | The supervisor gives the proxy to ssh logins from its own `os.Environ` (`writeSSHDEnv`), which works in the container because the container environment is also the process environment; in the VM the process has no session environment. | `PrepareVM` exports `session.Env` into the process before the supervisor. |
| 3 | `dockerd` and the docker client in the guest had no proxy (ADR-0037 design, egress). | It was not implemented. | A runtime drop-in for `docker.service` from the seed at every boot; `~/.docker/config.json` with `proxies.default` only if it does not exist. |

### 10.3 T1 test of tools generations (ADR-0037 slice 6)

Date: 7 November 2026 | Host: the reference host (same as 10.2) | Test: `tests/integration/vm_tools_test.go`, generations made of shell scripts instead of real binaries (real resolution needs the egress proxy, so T2).

Result: pass in 38 s. The guest runs `claude`, `codex` and `herdr` through the links `/usr/local/bin/* -> /opt/smith-tools/*` and reads the generation's `manifest.json`; while it runs it keeps the generation it was started with even though a new one became `current` (the backend shares the resolved generation, not the link); `Prune` with a live guest does not touch its generation; after `stop`/`start` the guest has the new one, and the old one is deleted. No findings that would need a code fix.

### 10.4 T2 of the VM backend on the reference workstation (ADR-0037)

Date: 13 November 2026 | Host: the reference host (Arch, kernel 7.2.14, QEMU 11.1.3, passt 2026_10_02, virtiofsd 1.14.0), a build of `main` plus the guest image of the last fix | Operator and agent together, the operator's steps under `sudo`.

Install: `backends.qemu.enabled: true` in `/etc/smith/config.yaml`, `smith install` as the operator (a changed plan is reviewed again; `--reapply` only repeats an unchanged one, and the command is never run under `sudo`), `smith install --only image --allow-unpinned-helpers` (guest image build boot 3m29s to 6m36s), `smith image refresh` (tools generation with claude-code 2.1.311, codex-cli 0.167.1, herdr 0.9.5), `smith doctor`: the six `VM backend` rows PASS.

Findings, all fixed the same day and each covered by a test that would have caught it:

| # | Symptom | Cause | Fix |
| --- | --- | --- | --- |
| 1 | `smithd` restarted every 90 s after the install | the QEMU probe opened `/dev/kvm` in the daemon's process, which `PrivateDevices=yes` hides; no `AF_VSOCK` in the unit | probe in a unit of the user manager; host drop-in adds `AF_VSOCK`; the start-up wait retries only the docker socket |
| 2 | `smith up --profile vm`: guest image `smith-runtime:...` not in the store | the policy used the container image reference for every profile | `backend.GuestImageRef` (`name-vm:tag`) for `vm-isolated` |
| 3 | `mkdir: Invalid input` on `/workspace` | virtiofsd translated to the daemon's effective gid (`Group=smith-control`), not the account's primary gid | ids from the account database |
| 4 | `docker pull`: `lookup ... i/o timeout` | dockerd started before the proxy drop-in; the guest had the host's resolvers, which the host drops (A11) | the session service starts dockerd; passt `--dns none`; wait-online without `--dns` |
| 5 | images and build cache gone after `stop`/`start`; containers without egress after it | containerd's root was on the run's root overlay; `~/.docker/config.json` kept the previous run's proxy token | containerd's root bound onto the Docker disk; `proxies.default` set at every boot |

A stale guest image is a trap of its own: the new daemon with the image built before finding 4 boots for two minutes and the start times out; `--reapply` only notes that the image needs a rebuild when the helpers are unpinned, and the `guest image` doctor row stayed PASS. Fixed the same day: the row compares the stored image's inputs with what this build makes and warns (checked on the reference host: WARN with the stale image in the store, PASS after the import of the rebuilt one, 0.3 s for the whole `doctor`).

Final pass, a fresh sandbox of the project `my-project`:

| Check | Result |
| --- | --- |
| `smith up vmtest --profile vm` | 17 to 24 s: boot to SSH 13 to 19 s, local repository transferred, agent started, added to Herdr |
| Guest | kernel 7.0.0-38, 4 vCPUs, 40 GiB RAM (the default `memory_max`), Docker disk 63 GB thin, `/var/lib/containerd` on the Docker disk |
| Tools generation | `claude` 2.1.311, `codex` 0.167.1, `herdr` 0.9.5 through `/opt/smith-tools` |
| Docker | 29.9.3, containerd image store, compose v5.7.1, buildx v0.39.0; `hello-world` pulled and run |
| Compose | build (alpine, `apk add`) 4 to 5 s, `up` of nginx with a published port and a named volume, `run` with HTTP 200 through the proxy |
| Egress (A11) | proxy in the login, in dockerd and in containers; direct HTTPS to `1.1.1.1` from the guest times out, direct TCP from a container refused, lookups fail at once |
| Host commands | `inspect` (vm row), `stats` (2.5 GiB of 40 GiB, 103 pids), `ssh`, `put`/`get` (identical file), `logs`, `forward` to the nginx in the guest (200), `pause`/`unpause` |
| `smith stop`, `smith start` | stop 2 s with no process left, start 14 to 15 s; files on `/workspace` and `/home/dev`, images, the named volume and the restart-policy container are there, the rebuild is `CACHED`, a compose service has egress with the new run's token, the agent resumes |

Open after this pass: VM18 (`smith uninstall` with VM sandboxes) was not run; the operator left it for a later test. Two observations of the pass were fixed the same day: a VM sandbox without `--memory-max` got the container default of 40 GiB as guest RAM (now `backends.qemu.default_memory`, 8 GiB; checked on the reference host after the install of the fix: a sandbox created without `--memory-max` shows `vm: 8192 MiB` and `smith stats` 8.0 GiB as its maximum), and the guest's hostname was `smith-vm-build`, left from the build boot (now the sandbox's name; checked on the reference host with a rebuilt guest image: `hostname` prints `vmtest` and the name resolves from `/etc/hosts`). `smith up NAME` refuses an existing sandbox, so a restart is `smith start NAME`.
