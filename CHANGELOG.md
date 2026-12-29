# Changes

## Unreleased

- Calendars and contacts for one person over JMAP, CalDAV and CardDAV, with passwords, app passwords and OAuth access tokens.
- Shared calendars and address books, delegates, free and busy times of others, notices about shares and web push.
- Invitations, changes, cancellations and answers by mail, scheduling over CalDAV, and alerts as `CalendarAlert` and by mail.
- Task lists over CalDAV, rooms and equipment that answer invitations themselves, an address book of the organization, and copying from other CalDAV and CardDAV servers.
- Metrics for Prometheus with [alert rules](contrib/prometheus/syncbinder-alerts.yml), and metrics, traces and logs for OpenTelemetry.
- Management over HTTP with a read-only MCP endpoint, and the program `syncbinderctl`.
- Compared with the standards line by line. The [architecture](ARCHITECTURE.md#where-syncbinder-deviates-from-the-standards) lists where SyncBinder deviates on purpose.
- First version in development, see the [milestones](docs/developers/milestones.md).
