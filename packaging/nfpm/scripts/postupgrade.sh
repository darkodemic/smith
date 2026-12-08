#!/bin/sh
# smith-host post-upgrade for Arch (post_upgrade); deb and rpm reach
# postinstall.sh on upgrade. Same content: re-read the replaced static units
# so that `smith install --apply --approved` (or its @restart-if-replaced) sees
# the new unit; nothing is restarted here (ADR-0017 D1, P06).
set -eu
if [ -d /run/systemd/system ]; then
    systemctl daemon-reload >/dev/null 2>&1 || :
fi
