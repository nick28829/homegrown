#!/bin/bash
# Runs etcd, the fencer and the agent, restarting each if it dies.
cluster=$(echo "$MEMBERS" | tr , '\n' | sed 's|.*|&=http://&:2380|' | paste -sd,)
keep() { while true; do "$@"; echo "$(date +%T) $1 $2 exited with $?"; sleep 1; done; }
keep etcd --name "$NODE" --data-dir /data/etcd --log-level "${ETCD_LOG:-error}" \
  --listen-client-urls http://0.0.0.0:2379 --advertise-client-urls "http://$NODE:2379" \
  --listen-peer-urls http://0.0.0.0:2380 --initial-advertise-peer-urls "http://$NODE:2380" \
  --initial-cluster "$cluster" --initial-cluster-state new &
keep pgha fence &
sleep 0.5
keep pgha agent &
wait
