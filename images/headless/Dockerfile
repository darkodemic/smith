# smith-runtime-headless: minimal non-root runtime used by fast integration
# tests and by the container-headless profile. No sshd, no Herdr, no agent
# CLIs; the fake agent and the session supervisor are copied in from the
# build context when the image pipeline (smith-imagebuild headless) has placed
# them there.
#
# The base is pinned by digest; images/versions.lock.yaml is the source of
# truth and the pipeline passes it as BASE_IMAGE, the default below only
# keeps a plain `docker build` reproducible.
ARG BASE_IMAGE=ubuntu:26.04@sha256:2260313b31c8c011cd2eebe728008efac1b3982be73eb71348ea2648d2c0e09b
FROM ${BASE_IMAGE}

ARG DEBIAN_FRONTEND=noninteractive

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
RUN apt-get update \
    && apt-get install -y --no-install-recommends tini ca-certificates locales \
    && rm -rf /var/lib/apt/lists/* \
    && sed -i 's/^# *en_US.UTF-8 UTF-8/en_US.UTF-8 UTF-8/' /etc/locale.gen \
    && locale-gen

ENV LANG=C.UTF-8 \
    LC_ALL=C.UTF-8

# User contract (handover chapter 10): exactly one account with UID/GID 1000
# named dev, home /home/dev, no password hash but not locked (`*`, never `!`
# because sshd with UsePAM no treats `!` as a locked account).
RUN if getent passwd 1000 >/dev/null; then userdel -r "$(getent passwd 1000 | cut -d: -f1)"; fi \
    && if getent group 1000 >/dev/null; then groupdel "$(getent group 1000 | cut -d: -f1)"; fi \
    && groupadd -g 1000 dev \
    && useradd -m -u 1000 -g 1000 -s /bin/bash -d /home/dev dev \
    && usermod -p '*' dev \
    && test "$(getent passwd 1000 | wc -l)" = 1 \
    && grep -q '^dev:\*:' /etc/shadow \
    && mkdir -p /workspace /opt/smith/seed /usr/local/libexec \
    && chown dev:dev /workspace /home/dev /opt/smith/seed

# Optional binaries from the build context. The directory always exists; the
# binaries are installed only when present so the image builds either way.
COPY context/ /tmp/smith-context/
RUN for b in smith-fake-agent smith-session-init smith-volume-init smith-connect; do \
        for src in "/tmp/smith-context/bin/$b" "/tmp/smith-context/$b"; do if [ -f "$src" ]; then install -m 0755 "$src" "/usr/local/libexec/$b"; fi; done; \
    done \
    && rm -rf /tmp/smith-context

WORKDIR /workspace
USER dev
# Provenance: UNPINNED names the lock entries a development build left
# unresolved and is empty for a release build.
ARG UNPINNED=""
LABEL smith.image.recipe="headless" \
      smith.image.apt-snapshot="${APT_SNAPSHOT}" \
      smith.image.unpinned="${UNPINNED}"

ENTRYPOINT ["/usr/bin/tini", "--"]
CMD ["sleep", "infinity"]
