# Troubleshooting

Start with these two. They usually say what is wrong:

```bash
homegrown status
```

```bash
homegrown apps
```

For more details, look at the messages of Homegrown on a server:

```bash
sudo journalctl -u homegrown -n 100
```

## A server cannot join

| Message | What to do |
|---|---|
| `the token is wrong, expired or already used` | Create a new one with `homegrown token`. Each works once and for one hour |
| `TCP port 7443 is already in use` | Another program uses the port. Stop it, or use another server |
| `docker is running` or another service | Homegrown needs the server for itself. Remove the service, or add `--force` if you know that they do not disturb each other |
| `this server already uses …, which overlaps the garden's private range` | Your network uses the same addresses as the garden. The range is chosen once, for example with `homegrown init --range 10.91.0.0/16` |
| It cannot reach the garden | Check that TCP port 7443 is open on a server with a public address, also in the provider's firewall |

## Two servers have no connection

If `CONNECTION` says `none`, check that UDP 51820 and UDP 52001 to 52250 are open on servers with a public address. `relay` is not an error. It means that both servers are behind routers that do not allow a direct connection.

Networks that block UDP completely do not work.

## This server cannot do that at the moment

You are root on a server that does not belong to the control plane. Run the command on one of the servers that the message names, or [sign in](people.md#sign-in) to use any computer.

## An app does not work

| `homegrown apps` says | What it means |
|---|---|
| `the last change was undone, because …` | The new version did not work, so the one before runs again. Read the reason, fix it and deploy again |
| `no server has … MB of memory free` | All memory is reserved. Lower `--memory`, delete something or add a server |
| `no server is available that can run this image` | The image does not exist for the processor of your servers, or their disks are full |
| `its volumes are on …, which is away` | The app waits for the server with its data |
| Many restarts | The app ends by itself. Read its output with `homegrown logs CONTAINER` |

If the app works on your computer but never becomes ready here, check these three:

- It must listen on all addresses (`0.0.0.0`), not only on `localhost`.
- `--port` must be the port inside the container.
- The path in `--health` must answer without signing in.

## A domain does not work

`homegrown apps` shows the state of each domain at the end.

| It says | What to do |
|---|---|
| `waiting for a DNS record` | Create the record. It can take some minutes until others see it |
| `the DNS record … leads to …, which is not a gateway` | Change the record to the address that is named there |
| `no certificate yet: …` | Let's Encrypt could not reach the gateway. Check that TCP ports 80 and 443 are open |

After a failure, the next attempt starts after 5 minutes, then 30, then 60. This keeps you within the limits of Let's Encrypt.

A visitor who sees `The app does not answer at the moment` has reached the gateway, but no container of the app is ready.

## Nothing can be changed

`the control plane cannot be reached` or `is not available` means that too few of its servers are connected. See [When servers fail](failures.md#the-control-plane-is-away).

## Still stuck?

[Open an issue](https://github.com/nick28829/homegrown/issues) with the output of `homegrown version` and `homegrown status`. Remove addresses and names that you do not want to be public. Never include tokens or invitations.
