# Scheduled tasks

A task does something and ends, for example a nightly report. You create one with `deploy` and a schedule:

```bash
homegrown deploy report --image ghcr.io/acme/report:1 --schedule "30 2 * * *"
```

## Schedules

All times are in **UTC**.

| Schedule | Runs |
|---|---|
| `hourly` | At the start of each hour |
| `daily` | At 00:00 |
| `weekly` | On Monday at 00:00 |
| `manual` | Only when you start it |
| `"30 2 * * *"` | Each day at 02:30 |
| `"*/15 * * * *"` | Every 15 minutes |
| `"0 6 * * 1-5"` | Monday to Friday at 06:00 |

The five parts are minute, hour, day of the month, month and day of the week, as in cron.

## Start a task now

```bash
homegrown run report
```

This works for all tasks, not only for `manual` ones.

## See what happened

`homegrown apps` shows when the task runs next and how the last run went. The container of the last run stays until the next one, so you can still read its output with `homegrown logs CONTAINER`.

A run counts as failed if the program ends with another code than 0. It is not tried again until the next time.

## Good to know

- A run may take 60 minutes. Change this with `--timeout`, in minutes, up to 7 days.
- A task never runs twice at the same time. If the last run is still going, the next one is left out.
- If the control plane was away when a task was due, it starts up to one hour late. After that, the run is left out.
- A task can have variables, [secrets](secrets.md) and [volumes](volumes.md), but no port and no domain.
