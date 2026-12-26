# Homegrown

Homegrown turns servers you already have (cloud VMs, rack servers, Raspberry Pis) into one private cloud that runs containers, databases, object storage and functions.

> [!WARNING]
> Homegrown is at the planning and prototype stage. There is nothing to install yet.

- [Architecture and roadmap](docs/PLAN.md)
- [Failover prototype](prototypes/failover/README.md): Postgres failover without losing confirmed writes, tested under fault injection
- [Storage prototype](prototypes/storage/README.md): moving a bucket to more servers while clients keep using it
- [Network prototype](prototypes/network/README.md): connecting servers behind home routers, directly or through a relay, tested in a simulation
- [Contributing](CONTRIBUTING.md)
- [Reporting a vulnerability](SECURITY.md)

## License

[Apache 2.0](LICENSE)
