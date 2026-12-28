# Homegrown

Homegrown turns servers you already have (cloud VMs, rack servers, Raspberry Pis) into one private cloud that runs containers, databases, object storage and functions.

> [!WARNING]
> Homegrown is at an early stage. Servers can form a garden, run containers and serve them over HTTPS, but there is no storage for them, no web interface and no release yet. Only use it on servers without other workloads.

## What works

- Servers in different places join one private network, also behind home routers.
- With three or more servers, the garden keeps working when any one of them fails.
- Security updates install by themselves, and servers restart one at a time.
- Containers spread across servers, move when a server fails or restarts, and find each other by name within a project. An update that does not work is undone.
- Apps get HTTPS under their own domain, through one or more servers that you choose as gateways.
- People sign in from any computer and have a role in each project. CI uses tokens that expire. An audit log shows who changed what.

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

### Serve it on the internet

Choose a server with a public address as gateway, open TCP 80 and 443 there, and point a DNS record at it. Certificates come from Let's Encrypt.

```bash
sudo homegrown gateway add SERVER
```

```bash
sudo homegrown deploy web --image nginx:alpine --port 80 --health / --replicas 2 --domain shop.example.com
```

`deploy` always describes the whole app, so repeat the options that should stay. `sudo homegrown apps` says when the domain works, or what is missing.

### Work with others

Add an operator, who may do everything, or leave the option out for someone who only works in projects:

```bash
sudo homegrown user add anna --operator
```

This prints an invitation. Anna runs it on any computer with the `homegrown` program (Linux or macOS), chooses a password, and can use the same commands from there, without `sudo`.

```bash
homegrown project add shop
```

```bash
homegrown project grant shop ben developer
```

| Role | Can do |
|---|---|
| `viewer` | See apps and logs, but not the values of variables |
| `developer` | Also deploy and delete apps |
| `admin` | Also manage members and tokens, and delete the project |

For CI, `homegrown machine add NAME --project shop` prints a token. With it in the variable `HOMEGROWN_TOKEN`, all commands act on the garden in that role. `homegrown audit` shows who changed what.

## More

- [Architecture and roadmap](docs/PLAN.md)
- [Failover prototype](prototypes/failover/README.md): Postgres failover without losing confirmed writes, tested under fault injection
- [Storage prototype](prototypes/storage/README.md): moving a bucket to more servers while clients keep using it
- [Network prototype](prototypes/network/README.md): connecting servers behind home routers, directly or through a relay, tested in a simulation
- [Contributing](CONTRIBUTING.md)
- [Reporting a vulnerability](SECURITY.md)

## License

[Apache 2.0](LICENSE)
