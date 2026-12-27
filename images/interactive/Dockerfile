# smith-runtime interactive image (handover chapter 10, 11, 16.2).
#
# Every external artifact is pinned by version and SHA-256 through build
# arguments that the image pipeline reads from images/versions.lock.yaml. The
# build fails if any argument is still PIN_REQUIRED. The legacy builder is
# used (no BuildKit), so checksums are verified with sha256sum explicitly.
ARG BASE_IMAGE=ubuntu:26.04@sha256:2260313b31c8c011cd2eebe728008efac1b3982be73eb71348ea2648d2c0e09b

# ---------------------------------------------------------------------------
# Stage 1: fetch and verify pinned upstream binaries.
# ---------------------------------------------------------------------------
FROM ${BASE_IMAGE} AS fetch
ARG HERDR_URL=PIN_REQUIRED
ARG HERDR_SHA256=PIN_REQUIRED
ARG HERDR_CORE_URL=PIN_REQUIRED
ARG HERDR_CORE_SHA256=PIN_REQUIRED
ARG HERDR_CORE_BINARY=herdr-core
ARG CLAUDE_URL=PIN_REQUIRED
ARG CLAUDE_SHA256=PIN_REQUIRED
ARG CODEX_URL=PIN_REQUIRED
ARG CODEX_SHA256=PIN_REQUIRED
ARG CODEX_BINARY=codex-x86_64-unknown-linux-musl
ARG CODEX_CODE_MODE_HOST_URL=PIN_REQUIRED
ARG CODEX_CODE_MODE_HOST_SHA256=PIN_REQUIRED
ARG CODEX_CODE_MODE_HOST_BINARY=codex-code-mode-host-x86_64-unknown-linux-musl
ARG MISE_URL=PIN_REQUIRED
ARG MISE_SHA256=PIN_REQUIRED
ARG GH_URL=PIN_REQUIRED
ARG GH_SHA256=PIN_REQUIRED
ENV DEBIAN_FRONTEND=noninteractive
# apt follows an Ubuntu archive snapshot (T-0023): with APT_SNAPSHOT set,
# both source stanzas point at snapshot.ubuntu.com/ubuntu/<id>, so two
# builds of one lock install the same packages; the snapshot's Release files
# may be past their Valid-Until, which is the point. The snapshot host speaks
# only https and the base image trusts no CA yet, so ca-certificates (with
# openssl) comes from the live archive first, the one package that does.
# Empty keeps the live archive, for a plain `docker build` only.
ARG APT_SNAPSHOT=""
RUN set -eu; if [ -n "$APT_SNAPSHOT" ]; then \
      apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/* \
      && sed -i "s|^URIs: .*|URIs: http://snapshot.ubuntu.com/ubuntu/${APT_SNAPSHOT}/|" /etc/apt/sources.list.d/ubuntu.sources \
      && printf 'Acquire::Check-Valid-Until "false";\n' > /etc/apt/apt.conf.d/99smith-snapshot; fi
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl xz-utils \
    && rm -rf /var/lib/apt/lists/*
RUN set -eu; for v in "$HERDR_URL" "$HERDR_SHA256" "$HERDR_CORE_URL" "$HERDR_CORE_SHA256" "$CLAUDE_URL" "$CLAUDE_SHA256" "$CODEX_URL" "$CODEX_SHA256" "$CODEX_CODE_MODE_HOST_URL" "$CODEX_CODE_MODE_HOST_SHA256" "$MISE_URL" "$MISE_SHA256" "$GH_URL" "$GH_SHA256"; do \
      if [ "$v" = "PIN_REQUIRED" ]; then echo "refusing to build: an artifact is still PIN_REQUIRED" >&2; exit 1; fi; done
WORKDIR /fetch
RUN set -eu; curl -fsSL --retry 3 -o herdr "$HERDR_URL" && echo "$HERDR_SHA256  herdr" | sha256sum -c - && chmod 0755 herdr
# herdr-core (ADR-0038 D6): the terminal server of the herdr-core provider. The archive holds
# the executable, its license and the third-party notices; only the executable is kept.
RUN set -eu; curl -fsSL --retry 3 -o herdr-core.tar.gz "$HERDR_CORE_URL" && echo "$HERDR_CORE_SHA256  herdr-core.tar.gz" | sha256sum -c - \
    && mkdir hc-extract && tar -xzf herdr-core.tar.gz -C hc-extract && mv "hc-extract/$HERDR_CORE_BINARY" herdr-core && chmod 0755 herdr-core
RUN set -eu; curl -fsSL --retry 3 -o claude "$CLAUDE_URL" && echo "$CLAUDE_SHA256  claude" | sha256sum -c - && chmod 0755 claude
RUN set -eu; curl -fsSL --retry 3 -o codex.tar.gz "$CODEX_URL" && echo "$CODEX_SHA256  codex.tar.gz" | sha256sum -c - \
    && mkdir codex-extract && tar -xzf codex.tar.gz -C codex-extract && mv "codex-extract/$CODEX_BINARY" codex && chmod 0755 codex
# Codex's code-mode host (ADR-0027 amendment of 16 November 2026): a companion of the same
# release that Codex spawns for its shell tool when the account has Code Mode on.
RUN set -eu; curl -fsSL --retry 3 -o codex-code-mode-host.tar.gz "$CODEX_CODE_MODE_HOST_URL" && echo "$CODEX_CODE_MODE_HOST_SHA256  codex-code-mode-host.tar.gz" | sha256sum -c - \
    && mkdir cmh-extract && tar -xzf codex-code-mode-host.tar.gz -C cmh-extract && mv "cmh-extract/$CODEX_CODE_MODE_HOST_BINARY" codex-code-mode-host && chmod 0755 codex-code-mode-host
RUN set -eu; curl -fsSL --retry 3 -o mise.tar.gz "$MISE_URL" && echo "$MISE_SHA256  mise.tar.gz" | sha256sum -c - \
    && mkdir mise-extract && tar -xzf mise.tar.gz -C mise-extract && mv mise-extract/mise/bin/mise mise && chmod 0755 mise
# gh (ADR-0015): the release tarball holds <name>/bin/gh plus man pages; only the binary is kept.
RUN set -eu; curl -fsSL --retry 3 -o gh.tar.gz "$GH_URL" && echo "$GH_SHA256  gh.tar.gz" | sha256sum -c - \
    && mkdir gh-extract && tar -xzf gh.tar.gz -C gh-extract && mv gh-extract/*/bin/gh gh && chmod 0755 gh

