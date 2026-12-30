# Limits

## Numbers

| What | Limit |
|---|---|
| Servers in a garden | Made and tested for 3 to 20, at most 250 |
| Containers of one app | 50 |
| Containers on one server | 241, usually limited by memory before |
| Memory kept free for the system | 512 MB on each server |
| Files that a container writes, without volumes | 10 GB |
| Volumes of one app | 10 |
| Domains of one app | 20 |
| Size of a secret | 64 KB |
| Time for a task | 60 minutes by default, up to 7 days |
| Machine token | Valid for up to 365 days |
| Log of changes | The last 10,000 |

## Not there yet

- Backups of volumes and of the garden itself
- Data that is copied to other servers live
- Object storage, managed Postgres and functions
- Wildcard certificates, and other protocols than HTTP and HTTPS through gateways
- Signing in with a company account (OIDC)
- Metrics and a history of logs. You see the latest output of each container
- An own registry for images
- Virtual machines

## Not planned for version 1

- Running code from people you do not trust
- Networks that block UDP
- Other systems than Debian and Ubuntu on servers

The [roadmap](https://github.com/nick28829/homegrown/blob/main/docs/PLAN.md#11-roadmap) says what comes next.
