#!/bin/sh
# Stand-in for the sandbox sshd in the herdr-core spike: host key and config
# under /run, key login for dev only. The spike mounts its scratch directory
# (throwaway keys) read-only at /spike.
set -eu
mkdir -p /run/sshd /run/spike && chmod 755 /run/spike
cp /spike/host_key /run/spike/host_key && chmod 600 /run/spike/host_key
cp /spike/id.pub /run/spike/authorized_keys && chmod 644 /run/spike/authorized_keys
cat > /run/spike/sshd_config <<CFG
Port 2222
HostKey /run/spike/host_key
PidFile /run/spike/sshd.pid
AuthorizedKeysFile /run/spike/authorized_keys
PasswordAuthentication no
KbdInteractiveAuthentication no
UsePAM no
AllowUsers dev
PrintMotd no
Subsystem sftp /usr/lib/openssh/sftp-server
CFG
exec /usr/sbin/sshd -D -e -f /run/spike/sshd_config
