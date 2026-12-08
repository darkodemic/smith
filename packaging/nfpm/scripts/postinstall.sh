#!/bin/sh
# smith-host post-install (deb postinst, rpm %post, Arch post_install).
# The package ships static units into /usr/lib/systemd/system; systemd must
# re-read them. Nothing is enabled or started here: that is
# `smith install --apply`, which also writes the host drop-ins (ADR-0017 D1).
# Argument-only: the package managers pass their phase in $1 and this script
# reads nothing else. /run/systemd/system exists only while systemd is the
# running init (sd_booted(3)), so a chroot or container install is a no-op.
set -eu
if [ -d /run/systemd/system ]; then
    systemctl daemon-reload >/dev/null 2>&1 || :
fi
