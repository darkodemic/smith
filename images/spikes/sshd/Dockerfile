# Spike image: OpenSSH server on Ubuntu 26.04 under a minimal capability set.
# Not a product image. It exists to find the minimal --cap-add set for the
# interactive profile (handover chapter 11) and to prove the dev-user
# invariants from a real SSH session.
FROM ubuntu:26.04
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
 && apt-get install -y --no-install-recommends openssh-server openssh-sftp-server libcap2-bin \
 && rm -rf /var/lib/apt/lists/*
# The base image ships an "ubuntu" account at UID 1000; the contract wants a
# single "dev" account at that UID, so the base account is removed first.
# DEV_SHADOW is the shadow password field: "*" (no password, key login
# allowed) for the real contract, "!" only to demonstrate the UsePAM-no
# locked-account rejection.
ARG DEV_SHADOW='*'
RUN if getent passwd 1000 >/dev/null; then userdel -r "$(getent passwd 1000 | cut -d: -f1)"; fi \
 && groupadd -g 1000 dev \
 && useradd -m -u 1000 -g 1000 -s /bin/bash dev \
 && usermod -p "$DEV_SHADOW" dev
COPY sshd_config /etc/ssh/sshd_config
COPY entrypoint.sh /usr/local/bin/entrypoint.sh
RUN chmod 0755 /usr/local/bin/entrypoint.sh && chmod 0644 /etc/ssh/sshd_config
ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
