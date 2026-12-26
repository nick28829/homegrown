FROM quay.io/coreos/etcd:v3.6.7 AS etcd
FROM postgres:18-trixie
RUN apt-get update && apt-get install -y --no-install-recommends iptables procps && rm -rf /var/lib/apt/lists/*
COPY --from=etcd /usr/local/bin/etcd /usr/local/bin/etcdctl /usr/local/bin/
COPY build/agent /usr/local/bin/pgha
COPY node.sh /node.sh
RUN mkdir /data && chown postgres:postgres /data && chmod 700 /data
USER postgres
ENTRYPOINT ["/bin/bash", "/node.sh"]
