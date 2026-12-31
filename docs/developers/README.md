# Developer guide

[Architecture](../../ARCHITECTURE.md) · [Milestones](milestones.md) · [Toolchain](toolchain.md) · [Operations](../operations.md)

| Package | Owns |
|---|---|
| `cmd/syncbinder` | The server program: `serve`, `check`, `migrate` |
| `cmd/syncbinderctl` | The command line for the administration |
| `docs/api` | The contract of the administration, with its reviewed baseline |

**Running**

| Package | Owns |
|---|---|
| `internal/server` | Puts everything together: schema, listeners, jobs in the background, end |
| `internal/config` | The configuration, see the [full example](../syncbinder.full.yaml) |
| `internal/yamlsrc` | Strict reading of YAML with positions |
| `internal/credfile` | Files with secrets and certificates, and the change of a certificate while running |
| `internal/httpserve`, `internal/proxyproto` | Listeners, and the PROXY header of a Director |
| `internal/metrics` | Metrics for Prometheus |
| `internal/trace`, `internal/otlp` | Traces, and the delivery of metrics, traces and logs to OpenTelemetry |
| `internal/admin` | The administration over HTTP, and its reading part for assistants (MCP) |

**Login**

| Package | Owns |
|---|---|
| `internal/front` | The entrance of a tenant: which protocol, who, how many at once, and where a program finds the login server |
| `internal/login` | Who sends a request, by password or token |
| `internal/nauthilus` | Checks of passwords, app passwords and access tokens with Nauthilus |
| `internal/clientcreds` | SyncBinder's own access token for Nauthilus |
| `internal/gate` | Bounds on work done at once |

**Protocols**

| Package | Owns |
|---|---|
| `internal/davserver`, `internal/davxml` | CalDAV and CardDAV, and whole collections as files |
| `internal/jmapserver` | JMAP for calendars and contacts |
| `internal/davclient` | Reading from another CalDAV or CardDAV server, for `syncbinderctl fetch` |
| `internal/feeds` | Calendars elsewhere to which people subscribe |
| `internal/netguard` | Connections to addresses that somebody else chose, only to the internet |
| `internal/collate` | Order and comparison of texts in searches |
| `internal/texts` | The texts of events and contacts that searches look at |

**Data**

| Package | Owns |
|---|---|
| `internal/groupware` | The rules for calendars, address books and what is in them. All protocols and the administration go through it. |
| `internal/store`, `internal/pgpool` | PostgreSQL: schema, changes, quota, files, notices between instances |
| `internal/jscal`, `internal/jscard` | What a valid event and contact is, and when a series takes place |
| `internal/jsobj`, `internal/jsschema`, `internal/jcal` | Helpers for JSON objects, their properties and jCal |
| `internal/icalconv`, `internal/vcardconv`, `internal/contentline` | iCalendar and vCard in both directions |
| `internal/caltime`, `internal/recur` | Time zones and recurrence rules |

Tests that need PostgreSQL have the build tag `pgtest` and get a database each from `internal/storetest`. `make pgtest` starts a server for them.

`make loadtest` fills a database like that of a large organization and measures a server on it, see [load test](toolchain.md#load-test). Run it when you change a query. PostgreSQL takes accounts for equally large and the columns of a key for independent, so it underrates a large account and may choose a plan whose time grows with the square of the size. An index that has all columns of the question helps, conditions that are only there when they apply, and `EXISTS (... OFFSET 0)`, which the planner does not turn into a join.
