# M0 prototype: connecting servers anywhere

**Question:** can a cloud VM, a home server behind a router and a Raspberry Pi form one private network, directly or through a relay?

**Answer:** yes, both in a simulation with real kernel WireGuard and Linux routers, and between two cloud VMs and a machine behind a real home router. A Raspberry Pi and mobile networks are still untested. This is throwaway code that shows the design works, and the limits below matter.

## Results

Final run on 2026-12-26: 21 scenarios, each five times. All 105 passed.

| Situation | Connection between home and Pi |
|---|---|
| Same home | direct, local network |
| Two homes with ordinary routers, both using 192.168.1.x | direct |
| Home behind a second NAT at the provider | direct |
| Two servers behind one router, a third elsewhere | direct |
| One router changes ports for every destination ("symmetric") | relay |
| Both routers symmetric, but with IPv6 | direct, IPv6 |
| One home only has IPv6, the other only IPv4 | relay |
| Routers that accept unknown packets themselves | direct or relay, varies |
| UDP blocked | none, shown as such; other servers are not affected |

All servers reach each other about 2 s after they start.

| Fault | Traffic stops for |
|---|---|
| Direct path blocked, in one or both directions | about 3 s, then relay |
| Direct path works again | no pause |
| Home gets a new IP address | about 3 s |
| Relay fails, a second one exists | about 3.5 s |
| Agent on the relay restarts | under 1 s |
| Server restarts | about 3 s after it is back |
| Agents stop for 10 to 15 s | no pause |
| The only VM fails, servers at home are connected directly | no pause |
| Both servers at home restart while the VM is away | connected again after 2 s |
| 10% packet loss in each direction | path does not change |

TCP connections survive all of these except a restart of the server itself.

The relay cannot read the traffic, and someone who repeats recorded packets or sends forged ones gets nothing. Both are tested.

A direct connection reached 2.3 Gbit/s and one through the relay 1.6 Gbit/s, with everything on one Mac. Only the ratio says something.

The tester is itself tested: `make selftest` switches off one mechanism at a time and requires the tester to notice.

### On real machines

Two small cloud VMs in different datacenters (Ubuntu 24.04 and Debian 13) and a container on a Mac behind a home router, on 2026-12-26:

| | |
|---|---|
| All three connected directly | about 1 s after an agent started |
| Direct path between Mac and VM blocked | 2.4 s pause, then relay through the other VM |
| Agent on the relay restarted | 1.3 s pause |
| Direct path allowed again | no pause |
| Speed between the VMs | 500 Mbit/s |
| Speed from the Mac, direct and through the relay | 50 and 30 Mbit/s |

The home connection itself limits the last two. The router and Docker showed a different port to each VM, and direct connections still worked, because the VMs are public.

## Run it

Needs Go and Docker. The container is privileged, because it creates network namespaces, but has no network access.

```bash
make torture
```

```bash
make selftest
```

`make torture` takes about 1.5 minutes, `make selftest` about 40 seconds. Logs go to `results/`. `make speed` compares direct and relayed connections.

## How it works

1. **The kernel's WireGuard carries all traffic.** The agent only tells it at which address to reach a peer. If the agent stops, connections stay up.
2. **Probes use WireGuard's own port.** The agent sends and receives them through a raw socket. Routers cannot tell them from WireGuard traffic, so a path that works for a probe works for WireGuard. Trying a path never disturbs traffic.
3. **Servers find each other through answers.** Each answer to a probe says from which address the probe came and where the sender can be reached. Both sides then probe all addresses of the other, which opens both routers.
4. **The relay passes on encrypted packets.** It has one UDP port per server: what arrives on B's port goes to B. WireGuard sees it as just another address, so changing between direct and relay is a single change of address, and neither side has to wait for the other.
5. **Every public server is a relay.** Servers stay registered with all of them, so there is always a replacement ready.
6. **Known addresses are stored on disk.** Servers find each other again without the relay or the control plane.
7. **Probes are encrypted** with a key that both servers derive from their WireGuard keys. The relay only accepts a new address after a fresh challenge.

## What the tests found

| Problem | Effect | Fix |
|---|---|---|
| Both servers find a new path at the same moment and start a handshake. Each rejects the other's. | First connection took 5 to 10 s | The server with the lower number starts, the other waits 1.5 s |
| The relay stored one address per server, so IPv4 and IPv6 overwrote each other | Slow or failed connections through the relay | One address of each kind |
| WireGuard's default packet size does not fit through DSL and IPv6 connections | Large packets vanished, transfers hung | Packet size 1280 |

I expected that two servers behind one router would need different ports. With Linux routers they do not, so all servers use 51820.

## Limits of this result

**Not tested:**

- **Two real homes.** Many home routers are based on Linux, but not all of them, and mobile networks behave differently. In the worst case a connection uses the relay.
- **A wrong clock on the Raspberry Pi.** It has no battery-backed clock. WireGuard rejects handshakes from a server whose clock has gone backwards, until the time is synchronised.
- **More than 4 servers.**
- **UDP limits on relays**, for example of cloud providers, and how much traffic a small VM can relay.

**Known limits:**

- With only one public server, servers that need a relay lose their connection when it fails.
- A pause of 3 s is longer than etcd's default election timeout of 1 s, so a path change can cause an election.
- Idle traffic is about 1 KB/s for a server with 2 peers, roughly 90 MB per day. It grows with the number of servers and relays, and should be reduced for mobile connections.
- A public server with several IPv4 addresses may answer from the wrong one.

**For production:**

- The relay ports must be open: here 52000 plus the number of the server, next to 51820 for WireGuard.
- Joining, removing a server and changing keys are not part of this prototype. Neither is checking the private range for conflicts with the local network.
- The relay should be a separate process, so that agent updates do not interrupt it.
