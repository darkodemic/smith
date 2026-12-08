#!/bin/sh
# smith-host post-remove (deb postrm, rpm %postun, Arch post_remove). The
# static units are gone; systemd must forget them. /etc/smith, the host
# drop-ins, nftables and sshd files are `smith uninstall`'s to remove
# (ADR-0014, ADR-0017 P08), so this touches nothing under /etc.
set -eu
if [ -d /run/systemd/system ]; then
    systemctl daemon-reload >/dev/null 2>&1 || :
fi
