#!/usr/bin/env bash
# Spike 11 (ADR-0037), step 2: boot the verified Ubuntu cloud image once, as
# an unprivileged user, the way the QEMU backend would run a sandbox:
#   - KVM, memfd-backed memory (needed by virtiofs), q35, QMP socket
#   - passt as the only network path (QEMU -netdev stream to passt's socket,
#     or NETDEV=passt for QEMU's built-in launcher)
#   - two virtiofs shares: "workspace" read-write and "tools" read-only
#   - a second qcow2 disk for /var/lib/docker (reused across runs when
#     DOCKER_QCOW2 points at an existing file, to show the build cache survives)
#   - vsock: socat in the guest bridges CID:5000 to sshd, the host side uses
#     socat as ssh ProxyCommand (VSOCK=0 falls back to a passt port forward)
# cloud-init creates the dev account (UID 1000, no default ubuntu user),
# installs docker.io, docker-compose-v2 and socat, formats and mounts the
# docker disk and starts the vsock bridge. The script then runs the S1..S7
# checks from ADR-0037 §7 over ssh, records timings and RSS, and shuts the
# guest down through QMP. Everything lives under a scratch directory that is
# kept for inspection unless KEEP=0.
set -u
CACHE=${CACHE:-$HOME/.cache/smith-vm-spike}
IMG=${IMG:-$CACHE/ubuntu-26.04-server-cloudimg-amd64.img}
MEM=${MEM:-4G}
CPUS=${CPUS:-4}
NETDEV=${NETDEV:-stream}      # stream | passt
VSOCK=${VSOCK:-1}
HTTP_PORT=${HTTP_PORT:-38473}  # host loopback service the guest must reach via the passt gateway
FWD_PORT=${FWD_PORT:-38422}    # passt forward to guest sshd when VSOCK=0
READY_TIMEOUT=${READY_TIMEOUT:-600}
VIRTIOFSD=${VIRTIOFSD:-$(command -v virtiofsd || ls /usr/lib/virtiofsd /usr/libexec/virtiofsd 2>/dev/null | head -1)}
S=$(mktemp -d /tmp/smith-spike11.XXXXXX)
DOCKER_QCOW2=${DOCKER_QCOW2:-$S/docker.qcow2}
R="$S/results.txt"
CID=$(( 100 + RANDOM % 50000 ))
[ -s "$IMG" ] || { echo "image missing: $IMG (run 01-fetch-image.sh)" >&2; exit 1; }
now() { date +%s.%N; }
since() { awk -v a="$1" -v b="$(now)" 'BEGIN{printf "%.1f", b-a}'; }
rec() { echo "$*" | tee -a "$R"; }
PIDS=()
cleanup() {
  for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null; done
  if [ "${KEEP:-1}" = 0 ]; then rm -rf "$S"; else echo "kept $S (serial.log, cloud-init.log, results.txt)"; fi
}
trap cleanup EXIT

mkdir -p "$S/ws" "$S/tools"
echo "from-host $(date -Is)" > "$S/ws/from-host.txt"
printf '#!/bin/sh\necho tool-ok\n' > "$S/tools/smith-tool"; chmod 0755 "$S/tools/smith-tool"
ssh-keygen -q -t ed25519 -N '' -f "$S/key"
PUB=$(cat "$S/key.pub")

# --- disks -----------------------------------------------------------------
qemu-img create -q -f qcow2 -b "$IMG" -F qcow2 "$S/root.qcow2" 20G
[ -s "$DOCKER_QCOW2" ] || qemu-img create -q -f qcow2 "$DOCKER_QCOW2" 20G
rec "docker disk: $DOCKER_QCOW2 ($(qemu-img info --output=json "$DOCKER_QCOW2" | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d["actual-size"]//1048576, "MiB used")'))"

# --- cloud-init seed --------------------------------------------------------
cat > "$S/meta-data" <<EOF
instance-id: smith-spike11-$CID
local-hostname: smith-spike
EOF
cat > "$S/user-data" <<EOF
#cloud-config
# The image contract: exactly one UID 1000 named dev with GID 1000. bootcmd
# runs before the users module, so the dev group takes GID 1000 before the
# docker group is created.
bootcmd:
  - [sh, -c, "getent group dev >/dev/null || groupadd -g 1000 dev"]
groups: [docker]
users:
  - name: dev
    uid: 1000
    primary_group: dev
    groups: [docker]
    shell: /bin/bash
    lock_passwd: true
    sudo: false
    ssh_authorized_keys: ["$PUB"]
package_update: true
packages: [docker.io, docker-buildx, docker-compose-v2, socat]
fs_setup:
  - label: docker
    filesystem: ext4
    device: /dev/vdb
    overwrite: false
