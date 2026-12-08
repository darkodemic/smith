# Spike image: socat-based stream and echo services on the container loopback,
# used to compare exec-relay ingress with port publishing (ADR-0001).
FROM alpine:3.22
RUN apk add --no-cache socat
COPY serve.sh /usr/local/bin/serve.sh
RUN chmod 0755 /usr/local/bin/serve.sh
CMD ["/usr/local/bin/serve.sh"]
