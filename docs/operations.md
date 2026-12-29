# Operations

[Architecture](../ARCHITECTURE.md) · [Full configuration](syncbinder.full.yaml)

## Install

1. **Database.** Create a database and a role that owns it, in PostgreSQL 18, the version the tests use. The role needs no other rights. SyncBinder creates and updates its tables itself.
2. **Program.** `make build` writes both programs to `bin/`. `make image VERSION=<version>` builds a container image with them and publishes nothing. The image runs as user 2001 in group 2000 and holds no configuration.
3. **Configuration.** Start from the [full example](syncbinder.full.yaml). Passwords, tokens and keys stand in files of their own, which only the user of the program may read. `syncbinder check --config FILE` reads the configuration and all these files.
4. **Start** `syncbinder serve --config FILE`. The configuration is read at the start only; certificates may change while the program runs.

A Director in front asks `/healthz` on the listener of a tenant. The answer is 204, or 503 while the database does not answer or has another schema.

## Several instances

Any number of instances can use one database, with the same configuration. They tell each other about changes through PostgreSQL. SIGTERM ends an instance: it takes no new requests and gives those under way 20 seconds.

## Update

The first instance of a new version changes the tables, or `syncbinder migrate` does it beforehand. An instance whose version does not match the tables answers its health check with 503. A step back to an older version needs the backup from before, so make one first.

New rules for time zones come with the program. `syncbinderctl zones` lists, adds and activates them.

## Backup

Everything is in the database, attachments included. Use the means of PostgreSQL, and keep the configuration and the secret files too. The key for push belongs to them: with a new one all programs have to subscribe again.

`syncbinderctl backup TENANT DIRECTORY` writes an archive with iCalendar and vCard files for each account, and `restore` reads it. This is for single accounts or a move to another installation. It does not replace the backup of the database.

## Monitor

`metrics.listen` offers the metrics to Prometheus. The [alert rules](../contrib/prometheus/syncbinder-alerts.yml) name what needs attention and where to look; copy them and adjust the thresholds. The most important metrics:

| Metric | Says |
|---|---|
| `syncbinder_database_up` | Whether the database answers |
| `syncbinder_database_connections` | Connections in use, idle, and the most there can be |
| `syncbinder_requests_total`, `syncbinder_request_seconds` | Requests by tenant, protocol and status, and how long they take |
| `syncbinder_logins_total` | Logins by result. `refused` is a wrong password; `unavailable`, `timeout` and `service_credentials` are trouble with Nauthilus. |
| `syncbinder_mails_waiting_seconds` | How long the oldest mail waits for SwitchPost |
| `syncbinder_mails_total`, `syncbinder_push_messages_total`, `syncbinder_alerts_total` | What was sent, by result |
| `syncbinder_time_zones_accounts_behind` | Accounts that still have to change to new time zone rules |

The section `telemetry` sends metrics, traces and, if wanted, the log to a collector of OpenTelemetry. Metrics and traces name operations, tenants and results, never people. The log has account names in it.
