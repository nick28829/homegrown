# Homegrown: architecture and roadmap

Status: M1 and M2 are built except for the open points in section 11, 2026-12-30

Homegrown turns servers you already have (cloud VMs, rack servers, Raspberry Pis) into one private cloud. You install one package per server, and the servers form a **garden**. You then create containers, databases, buckets and functions through a UI, a CLI or OpenTofu, without choosing or maintaining the machines behind them.

## 1. Decisions

### Settled

| Topic | Decision |
|---|---|
| First audience | Small teams running production on about 3-20 servers |
| Topology | Servers anywhere, each assigned to a **site** |
| Foundation | Own lightweight control plane, no Kubernetes or Nomad |
| v1 services | Containers/tasks, object storage, managed Postgres, functions |
| Replication | Each engine replicates its own data, under one shared policy framework |
| Cluster state | Automatically managed voting group (1, 3 or 5 servers) |
| Network | WireGuard, built in |
| Language | Go |
| Isolation | Hardened containers, gVisor optional per workload |
| License | Apache 2.0 |
| Functions | Code bundle (Node.js, Python) or container image |
| Postgres failover | Own Go package, closely modelled on Patroni |
| Object storage engine | RustFS |
| Permissions | Projects with roles |
| Name for the group of servers | Garden |
| Project name and domain | Homegrown, homegrown.tech |

### Defaults

These are smaller or follow from the decisions above, and are still open to change.

| Topic | Default | Why |
|---|---|---|
| State store | etcd, embedded in our binary | Provides the leases, compare-and-swap and watches that Patroni's design relies on |
| Container runtime | containerd | Usable directly from Go, no Docker daemon needed |
| HTTPS routing | CertMagic, the certificate library of Caddy, with a small proxy of our own | Automatic certificates that all gateways share. All of Caddy would add much that we do not use |
| Postgres backups | pgBackRest | Reported abandoned in April 2026, but active again: the repository had commits this week |
| Supported systems | Debian 13, Ubuntu 24.04 and 26.04, on amd64 and arm64 | Small enough to test properly |
| UI | React and TypeScript, served by our binary | Nothing extra to deploy |
| Container images | Pulled from external registries in v1 | A built-in registry can follow once object storage is stable |

## 2. Positioning

