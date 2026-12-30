# OpenTofu

With [OpenTofu](https://opentofu.org), you describe your apps in files that you can review and keep in Git. The provider also works with Terraform. Both need version 1.11 or newer.

> [!NOTE]
> The provider is not in the public registry yet. Its [repository](https://github.com/nick28829/terraform-provider-homegrown) explains how to build and use it.

## Example

```hcl
terraform {
  required_providers {
    homegrown = { source = "nick28829/homegrown" }
  }
}

provider "homegrown" {}

variable "db_password" {
  sensitive = true
  ephemeral = true
}

resource "homegrown_secret" "db" {
  project  = "shop"
  name     = "db-password"
  value    = var.db_password
  revision = "1"
}

resource "homegrown_app" "web" {
  project  = "shop"
  name     = "web"
  image    = "ghcr.io/acme/shop:1.4.2"
  replicas = 2
  port     = 8080
  health   = "/health"
  domains  = ["shop.example.com"]
  secrets  = { DATABASE_PASSWORD = homegrown_secret.db.name }
}
```

The value of a secret is only sent to the garden and never stored in OpenTofu's state. That is also why OpenTofu cannot see that it changed. Change `revision` to send it again.

## Sign in

The provider uses `HOMEGROWN_TOKEN`, or your session from `homegrown login`. A [machine token](ci.md) can manage apps, secrets and registry logins in its project. Projects and gateways need the session of an operator.

## What it manages

| Resource | What it is |
|---|---|
| `homegrown_app` | An app or a task |
| `homegrown_secret` | A secret |
| `homegrown_registry` | A login for private images |
| `homegrown_project` | A project and its members |
| `homegrown_gateway` | A server that accepts traffic from the internet |

When you change an app, the provider waits up to 5 minutes until the new version works, and reports an error if it does not.
