FROM alpine:3.23
RUN apk add --no-cache findmnt iproute2 nftables wireguard-tools-wg
COPY homegrown faults /
ENTRYPOINT ["/faults"]
