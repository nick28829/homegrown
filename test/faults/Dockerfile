# Let's Encrypt's own test server, and a DNS server to go with it.
FROM ghcr.io/letsencrypt/pebble@sha256:0c81f05db371f436c97fb894bd6d2ab8fc9c8e2ce40f8bef8a8e15941bcd75ef AS pebble
FROM ghcr.io/letsencrypt/pebble-challtestsrv@sha256:0152c8cb506e2ecba2900ed47d23932e27e3e6575a7d2c8ef93c7719ee3dea4c AS dns

FROM alpine:3.23
RUN apk add --no-cache curl findmnt iproute2 nftables wireguard-tools-wg
COPY --from=pebble /app /pebble/pebble
COPY --from=pebble /test/certs /pebble/certs
COPY --from=dns /app /pebble/dns
COPY homegrown faults /
ENTRYPOINT ["/faults"]
