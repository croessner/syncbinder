# SyncBinder

SyncBinder is one server for calendars and contacts. It speaks JMAP, CalDAV and CardDAV on the same data. Mail stays with its sister projects: ShardPost stores it, SwitchPost transports it, and the Nauthilus Director is the common entrance. Logins, users and groups come from Nauthilus.

**Status: in development.** Nothing is released yet. The [milestones](docs/developers/milestones.md) say what is built.

- [Architecture and decisions](ARCHITECTURE.md)
- [Developer guide](docs/developers/README.md) and [toolchain](docs/developers/toolchain.md)
- [Changes](CHANGELOG.md)

## Build from source

With Git and Go installed, `make build` puts the programs into `bin/`. `make guardrails` runs every check.

## License

SyncBinder, including its documentation, is licensed under the [GNU General Public License, version 3 only](LICENSE) (SPDX `GPL-3.0-only`).
