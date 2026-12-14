# Part 3.1 — fail-closed per-profile gateway container.
# Forwards the phone's TCP via the configured upstream proxy, serves DNS, and
# exposes a /health endpoint on the phone-facing veth IP (10.0.N.1:8080).
FROM alpine:3.20

RUN apk add --no-cache redsocks dnsmasq socat curl

COPY entrypoint.sh /usr/local/bin/entrypoint.sh
COPY health.txt /usr/share/zelodroid/health.txt
RUN chmod +x /usr/local/bin/entrypoint.sh

# No published ports; the orchestrator moves the veth endpoint into this
# container's netns after start.
EXPOSE 53/udp 8080/tcp
ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]