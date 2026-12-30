# Your first garden

This takes about ten minutes. At the end, an app runs on your servers and you can open the web interface. You need at least one server on which Homegrown is [installed](install.md).

## 1. Create the garden

On the first server, preferably one with a public address:

```bash
sudo homegrown init --site datacenter
```

`--site` says where the server is. Choose any name. Servers that may fail together, because they share power or internet, should have the same site.

## 2. Add more servers

You can skip this and add servers later. On the first server, create a token:

```bash
sudo homegrown token
```

It prints a command. Run that on the new server, with `sudo` and its site:

```bash
sudo homegrown join hg1.… --site home
```

The token works once and for one hour. Create a new one for each server.

Then look at the garden:

```bash
sudo homegrown status
```

```text
SERVER     SITE         ADDRESS     STATE   CONTROL PLANE   CONNECTION      VERSION
server-1   datacenter   10.90.1.1   ok      leader          this server     0.1.0
server-2   home         10.90.2.1   ok      voter           direct, 25 ms   0.1.0
server-3   home         10.90.3.1   ok      voter           direct, 26 ms   0.1.0

Your garden survives losing any one server.
Servers may restart for updates: 02:00-05:00 UTC
```

Do the next steps on the first server too. As root, commands that change something only work on servers of the control plane. These have the role `leader` or `voter` in this table.

With three servers, it takes a minute or two until the last line but one says this.

## 3. Run an app

```bash
sudo homegrown deploy web --image nginx:alpine --port 80 --health / --replicas 2
```

See where it runs:

```bash
sudo homegrown apps
```

When the state is `ready`, the app works. From any server, you can open it at the address that is shown:

```bash
curl http://ADDRESS
```

To make it reachable on the internet, see [Domains and HTTPS](domains.md).

## 4. Use it from your own computer

So far you worked as root on a server. Create an account for yourself:

```bash
sudo homegrown user add anna --operator
```

This prints an invitation, which works once and for three days. Run it on [your own computer](install.md#install-on-your-own-computer), without `sudo`, and choose a password:

```bash
homegrown login hgi1.…
```

From now on, all commands work from there, and no longer only on certain servers. Open the web interface with:

```bash
homegrown ui
```

It prints an address for your browser. This needs no domain, and works for as long as the command runs.

## 5. Clean up

```bash
homegrown delete web
```

## Where to go from here

- [Deploy apps](apps.md): updates, memory, health checks and how apps find each other
- [Domains and HTTPS](domains.md)
- [Passwords and private images](secrets.md)
- [People and projects](people.md): let others work with your garden
