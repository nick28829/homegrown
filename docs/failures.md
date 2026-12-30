# When servers fail

## One server fails

With three or more servers, you do not have to do anything:

| After | What happens |
|---|---|
| A few seconds | Gateways send requests only to containers that still answer. Another server becomes leader if needed |
| 45 seconds | The containers of the lost server start on others |
| 10 minutes | If it was part of the control plane, another server takes its place, if there is one |

When the server comes back, it joins again by itself.

Apps with a [volume](volumes.md) wait for their server, because nobody else has their data. If the server will not come back, delete the app and its volume, then deploy the app again and restore your copy of the data:

```bash
homegrown delete db
```

```bash
homegrown volume remove db
```

After that, remove the lost server:

```bash
homegrown remove server-3
```

## The control plane is away

This happens if more than half of its servers are lost or cannot reach each other. **Apps keep running**, and gateways keep serving websites. But nothing can be changed, and containers do not move to other servers.

If the servers come back, everything continues by itself. Wait for that if you can.

## Most of the control plane is lost for good

If those servers will never come back, choose one server that is left and has the role `voter`. Run there:

```bash
sudo homegrown recover
```

> [!WARNING]
> Run this on one server only, and only if the others are really lost. The latest changes to the garden may be missing afterwards.

The garden continues with the data of that server. This takes about 10 seconds. Then remove the lost servers, and add new ones:

```bash
sudo homegrown remove server-2
```

If a server that you thought was lost comes back later, it joins again by itself.

## All servers are lost

There is no backup of the garden itself yet. You would set it up again from the start. Keep these outside of the garden:

- Copies of the [data in volumes](volumes.md#make-copies)
- The commands or [OpenTofu files](opentofu.md) that describe your apps
- The values of your secrets, for example in a password manager