mounts:
  - [/dev/vdb, /var/lib/docker, ext4, "defaults,noatime", "0", "2"]
  - [workspace, /workspace, virtiofs, "defaults,_netdev", "0", "0"]
  - [tools, /opt/smith-tools, virtiofs, "defaults,ro,_netdev", "0", "0"]
write_files:
  - path: /etc/systemd/system/vsock-ssh.service
    content: |
      [Unit]
      Description=vsock to sshd bridge (spike 11)
      After=ssh.service
      [Service]
      ExecStart=/usr/bin/socat VSOCK-LISTEN:5000,fork,reuseaddr TCP:127.0.0.1:22
      Restart=always
      [Install]
      WantedBy=multi-user.target
  - path: /home/dev/spike/Dockerfile
    owner: dev:dev
    defer: true
    content: |
      FROM public.ecr.aws/docker/library/alpine:3.22
      RUN echo built-in-guest > /built.txt
      CMD cat /built.txt
  - path: /home/dev/spike/compose.yaml
    owner: dev:dev
    defer: true
    content: |
      services:
        one:
          build: .
          command: ["sh", "-c", "cat /built.txt && sleep 300"]
        two:
          image: public.ecr.aws/docker/library/alpine:3.22
          command: ["sh", "-c", "echo two-up && sleep 300"]
runcmd:
  - [systemctl, daemon-reload]
  - [systemctl, enable, --now, vsock-ssh.service]
  - [sh, -c, "echo root-wrote > /workspace/root-file.txt"]
  - [sh, -c, "date -Is > /run/spike-cloud-init-done"]
EOF
if command -v cloud-localds >/dev/null 2>&1; then
  cloud-localds "$S/seed.iso" "$S/user-data" "$S/meta-data"
else
  iso=$(command -v mkisofs || command -v genisoimage || command -v xorrisofs)
  "$iso" -quiet -output "$S/seed.iso" -volid cidata -joliet -rock "$S/user-data" "$S/meta-data"
fi

# --- host loopback service the guest must reach only through the passt gateway
( cd "$S" && python3 -m http.server --bind 127.0.0.1 "$HTTP_PORT" >"$S/http.log" 2>&1 ) & PIDS+=($!)

# --- virtiofsd, one per share, unprivileged -----------------------------------
SANDBOX=${VFS_SANDBOX:-namespace}
start_vfs() { # name dir extra-args...
  local n=$1 d=$2; shift 2
  "$VIRTIOFSD" --socket-path "$S/vfs-$n.sock" --shared-dir "$d" --sandbox "$SANDBOX" --cache auto \
    --translate-uid "map:1000:$(id -u):1" --translate-uid "squash-guest:0:$(id -u):1000" --translate-uid "squash-guest:1001:$(id -u):64535" \
    --translate-gid "map:1000:$(id -g):1" --translate-gid "squash-guest:0:$(id -g):1000" --translate-gid "squash-guest:1001:$(id -g):64535" "$@" >"$S/vfs-$n.log" 2>&1 &
  PIDS+=($!)
}
start_vfs ws "$S/ws"
start_vfs tools "$S/tools" --readonly
sleep 0.5
for n in ws tools; do
  [ -S "$S/vfs-$n.sock" ] || { echo "virtiofsd $n did not create its socket (sandbox=$SANDBOX):"; cat "$S/vfs-$n.log"; exit 1; }
done
rec "virtiofsd: $("$VIRTIOFSD" --version 2>&1 | head -1), sandbox=$SANDBOX, uid map guest 1000 <-> host $(id -u), other guest ids squashed to host $(id -u)"

# --- network ----------------------------------------------------------------
NETARGS=()
if [ "$NETDEV" = passt ]; then
  NETARGS=(-netdev "passt,id=net0" -device virtio-net-pci,netdev=net0)
else
  PASST_ARGS=(--foreground --socket "$S/passt.sock" --pid "$S/passt.pid" --log-file "$S/passt.log" --quiet)
  [ "$VSOCK" = 0 ] && PASST_ARGS+=(-t "127.0.0.1/$FWD_PORT:22")
  passt "${PASST_ARGS[@]}" & PIDS+=($!)
  sleep 0.3
  [ -S "$S/passt.sock" ] || { echo "passt did not create its socket:"; cat "$S/passt.log"; exit 1; }
  NETARGS=(-netdev "stream,id=net0,addr.type=unix,addr.path=$S/passt.sock" -device virtio-net-pci,netdev=net0)
fi
rec "network: $NETDEV ($(passt --version 2>&1 | head -1))"

