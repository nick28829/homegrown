# Commands

<!-- Written by "make docs" from the program. Do not change it here. -->

All commands act on the garden as whoever you are:

1. as a machine, if the variable `HOMEGROWN_TOKEN` is set
2. as the person who signed in with `homegrown login`
3. as root on a server of the control plane, with `sudo`

Options can come before or after names.

## On a server

### homegrown init

```text
homegrown init [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--force` | continue despite warnings |  |
| `--name` | name of this server | the hostname |
| `--no-start` | do not start the service |  |
| `--public` | addresses under which anyone can reach this server, separated by commas, auto or none | `auto` |
| `--range` | private addresses for the garden, a /16 network | `10.90.0.0/16` |
| `--replace-after` | how long a server may be away before another one takes over its vote | `10m` |
| `--site` | where the server is. Servers at one site may fail together | `main` |
| `--window` | when servers may restart for updates, in UTC | `02:00-05:00` |

### homegrown join

```text
homegrown join [options] TOKEN
```

| Option | Meaning | Default |
|---|---|---|
| `--force` | continue despite warnings |  |
| `--name` | name of this server | the hostname |
| `--no-start` | do not start the service |  |
| `--public` | addresses under which anyone can reach this server, separated by commas, auto or none | `auto` |
| `--site` | where the server is. Servers at one site may fail together | `main` |

### homegrown reset

```text
homegrown reset [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--yes` | do not ask |  |

## Apps

### homegrown deploy

```text
homegrown deploy NAME --image IMAGE [options] [-- COMMAND]
```

| Option | Meaning | Default |
|---|---|---|
| `--cpu` | limit for each container in thousandths of a core, 0 for none |  |
| `--domain` | where the internet reaches the app, for example shop.example.com, can be repeated |  |
| `--env` | variable as NAME=VALUE, can be repeated |  |
| `--health` | path that answers when the app works, for example /health |  |
| `--image` | for example nginx:1.29 or ghcr.io/acme/shop:1.4.2 |  |
| `--memory` | memory for each container in MB | `256` |
| `--port` | port that the app listens on |  |
| `--project` | containers only reach others of the same project | `default` |
| `--replicas` | how many containers run | `1` |
| `--schedule` | run a task at these times in UTC, like cron: "30 2 * * *", hourly, daily, weekly or manual |  |
| `--secret` | variable with a secret as VARIABLE=SECRET, can be repeated. See: homegrown secret |  |
| `--timeout` | minutes that a task may take | `60` |
| `--volume` | keeps data as NAME=PATH, can be repeated. It is on one server and has no copy |  |

### homegrown apps

```text
homegrown apps [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--json` | for scripts |  |

### homegrown logs

```text
homegrown logs CONTAINER
```

### homegrown delete

```text
homegrown delete NAME [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--project` | of the app | `default` |

### homegrown run

```text
homegrown run NAME [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--project` | that it belongs to | `default` |

### homegrown volume

#### homegrown volume list

```text
homegrown volume list [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--project` | that it belongs to | `default` |

#### homegrown volume remove

```text
homegrown volume remove APP [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--project` | that it belongs to | `default` |

### homegrown secret

#### homegrown secret list

```text
homegrown secret list [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--project` | that it belongs to | `default` |

#### homegrown secret remove

```text
homegrown secret remove NAME [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--project` | that it belongs to | `default` |

#### homegrown secret set

```text
homegrown secret set NAME [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--project` | that it belongs to | `default` |

### homegrown registry

#### homegrown registry list

```text
homegrown registry list [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--project` | that it belongs to | `default` |

#### homegrown registry login

```text
homegrown registry login HOST --user NAME [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--project` | whose apps use the login | `default` |
| `--user` | name at the registry |  |

#### homegrown registry logout

```text
homegrown registry logout HOST [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--project` | that it belongs to | `default` |

## People and projects

### homegrown login

```text
homegrown login INVITATION
homegrown login DOMAIN
```

| Option | Meaning | Default |
|---|---|---|
| `--name` | your name, if you do not use an invitation |  |

### homegrown logout

```text
homegrown logout
```

### homegrown ui

```text
homegrown ui [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--port` | port on this computer, chosen by itself if you leave it out |  |

### homegrown factor

#### homegrown factor off

```text
homegrown factor off
```

#### homegrown factor on

```text
homegrown factor on
```

### homegrown whoami

```text
homegrown whoami
```

### homegrown project

#### homegrown project add

```text
homegrown project add NAME
```

#### homegrown project grant

```text
homegrown project grant PROJECT USER viewer|developer|admin
```

#### homegrown project list

```text
homegrown project list
```

#### homegrown project remove

```text
homegrown project remove NAME
```

#### homegrown project revoke

```text
homegrown project revoke PROJECT USER
```

### homegrown machine

#### homegrown machine add

```text
homegrown machine add NAME [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--days` | how long the token is valid, at most 365 | `90` |
| `--project` | that the token belongs to | `default` |
| `--role` | viewer or developer | `developer` |

#### homegrown machine list

```text
homegrown machine list [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--project` | that the token belongs to | `default` |

#### homegrown machine remove

```text
homegrown machine remove NAME [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--project` | that the token belongs to | `default` |

### homegrown user

#### homegrown user add

```text
homegrown user add NAME [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--operator` | manages servers and users, and may do everything |  |

#### homegrown user invite

```text
homegrown user invite NAME
```

#### homegrown user list

```text
homegrown user list
```

#### homegrown user remove

```text
homegrown user remove NAME
```

### homegrown audit

```text
homegrown audit [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--limit` | how many changes to show | `50` |
| `--project` | only show changes in this project |  |

## The garden

### homegrown status

```text
homegrown status [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--json` | for scripts |  |

### homegrown token

```text
homegrown token
```

### homegrown remove

```text
homegrown remove NAME
```

### homegrown recover

```text
homegrown recover [options]
```

| Option | Meaning | Default |
|---|---|---|
| `--yes` | do not ask |  |

### homegrown gateway

#### homegrown gateway add

```text
homegrown gateway add SERVER
```

#### homegrown gateway remove

```text
homegrown gateway remove SERVER
```

### homegrown domain

```text
homegrown domain DOMAIN
homegrown domain none
```

### homegrown window

```text
homegrown window TIME
```
