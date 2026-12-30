# Deploy from CI

CI systems and scripts use a **machine token**. It belongs to one project, has a role and expires.

## 1. Create a token

You need to be `admin` of the project:

```bash
homegrown machine add github --project shop --days 90
```

The token is shown once. It is a `developer` unless you add `--role viewer`. It can never manage people, servers or other tokens. The longest time is 365 days.

## 2. Give it to your CI

Store the token as a secret with the name `HOMEGROWN_TOKEN`. When this variable is set, `homegrown` uses it instead of your own session.

## 3. Deploy

This example is for GitHub Actions. It expects the program `homegrown` at an address of your own, because there is no release to download yet:

```yaml
name: Deploy
on:
  push:
    tags: ["v*"]
permissions: {}
jobs:
  deploy:
    runs-on: ubuntu-24.04
    steps:
      - name: Get homegrown
        run: |
          curl -fsSL https://downloads.example.com/homegrown -o homegrown
          chmod +x homegrown
      - name: Deploy the new version
        env:
          HOMEGROWN_TOKEN: ${{ secrets.HOMEGROWN_TOKEN }}
        run: |
          ./homegrown deploy web --project shop \
            --image "ghcr.io/acme/shop:$GITHUB_REF_NAME" \
            --port 8080 --health /health --replicas 2 \
            --domain shop.example.com
```

`deploy` returns once the garden has accepted the change. It does not wait until the new version works. The [OpenTofu provider](opentofu.md) does.

The CI must reach a server of the garden on TCP port 7443.

## For scripts

`homegrown apps --json` and `homegrown status --json` print everything in a form for programs. The second one needs an operator.

## Replace a token

Create a second token with another name, change it in your CI, then remove the first:

```bash
homegrown machine remove github --project shop
```

`homegrown machine list --project shop` shows when tokens expire.
