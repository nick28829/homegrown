# Servers and updates

Only [operators](people.md#roles) can use the commands on this page. `init`, `join` and `reset` need root on the server itself.

## See how they are doing

```bash
homegrown status
```

| Column | Meaning |
|---|---|
| `STATE` | `ok`, `away`, `restarting for updates`, or `ok, restart needed` |
| `CONTROL PLANE` | `leader` and `voter` decide what runs where. `preparing` is about to become one. `-` only runs apps |
| `CONNECTION` | How this server reaches the others: `direct`, or through a `relay` if a router is in the way. You see this only on a server |

Below the table, it says in one sentence what the garden can survive at the moment.

## Add a server

Signed in as operator on your computer, or with `sudo` on a server of the control plane:

```bash
homegrown token
```

Run the printed command on the new server as root. These options are useful:

| Option | Meaning |
|---|---|
| `--site` | Where the server is |
| `--name` | Its name, if the hostname does not fit |
| `--public` | Its public addresses, if they are not found by themselves, for example behind a one-to-one NAT |

## Sites

Servers at one site may fail together. The garden uses this in two ways: it spreads the copies of an app across sites, and it does the same with its control plane.

| Your garden | Survives |
|---|---|
| 1 or 2 servers | No loss. Apps on the other server keep running, but nothing can be changed if the control plane is lost |
| 3 or more, one site | Losing any one server |
| 5 or more, one site | Losing any two servers |
| 3 or more, spread over three sites | Also losing a whole site |

The third site can be one very small server.

## Updates of the system

Security updates install by themselves every day. Some need a restart. Homegrown then restarts **one server at a time**, only at a certain time of day, and only while the rest of the garden works. Containers move to other servers first.

The default is 02:00 to 05:00 UTC. To change it:

```bash
homegrown window 22:00-01:00
```

`always` allows restarts at any time, and `never` stops them. With `never`, restart servers yourself when `homegrown status` says that it is needed.

> [!NOTE]
> Apps with a [volume](volumes.md) cannot move, and with a single server nothing can. These apps are away while their server restarts.

If a server does not come back from its restart, no other one restarts until it does or you remove it.

## Update Homegrown

Install the new package on one server after the other, and check `homegrown status` in between:

```bash
sudo apt install ./homegrown_*_linux_amd64.deb
```

Apps keep running, and visitors keep their connections to the gateway.

## Remove a server

From your computer, or with `sudo` on another server of the control plane:

```bash
homegrown remove server-3
```

Its containers start elsewhere. If it has [volumes](volumes.md), delete those first, because no other server has their data.

Then clean up the server that you removed:

```bash
sudo homegrown reset
```

This deletes the garden's keys and data from it. To uninstall the program as well:

```bash
sudo apt purge homegrown
```