# --- QEMU -------------------------------------------------------------------
VSOCKARGS=()
[ "$VSOCK" = 1 ] && VSOCKARGS=(-device "vhost-vsock-pci,guest-cid=$CID")
T0=$(now)
qemu-system-x86_64 \
  -machine q35,accel=kvm,memory-backend=mem -cpu host -smp "$CPUS" -m "$MEM" \
  -object "memory-backend-memfd,id=mem,size=$MEM,share=on" \
  -drive "file=$S/root.qcow2,if=virtio,format=qcow2,discard=unmap" \
  -drive "file=$DOCKER_QCOW2,if=virtio,format=qcow2,discard=unmap" \
  -drive "file=$S/seed.iso,if=virtio,format=raw,readonly=on" \
  "${NETARGS[@]}" \
  -chardev "socket,id=vfsws,path=$S/vfs-ws.sock" -device "vhost-user-fs-pci,chardev=vfsws,tag=workspace" \
  -chardev "socket,id=vfstools,path=$S/vfs-tools.sock" -device "vhost-user-fs-pci,chardev=vfstools,tag=tools" \
  "${VSOCKARGS[@]}" \
  -qmp "unix:$S/qmp.sock,server,nowait" -pidfile "$S/qemu.pid" \
  -display none -serial "file:$S/serial.log" -daemonize >"$S/qemu.log" 2>&1 \
  || { echo "qemu failed:"; cat "$S/qemu.log"; exit 1; }
QPID=$(cat "$S/qemu.pid")
rec "qemu: pid $QPID, $(qemu-system-x86_64 --version | head -1), mem=$MEM smp=$CPUS cid=$CID"

# --- ssh path ---------------------------------------------------------------
SSH=(ssh -q -i "$S/key" -o StrictHostKeyChecking=no -o UserKnownHostsFile="$S/known_hosts" -o ConnectTimeout=5 -o BatchMode=yes)
if [ "$VSOCK" = 1 ]; then
  SSH+=(-o "ProxyCommand=socat - VSOCK-CONNECT:$CID:5000" dev@smith-spike)
else
  SSH+=(-p "$FWD_PORT" dev@127.0.0.1)
fi
g() { "${SSH[@]}" "$@"; }

echo "waiting for sshd (vsock=$VSOCK, up to ${READY_TIMEOUT}s)..."
while ! g true 2>/dev/null; do
  if [ "$(since "$T0" | cut -d. -f1)" -ge "$READY_TIMEOUT" ]; then echo "guest not reachable; tail of serial.log:"; tail -30 "$S/serial.log"; exit 1; fi
  sleep 1
done
rec "S1/S3 time to first ssh over $([ "$VSOCK" = 1 ] && echo vsock || echo passt-forward): $(since "$T0") s"
while ! g test -f /run/spike-cloud-init-done 2>/dev/null; do sleep 2; done
rec "S1 time to cloud-init done (packages installed): $(since "$T0") s"
g cat /proc/version /etc/os-release 2>/dev/null | grep -E '^Linux|PRETTY' | sed 's/^/   guest: /' | tee -a "$R"

# --- S2 virtiofs -------------------------------------------------------------
g 'id; findmnt -no FSTYPE,OPTIONS /workspace; findmnt -no FSTYPE,OPTIONS /opt/smith-tools; ls -ln /workspace; cat /workspace/from-host.txt; echo "from-guest $(date -Is)" > /workspace/from-guest.txt; /opt/smith-tools/smith-tool; (touch /opt/smith-tools/x 2>&1 || true)' | sed 's/^/   S2 guest: /' | tee -a "$R"
rec "S2 host sees: $(ls -ln "$S/ws" | tail -n +2 | awk '{print $3":"$4, $9}' | tr '\n' ' ')"
g 'cat /workspace/from-guest.txt; ls -ln /workspace/root-file.txt' | sed 's/^/   S2 guest after write: /' | tee -a "$R"

# --- S4 passt gateway -> host loopback ---------------------------------------
GW=$(g "ip -4 route show default | awk '{print \$3; exit}'")
rec "S4 guest default gateway: $GW; guest addr: $(g "ip -4 -o addr show scope global | awk '{print \$4; exit}'")"
g "curl -s -o /dev/null -w 'http %{http_code} in %{time_total}s' http://$GW:$HTTP_PORT/results.txt" | sed 's/^/   S4 gateway:'"$HTTP_PORT"' -> host loopback: /' | tee -a "$R"; echo
g "curl -s -m 5 -o /dev/null -w 'http %{http_code}' https://cloud-images.ubuntu.com/ || echo 'direct egress failed (expected once the UID rule applies)'" | sed 's/^/   S4 direct egress as operator: /' | tee -a "$R"; echo

