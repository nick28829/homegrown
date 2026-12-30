# How it works

You do not need this page to use Homegrown. It helps to understand what happens, and why.

## One program

Every server runs the same program, `homegrown`, as a system service. It keeps the private network up, starts containers with containerd, and restarts the server for updates.

On some servers it also runs the **control plane**: an API, a scheduler and a database, [etcd](https://etcd.io). The web interface, the command line and the OpenTofu provider all use the same API.

## Majority

The control plane runs on 1, 3 or 5 servers, which the garden chooses by itself. Each change needs more than half of them. That is why three servers survive losing one, and two servers survive losing none: half of two is not a majority.

The garden prefers servers at different [sites](servers.md#sites), and avoids those that run from an SD card.

## From a wish to a container

1. You say what should run, for example *two copies of this image*.
2. The control plane checks this, stores it, and compares it with what runs.
3. It picks servers: first those that spread the copies over sites and servers, then those with the most free memory.
4. Each of these servers fetches the image and starts its container.
5. Each server reports every three seconds how its containers are doing.

The control plane keeps comparing. That is how it notices a lost server or a container that does not work.

## Apps do not depend on it

Every server keeps a copy of its tasks and of the addresses of the others. If the control plane is away, apps, private network and gateways keep working, even through a restart of a server.

## The private network

Each server gets an address like `10.90.1.1`, and its containers get the others in `10.90.1.x`. WireGuard encrypts everything between servers.

Servers behind routers connect to each other directly if the routers allow it. They learn their outside addresses from servers with a public address. If no direct connection is possible, one of those passes the encrypted packets on. When a connection breaks, another path takes over after about 3 seconds.

## More

[Architecture and roadmap](https://github.com/nick28829/homegrown/blob/main/docs/PLAN.md) explains the decisions behind all of this. The parts that carry the most risk were tried first in [prototypes](https://github.com/nick28829/homegrown/tree/main/prototypes), with failures caused on purpose.
