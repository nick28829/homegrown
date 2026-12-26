FROM alpine:3.23
RUN apk add --no-cache conntrack-tools iproute2 nftables wireguard-tools-wg
COPY build/agent build/sim /
ENTRYPOINT ["/sim"]
