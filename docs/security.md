# Security

To report a vulnerability, follow the [security policy](https://github.com/nick28829/homegrown/security/policy). Please do not open a public issue.

## What Homegrown protects

**Traffic between servers** is encrypted with WireGuard. If two servers need a third one to reach each other, it passes the packets on and cannot read them.

**Joining.** Tokens and invitations work once and expire. They contain the fingerprint of your garden's certificate, so nobody in between can pretend to be your garden.

**Containers** are limited in several ways:

- Root in a container is an ordinary user without rights on the server.
- They have few kernel permissions, a filter for system calls and an AppArmor profile. There is no privileged mode.
- They cannot reach the services of the servers, containers of other projects, or the address where cloud providers hand out credentials.

**Secrets** are stored encrypted. A server receives only those of the apps that it runs.

**People** need a password of at least 12 characters, and a [second factor](people.md#second-factor) if they turn it on. After five wrong passwords, further attempts have to wait. The garden stores only hashes of passwords, sessions and tokens.

**Changes** are recorded in a [log](people.md#who-changed-what).

## What it does not protect against

- **Hostile code.** Containers share the kernel of their server. Projects separate teams that trust each other, not strangers.
- **Root on a server.** Whoever has root on a server of the control plane can do everything in the garden. On the other servers, they can read the data and secrets of the apps that run there.
- **Stolen disks.** The garden's own keys and the data in volumes are not encrypted on disk. Use disk encryption if someone could take a server away.

## What you should do

1. Turn on the second factor for all operators.
2. Give people the smallest [role](people.md#roles) that is enough, and make few of them operators.
3. Open only the [ports that are needed](install.md#open-ports).
4. Protect SSH on your servers. Homegrown does not change its settings.
