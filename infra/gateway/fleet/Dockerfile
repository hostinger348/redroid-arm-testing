FROM alpine:3.20
RUN apk add --no-cache iproute2 iptables util-linux python3 dnsmasq
COPY gateway.py link.sh phone-lockdown.sh /usr/local/bin/
RUN chmod 755 /usr/local/bin/link.sh /usr/local/bin/phone-lockdown.sh
ENTRYPOINT ["sh", "-c", "exec python3 /usr/local/bin/gateway.py 2>&1"]
