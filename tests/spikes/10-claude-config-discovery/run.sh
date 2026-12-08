#!/usr/bin/env bash
# Spike 10 (ACP C0): instruction and rules discovery, setting sources,
# settings snapshot precedence, retention and resume after recreate on the
# pinned Claude Code. Runs the pinned interactive image on the development
# rootless daemon with a marker-logging fake Anthropic Messages gateway;
# fake tokens only. SPIKE_SCRIPT=spike2.sh runs the snapshot pinning probes.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
CGO_ENABLED=0 go build -o "$work/fakegw-bin" "$here/main.go"
cp "$here/${SPIKE_SCRIPT:-spike.sh}" "$work/spike.sh"
chmod 755 "$work/fakegw-bin" "$work/spike.sh"
: "${SMITH_TEST_DOCKER_HOST:=unix:///run/user/1000/docker.sock}"
: "${SPIKE_IMAGE:=smith-runtime-interactive:m5test}"
DOCKER_HOST=$SMITH_TEST_DOCKER_HOST docker run --rm --user dev -v "$work:/opt/spike:ro" --entrypoint /bin/sh "$SPIKE_IMAGE" /opt/spike/spike.sh
