# Operations

[Architecture](../ARCHITECTURE.md) · [Full configuration](syncbinder.full.yaml)

## Install

1. **Database.** Create a database and a role that owns it, in PostgreSQL 18, the version the tests use. The role needs no other rights. SyncBinder creates and updates its tables itself.
2. **Program.** `make build` writes both programs to `bin/`. `make image VERSION=<version>` builds a container image with them and publishes nothing. The image runs as user 2001 in group 2000 and holds no configuration.
3. **Configuration.** Start from the [full example](syncbinder.full.yaml). Passwords, tokens and keys stand in files of their own, which only the user of the program may read. `syncbinder check --config FILE` reads the configuration and all these files.
4. **Start** `syncbinder serve --config FILE`. The configuration is read at the start only; certificates may change while the program runs.

A Director in front asks `/healthz` on the listener of a tenant. The answer is 204, or 503 while the database does not answer or has another schema.

## Links for people without an account

With `links` in the [configuration](syncbinder.full.yaml), people can show a calendar to others who have no account. The listeners for it answer nothing but `/calendar-links/…`, and need no login. A proxy in front

- passes on this path only, and to these listeners only,
- does not write it to its log, because the address is the secret,
- limits how often one address on the internet asks. SyncBinder answers at most eight such requests at a time, two for one client address, for which it needs the PROXY header.

`syncbinderctl links list` tells which links an account has and when somebody last read there. `syncbinderctl links delete` ends one, and `renew` gives it another address.

## Several instances

Any number of instances can use one database, with the same configuration. They tell each other about changes through PostgreSQL. SIGTERM ends an instance: it takes no new requests and gives those under way 20 seconds.

## Update

The first instance of a new version changes the tables, or `syncbinder migrate` does it beforehand. An instance whose version does not match the tables answers its health check with 503. A step back to an older version needs the backup from before, so make one first.

From 0.1.0, stop all instances before the tables change: one that still runs would count wrongly what an account holds. The change writes every event and contact once. That took about two minutes for 2.8 million of them, and for that time the database needs free space of about the size it has. With so many, run `syncbinder migrate` beforehand, so that nothing ends a start that seems to hang.

New rules for time zones come with the program. `syncbinderctl zones` lists, adds and activates them.

## Size

An event takes about 2.7 KB in the database with all indexes, attachments not included. Every question names one account, or the few that share something with it, so the number of people hardly matters; what counts is how much is in one calendar.

`make loadtest` measured these times (median) on a laptop, with the database in a container beside it, 50,000 people with 30 events each, some with far more, and 4 to 8 requests at once. They compare sizes and say nothing about other hardware.

| Request | 30 events | 3,000 | 20,000 | 90,000 |
|---|---|---|---|---|
| Events of a week, JMAP | 6 ms | 17 ms | 49 ms | 159 ms |
| Events of a month, CalDAV | 4 ms | 12 ms | 56 ms | 220 ms |
| Free and busy times of a month | 4 ms | 11 ms | 51 ms | 206 ms |
| New event, CalDAV | 13 ms | 18 ms | 23 ms | 187 ms |
| Search for a rare text | 3 ms | 5 ms | 22 ms | 91 ms |
| Search for words that most events have | 3 ms | 47 ms | 291 ms | 1.3 s |

A person is found among 50,000 in the address book of the organization in 30 ms.

After a start, and when the rules for time zones change, the alerts of all people are calculated again, over 50 ms for each of them: 50,000 take 40 minutes. Alerts that are already known ring in time meanwhile. One instance managed about 20 people a second in the test, so more instances help here.

Attachments are in the database too and are not a part of the test. With many large ones, watch the size of the backup, and set `limits`.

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
