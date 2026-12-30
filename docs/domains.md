# Domains and HTTPS

Visitors reach your apps through **gateways**. These are servers with a public address that you choose. They get certificates from [Let's Encrypt](https://letsencrypt.org) and renew them by themselves.

## 1. Choose a gateway

Only [operators](people.md#roles) can do this. Use the server's name from `homegrown status`:

```bash
homegrown gateway add SERVER
```

Open TCP ports 80 and 443 on this server, and in your cloud provider's firewall. By using a gateway, you accept the [terms of Let's Encrypt](https://letsencrypt.org/repository/).

## 2. Point your domain at it

At your DNS provider, create an `A` record that leads to the gateway's public address:

```text
shop.example.com.   A   203.0.113.10
```

If you create a record for `*.example.com` instead, all names below it lead to the gateway, and you never need to do this again. You still name each domain when you deploy.

## 3. Give the app its domain

```bash
homegrown deploy web --image nginx:alpine --port 80 --health / --replicas 2 --domain shop.example.com
```

`--domain` can be repeated, up to 20 times. Each domain belongs to one app.

`homegrown apps` shows at the end whether the domain works, or what is missing:

```text
https://shop.example.com (web): works
```

The certificate usually takes less than a minute once the DNS record is right. Requests to `http://` are sent on to `https://`.

## What your app receives

The app gets plain HTTP. These headers tell more about the visitor:

| Header | Content |
|---|---|
| `Host` | Your domain |
| `X-Forwarded-For` | Address of the visitor |
| `X-Forwarded-Proto` | `https` |

Values that visitors send for these headers are replaced.

## More than one gateway

With two gateways, your sites stay online when one fails. Add both, and create a DNS record for each address. Browsers try the other one if one does not answer. Some other programs do not.

Gateways share their certificates, and keep a copy for the time when the control plane is away.

## A domain for the garden itself

With a domain, people can open the web interface in any browser and sign in without an invitation in their hand:

```bash
homegrown domain garden.example.com
```

It needs a DNS record like any other. `homegrown status` shows whether it works. `homegrown domain none` removes it.

## No server with a public address?

Forward TCP ports 80 and 443 in your router to one server and make that the gateway. If your provider does not allow this, add the smallest cloud VM you can get to the garden as gateway.

## Not possible yet

- Wildcard certificates
- Other protocols than HTTP and HTTPS
