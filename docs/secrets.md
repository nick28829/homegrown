# Passwords and private images

## Store a secret

Secrets are passwords, keys and other values that should not be in your commands or files. They belong to a project and are stored encrypted.

```bash
homegrown secret set db-password
```

This asks for the value. It can also come from another program:

```bash
openssl rand -hex 24 | homegrown secret set db-password
```

Nobody can read the value back, not even with the web interface. A secret can have up to 64 KB.

## Use it in an app

`--secret` takes the name of the variable that your app reads, then the name of the secret:

```bash
homegrown deploy shop --image ghcr.io/acme/shop:1.4.2 --port 8080 --secret DATABASE_PASSWORD=db-password
```

Only servers that run the app receive the value.

> [!NOTE]
> Everyone who may deploy in a project can write an app that prints its secrets. Give the role `developer` only to people who may know them.

## Change or remove it

Run `secret set` again with the same name. Apps that use the secret then start again with the new value, one container at a time.

```bash
homegrown secret list
```

```bash
homegrown secret remove db-password
```

A secret can only be removed when no app uses it.

## Private images

Sign in to a registry once per project. Use a token that can only read images, not your own password:

```bash
homegrown registry login ghcr.io --user NAME
```

All apps in the project can then use images from there. `homegrown registry list` shows the logins, and `homegrown registry logout ghcr.io` removes one.

For Docker Hub, the name of the registry is `docker.io`.
