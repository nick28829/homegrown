# People and projects

## Invite someone

Only operators can add people:

```bash
homegrown user add ben
```

This prints an invitation. Send it to Ben in private. It works once and for three days, on any computer with [Homegrown](install.md#install-on-your-own-computer) or, if the garden has a [domain](domains.md#a-domain-for-the-garden-itself), in a browser.

With `--operator`, the person may do everything in the garden.

If someone forgets their password or loses their phone, send a new invitation. It lets them choose a new password, turns off the second factor and signs them out everywhere:

```bash
homegrown user invite ben
```

## Projects

Apps in one project can reach each other, and nobody else can reach them. Use one project for each team or product. A new garden has a project named `default`.

```bash
homegrown project add shop
```

```bash
homegrown project grant shop ben developer
```

Commands work in the project `default`. For another one, add `--project shop`.

## Roles

| Role | Can do |
|---|---|
| `viewer` | See apps, their output and the names of secrets, but not the values of variables |
| `developer` | Also deploy and delete apps, and change secrets, volumes and registry logins |
| `admin` | Also manage members and tokens, see changes, and delete the project |
| Operator | Everything, in all projects. Also servers, gateways, people and new projects |

The first three are given per project. Someone without a role in a project does not see it.

`homegrown whoami` shows your own roles, and `homegrown user list` those of everyone.

## Sign in

If the garden has a domain:

```bash
homegrown login garden.example.com
```

A session lasts 30 days. `homegrown logout` ends it earlier.

## Second factor

With a second factor, a stolen password is not enough to sign in. You need an authenticator app on your phone. Turn it on in the web interface under your name, or with:

```bash
homegrown factor on
```

## Who changed what

```bash
homegrown audit
```

This shows the latest changes in the garden, with time and name. `--project shop` limits it to one project. The garden keeps the last 10,000 changes.

## Remove someone

```bash
homegrown user remove ben
```

Ben is signed out at once. [Tokens for machines](ci.md) that Ben created keep working, so check them with `homegrown machine list`.
