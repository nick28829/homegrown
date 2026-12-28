# Homegrown

Homegrown turns servers you already have (cloud VMs, rack servers, Raspberry Pis) into one private cloud that runs containers, databases, object storage and functions.

> [!WARNING]
> Homegrown is at an early stage. Servers can form a garden and run containers, but apps cannot be reached from the internet yet. Only use it on servers without other workloads.

## What works

- Servers in different places join one private network, also behind home routers.
- With three or more servers, the garden keeps working when any one of them fails.
- Security updates install by themselves, and servers restart one at a time.
- Containers spread across servers, move when a server fails or restarts, and find each other by name within a project. An update that does not work is undone.

## Try it

There is no package repository yet. Build the packages with `make snapshot` and install the `.deb` from `dist/` on Debian 13 or Ubuntu 24.04. Servers with a public address need TCP 7443, UDP 51820 and UDP 52001 to 52250 open.

On the first server:

```bash
sudo homegrown init --site datacenter
```

```bash
sudo homegrown token
```

The second command prints the command to run on the next server. `sudo homegrown status` shows all servers and what the garden can survive.

Run an app on the garden, from a server that is part of its control plane:

```bash
sudo homegrown deploy web --image nginx:alpine --port 80 --health / --replicas 2
```

`sudo homegrown apps` shows the containers. Others in the same project reach the app at `http://web`.

## More

- [Architecture and roadmap](docs/PLAN.md)
- [Failover prototype](prototypes/failover/README.md): Postgres failover without losing confirmed writes, tested under fault injection
- [Storage prototype](prototypes/storage/README.md): moving a bucket to more servers while clients keep using it
- [Network prototype](prototypes/network/README.md): connecting servers behind home routers, directly or through a relay, tested in a simulation
- [Contributing](CONTRIBUTING.md)
- [Reporting a vulnerability](SECURITY.md)

## License

[Apache 2.0](LICENSE)
