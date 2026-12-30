# Install

Homegrown goes on every server of your garden. You can also use it on your own computer, to work with a garden from there.

> [!WARNING]
> Homegrown takes over the servers it is installed on. Only use servers without other workloads.

## What a server needs

| Part | What you need |
|---|---|
| System | Debian 13, Ubuntu 24.04 or Ubuntu 26.04 |
| Processor | amd64 or arm64, for example a Raspberry Pi 4 or 5 |
| Memory | At least 1 GB. Homegrown keeps 512 MB of it for the system, the rest is for apps |
| Disk | More than 2 GB free. A server with less gets no containers |

One server is enough to start. With **three or more**, the garden keeps working when any one of them fails.

## Open ports

At least one server needs a public address, so that the others can find it. Servers behind a router need no open ports.

| Port | Where | For |
|---|---|---|
| TCP 7443 | Servers with a public address | Joining, and the command line from other computers |
| UDP 51820 | Servers with a public address | Private network |
| UDP 52001 to 52250 | Servers with a public address | Connections for servers that cannot reach each other directly |
| TCP 80 and 443 | [Gateways](domains.md) | Websites |

If all servers are in the same local network, none of them needs a public address.

Many cloud providers have a firewall outside the server. Open the ports there as well.

## Install on a server

There is no release and no package repository yet, so build the packages yourself. You need Git, Make and Docker, on any computer:

```bash
git clone https://github.com/nick28829/homegrown.git
```

```bash
cd homegrown && make snapshot
```

This creates `dist/homegrown_VERSION_linux_amd64.deb`, and one for `arm64`. Copy the right one to each server and install it there:

```bash
sudo apt install ./homegrown_*_linux_amd64.deb
```

This also installs containerd and turns on automatic security updates. Nothing else happens until you [create or join a garden](first-garden.md).

## Install on your own computer

To use a garden from Linux or macOS, unpack the archive for your computer from `dist/`, and put the program `homegrown` in a directory of your `PATH`:

```bash
sudo install homegrown /usr/local/bin/
```

Check that it works:

```bash
homegrown version
```

Next: [Your first garden](first-garden.md)
