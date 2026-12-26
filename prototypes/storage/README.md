# M0 prototype: moving a live bucket

**Question:** can a gateway move a bucket from one RustFS server to a 3-server pool while clients keep using it?

**Answer:** yes. In the final run no confirmed write was lost and no outdated data was returned, also when servers, gateways or etcd failed during the move. This is throwaway code that shows the design works, and the limits below matter.

## Results

Final run on 2026-12-26: 15 scenarios, each twice. An ordinary S3 client used the bucket through two gateways during each move.

| | |
|---|---|
| Moves completed | 30 of 30 |
| Client operations | 145,385 |
| Wrong answers (lost, outdated or resurrected data) | 0 |
| Failed operations | 1, while both gateways were down |
| Downloads that broke off | 15, see [RustFS 1.1.0](#rustfs-110) and the limits |
| Pause for writes at the switch | median 0.03 s, longest 0.2 s |
| Slowest operation, no fault | 4.5 s with three clusters sharing the machine, 1.0 s with one |
| Slowest operation, with faults | 14.5 s |

Earlier runs did return wrong answers. See "What the tests found".

The objects keep their ETag, modification time, metadata and tags, so sync tools do not see a change.

The tester is itself tested. `make selftest` switches off one safety mechanism at a time and requires the tester to notice.

## Run it

Needs Go and Docker.

```bash
make torture
```

```bash
make selftest
```

`make torture` runs 15 scenarios on 3 parallel clusters in about 5 minutes, `make selftest` takes about 2. Logs go to `results/`. A failed cluster is left running for inspection; `make down` removes it.

## How it works

Clients talk to any gateway. etcd stores which phase each bucket is in, and every gateway must confirm a phase before the next one starts.

| Phase | Writes | Reads |
|---|---|---|
| `announce` | old server | old server |
| `freeze` | wait, median 0.03 s | new pool, then old server |
| `move` | new pool | new pool, then old server |
| `settle` | new pool | new pool |
| `sweep` | new pool | new pool |

1. **No locks.** The copier writes with `If-None-Match: *`, so it can never replace something newer. Every step is one atomic write, so a crash leaves nothing half done.
2. **Deletes leave a tombstone** on the new pool. Otherwise the copier would bring deleted objects back. They are removed in `sweep`.
3. **Slow uploads survive the switch.** The gateway holds back the last byte until it knows the current phase. An upload that started on the old server is finished there, then copied before the client gets its answer.
4. **An unreachable gateway delays the move.** It is never skipped, because it might still write to the old server. Nothing changes for clients meanwhile.
5. **etcd can fail.** Gateways keep serving with the phase they know. Only starting a gateway and changing phases need etcd.
6. **The old server keeps its data.** Deleting it is a separate decision.

## What the tests found

| Problem | Effect | Fix |
|---|---|---|
| A gateway that heard late about `move` still read only the old server | Outdated reads | Read both during `freeze` as well |
| RustFS answers 503 when a key is deleted twice while a pool server is down | A client retried for 105 s | The gateway checks whether the key is gone and reports success |
| A create-if-absent met a tombstone just as it was cleaned up, or was larger than 16 MB | The client was told the object exists | Check again before refusing |
| Leftover objects in the destination bucket would hide newer ones | Found in review | The move refuses a bucket that is not empty |

### RustFS 1.1.0

`go run ./probe` checks the behaviour the design relies on, and `go run ./probe/faults` shows the problems. Neither uses the gateway.

- **Conditional writes are atomic** across servers, also with one server down.
- **Downloads of multipart objects can break** when the object is replaced or deleted meanwhile. This also happens on a single server. AWS S3 finishes such downloads.
- **Repeated deletes fail** while a pool server is down, as described above.
- **A pool starts with 2 of 3 servers** in about 25 s, but only if the missing server's name still resolves. Homegrown should configure addresses that do not depend on DNS.

## Limits of this result

**Not tested:** large buckets (these had about 650 objects), full disks, power loss, real networks and separate machines. Everything shared one Mac. The time a move takes here says nothing about real hardware.

**Clients can still notice:**

- a download that is running through a gateway when that gateway is killed
- a conditional upload over 16 MB, or a conditional multipart upload, that crosses the switch; it gets a 503 and must be repeated
- an old server that is down during the move, for objects not copied yet

**Not supported by this gateway:** checking client signatures and permissions, versioning, object lock, checksums other than MD5, listing buckets, ListObjects version 1, UploadPartCopy, and copying between buckets.

**For production:**

- The gateway must drop `X-Minio-*` and `X-Rustfs-*` headers from clients, as this one does. They allow forging modification times.
- The tombstone content must be secret for each garden, so that no client can create one.
- An upload that a client never finishes blocks the end of a move. It needs a time limit.
- Moves need progress reporting, a speed limit that adapts to load, and a way to cancel.
