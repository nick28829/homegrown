# Deploy apps

An app is a container image, and how many copies of it should run. The garden chooses the servers, and starts copies elsewhere when a server fails.

> [!NOTE]
> The examples run on [your own computer](first-garden.md#4-use-it-from-your-own-computer). As root, they work on servers of the [control plane](servers.md#see-how-they-are-doing), with `sudo` in front.

## Start or change an app

```bash
homegrown deploy web --image ghcr.io/acme/shop:1.4.2 --port 8080 --health /health --replicas 2
```

Run the same command with other values to change the app.

> [!IMPORTANT]
> `deploy` always describes the whole app. Options that you leave out go back to their defaults, so repeat the ones that should stay.

| Option | Meaning |
|---|---|
| `--image` | What to run. This is the only one you always need |
| `--replicas` | How many containers run, 0 to 50. The default is 1 |
| `--port` | Port that the app listens on |
| `--health` | Path that answers with a success when the app works |
| `--memory` | Memory for each container in MB. The default is 256 |
| `--cpu` | Limit for each container in thousandths of a core, so 500 is half a core |
| `--env NAME=VALUE` | Variable for the app. Can be repeated |
| `--project` | [Project](people.md) of the app. The default is `default` |

For the others, see [secrets](secrets.md), [volumes](volumes.md), [domains](domains.md), [tasks](tasks.md) and the [list of all options](commands.md#homegrown-deploy).

To run something else than the image's own command, put it at the end after `--`:

```bash
homegrown deploy worker --image ghcr.io/acme/shop:1.4.2 -- /app/worker --queue mail
```

## See how it is doing

```bash
homegrown apps
```

This shows each container, its server, its state, and what is wrong if it does not work. To read the latest output of a container, use the name from the column `CONTAINER`:

```bash
homegrown logs CONTAINER
```

## Updates

When you deploy a new version, new containers start first. The old ones go away one by one as the new ones become ready, so with a health check visitors do not notice.

If the new version does not work, the garden **goes back to the last one that did**. `homegrown apps` then says why. This happens when a new container ends three times, or is not ready after 5 minutes.

A tag such as `nginx:alpine` can point to something new over time. Homegrown looks this up once for each `deploy`, so all copies run exactly the same image. To get a newer image with the same tag, deploy again.

## Health checks

| You set | The app counts as ready when |
|---|---|
| `--port` and `--health` | The path answers with a status from 200 to 399 within 3 seconds |
| Only `--port` | The port accepts connections |
| Neither | It has run for 5 seconds |

Only ready containers get requests. One that does not answer for a minute is restarted.

## How apps find each other

Apps in the same project reach each other by name. An app named `api` with port 8080 is at:

```text
http://api:8080
```

`api.internal` works too. The name leads to all containers of the app that are ready. Apps in other projects cannot be reached, unless they have a domain.

## Memory and disk

A server's memory is reserved for each container, whether it is used or not. A container that uses more than its limit is ended and started again. If no server has room, `homegrown apps` says so.

A container can write up to 10 GB to its own files. They are gone when the container is replaced. To keep data, use a [volume](volumes.md).

## Stop or delete an app

`--replicas 0` stops an app and keeps its description. To delete it:

```bash
homegrown delete web
```

Containers get the signal `SIGTERM` and have 10 seconds to finish.