# --- S5 docker in the guest ----------------------------------------------------
g 'docker version --format "{{.Server.Version}}" 2>&1; findmnt -no SOURCE,FSTYPE /var/lib/docker' | sed 's/^/   S5 dockerd: /' | tee -a "$R"
TB=$(now); g 'cd ~/spike && docker build -q -t spike:1 . >/dev/null && docker run --rm spike:1' | sed 's/^/   S5 build+run: /' | tee -a "$R"; rec "S5 docker build+run: $(since "$TB") s"
TC=$(now); g 'cd ~/spike && docker compose up -d --quiet-pull >/dev/null 2>&1; sleep 2; docker compose ps --format "{{.Service}} {{.State}}"; docker compose logs --no-log-prefix 2>/dev/null | head -2; docker compose down -t 1 >/dev/null 2>&1' | sed 's/^/   S5 compose: /' | tee -a "$R"; rec "S5 compose up/down: $(since "$TC") s"
g 'docker system df --format "{{.Type}} {{.TotalCount}} {{.Size}}"' | sed 's/^/   S5 cache: /' | tee -a "$R"

# --- S6 host footprint ----------------------------------------------------------
rss() { awk '/VmRSS/{print $2/1024}' "/proc/$1/status" 2>/dev/null; }
rec "S6 RSS MiB: qemu $(rss "$QPID"), passt $(rss "$(cat "$S/passt.pid" 2>/dev/null || echo 0)"), virtiofsd $(for p in $(pgrep -f "vfs-ws.sock|vfs-tools.sock"); do rss "$p"; done | awk '{t+=$1} END{print t+0}'); guest configured $MEM"
pss() { awk '/^Pss:/{printf "%.0f", $2/1024}' "/proc/$1/smaps_rollup" 2>/dev/null; }
rec "S6 PSS MiB (shared memfd counted once): qemu $(pss "$QPID"), virtiofsd $(for p in $(pgrep -f "vfs-ws.sock|vfs-tools.sock"); do pss "$p"; echo; done | awk '{t+=$1} END{print t+0}'), passt $(pss "$(cat "$S/passt.pid" 2>/dev/null || pgrep -n -x passt)")"
CG=/sys/fs/cgroup$(cut -d: -f3 /proc/self/cgroup)
[ -r "$CG/memory.current" ] && rec "S6 cgroup of this run ($CG): memory.current $(( $(cat "$CG/memory.current") / 1048576 )) MiB, memory.peak $(( $(cat "$CG/memory.peak" 2>/dev/null || echo 0) / 1048576 )) MiB, pids $(cat "$CG/pids.current" 2>/dev/null)"
rec "S1 guest timeline (serial.log): sshd $(grep -E 'Started .*ssh.service' "$S/serial.log" | head -1 | grep -o -E '^\[ *[0-9.]+\]' || echo 'n/a'); $(grep -o -E "running 'modules:final'.*Up [0-9.]+ seconds" "$S/serial.log" | grep -o -E 'Up [0-9.]+ seconds' | sed 's/^/final stage /'); $(grep -o -E 'finished at .*Up [0-9.]+ seconds' "$S/serial.log" | grep -o -E 'Up [0-9.]+ seconds' | sed 's/^/cloud-init finished /')"
rec "S6 cgroup of qemu: $(cat "/proc/$QPID/cgroup")"

# --- S6 shutdown through QMP -------------------------------------------------------
TS=$(now)
python3 - "$S/qmp.sock" <<'EOF'
import json, socket, sys
s = socket.socket(socket.AF_UNIX); s.connect(sys.argv[1]); f = s.makefile("rw")
f.readline()
for cmd in ("qmp_capabilities", "system_powerdown"):
    f.write(json.dumps({"execute": cmd}) + "\n"); f.flush(); f.readline()
EOF
while kill -0 "$QPID" 2>/dev/null; do
  if [ "$(since "$TS" | cut -d. -f1)" -ge 60 ]; then rec "S6 powerdown timed out after 60 s, quitting"; python3 - "$S/qmp.sock" <<'EOF'
import json, socket, sys
s = socket.socket(socket.AF_UNIX); s.connect(sys.argv[1]); f = s.makefile("rw"); f.readline()
for cmd in ("qmp_capabilities", "quit"):
    f.write(json.dumps({"execute": cmd}) + "\n"); f.flush(); f.readline()
EOF
    break; fi
  sleep 0.5
done
rec "S6 system_powerdown to exit: $(since "$TS") s"
rec "docker disk after run: $(qemu-img info --output=json "$DOCKER_QCOW2" | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d["actual-size"]//1048576, "MiB used")') (rerun with DOCKER_QCOW2=$DOCKER_QCOW2 to show the cache survives)"
echo; echo "=== results ($R)"; cat "$R"
