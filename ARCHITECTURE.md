# SyncBinder architecture

Planning state of December 28, 2026. Nothing here is implemented.

- [Decisions](#1-decisions) are made.
- [Facts](#2-facts) were checked on the date above against the named source.
- [How the parts work together](#3-how-the-parts-work-together) is a proposal that follows from both.
- [Open questions](#4-open-questions) are not decided, and nothing in this document should be read as an answer to them.

## Goal

SyncBinder is meant for organizations that want to keep their calendars and contacts under their own control instead of in Microsoft 365. Outlook should be connectable if that is possible.

## 1. Decisions

| No. | Decision | Reason | Status |
|---|---|---|---|
| 1 | SyncBinder is one product for calendars and contacts, separate from the mail store and the mail transport. | Each product owns its data. | Decided |
| 2 | It is reached over JMAP through the Nauthilus Director, which joins it with the other products to one JMAP session. | A client knows one server. | Decided |
| 3 | It speaks JMAP, CalDAV and CardDAV. JMAP is the core. | The calendar and contacts programs in common use speak only CalDAV and CardDAV today, see [clients](#23-clients). | Decided 2026-12-28 |
| 4 | It stores its data in PostgreSQL. | Events and contacts are many small records that are searched by time range and name. | Decided 2026-12-28, open to revision if reasons against it appear |
| 5 | Sharing goes far enough for organizations and includes delegation, which means acting for somebody else. | See the goal. | Decided 2026-12-28, the graded rights are open |
| 6 | One installation serves several organizations (tenants) that are strictly separated, from the first version. | Separation is hard to add later. | Decided 2026-12-28 |
| 7 | SyncBinder sends invitations by mail itself, through SwitchPost, and enters the answers into the event, also for people outside the organization. ShardPost passes incoming answers on to SyncBinder. | An event has one owner, whoever takes part. | Decided 2026-12-28 |
| 8 | Users and groups come from Nauthilus, which reads the directory of the organization. SyncBinder manages no users and no passwords, only calendars, address books, rooms and shares. | People are maintained in one place. | Decided 2026-12-28 |
| 9 | Task lists belong to the data model from the start. They are offered over CalDAV first, and over JMAP once its standard is finished. | CalDAV programs use tasks today, JMAP for tasks is a draft. | Decided 2026-12-28 |
| 10 | Several instances run at the same time and keep all data in PostgreSQL. A small site runs one. | If one instance fails, the others go on. | Decided 2026-12-28 |
| 11 | CalDAV and CardDAV are reached through the Director as well, which learns to pass them on. | One entrance for everything. | Decided 2026-12-28 |
| 12 | Classic Outlook for Windows is connected through the add-in [Outlook CalDav Synchronizer](https://github.com/aluxnimm/outlookcaldavsynchronizer). The Exchange protocols are left out for now. | The add-in speaks CalDAV and CardDAV already. Exchange would be a very large project with open patent questions, see [2.7](#27-outlook). The new Outlook stays unconnected. | Decided 2026-12-28 |
| 13 | SyncBinder works without app passwords: Nauthilus checks the normal password. App passwords are optional and may be added to Nauthilus later as separate work, see [5](#5-optional-app-passwords-in-nauthilus). | Nothing has to wait for them. | Decided 2026-12-28 |
| 14 | It is built in the four milestones of [section 6](#6-milestones). | Each one is useful by itself, and the first connects phones already. | Decided 2026-12-28 |
| 15 | A user logs in with any name that Nauthilus accepts. SyncBinder knows the user by the tenant and the stable identifier from Nauthilus and never interprets a name. Mail addresses are attributes, used for invitations, and may change. | A mandatory mail address would rule out logins by another name, such as the unique identifier of the directory. | Decided 2026-12-28, details in [2.8](#28-identity-of-a-user) |
| 16 | SyncBinder is a server without a calendar interface of its own. People use it through existing programs, perhaps later through JMapper. It is administered over an API and the command line, and has a read-only MCP endpoint. | The same way as the other products. | Decided 2026-12-28 |
| 17 | SyncBinder has no web interface for administration. Its administration API is complete from the start and described with OpenAPI, so that one common web interface for all products can be built on it later, as a project of its own. | An organization wants to manage everything in one place. | Decided 2026-12-28 |

**Scope of decision 5.** Sharing with persons and groups, delegation, free and busy times, rooms and an address book of the organization are part of the agreed milestones (decision 14). Which rights can be given is open.

## 2. Facts

### 2.1 Standards

| Subject | Document | State |
|---|---|---|
| JMAP for contacts | [RFC 9610](https://www.rfc-editor.org/rfc/rfc9610.html) | Published December 2024 |
| Contact format JSContact | [RFC 9553](https://www.rfc-editor.org/rfc/rfc9553.html), version 2.0 in [RFC 9982](https://www.rfc-editor.org/rfc/rfc9982.html) | Published May 2024 and May 2026. A version 3.0 is a working group draft. |
| JSContact and vCard | [RFC 9555](https://www.rfc-editor.org/rfc/rfc9555.html) | Published. A successor is a working group draft. |
| JMAP for calendars | [draft-ietf-jmap-calendars-36](https://datatracker.ietf.org/doc/draft-ietf-jmap-calendars/) | Approved, in the RFC Editor queue. No RFC number yet. |
| Calendar format JSCalendar 2.0 | [draft-ietf-calext-jscalendarbis-25](https://datatracker.ietf.org/doc/draft-ietf-calext-jscalendarbis/) | Waiting for the area director after IETF last call. JMAP for calendars builds on it. |
| JSCalendar and iCalendar | [draft-ietf-calext-jscalendar-icalendar-33](https://datatracker.ietf.org/doc/draft-ietf-calext-jscalendar-icalendar/) | Same state |
| Sharing in JMAP | [RFC 9670](https://www.rfc-editor.org/rfc/rfc9670.html) | Published November 2024 |
| Sharing over CalDAV and CardDAV | WebDAV ACL ([RFC 3744](https://www.rfc-editor.org/rfc/rfc3744.html)) for rights only | No RFC for offering a share or for delegation. An [old draft](https://datatracker.ietf.org/doc/draft-pot-webdav-resource-sharing/) expired; programs use extensions of single vendors. |
| Tasks in JMAP | [draft-ietf-jmap-tasks-07](https://datatracker.ietf.org/doc/draft-ietf-jmap-tasks/) | Working group draft, revived November 2026 |

JMAP for calendars is written so that a server can offer the same data over CalDAV. It does not cover tasks and journal entries (section 1).

### 2.2 What the Director carries today

Checked in the source of nauthilus-director 1.3.0 and its guide `docs/operations/jmap.md`. A *service* there is a product besides the mail store, the *primary*, that owns named capabilities and data types.

**Works through configuration alone**

- Several services per listener, each with its own backends, capabilities and data types.
- `AddressBook`, `ContactCard`, `Calendar`, `CalendarEvent`, `CalendarEventNotification` and `ParticipantIdentity` calls reach their owner, also within one request with mail calls. Result references and creation IDs pass between products.
- State changes of these types in the joined event stream.

**Does not work yet**

| Gap | Effect | Cause |
|---|---|---|
| Accounts | A calendar of a person who shares no mail with the user stays invisible. | The joined session has the accounts of the primary only. A user without a mailbox therefore gets no calendar over JMAP either. |
| Blobs | A contact photo or an event attachment kept by SyncBinder cannot be downloaded, and an upload lands in the mail store. | Upload, download and `Blob/*` go to the primary. The path names only the account, which is the same in both products, so the Director cannot tell them apart by it. |
| Free and busy times | `Principal/getAvailability` reaches the mail store, which does not know the calendars. `Principal` also needs a calendar entry in its `capabilities`. | One data type has one owner, and `Principal` belongs to the mail store. |
| Notices about shares | `ShareNotification` for calendars and address books has the same problem. | As above |
| Alerts | The event `calendarAlert` is dropped. The draft makes it mandatory both in the event stream and in push subscriptions (section 6.4). | Of the stream of a service only state events are passed on. |
| Web push | No push to a sleeping device for calendars and contacts. | `PushSubscription` belongs to the primary and covers its types only. |
| Tenant | A service is not told the tenant. A header of that kind sent by a client would pass through. | Only headers with client addresses are removed. |
| CalDAV and CardDAV | Not reachable through the Director. | It forwards the JMAP paths and nothing else. |

**Effort for CalDAV and CardDAV.** Estimated from the source, not tried: clearly smaller than the division of JMAP requests, because a request goes to one product as a whole. The checks of passwords and tokens with their cache, TLS, the backend connections and the choice of a backend without shards exist in the JMAP listener. New are the paths, the WebDAV methods such as `PROPFIND` and `REPORT`, the discovery addresses `/.well-known/caldav` and `/.well-known/carddav`, configuration, metrics and tests. The key of the login cache holds neither protocol nor tenant, which it must once one Director serves several. The login uses the normal password (decision 13).

SyncBinder must name each account as the mail store does, because the Director joins the accounts by their ID. SwitchPost already does this for submission.

### 2.3 Clients

| Program | CalDAV and CardDAV | JMAP for calendars and contacts |
|---|---|---|
| Apple Calendar and Contacts | Yes, as [accounts of their own](https://support.apple.com/guide/iphone/set-up-mail-contacts-and-calendar-accounts-ipha0d932e96/ios) | No sign of it found |
| Thunderbird for desktop | Yes | No. JMAP is [planned for 2027](https://roadmaps.thunderbird.net/en-US/desktop); whether that includes calendars is not stated. |
| Android with [DAVx5](https://www.davx5.com/) | Yes | No sign of it found |
| JMapper | No. It writes to the calendar and contacts of the device. | Not yet |

[Stalwart](https://stalw.art/blog/jmap-collaboration/) serves both families of protocols on the same data, as planned here. A few smaller clients that speak JMAP for calendars or contacts exist. None was tested.

### 2.4 Invitations

When a client asks for it, the server itself must send invitations and answers ([JMAP for calendars](https://datatracker.ietf.org/doc/draft-ietf-jmap-calendars/), section 5.9.2). By mail that is iMIP ([RFC 6047](https://www.rfc-editor.org/rfc/rfc6047.html)). Refusing is allowed only with an error for that change (`noSupportedScheduleMethods`); other changes of the same request are not affected. An alert of the kind `email` must be sent by the server too (section 6).

Neither way exists between the products yet. For sending, SwitchPost has the native submission contract that its JMAP service uses: a service hands over a message and names the user, who can send from the own account only. For receiving, ShardPost has nothing that recognizes a calendar answer and passes it on. Its Sieve can hand a message to an allowed external program.

### 2.5 Tenants in the sister projects

Checked in the source on December 28, 2026. The products do not share one notion of a tenant.

| Product | How a tenant is known | What it separates |
|---|---|---|
| Nauthilus 4.3 | A configured name, `[a-z0-9][a-z0-9-]{0,62}`. It comes from the pinned listener, from the host name at the identity provider, or from the caller in `x-nauthilus-tenant`. An unknown name is refused. | Issuer, clients, keys, sessions and the choice of user directories |
| Director 1.3.0 | The routing attribute `tenant` in the answer of Nauthilus, otherwise `default`. A name for Nauthilus can be set as fixed metadata of an authority. | The placement of accounts. A JMAP service is not told the tenant. |
| SwitchPost 0.3.1 | `nauthilus.tenant` in the login profile, fixed by configuration | Each instance has its own configuration and queue. The tables of the JMAP service know accounts only. |
| ShardPost | None. It names no tenant to Nauthilus. | Every account has its own storage namespace, named after the account |

Nauthilus does not name the tenant in its answer. Whoever asks must know it before the login is checked. Two tenants with an equal account name would meet in ShardPost.

### 2.6 Users and groups in Nauthilus

Nauthilus checks a login, looks up one account and lists accounts (`api/auth/v1/auth.proto`). The answer for one account names its groups. No call lists the groups or the members of a group. Sharing with a group works with that. Searching for a group and inviting its members needs an addition to Nauthilus.

### 2.7 Outlook

| Way | Classic Outlook for Windows | New Outlook for Windows | Cost for SyncBinder |
|---|---|---|---|
| CalDAV and CardDAV | Not built in. The free add-in [Outlook CalDav Synchronizer](https://github.com/aluxnimm/outlookcaldavsynchronizer) (AGPL-3.0) does it; last commit August 2026. | No. It [loads no COM add-ins](https://learn.microsoft.com/en-us/office/dev/add-ins/outlook/one-outlook). | None beyond decision 3. An add-in on every PC. |
| Exchange ActiveSync | Unclear. Microsoft [supports it for services other than Exchange](https://learn.microsoft.com/en-us/troubleshoot/outlook/profiles-and-accounts/outlook-cannot-use-activesync-connect-exchange); users report it as removed. | No | Medium. Its main use is phones, which have CalDAV and CardDAV or DAVx5. |
| Exchange Web Services | Beside MAPI only | No | Large. Serves Outlook for Mac. Microsoft ends it in its own cloud in April 2027. |
| MAPI over HTTP | Yes, the native way without an add-in | No | Very large |
| Microsoft Graph | No | No. It is the interface of Microsoft's cloud. | Not a way to connect Outlook to another server |

- **The new Outlook is closed.** Microsoft lists [the accounts it supports](https://learn.microsoft.com/en-us/microsoft-365-apps/outlook/get-started/supported-account-types): its own cloud, Gmail, Yahoo, iCloud, IMAP and POP. Exchange in an organization's own data center is excluded too.
- **The classic one stays.** Microsoft extended its support from 2029 to at least 2035, as [reported on December 16, 2026](https://www.windowslatest.com/2026/12/16/classic-outlook-just-won-microsoft-adds-six-more-years-of-support-to-at-least-2035-and-stops-forcing-the-switch-to-new-outlook-on-windows/) from a notice to administrators. No public Microsoft page was found for it.
- **Size.** [Stalwart](https://stalw.art/blog/microsoft-exchange-replacement/) added all Exchange protocols in November 2026 and names about 200,000 lines of code. [Gromox](https://github.com/grommunio/gromox) (AGPL-3.0) is another open implementation.
- **More than SyncBinder.** An Exchange account holds mail, calendars and contacts together. SyncBinder alone cannot offer one. It would be a front end of its own before ShardPost, SwitchPost and SyncBinder.
- **Patents.** Microsoft publishes the protocols, but [grants no patent licence with them](https://learn.microsoft.com/en-us/openspecs/exchange_server_protocols/ms-ashttp/4cbf28dc-2876-41c6-9d87-ba9db86cd40d). Its free [Open Specification Promise](https://learn.microsoft.com/en-us/openspecs/dev_center/ms-devcentlp/1c24c7c8-28b0-4ce1-a47d-95fe1ff504bc) names none of the ActiveSync, EWS or MAPI documents. A [pledge for open source developers](https://learn.microsoft.com/en-us/openspecs/dev_center/ms-devcentlp/a83d8d17-0cde-46df-a496-2686bff58d5d) ends where software is distributed commercially, which includes subscriptions. Microsoft offers licences for the rest. Which patents still apply was not checked. This needs a lawyer before any such work starts.

None of these ways was tested.

### 2.8 Identity of a user

Checked in the source of Nauthilus, the Director, ShardPost and SwitchPost.

- **Account name.** Nauthilus returns the first value of the configured account attribute, whatever name was used to log in. It is therefore the same for every login name of a person, but only as stable as that attribute. If the attribute is the mail address, a new address is a new account.
- **Unique ID.** Nauthilus can name a second attribute for it (`unique_user_id_field`), for example `entryUUID`, which survives a change of name or address. It is optional and has to be set up. It also tells a new person from a former one who had the same address.
- **JMAP account ID.** ShardPost uses the account name as the ID. A mail address is not a valid one: [RFC 8620](https://www.rfc-editor.org/rfc/rfc8620.html#section-1.2), section 1.2, allows letters, digits, `-` and `_` only. This is a known deviation of ShardPost, which SwitchPost inherits. It stays for now, because JMapper ties notes, tags and settings to the ID and would lose the connection. A strict client fails on it: [jmap-dart-client](https://github.com/linagora/jmap-dart-client), the library of Twake Mail, refuses such an ID (read in the source, not tried). A change needs JMapper to move its data first. SwitchPost asks the mail store for the ID and keeps it. The Director joins the accounts by this ID and routes by the account name in lower case.
- **Change of the account name.** ShardPost, SwitchPost and the Director know the account name only, so for them a changed name is another account. SyncBinder can do better for its own data, not for the mail.

**Applied to decision 15.** These details follow from the findings and were not confirmed one by one:

- The stable identifier is the unique ID from Nauthilus. Which attribute supplies it is configured in Nauthilus, for example `entryUUID` or `uid`. SyncBinder prescribes none and gets its own protocol entry there. The installation guide says to choose an attribute that never changes and is never given to another person. The account name may stand in only where that holds for it. Otherwise a successor could get the calendars of a predecessor.
- SyncBinder gives each user an ID of its own and finds it by the tenant and the stable identifier.
- To the outside, the JMAP account ID is the one of the mail store. Inside, it is never a key.

## 3. How the parts work together

A proposal that follows from the decisions and the facts. The open questions stay open.

### 3.1 Parts and their owners

| Part | Owner |
|---|---|
| Entrance for all clients, joining the JMAP sessions, dividing requests | Nauthilus Director |
| Login, tenants, users, groups | Nauthilus |
| Calendars, events, task lists, address books, contacts, rooms, shares, invitations and the state of the answers | SyncBinder |
| Mail, mailboxes, recognizing incoming answers | ShardPost |
| Mail transport, submission | SwitchPost |

```mermaid
flowchart LR
    C[Calendar, contacts and mail programs] -->|JMAP, CalDAV, CardDAV| D[Director]
    D -->|calendars, contacts| B[SyncBinder instances]
    D -->|mail| S[ShardPost]
    D -->|JMAP submission| P[SwitchPost]
    B --> G[(PostgreSQL)]
    D -.->|login| N[Nauthilus]
    B -.->|login, users, groups| N
    B -->|invitations| P
    S -->|answers| B
```

### 3.2 A request

1. The tenant is fixed before the login is checked. It comes from the listener or host name that was reached, or from a field that the Director sets. SyncBinder accepts that field from an authenticated Director only, and the Director removes any such field a client sent.
2. The Director checks the login with Nauthilus and passes the request on with the login data unchanged.
3. SyncBinder checks the login with Nauthilus itself, for the same tenant, as ShardPost and SwitchPost do. It names the protocol and the address of the client, which it takes from the PROXY header of the Director. Otherwise Nauthilus would see every attack as coming from the Director. A successful check may be cached for a short time, separately for each tenant and protocol.
4. It finds the user by the tenant and the stable identifier (2.8). If either is missing, it refuses the request.
5. It checks the rights in one place, whichever protocol the request used. They decide not only on the calendar but also on what is visible of a private or secret event, in searches, changes and notices too.

### 3.3 Data

- **One model.** JMAP, CalDAV and CardDAV read and write the same objects. Every table has the tenant in its key.
- **One order of changes.** A change and its entry in the change log are written in one transaction. JMAP states and the sync tokens of CalDAV and CardDAV come from this log. Its numbers become visible in ascending order for each account, for example through a lock on the counter of the account. With plain sequences a client could miss a change of another instance for good. Deletions stay in the log. A client whose state is too old for it reads everything again.
- **No silent overwriting.** Every write that names a state or an ETag is checked against the current one in the same transaction.
- **Equal UIDs.** JMAP allows a UID once in an account, CalDAV and CardDAV once in a collection. Objects that conflict are never merged or replaced silently.
- **No state in an instance.** Any instance can answer any request. What an instance caches can be lost.

### 3.4 Invitations

- Mail carries both directions: invitations and cancellations from outside come in and are answered, and SyncBinder's own go out and their answers come in. ShardPost passes all of these on, not only answers.
- A message to be sent is stored in the same transaction as the event, with an ID of its own, and handed to SwitchPost afterwards. A failed instance loses none. SwitchPost must be able to recognize the ID, so that an uncertain handover is neither lost nor sent twice.
- An answer changes only the state of the person who sent it, and only if it fits the event, its occurrence and its version. The time stamp in the answer decides between two answers to the same version, because mail can arrive in the wrong order.
- Until milestone 3, SyncBinder does not announce to CalDAV clients that it sends invitations. A JMAP change that asks for a message to somebody is refused with the error of the standard, not saved silently.

## 4. Open questions

### Before milestone 1

- **Tenant.** Proposal: the tenant name of Nauthilus holds in every product. Open is whether a tenant has its own listener or host name, or one Director listener serves several, and what ShardPost needs.
- **JMAP account ID.** Which ID a person without a mailbox gets.
- **Files.** Either they all stay in the mail store and SyncBinder reads them there with the login of the user, as SwitchPost reads messages, or their IDs name the owner.
- **Alerts.** Alerts by mail need SwitchPost before milestone 3, and complete support needs push subscriptions. Either both move forward, or milestone 1 states what it lacks.
- **Stored form.** JSCalendar and JSContact as the only form, or the original iCalendar and vCard text beside it, so that nothing a DAV client wrote is lost. Which one leads after a change over the other protocol.
- **Equal UIDs.** What happens when a DAV client copies an object to a second calendar or address book.
- **Login tokens.** JMAP through the Director can use OAuth tokens. Which audience and scopes SyncBinder accepts.
- **News between instances.** How an instance learns of a change made in another one, for push.
- **Backup and restore,** also of a single tenant or a single calendar.
- **License, language and program layout.** The sister projects are written in Go; neither is decided for SyncBinder.

### Later

- **Valid JMAP account IDs.** Whether and how ShardPost moves to them, see 2.8.
- **Rights.** Which rights a share can give, and what a delegate may do, for example answer invitations or see private events.
- **Sharing over CalDAV and CardDAV.** Which extensions of which vendors SyncBinder speaks, or whether shares are set up over JMAP and administration only.
- **Groups in Nauthilus.** Listing groups and their members, see 2.6. How a change of membership reaches SyncBinder.
- **Incoming invitations.** Whether they are entered into the calendar at once or only shown. How ShardPost recognizes them and hands them over, and how forged ones are refused.
- **Sender of an invitation.** Which account and address stand in it when a delegate acts, for a room, and for a person without a mailbox.
- **Rooms.** SyncBinder manages them, but an invitation needs a mail address that arrives somewhere.
- **People who leave.** What happens to the calendars, shares and future events of a user whom Nauthilus no longer knows.
- **Import** of existing calendars and address books: from which systems, and by whom.
- **Gaps in the Director.** Which of them are closed there and which are solved in SyncBinder. [Section 6](#6-milestones) proposes the order.
- **Outlook add-in.** Not tested yet, in particular with shared calendars, invitations and task lists.
- **Large attachments.** In PostgreSQL, or later in Ceph.

## 5. Optional: app passwords in Nauthilus

Not part of SyncBinder. This is the design note for later work in Nauthilus, read from its source and not tried.

Many CalDAV and CardDAV programs send a user name and a password with every request and cannot ask for a second factor. An app password is a random password for one device that can be revoked alone. Without them, the main password is stored on each device and works there without a second factor.

SyncBinder needs no change when they arrive if it keeps two rules from the start:

- It hands every password to Nauthilus as it came and expects no particular form.
- It and the Director name the protocol of the login to Nauthilus, so that an app password can be limited to calendars and contacts.

In Nauthilus:

- A step before the configured backends checks the app password. On a match the backends are asked for the account only, without a password, as Nauthilus already does for identity lookups. LDAP then never binds with an app password, so every backend type works.
- App passwords need a form that can be recognized. A wrong or revoked one then ends in that step and does not reach the LDAP bind.
- The step has to sit before the `cache` backend. That cache keeps one password for each account and cache name, refuses any other while the entry lives, and does not know the protocol.
- The browser login must refuse app passwords, because they would bypass the second factor.
- An account locked in LDAP must be refused in this step too, because the lock may only show in the bind.
- Proposal for storage: hashes with the account, as with the recovery codes: an LDAP attribute, or the store of the Lua backend or plugin.
- A Go plugin before `cache` and `ldap` can do the check without a change to the core, but has to fetch attributes and groups itself. Pages to create and revoke app passwords are needed either way.

## 6. Milestones

| No. | Content | Needed in other products |
|---|---|---|
| 1 | Foundation: PostgreSQL, tenants, login through Nauthilus, a person's own calendars and address books over CalDAV, CardDAV and JMAP | The Director passes CalDAV and CardDAV on and tells SyncBinder the tenant. Alerts and files over JMAP, see 2.2 |
| 2 | Working together: sharing, delegation, free and busy times | Accounts, free and busy times and notices about shares in the Director, see 2.2. A share with a person or group works by exact name through Nauthilus today; searching for them needs an addition there, see 2.6 |
| 3 | Invitations by mail | Submission through SwitchPost. ShardPost passes incoming invitations, cancellations and answers on |
| 4 | Rooms, address book of the organization, task lists, import of existing data | Names and addresses of all people from Nauthilus, which lists account names only today |

Free and busy times come over JMAP in milestone 2. CalDAV programs ask for them through the same feature that announces invitations ([RFC 6638](https://www.rfc-editor.org/rfc/rfc6638.html), section 5), so they get them with milestone 3.

The data model has tenants, shares and task lists in mind from milestone 1 on (decisions 5, 6 and 9), even where they are offered later.
