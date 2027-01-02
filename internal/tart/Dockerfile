# The guest's only NIC terminates inside Factory's existing firewall.
FROM alpine:3.22
RUN apk add --no-cache ca-certificates jq \
 && wget -q -O /usr/bin/gvproxy https://github.com/containers/gvisor-tap-vsock/releases/download/v0.9.1/gvproxy-linux-arm64 \
 && echo 'f5aa87a85f24d644b9533db705d874409d4ac4729e3d28e9f3c17928ab816300  /usr/bin/gvproxy' | sha256sum -c - \
 && chmod 755 /usr/bin/gvproxy
USER 65534
ENTRYPOINT ["/usr/bin/gvproxy", "-listen-stdio", "true", "-ssh-port", "-1"]
