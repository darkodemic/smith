#!/bin/sh
# Spike entrypoint: prepares /run (tmpfs), generates a throwaway host key,
# installs the authorized key passed through AUTHORIZED_KEY and runs sshd in
# the foreground logging to stderr. The root filesystem is read-only, so the
# shadow field is chosen at build time (DEV_SHADOW build arg).
set -eu
mkdir -p /run/sshd /run/smith-identity /run/smith-access
chmod 0755 /run/sshd /run/smith-identity /run/smith-access
if [ ! -f /run/smith-identity/ssh_host_ed25519_key ]; then
  ssh-keygen -q -t ed25519 -N '' -f /run/smith-identity/ssh_host_ed25519_key
fi
chmod 0600 /run/smith-identity/ssh_host_ed25519_key
printf '%s\n' "${AUTHORIZED_KEY:?AUTHORIZED_KEY is required}" > /run/smith-access/authorized_keys
chmod 0644 /run/smith-access/authorized_keys
echo "spike: dev shadow field: $(getent shadow dev | cut -d: -f2)" >&2
echo "spike: sshd binaries: $(ls /usr/sbin/sshd /usr/lib/openssh/sshd-session /usr/lib/openssh/sshd-auth 2>&1 | tr '\n' ' ')" >&2
echo "spike: libaudit linked: $(ldd /usr/sbin/sshd | grep -c libaudit || true)" >&2
exec /usr/sbin/sshd -D -e
