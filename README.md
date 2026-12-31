# SyncBinder

SyncBinder is one server for calendars and contacts. It speaks JMAP, CalDAV and CardDAV on the same data. Mail stays with its sister projects: ShardPost stores it, SwitchPost transports it, and the Nauthilus Director is the common entrance. Logins, users and groups come from Nauthilus.

**[syncbinder.de](https://syncbinder.de/)** has a [tour of ten minutes](https://syncbinder.de/get-started/) and the [handbook](https://syncbinder.de/handbook/).

**Status:** 0.4.0 is the current release and in production use, with Apple Calendar among others. Programs such as Thunderbird have not been tried yet. The [milestones](docs/developers/milestones.md) say what is built.

- [Architecture and decisions](ARCHITECTURE.md)
- [Operations](docs/operations.md): installation, backup, monitoring
- [Developer guide](docs/developers/README.md) and [toolchain](docs/developers/toolchain.md)
- [Changes](CHANGELOG.md)

## What it does today

- Calendars and address books over CalDAV, CardDAV and JMAP on the same data, shared with others or not, with free and busy times. Task lists over CalDAV, and over JMAP after its [draft](ARCHITECTURE.md#where-syncbinder-deviates-from-the-standards).
- Invitations and alerts by mail, through the sister projects. Rooms and equipment that can be booked.
- Rules for domains that say who can find whom, share and appoint delegates. Links for people without an account.
- An address book of the organization with the people that Nauthilus knows.
- Calendars elsewhere, such as those of holidays, to which people subscribe: the server reads them, and they show on all devices.
- Several organizations in one installation, each with its own address, login server and limits.
- Login with passwords, app passwords and access tokens, all checked by Nauthilus.
- Several instances on one PostgreSQL database.
- Administration over an [HTTP interface](docs/api/admin-v1.yaml) and `syncbinderctl`, with export and import of whole accounts, and a read-only MCP endpoint. `syncbinderctl fetch` copies from other CalDAV and CardDAV servers.
- Metrics for Prometheus with alert rules, and metrics, traces and logs for OpenTelemetry.

## Start

1. Create an empty PostgreSQL database and a user that owns it.
2. Write a configuration, starting from the [full example](docs/syncbinder.full.yaml), and check it with `syncbinder check --config FILE`.
3. Run `syncbinder serve --config FILE`. It creates the tables itself.

## Build from source

With Git and Go installed, `make build` puts the programs into `bin/`. `make guardrails` runs every check.

## License

SyncBinder, including its documentation, is licensed under the [GNU General Public License, version 3 only](LICENSE) (SPDX `GPL-3.0-only`).
