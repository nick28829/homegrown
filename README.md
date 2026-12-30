# Homegrown

Homegrown turns servers you already have (cloud VMs, rack servers, Raspberry Pis) into one private cloud that runs containers, databases, object storage and functions.

> [!WARNING]
> Homegrown is at an early stage. There is no release yet, volumes have no backup, and managed databases and object storage do not exist yet. Only use it on servers without other workloads, and keep copies of your data elsewhere.

## What works

- Servers in different places join one private network, also behind home routers.
- With three or more servers, the garden keeps working when any one of them fails.
- Security updates install by themselves, and servers restart one at a time.
- Containers spread across servers, move when a server fails or restarts, and find each other by name within a project. An update that does not work is undone.
- Apps get HTTPS under their own domain, through one or more servers that you choose as gateways.
- Apps can keep data in volumes, get passwords from encrypted secrets, use private images, and run as scheduled tasks.
- A web interface, a command line and an [OpenTofu provider](https://github.com/nick28829/terraform-provider-homegrown) do the same things.
- People sign in from any computer, with a second factor if they like, and have a role in each project. CI uses tokens that expire. An audit log shows who changed what.

## Try it

There is no package repository yet, so you build the packages yourself. [Install](docs/install.md) explains how, and which ports to open. Then, on the first server:

```bash
sudo homegrown init --site datacenter
```

```bash
sudo homegrown deploy web --image nginx:alpine --port 80 --health / --replicas 2
```

[Your first garden](docs/first-garden.md) goes on from here: more servers, the web interface, and working from your own computer.

## Documentation

- [Deploy apps](docs/apps.md), with [domains and HTTPS](docs/domains.md), [secrets](docs/secrets.md), [volumes](docs/volumes.md) and [scheduled tasks](docs/tasks.md)
- [Work as a team](docs/people.md), [deploy from CI](docs/ci.md) or [use OpenTofu](docs/opentofu.md)
- [Run the servers](docs/servers.md), and what to do [when some fail](docs/failures.md)
- [All pages](docs/README.md)

## More

- [Architecture and roadmap](docs/PLAN.md)
- [Failover prototype](prototypes/failover/README.md): Postgres failover without losing confirmed writes, tested under fault injection
- [Storage prototype](prototypes/storage/README.md): moving a bucket to more servers while clients keep using it
- [Network prototype](prototypes/network/README.md): connecting servers behind home routers, directly or through a relay, tested in a simulation
- [Contributing](CONTRIBUTING.md)
- [Reporting a vulnerability](SECURITY.md)

## License

[Apache 2.0](LICENSE)
