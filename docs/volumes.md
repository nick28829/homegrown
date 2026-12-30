# Keep data

The files of a container are gone when it is replaced, for example by an update. A volume keeps them.

> [!CAUTION]
> A volume is on one server and has no backup yet. If that server is lost, so is the data. Keep copies of everything that matters somewhere else.

## Add a volume

```bash
homegrown deploy db --image postgres:18 --port 5432 --volume data=/var/lib/postgresql --secret POSTGRES_PASSWORD=db-password
```

`data` is a name of your choice, and the path is where the app keeps its files. An app can have up to 10 volumes.

Two things are different for an app with volumes:

- **It runs in one container**, on the server that has its data.
- **Updates have a short pause.** The old container ends before the new one starts, so that two never write to the same files.

If the server is away, the app waits until it comes back. It does not start elsewhere without its data.

## Make copies

Until Homegrown has backups, a [task](tasks.md) can copy your data to another place. This one saves a database every night. Your image needs `pg_dump` and a program that uploads the result:

```bash
homegrown deploy db-backup --image ghcr.io/acme/db-backup:1 --schedule "30 2 * * *" --secret PGPASSWORD=db-password --env PGHOST=db
```

Restore a copy now and then, to know that it works.

## Delete the data

Deleting an app keeps its volumes. If you deploy an app with the same name again, it finds its data. To delete the volumes as well:

```bash
homegrown volume list
```

```bash
homegrown volume remove db
```

The server keeps the files for 7 more days in `/var/lib/homegrown/volumes`, in case this was a mistake.
