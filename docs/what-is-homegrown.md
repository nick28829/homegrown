# What Homegrown is

Homegrown turns servers you already have into one private cloud. The servers can be cloud VMs, rack servers or Raspberry Pis, in different places and also behind home routers.

You install one program on each server. The servers join a private network and decide together what runs where. You say *run two copies of this container*, and never choose a machine for it.

## What you get today

- **Containers** that spread across servers and move when a server fails. An update that does not work is undone.
- **HTTPS** under your own domains, with certificates that renew themselves.
- **A private network** between all servers, encrypted, without setting up a VPN.
- **Updates**: security updates install by themselves, and servers restart one at a time.
- **Teams**: projects, roles, a second factor, tokens for CI, and a log of who changed what.
- **Three ways to use it**: a web interface, a command line and an [OpenTofu provider](opentofu.md).

## What is not there yet

Homegrown is at an early stage, and there is no release yet.

- Volumes have no backup and exist on one server only.
- Object storage, managed Postgres and functions are planned, in this order. The [roadmap](https://github.com/nick28829/homegrown/blob/main/docs/PLAN.md#11-roadmap) has the details.
- Homegrown is made for people who trust each other. It is not meant for running code from strangers.

See [Limits](limits.md) for the full list.

## Words used in these docs

| Word | Meaning |
|---|---|
| Garden | All servers that belong together |
| Site | A place where servers are close together and may fail together, such as a datacenter or your home |
| Control plane | The servers that decide what runs where. The garden chooses 1, 3 or 5 of its servers for this |
| Gateway | A server that accepts traffic from the internet |
| Project | A group of apps that can reach each other. People get their roles per project |
| App | One or more copies of a container that should always run |
| Task | A container that does something and ends |

Next: [Install](install.md)
