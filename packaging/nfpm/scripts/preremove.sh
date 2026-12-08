#!/bin/sh
# smith-host pre-remove (deb prerm, rpm %preun, Arch pre_remove). The package
# carries the binaries and the static units; removing it while smithd runs
# would leave a daemon running from a deleted binary. Nothing is stopped or
# disabled here (ADR-0017 P08: the package manager never changes service
# state); the removal is refused instead, and `smith uninstall` is named as
# the step that comes first. An upgrade (rpm passes a count above 0, deb
# passes "upgrade") is not a removal and passes.
# Argument-only: the package managers pass their phase in $1 and this script
# reads nothing else.
set -eu
case "${1:-}" in
    upgrade|[1-9]*) exit 0 ;;
esac
if [ -d /run/systemd/system ] && systemctl is-active --quiet smithd.service; then
    echo "smith-host: smithd.service is running; run 'sudo smith uninstall' first, then remove the package" >&2
    exit 1
fi
