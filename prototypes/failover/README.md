# M0 prototype: Postgres failover

**Question:** can a small Go agent fail over a 3-server Postgres cluster without losing a confirmed write?

**Answer:** yes, for every failure tested here. This is throwaway code that shows the design works. It is not the production package, and the list of untested cases below matters.

## Results

Final run on 2026-12-26: 6 clusters, each going through all 17 faults in a different random order.

| | |
|---|---|
| Faults injected | 102 |
| Confirmed writes | 169,500 |
| Confirmed writes lost | 0 |
| Writes accepted by a stale primary | 0 |
| Data on the 3 servers after each cluster's run | identical |
| Time until a new primary confirms writes | median 14.7 s, range 11.4-18.2 s (42 failovers) |

Earlier runs also lost no confirmed write, but they did fail in other ways. See "What the tests found".

The tester is itself tested. `make selftest` switches off a safety mechanism and requires the tester to notice: without synchronous replication it reported 1,488 lost writes, and without votes 712.

## Run it

Needs Go and Docker.

```bash
make unit
```

```bash
make torture
```

`make torture` runs every fault once on 4 parallel clusters, in about 2 minutes. The full run above is `make torture CLUSTERS=6 ROUNDS=17 SEED=8 ARGS="-of 1"`, about 7 minutes. Logs go to `results/`. A failed cluster is left running for inspection; `make down` removes it.

## How it works

Each server runs etcd, Postgres, the agent and a small fencer process.

1. **Writes need two servers.** A commit is confirmed only once it is on the primary and at least one replica.
2. **One leader at a time.** The primary holds a key in etcd that expires after 10 s. It stops itself 7 s after its last successful renewal.
3. **Votes cut off the old primary.** A candidate needs one vote besides its own. The voter first stops receiving from the old primary, then reports how current it is. From then on the old primary cannot confirm writes, even if it was frozen and wakes up later.
4. **Newer leader beats longer log.** Positions are compared by election number first and WAL position second, as in Raft.
5. **Unsure means no vote.** A server that is being rebuilt, or has not caught up after a repair, does not vote.
6. **The fencer is the backstop.** If the agent hangs, a separate process kills this Postgres and nothing else on the server.

### Compared with Patroni

The leader lease, failsafe mode, `pg_rewind` handling and careful demotion follow Patroni's design (reviewed at commit `07cf046`). No code was translated. Deliberate differences:

- Votes physically stop replication (point 3). Patroni relies on lease timing and a watchdog.
- Timeline numbers are handed out through etcd, so two isolated servers cannot pick the same one.
- The fencer kills one database, not the whole machine.
- With exactly 3 fixed members, a simple majority is enough. Patroni's `QuorumStateResolver` becomes necessary once members can be added or removed.

## What the tests found

All of these are fixed here, and all apply to the production version.

| Problem | Effect | Fix |
|---|---|---|
| Leftover pid file named a process number now used by etcd | Stopping Postgres killed etcd | Check that the process really is our Postgres |
| Leftover socket lock file, same cause | Server could not rejoin | Private socket directory, cleared before start |
| Negative HTTP timeout means "forever" in Go | Primary overshot its deadline by 10 s; the fencer stopped it on time | Never pass a timeout below 1 ms |
| Election waited for a dead server's vote | 5 s slower | Continue once there are enough votes |
| Two candidates checking each other both looked busy | Slower elections | Status checks no longer wait for a lock |
| Lease expired during an etcd outage | Healthy primary stepped down when etcd returned | It may resume if all members agree and nobody else holds the key |
| TCP backs off during a network cut | Link stayed dead after healing; once, no failover within 30 s | `tcp_retries2 = 3`, so dead connections are replaced quickly |

## Limits of this result

**Not tested:**

- Real power loss. Killing a container keeps the operating system's disk cache, so this does not prove that data reached the disk.
- Full or failing disks, clock changes, slow or lossy networks, and real separate machines. All servers shared one Mac.
- Large databases and heavy load. Tables were small, at a few hundred writes per second.
- Rebuilding a server from scratch after a fault. `pg_rewind` always succeeded, so the fallback never ran.
- Stale reads. A cut-off primary can answer reads with old data until it stops, up to about 8.5 s.

**Missing for production:**

- Adding, removing and replacing members, and 2-server setups
- Planned switchover without waiting for the lease to expire
- Restarting the agent without restarting Postgres
- Passwords and encryption between servers; this prototype trusts its network
- Backups and Postgres upgrades

**Worth improving:** failover is slowest when the failed server was also etcd's leader, because the new etcd leader restarts the lease countdown. Since votes, not the lease, protect confirmed writes, replicas could safely replace an unreachable primary sooner.
