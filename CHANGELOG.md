# Changes

## 0.5.0

- People can subscribe to calendars elsewhere, such as those of holidays or of a club: the server reads the address every hour, and the calendar shows in all programs of the person, for reading only. That needs [`subscriptions`](docs/syncbinder.full.yaml) in the configuration and a program that knows the [JMAP extension](ARCHITECTURE.md) for it. The server connects to addresses on the internet only, see [calendars elsewhere](docs/operations.md#calendars-elsewhere). Behind a Director, add `https://syncbinder.de/jmap/calendar-subscriptions` to the capabilities and `CalendarSubscription` to the data types for this server.
- **Before the update**, stop all instances of the version before. The first start adds a table, and an older version does not start on that database any more.

## 0.4.1

- The labels iPhone, Apple Watch and main of phone numbers reach the programs of Apple. They were kept, but written so that these programs showed "mobile" and "main-number". Programs read all contacts once more after the update, so the labels come back by themselves. They are only gone where a contact was changed in such a program in the meantime.

## 0.4.0

- Task lists and tasks over JMAP, on the same data as over CalDAV: lists with their own colors, default alerts and shares, tasks with a due time, alerts, repetitions and progress, searches, notices about changes by others, and `TaskAlert` in the event stream and by push. This follows version 07 of [the draft](https://datatracker.ietf.org/doc/draft-ietf-jmap-tasks/), which may still change. `jmap_tasks: false` switches it off. Behind a Director, add `urn:ietf:params:jmap:tasks` to the capabilities and `TaskList`, `Task` and `TaskNotification` to the data types for this server.
- Alerts of tasks ring, and are sent as a mail if they ask for that. Until now only those of events did.

## 0.3.0

- People can save a calendar or an address book as a file and read such a file in, with a program that knows the [JMAP extension](ARCHITECTURE.md) for it. Until now only the administration could. The same file read twice adds nothing, and nobody gets an invitation from it. Behind a Director, add `https://syncbinder.de/jmap/files` to its capabilities for this server.
- Events and contacts without a UID are read from files too, as some programs write them. Until now they were refused.

## 0.2.2

- Contacts and events show up in the programs of Apple. They ask for changes with `Depth: 1` beside the level 1. RFC 6578 wants `Depth: 0` there, so the server refused, and the programs showed empty address books and calendars without a message. This form is taken now.
- A request that is malformed is logged with its reason at the level info, no longer only at debug.

## 0.2.1

- Programs whose access tokens name no resource can use calendars and contacts: `without_resource: true` under [`tokens`](docs/syncbinder.full.yaml). It is off unless you set it, and needed behind a Director with `token_binding: introspection_allowlist`. Until now such a program was refused with the cause `audience`, although it could read mail.

## 0.2.0

- Fast with tens of thousands of people and very large calendars, see [size](docs/operations.md#size): searches in the address book of the organization, reports of CalDAV for a period, searches for texts, changes in full accounts, and what changed in shared collections.
- The alerts of all people are calculated over a longer time after a start, so that a large installation does not delay those that are due.
- **Before the update**, stop all instances of 0.1.0. The first start changes the tables, and that takes minutes with millions of events, see [update](docs/operations.md#update).
- **Sharing is off until you allow it.** Until now everybody in a tenant could find everybody else by exactly their name and share with them. Now that needs `people` in the configuration and a rule for their domain, see [who can find whom](docs/operations.md#who-can-find-whom). Without both, the shares and delegates that exist rest. For the behavior of 0.1.0, set `people: {sharing: tenant, delegates: true}` and run `syncbinderctl people set TENANT '*' --sharing --delegates --others '*'` after the update.
- Rooms and equipment with a domain in their name are found by the people of that domain, and by those whose rule names it. Those without a domain are for everybody in the tenant, as before.
- Each person can decide whether invitations that arrive by mail are entered into the calendar: with a program that knows the JMAP extension for it, or through the administration (`syncbinderctl accounts set --invitations`). As before, they are.
- Each person can appoint and remove their delegates, with a program that knows the JMAP extension for it. Until now only the administration could.
- The owner of a calendar can let single persons, groups and delegates read what stands in private events (`mayReadPrivate`, also with `syncbinderctl shares set` and `syncbinderctl delegates add --private`). Without that, others see only the time, as before.
- A calendar can be shown to people without an account under a secret address that every calendar program can subscribe to: only when the owner is busy, or with details. It needs [`links`](docs/syncbinder.full.yaml) in the configuration. `syncbinderctl links` lists, makes, renews and ends them.
- `make loadtest` measures a server on the database of a large organization.

## 0.1.0

- Calendars and contacts for one person over JMAP, CalDAV and CardDAV, with passwords, app passwords and OAuth access tokens.
- Shared calendars and address books, delegates, free and busy times of others, notices about shares and web push.
- Invitations, changes, cancellations and answers by mail, scheduling over CalDAV, and alerts as `CalendarAlert` and by mail.
- Task lists over CalDAV, rooms and equipment that answer invitations themselves, an address book of the organization, and copying from other CalDAV and CardDAV servers.
- Metrics for Prometheus with [alert rules](contrib/prometheus/syncbinder-alerts.yml), and metrics, traces and logs for OpenTelemetry.
- Management over HTTP with a read-only MCP endpoint, and the program `syncbinderctl`.
- Compared with the standards line by line. The [architecture](ARCHITECTURE.md#where-syncbinder-deviates-from-the-standards) lists where SyncBinder deviates on purpose.
