#!/usr/bin/env bash
# Spike 9 (pre-v1 auth AP0): which credential and base URL does the pinned
# Claude Code use when the process environment, project settings,
# --setting-sources, --settings snapshots and apiKeyHelper disagree? Runs the
# pinned interactive image on the development rootless daemon with a fake
# Anthropic Messages gateway built from main.go; fake tokens only.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
CGO_ENABLED=0 go build -o "$work/fakegw-bin" "$here/main.go"
cp "$here/spike.sh" "$work/spike.sh"
chmod 755 "$work/fakegw-bin" "$work/spike.sh"
: "${SMITH_TEST_DOCKER_HOST:=unix:///run/user/1000/docker.sock}"
: "${SPIKE_IMAGE:=smith-runtime-interactive:m5test}"
DOCKER_HOST=$SMITH_TEST_DOCKER_HOST docker run --rm --user dev -v "$work:/opt/spike:ro" --entrypoint /bin/sh "$SPIKE_IMAGE" /opt/spike/spike.sh