# ---------------------------------------------------------------------------
# Stage 2: the runtime image.
# ---------------------------------------------------------------------------
FROM ${BASE_IMAGE}
ENV DEBIAN_FRONTEND=noninteractive LANG=C.UTF-8 LC_ALL=C.UTF-8
# apt follows an Ubuntu archive snapshot (T-0023): with APT_SNAPSHOT set,
# both source stanzas point at snapshot.ubuntu.com/ubuntu/<id>, so two
# builds of one lock install the same packages; the snapshot's Release files
# may be past their Valid-Until, which is the point. The snapshot host speaks
# only https and the base image trusts no CA yet, so ca-certificates (with
# openssl) comes from the live archive first, the one package that does.
# Empty keeps the live archive, for a plain `docker build` only.
ARG APT_SNAPSHOT=""
RUN set -eu; if [ -n "$APT_SNAPSHOT" ]; then \
      apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/* \
      && sed -i "s|^URIs: .*|URIs: http://snapshot.ubuntu.com/ubuntu/${APT_SNAPSHOT}/|" /etc/apt/sources.list.d/ubuntu.sources \
      && printf 'Acquire::Check-Valid-Until "false";\n' > /etc/apt/apt.conf.d/99smith-snapshot; fi
# python3 is here for the operator's agent hooks (ADR-0025 D7), not as a
# development toolchain, which mise provides per project: a mise shim with no
# version set runs the system's python3 and fails when there is none.
RUN apt-get update && apt-get install -y --no-install-recommends \
      bash zsh coreutils util-linux locales ca-certificates tzdata \
      git git-lfs rsync tar unzip zip xz-utils jq less findutils \
      procps lsof iproute2 dnsutils netcat-openbsd ripgrep fd-find \
      curl wget openssh-client openssh-server \
      build-essential pkg-config cmake ninja-build \
      python3 \
      tini \
    && rm -rf /var/lib/apt/lists/* \
    && (locale-gen C.UTF-8 en_US.UTF-8 || true) \
    && ln -sf /usr/bin/fdfind /usr/local/bin/fd

# Account contract: exactly one UID 1000 named dev, shadow field '*' (never
# '!', which sshd with UsePAM no treats as locked). Ubuntu's base image ships
# an 'ubuntu' account with UID 1000 that must go.
RUN set -eu; \
    if id ubuntu >/dev/null 2>&1; then userdel -r ubuntu || userdel ubuntu; fi; \
    groupadd -g 1000 dev && useradd -m -u 1000 -g 1000 -s /bin/zsh -d /home/dev dev && usermod -p '*' dev; \
    test "$(getent passwd 1000 | cut -d: -f1)" = dev; \
    test "$(awk -F: '$3 == 1000' /etc/passwd | wc -l)" = 1; \
    grep -q '^dev:\*:' /etc/shadow; \
    mkdir -p /workspace /opt/smith/seed /etc/smith /run/sshd && chown dev:dev /workspace

# No setuid helpers, no package-generated host keys, no sudo.
RUN set -eu; \
    rm -f /etc/ssh/ssh_host_*; \
    if [ -e /usr/lib/openssh/ssh-keysign ]; then chmod u-s /usr/lib/openssh/ssh-keysign; fi; \
    ! command -v sudo >/dev/null 2>&1; \
    find / -xdev -perm -4000 -type f 2>/dev/null | grep -vE '^/usr/bin/(passwd|chsh|chfn|gpasswd|newgrp|su|mount|umount|newuidmap|newgidmap)$' \
      | tee /tmp/setuid-left; test ! -s /tmp/setuid-left; rm -f /tmp/setuid-left

COPY --from=fetch /fetch/herdr /usr/local/bin/herdr
COPY --from=fetch /fetch/herdr-core /usr/local/bin/herdr-core
COPY --from=fetch /fetch/claude /usr/local/bin/claude
COPY --from=fetch /fetch/codex /usr/local/bin/codex
COPY --from=fetch /fetch/codex-code-mode-host /usr/local/bin/codex-code-mode-host
COPY --from=fetch /fetch/mise /usr/local/bin/mise
COPY --from=fetch /fetch/gh /usr/local/bin/gh
COPY sshd_config /etc/smith/sshd_config
COPY managed-settings.json /etc/claude-code/managed-settings.json
COPY seed/ /opt/smith/seed/
# Smith helper binaries are built by the pipeline into context/bin/.
COPY context/bin/ /usr/local/libexec/
# git asks smith-git-credential for every https credential (ADR-0015); it answers only for the
# hosts smithd staged under /run/smith-git and stays silent for every other host. The system
# gitconfig is root-owned, so nothing in the sandbox can point git at another helper globally.
RUN set -eu; chmod 0755 /usr/local/libexec/smith-* && chown -R root:root /usr/local/libexec /usr/local/bin /opt/smith /etc/smith \
    && git config --system credential.helper /usr/local/libexec/smith-git-credential \
    && test "$(git config --system credential.helper)" = /usr/local/libexec/smith-git-credential \
    && ln -s herdr-core /usr/local/bin/hc && /usr/local/bin/herdr-core --version && /usr/local/bin/hc --version \
    && /usr/local/bin/herdr --version && /usr/local/bin/claude --version && /usr/local/bin/codex --version && test -x /usr/local/bin/codex-code-mode-host && /usr/local/bin/mise --version && /usr/local/bin/gh --version && /usr/bin/python3 --version \
    && ssh-keygen -q -t ed25519 -N '' -f /tmp/smith-build-hostkey \
    && /usr/sbin/sshd -t -f /etc/smith/sshd_config -h /tmp/smith-build-hostkey \
    && rm -f /tmp/smith-build-hostkey /tmp/smith-build-hostkey.pub

WORKDIR /workspace
# Provenance: the pipeline passes these from images/versions.lock.yaml so the
# built image itself records what it was built from. UNPINNED is empty for a
# release build and names the lock entries a development build left
# unresolved.
ARG HERDR_VERSION=unknown
ARG HERDR_CORE_VERSION=unknown
ARG CLAUDE_VERSION=unknown
ARG CODEX_VERSION=unknown
ARG MISE_VERSION=unknown
ARG GH_VERSION=unknown
ARG UNPINNED=""
# The digest of managed-settings.json as copied above, passed by the
# pipeline from the recipe directory, so that `smith doctor` can tell the
# repository's file from any other (T-0025).
ARG MANAGED_SETTINGS_SHA256=""
LABEL smith.image.recipe="interactive" \
      smith.image.apt-snapshot="${APT_SNAPSHOT}" \
      smith.image.managed-settings="${MANAGED_SETTINGS_SHA256}" \
      smith.component.herdr="${HERDR_VERSION}" \
      smith.component.herdr-core="${HERDR_CORE_VERSION}" \
      smith.component.claude-code="${CLAUDE_VERSION}" \
      smith.component.codex-cli="${CODEX_VERSION}" \
      smith.component.mise="${MISE_VERSION}" \
      smith.component.gh="${GH_VERSION}" \
      smith.image.unpinned="${UNPINNED}"

ENTRYPOINT ["/usr/bin/tini", "--"]
CMD ["/usr/local/libexec/smith-session-init", "run", "--config", "/run/smith-init/config.json"]