[Uncloud](https://github.com/psviderski/uncloud) is the closest existing project. It already offers a WireGuard mesh, multi-server containers and automatic HTTPS, and deliberately has no control plane. Coolify and Dokploy cover self-hosted app deployment.

Containers on a mesh are therefore not enough to stand out. Homegrown's distinct value is:

1. Data services that survive losing a server.
2. OpenTofu as a first-class way to manage everything.
3. Projects and permissions for teams.
4. Servers that keep themselves updated.

## 3. System overview

```text
 Users        UI          CLI         OpenTofu provider
                \          |          /
                 +---- one public API ----+
 Cloud level     projects, containers, buckets, databases, functions
 -----------------------------------------------------------------
 Admin level     servers, sites, gateways, DNS, users, updates
                           |
 Control plane   API, scheduler, controllers, etcd   (1, 3 or 5 servers)
                           |
 Every server    agent: WireGuard, containerd, proxy, OS updates
```

There is one binary, `homegrown`. Every server runs the agent, and some also run the control plane, chosen automatically.

**Desired state.** The API stores what should exist. Controllers compare that with reality and correct differences. The UI, CLI and OpenTofu provider are equal clients of the same API.

**Running workloads do not depend on the control plane.** Agents cache their assignments and network peers on disk, so apps keep running, and a server can reboot, while the control plane is unavailable. Databases have stricter rules, covered in section 6.

### Main concepts

| Concept | Meaning |
|---|---|
| Garden | All servers joined together |
| Site | Servers that share a fast network and may fail together, such as one datacenter or home |
| Node | One server |
| Gateway | A node that accepts traffic from the internet |
| Project | A container for resources, and the unit of permissions |
| Resource | A container app, bucket, database or function |

## 4. Servers and network

### Installation

```bash
curl -fsSL https://get.homegrown.tech | sudo sh
```

The script adds our signed apt repository and installs the package. Then:

- `homegrown init` creates a garden and prints the admin URL.
- `homegrown join <token>` joins one. Tokens are single-use and short-lived, and include the garden's certificate fingerprint so a new server cannot be tricked into joining an impostor.

Homegrown takes over the server, so installation first checks for a supported OS, existing workloads, port conflicts and enough resources. It refuses to continue on a server already in use unless overridden.

### Private network

- Kernel WireGuard, with a private address range per garden and a subnet per node. The range is checked for conflicts with the local network when a server joins.
- **Servers behind routers:** publicly reachable nodes observe the address a hidden node connects from and share it with the others, which then try to connect directly.
- **Fallback:** if a direct link fails, traffic is relayed through a public node in the garden. The node passes on encrypted packets and cannot read them. Every public node is a relay, so a second one keeps relayed connections alive when the first fails.
- **Ports:** public nodes need UDP 51820 for WireGuard and one more UDP port per server for the relay (52000 plus its number). Servers join through TCP 7443.
- **Path changes** pause traffic for about 3 s. Timeouts of etcd and database failover must allow for that. The [M0 prototype](../prototypes/network/README.md) tests this and lists what is still open.
- **v1 limit:** networks that block UDP entirely are not supported.

### Public access

You pick one or more gateways and point a DNS record at them, for example `*.cloud.example.com`. Homegrown checks the record and obtains certificates from Let's Encrypt. A garden without any public server needs port forwarding or one small VM as gateway.

- **Certificates** are stored in the control plane, and only gateways can read them. Each gateway keeps a copy, so sites stay online without the control plane.
- **Several gateways** need a DNS record for each of them. Browsers then use another one when a gateway fails, but some other programs do not.
- **Domains** belong to one app at a time. The garden itself can have one too, where people sign in and use the UI.
- **v1 limit:** only HTTP and HTTPS, and no wildcard certificates, which would need access to the DNS provider.

### Updates

- **OS:** security updates install automatically through apt.
- **Reboots:** coordinated by homegrown, one server at a time, inside a maintenance window. Workloads move first, and databases switch to another server beforehand.
- **Homegrown itself:** rolling updates from our apt repository. Neighbouring versions must work together, and database processes are not restarted by an agent update.

### Voting group

Homegrown selects voters by reliability and spreads them across sites. New voters first join as non-voting learners, and the group only grows when it can reach 3 or 5. A voter that is away for 10 minutes is replaced if another server is free.

| Garden | What it survives |
|---|---|
| 1-2 servers | No automatic failover. Restore from backup or promote manually. |
| 3+ servers, 1 site | Loss of one server |
| 2 sites | Loss of a server, but not of the site holding most voters |
| 3+ sites | Loss of a whole site. The third site can be one tiny server that only votes. |

The admin UI should show this in plain language, for example: "Your garden survives losing any one server."

## 5. Data replication framework

This is the core of the project. Every stateful service implements the same Go interface, so placement, health, backups and UI behave consistently.

A **service driver** must define how to:

1. create, resize and delete an instance
2. add, remove and rebuild a copy
3. report how current each copy is
4. hand over to another copy, planned or after a failure
5. back up, restore and verify a restore
6. upgrade the engine

Users choose a durability level rather than engine settings:

| Level | Copies | Meaning |
|---|---|---|
| `single` | 1 + backups | Server loss means restoring from backup |
| `replicated` | 2 or more | Copies on different servers; recent writes may be lost on failure |
| `ha` | Engine-specific, needs 3+ servers | Automatic failover with no loss of confirmed writes when one server fails |

Rules that apply to every service:

- Copies never share a server. Synchronous copies stay in one site by default; copies in other sites are asynchronous.
- If the garden cannot provide the requested level, creation fails with a clear reason. It never silently provides less.
- If a level is lost later, the resource is shown as degraded and rebuilt when capacity allows.
- Backups are tested by automatically restoring them on a schedule.
- Backups should also go to storage outside the garden. The UI keeps warning until this is configured.

**Container volumes** stay on one server and are backed up, not live-replicated. Losing the server loses changes since the last backup, and the UI must say so when a volume is created.

## 6. Managed Postgres

### Failover package: `pkg/pgha`

A Go package modelled on Patroni (reviewed at version 5.0.0, commit `07cf046`), usable without the rest of homegrown. Patroni is MIT-licensed. Translated code must keep its copyright notice, which we record in `NOTICE`.

**What to carry over:**

| Patroni source | What it does |
|---|---|
| `ha.py`: `_run_cycle`, `process_healthy_cluster`, `process_unhealthy_cluster` | Main decision loop |
| `ha.py`: `_is_healthiest_node` | Checks lag, history, votes and site before a replica may take over |
| `ha.py`: `demote` | Distinct shutdown modes for planned, emergency and lost-lock cases |
| `quorum.py`: `QuorumStateResolver` | Changes synchronous replicas in a safe order |
| `ha.py`: `check_failsafe_topology` | Keeps the primary running through an etcd outage |
| `rewind.py` | Repairs a former primary so it can rejoin |
| `slots.py` | Keeps the change log needed by replicas without filling the disk |

**What to leave out:** Citus, Kubernetes, Consul, ZooKeeper, standby clusters and custom callback scripts.

**Safety rules, each backed by tests:**

1. Postgres accepts writes only while its supervisor holds the leader lease.
2. A primary that cannot renew the lease stops before the lease expires.
3. Any set of replicas able to confirm a write overlaps any set able to elect a new primary.
4. A replica needs enough votes to be promoted. A vote only counts if the voter is not more current than the candidate. A voter stops receiving from the old primary *before* it answers, so a stale primary can no longer confirm writes, even if its server froze and wakes up later. Patroni relies on timing here; we do not.
5. A former primary rejoins only after its history is checked, then repaired or rebuilt.
6. Timeline numbers are handed out centrally. Otherwise two isolated servers can pick the same number, and `pg_rewind` cannot see that their data differs.

**Where we must differ from Patroni:** fencing. Patroni can use a watchdog that resets the entire machine if Patroni hangs. Our servers run many workloads, so one stuck database must not reboot all of them. Instead, a small separate process kills only that database's process group when its deadline passes. The machine-level watchdog remains as a last resort if that process itself hangs.

**When etcd has no majority:** by default, Patroni makes the primary read-only. We enable the equivalent of its failsafe mode, so the primary stays writable only if it can reach *all* its replicas. A primary cut off from any replica becomes read-only. This is deliberate, because it prevents two primaries.

The [M0 prototype](../prototypes/failover/README.md) tests these rules under fault injection and lists what still has to change for production.

### Rest of the service

- **Connections:** one stable address per database. The proxy on each node sends connections to the current primary, with an optional read-only address for replicas.
- **Backups:** continuous archiving to object storage with point-in-time restore. Restores create a new database rather than overwriting the old one.
- **Upgrades:** minor versions roll out automatically. Major versions are started by the user, with a tested copy first.

### Quality gate

Failover bugs lose customer data, so Postgres stays labelled "preview" until all of these pass:

- Patroni's quorum unit tests and relevant behaviour tests, ported to Go
- A simulator that explores random failures, delays and restarts repeatably
- Fault tests on real servers: network splits, frozen processes, full disks, clock jumps and power loss, with a check that no confirmed write disappeared
- The same scenarios run against Patroni, with every difference explained

## 7. Object storage

RustFS provides storage. Homegrown puts its own **S3 gateway** in front, and RustFS is reachable only on the private network.

**Why a gateway:**

- **Security.** RustFS has published at least 30 security advisories since June 2026, many of them authorization bypasses. The gateway checks project permissions itself, so RustFS's access rules are not our only boundary. The RustFS console and its FTP, WebDAV and Swift interfaces stay off.
- **Growth.** The gateway can move buckets between RustFS deployments while clients keep the same address.
- **Replaceability.** RustFS only reached 1.0 in September 2026 according to a third-party report. A gateway lets us change engines later.

The cost is one extra network hop and an S3 signature implementation that we must test thoroughly.

**Layout.** RustFS has firm constraints: a single-drive deployment cannot expand in place, and a pool's drive count can never change. You grow by adding whole pools with the same set width.

| Servers in a site | Layout |
|---|---|
| 1 | One single-drive RustFS |
| 2 | Two independent ones, with asynchronous copying |
| 3+ | One pool of 3 servers that survives losing one; grows 3 servers at a time |

Moving from 1 or 2 servers to 3 means creating a new deployment and copying the data through S3, the route RustFS documents. Homegrown automates this behind the gateway, as tested in the [M0 prototype](../prototypes/storage/README.md). Every gateway must confirm each phase of a move, so a gateway that cannot be reached delays it. Usable capacity in a 3-server pool is about two thirds of raw capacity, limited by the smallest disk.

Between sites, buckets are copied asynchronously, never as one stretched pool.

## 8. Containers and functions

### Containers and tasks

- Long-running apps with replicas, health checks, rolling updates and automatic rollback; one-off and scheduled tasks.
- The scheduler considers CPU architecture, memory, CPU, site and spreading. It stays deliberately simple: no plugins or custom scheduling language.
- Each project gets its own network by default. Internal DNS names resolve within a project.
- A container whose server is silent for 45 s starts on another one. A server that is cut off keeps running its containers, so for a while there can be more of them than wanted.
- Default hardening: no privileged mode, reduced capabilities, a system call filter, AppArmor and user namespaces. Containers cannot reach the servers' own services or the cloud provider's metadata address. `sandbox = "gvisor"` adds stronger isolation.

Projects separate teams that broadly trust each other. v1 is **not** meant for running hostile code from strangers.

### Functions

- **Bundle:** a zip including its dependencies, stored in object storage and mounted into a runtime image we maintain. There is no build step on the server.
- **Image:** any container that answers HTTP.
- **Triggers in v1:** HTTP and schedules. Bucket events and queues come later.
- **Scaling:** down to zero when idle. The proxy holds the first request while an instance starts, and a minimum of warm instances can be set.

## 9. Users and permissions

| Role | Scope | Can do |
|---|---|---|
| Viewer | Project | See resources, metrics and logs, but not secrets |
| Developer | Project | Create and change resources |
| Admin | Project | Also manage members and delete the project |
| Operator | Garden | Manage servers, sites, gateways, users and updates |

- People sign in with a password and optional second factor. Company sign-in (OIDC) follows after v1.
- New people get an invitation that works once. It carries the garden's certificate fingerprint like a join token, so it also works before the garden has a domain.
- CI and OpenTofu use machine tokens that are limited to a project and expire. They can be viewers or developers.
- Every change is recorded in an audit log, in the same step as the change itself. The latest 10,000 entries are kept.
- Root on a server of the control plane may do everything. That is how the first operator is added.
- API for people: `/api/v1` on TCP 7443 of every server that is reachable, and on the garden's domain. Servers talk to each other under `/v1`, which needs a server's certificate and is not reachable through gateways.
- Secrets are encrypted in etcd. A server receives only the secrets of workloads assigned to it.

## 10. OpenTofu

The provider also works with Terraform. It lives in [its own repository](https://github.com/nick28829/terraform-provider-homegrown), as the public registries expect. It manages apps, secrets, registries, projects and gateways. The databases in this example follow with M4:

```hcl
resource "homegrown_postgres" "main" {
  project    = "shop"
  name       = "main"
  version    = "18"
  storage    = "50Gi"
  durability = "ha"
}

resource "homegrown_app" "web" {
  project  = "shop"
  name     = "web"
  image    = "ghcr.io/acme/shop:1.4.2"
  replicas = 2
  domains  = ["shop.example.com"]

  secrets = {
    DATABASE_URL = homegrown_postgres.main.connection_secret
  }
}
```

`connection_secret` is a reference, so the password itself does not end up in the OpenTofu state file. The UI should later mark resources that OpenTofu manages, and warn before a manual edit.

## 11. Roadmap

Each milestone ends with something usable.

**M0: Prove the risky parts.** Throwaway prototypes with a clear pass or fail:
- *Failover (passed on 2026-12-26):* a minimal `pgha` on 3 servers loses no confirmed write across repeated kills and network splits. [Results and limits](../prototypes/failover/README.md).
- *Storage (passed on 2026-12-26):* move a live bucket from one RustFS server to a 3-server pool through the gateway. [Results and limits](../prototypes/storage/README.md).
- *Network (passed on 2026-12-26, a real Raspberry Pi still to do):* connect a cloud VM, a home server behind a router and a Raspberry Pi, directly or through a relay. [Results and limits](../prototypes/network/README.md).

**M1: Garden.** Install, join, private network, voting group, OS updates and CLI.
*Done when* a 3-server garden survives losing any server and reboots itself safely for updates.
*Reached on 2026-12-26* with two cloud VMs and a server at home, and in the [fault tests](../test/faults/scenarios.go). Still missing:
- a signed apt repository and the install script
- a check on a real Raspberry Pi
- encrypting the garden's own keys in etcd. Secrets of apps are encrypted there, the keys of certificates are not.

**M2: Containers.** Scheduler, HTTPS, projects and roles, UI and OpenTofu provider. **First public alpha.**
*Done when* someone outside the project deploys an app from the docs alone.
*Containers work since 2026-12-28:* scheduling, updates with automatic undo, private networks and names per project, and moving before a server restarts.
*HTTPS, projects and roles work since 2026-12-28:* gateways with shared certificates, users, machine tokens, an audit log, and commands from any computer. Certificates were only tested with Let's Encrypt's test server so far. Still to do:
- a real certificate from Let's Encrypt
- private registries on real servers, which only have unit tests so far
- gVisor. Debian and Ubuntu package it, but in versions from 2024 and 2023, which is too old for a security boundary. The alternative is Google's package source on every server.
- marking resources in the UI that OpenTofu manages

*Since 2026-12-30:* documentation and a website, the UI, the OpenTofu provider, second factors, volumes, secrets, private registries, scheduled tasks, disk limits, and restarts of the agent without lost connections.

**M3: Object storage.** Gateway, RustFS driver and the replication framework.
*Done when* one server can be lost with no failed reads, and growth from 1 to 3 servers is automatic.

**M4: Managed Postgres (preview).** `pgha`, backups, restore and connection routing. Needs M3 for backups; `pgha` itself can be developed from M0 onwards.
*Done when* failover works end to end and a restore test runs on schedule.

**M5: Functions.** Bundles, images, scale to zero and schedules.
*Done when* an idle function uses no memory and starts on request.

**M6: v1.0.** Postgres quality gate, upgrade tests, external security review and disaster recovery docs.
*Done when* a whole garden can be rebuilt from off-site backups.

**Later:** VMs, OIDC sign-in, queues and events, a built-in registry, live-replicated volumes, a data warehouse.

## 12. Repository layout

```text
cmd/homegrown/       the single binary: agent, control plane, CLI
internal/agent/      runtime, network, OS updates
internal/control/    API server, scheduler, controllers
internal/services/   container, bucket, postgres and function drivers
pkg/pgha/            Postgres failover, usable on its own
ui/                  web interface
packaging/           apt packages and install script
test/faults/         multi-server failure tests
prototypes/          throwaway experiments, not part of any release
scripts/             development and CI helpers
docs/                documentation and this plan
website/             turns docs/ into homegrown.tech
```

## 13. Main risks

| Risk | Response |
|---|---|
| **Scope.** Own scheduler, network and failover plus four services is a lot for a new project | Ship the alpha after M2. Add no services before v1.0. |
| **Own failover code loses data** | The quality gate in section 6. `pgha` sits behind an interface, so Patroni can replace it if the gate is not met. |
| **RustFS is young** | Gateway, off-site backups, pinned versions and our own failure tests before each engine upgrade |
| **Circular recovery.** Postgres backups live in object storage in the same garden | Off-site copy, plus recovery that works with only the backup and its key |
| **Slow links between sites destabilise voting** | Tune etcd timeouts from measured latency, and prefer nearby voters |
| **Raspberry Pi SD cards wear out under etcd** | Do not choose servers with SD card storage as voters when alternatives exist |

## 14. Still open

- Project governance, and whether contributors sign a CLA or a simple sign-off (DCO). I suggest DCO.
- How the project is funded long term.
