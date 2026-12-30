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

### Open the web interface

It needs no domain. Run this on your own computer, once you are signed in there as described under [Work with others](#work-with-others):

```bash
homegrown ui
```

Once the garden has a gateway, `sudo homegrown domain garden.example.com` makes it reachable there as well.

### Keep data and passwords

`secret set` asks for the value, or reads it from another program:

```bash
sudo homegrown secret set db-password
```

```bash
sudo homegrown deploy db --image postgres:18 --port 5432 --volume data=/var/lib/postgresql --secret POSTGRES_PASSWORD=db-password
```

> [!CAUTION]
> A volume is on one server and has no backup yet. If that server is lost, so is the data.

A task runs and ends by itself. The times are in UTC:

```bash
sudo homegrown deploy report --image ghcr.io/acme/report:1 --schedule "30 2 * * *"
```

For private images, sign in once per project with `homegrown registry login ghcr.io --user NAME`.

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

## When servers are lost

A garden with three or more servers continues by itself when one fails. If most servers of the control plane are gone for good, run this on one that is left:

```bash
sudo homegrown recover
```

It continues with the data of that server. Others that come back later join again by themselves.

## More

- [Architecture and roadmap](docs/PLAN.md)
- [Failover prototype](prototypes/failover/README.md): Postgres failover without losing confirmed writes, tested under fault injection
- [Storage prototype](prototypes/storage/README.md): moving a bucket to more servers while clients keep using it
- [Network prototype](prototypes/network/README.md): connecting servers behind home routers, directly or through a relay, tested in a simulation
- [Contributing](CONTRIBUTING.md)
- [Reporting a vulnerability](SECURITY.md)

## License

[Apache 2.0](LICENSE)
