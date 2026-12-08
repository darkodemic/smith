# Spike image: pinned Herdr on Ubuntu 26.04 for the headless-server spike
# (handover 12.2). The asset URL and SHA-256 come from images/versions.lock.yaml
# and are passed as build args; the build fails on a checksum mismatch.
FROM ubuntu:26.04
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl bash procps \
 && rm -rf /var/lib/apt/lists/*
ARG HERDR_URL
ARG HERDR_SHA256
RUN curl -fsSL --retry 3 -o /usr/local/bin/herdr "$HERDR_URL" \
 && echo "$HERDR_SHA256  /usr/local/bin/herdr" | sha256sum -c - \
 && chmod 0755 /usr/local/bin/herdr
RUN if getent passwd 1000 >/dev/null; then userdel -r "$(getent passwd 1000 | cut -d: -f1)"; fi \
 && groupadd -g 1000 dev && useradd -m -u 1000 -g 1000 -s /bin/bash dev && usermod -p '*' dev \
 && mkdir -p /home/dev/.config/herdr /workspace && chown -R dev:dev /home/dev /workspace
COPY --chown=dev:dev config.toml /home/dev/.config/herdr/config.toml
USER dev
WORKDIR /workspace
CMD ["sleep", "infinity"]
