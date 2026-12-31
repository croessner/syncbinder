# SyncBinder architecture

Planned in December 2026. The [milestones](docs/developers/milestones.md) say what is implemented; what belongs to a later one is a plan.

- [Decisions](#1-decisions) are made.
- [Facts](#2-facts) were checked on December 28 or 29, 2026 against the named source.
- [How the parts work together](#3-how-the-parts-work-together) is a proposal that follows from both.
- [Choices and open questions](#4-choices-and-open-questions) separates technical choices, which practice may correct, from questions that are still open.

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
| 9 | Task lists belong to the data model from the start. They are offered over CalDAV, and since 0.4.0 also over JMAP after the current draft. An operator can switch the latter off. | CalDAV programs use tasks today. JMAP for tasks is a draft that is close to its end. | Decided 2026-12-28, JMAP before the standard is finished: decided 2026-12-30 |
| 10 | Several instances run at the same time and keep all data in PostgreSQL. A small site runs one. | If one instance fails, the others go on. | Decided 2026-12-28 |
| 11 | CalDAV and CardDAV are reached through the Director as well, which learns to pass them on. | One entrance for everything. | Decided 2026-12-28 |
| 12 | Classic Outlook for Windows is connected through the add-in [Outlook CalDav Synchronizer](https://github.com/aluxnimm/outlookcaldavsynchronizer). The Exchange protocols are left out for now. | The add-in speaks CalDAV and CardDAV already. Exchange would be a very large project with open patent questions, see [2.7](#27-outlook). The new Outlook stays unconnected. | Decided 2026-12-28 |
| 13 | From milestone 1 on, SyncBinder accepts OpenID Connect access tokens and passwords, app passwords among them, for JMAP, CalDAV and CardDAV. Nauthilus checks them all, and the Director passes them on, see [5](#5-login). | Programs that can use a token should. Many CalDAV and CardDAV programs cannot, and an app password keeps the main password off the device. | Decided 2026-12-29, replaces the decision of 2026-12-28 to leave app passwords for later |
| 14 | It is built in the four milestones of [section 6](#6-milestones). | Each one is useful by itself, and the first connects phones already. | Decided 2026-12-28 |
| 15 | A user logs in with any name that Nauthilus accepts. SyncBinder knows the user by the tenant and the stable identifier from Nauthilus and never interprets a name. Mail addresses are attributes, used for invitations, and may change. | A mandatory mail address would rule out logins by another name, such as the unique identifier of the directory. | Decided 2026-12-28, details in [2.8](#28-identity-of-a-user) |
| 16 | SyncBinder is a server without a calendar interface of its own. People use it through existing programs, perhaps later through JMapper. It is administered over an API and the command line, and has a read-only MCP endpoint. | The same way as the other products. | Decided 2026-12-28 |
| 17 | SyncBinder has no web interface for administration. Its administration API is complete from the start and described with OpenAPI, so that one common web interface for all products can be built on it later, as a project of its own. | An organization wants to manage everything in one place. | Decided 2026-12-28 |
| 18 | A program finds the login server through [RFC 9728](https://www.rfc-editor.org/rfc/rfc9728.html) from the start. The scope names and the open registration of [draft-ietf-mailmaint-oauth-public](https://datatracker.ietf.org/doc/draft-ietf-mailmaint-oauth-public/) are built so that they can be switched on, and are off at first. | RFC 9728 is finished. The draft may still change. | Decided 2026-12-29 |
| 19 | What Nauthilus lacks for this is designed here and released as Nauthilus 4.4.0, see [5.4](#54-nauthilus-440). | SyncBinder needs it. | Decided 2026-12-29 |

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
| Finding the login server | [RFC 9728](https://www.rfc-editor.org/rfc/rfc9728.html) for the resource, [RFC 8414](https://www.rfc-editor.org/rfc/rfc8414.html) for the login server | Published |
| Common OAuth profile for mail, calendar and contacts programs | [draft-ietf-mailmaint-oauth-public-08](https://datatracker.ietf.org/doc/draft-ietf-mailmaint-oauth-public/) | Working group draft of November 18, 2026, meant to be informational. Not yet submitted to the IESG. |

JMAP for calendars is written so that a server can offer the same data over CalDAV. It does not cover tasks and journal entries (section 1). Tasks have a draft of their own.

### 2.2 What the Director carries today

Checked in the source of nauthilus-director 1.3.0 and its guide `docs/operations/jmap.md`. A *service* there is a product besides the mail store, the *primary*, that owns named capabilities and data types.

Version 1.4.0 closed the gaps for accounts, files, CalDAV and CardDAV. The next one joins principals, notices about shares and push subscriptions of several products (`shared_types`), sends the question for free and busy times to SyncBinder and passes the alerts of events on. The rest of this section is the state before.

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

**Effort for CalDAV and CardDAV.** Estimated from the source, not tried: clearly smaller than the division of JMAP requests, because a request goes to one product as a whole. The checks of passwords and tokens with their cache, TLS, the backend connections and the choice of a backend without shards exist in the JMAP listener. New are the paths, the WebDAV methods such as `PROPFIND` and `REPORT`, the discovery addresses `/.well-known/caldav` and `/.well-known/carddav`, configuration, metrics and tests. The key of the login cache holds neither protocol nor tenant, which it must once one Director serves several. What the Director needs for tokens is in [5.3](#53-the-director).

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

Nauthilus checks a login, looks up one account and lists accounts (`api/auth/v1/auth.proto`). The answer for one account names its groups. Together that gives the names and addresses of all people, see [milestone 4](#chosen-for-milestone-4). No call lists the groups or the members of a group. Sharing with a group works with that. Searching for a group and inviting its members needs an addition to Nauthilus.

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
- **JMAP account ID.** [RFC 8620](https://www.rfc-editor.org/rfc/rfc8620.html#section-1.2), section 1.2, allows letters, digits, `-` and `_` only. ShardPost 0.58.1 takes the ID from the attribute that Nauthilus names in `unique_user_id_field` (setting `jmap.account_id: unique_user_id`) and answers 503 if there is none. Without that setting the ID is the account name, which is no valid ID if it is a mail address. Since Nauthilus 4.3.4 every form of its answer names the attribute. SwitchPost asks the mail store for the ID and keeps it. The Director joins the accounts by this ID and routes by the account name in lower case.
- **Change of the account name.** ShardPost, SwitchPost and the Director know the account name only, so for them a changed name is another account. SyncBinder can do better for its own data, not for the mail.

**Applied to decision 15.** These details follow from the findings and were not confirmed one by one:

- The stable identifier is the unique ID from Nauthilus. Which attribute supplies it is configured in Nauthilus, for example `entryUUID` or `uid`. SyncBinder prescribes none and gets its own protocol entry there. The installation guide says to choose an attribute that never changes and is never given to another person. The account attribute may be configured as that attribute only where this holds for it. Otherwise a successor could get the calendars of a predecessor. SyncBinder never falls back to the account name by itself: if Nauthilus names no stable identifier, the login is refused as a temporary failure. In a joined installation the attribute must be the same for all protocols of all products and for the subject of a token.
- SyncBinder gives each user an ID of its own and finds it by the tenant and the stable identifier. The addresses of principals, calendars and address books contain this ID, because programs store them for good.
- Beside the stable identifier SyncBinder keeps the name of its attribute and the last account name. If the attribute has another name than before, the login is refused, because its values cannot be compared. If the account name changed, SyncBinder asks Nauthilus for the former one. If that still belongs to somebody with the same identifier, two people share it, and the login is refused, as ShardPost does.
- To the outside, the JMAP account ID is the stable identifier, by the same rule as in ShardPost, so both name the same ID without asking each other. Every login needs exactly one value; none or several name nobody, for every protocol. For JMAP the limits of ShardPost hold as well: 1 to 255 of the characters allowed, and not `_public`, which it reserves. If the value breaks only these, JMAP is refused for that person, not CalDAV and CardDAV. Inside, the ID is never a key.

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

1. The tenant is fixed before the login is checked. Each listener of SyncBinder belongs to one tenant by configuration, and the Director has a backend pool for each. No field of a request names a tenant, so none can be forged.
2. The Director checks the login with Nauthilus and passes the request on with the login data unchanged.
3. SyncBinder checks the login with Nauthilus itself, for the same tenant, as ShardPost and SwitchPost do. For a token it also checks that it is meant for this server and carries the scope for calendars or contacts. It names the protocol and the address of the client, which it takes from the PROXY header. It accepts that header only from the configured addresses of the Director. Otherwise Nauthilus would see every attack as coming from the Director. A successful check of a token may be cached for a short time, separately for each tenant, protocol and client address, and never beyond the end of the token. A checked password is not cached, see 5.2.
4. It finds the user by the tenant and the stable identifier (2.8). If either is missing, it refuses the request. For a token, the subject that Nauthilus wrote into it must equal the stable identifier that the lookup returns now, see 5.1.
5. It checks the rights in one place, whichever protocol the request used. They decide not only on the calendar but also on what is visible of a private or secret event, in searches, changes and notices too.

### 3.3 Data

- **One model.** JMAP, CalDAV and CardDAV read and write the same objects. Every table has the tenant in its key.
- **One order of changes.** A change and its entry in the change log are written in one transaction. JMAP states and the sync tokens of CalDAV and CardDAV come from this log. Its numbers become visible in ascending order for each account, for example through a lock on the counter of the account. With plain sequences a client could miss a change of another instance for good. Deletions stay in the log. A client whose state is too old for it reads everything again.
- **What the log records.** Changes of an object, and separately each time it enters or leaves a calendar or address book, with the collection and the DAV address it had there. A move is a removal in one collection and an addition in the other, while the object and its JMAP ID stay. Leaving one of several collections deletes nothing. A sync token belongs to one collection, a JMAP state to one account and data type.
- **No silent overwriting.** Every write that names a state or an ETag is checked against the current one in the same transaction.
- **Equal UIDs.** CalDAV and CardDAV allow a UID once in a collection. JMAP allows a contact UID once in an account ([RFC 9610](https://www.rfc-editor.org/rfc/rfc9610.html#section-3), section 3). For events ([draft](https://www.ietf.org/archive/id/draft-ietf-jmap-calendars-36.html#section-1.4.1), section 1.4.1) an account has either one event with the UID, or several that each stand for another single occurrence of a series, because somebody was invited to those only. These all have the same privacy. The transaction checks this. Objects that conflict are never merged or replaced silently.
- **DAV address.** The address of an object in a collection is kept apart from the object. In CalDAV a resource belongs to one collection and one UID, with its own address, content and ETag. It shows all events of the account with this UID that lie in this collection: usually one, or several single occurrences. An occurrence can lie in further collections than its siblings, so the resources of one UID may differ. A write through DAV is compared occurrence by occurrence and changes the event and every resource that shows it in one transaction. Deleting a resource takes its events out of this collection only.
- **No state in an instance.** Any instance can answer any request. What an instance caches can be lost.

### 3.4 Time

Checked against the current drafts for [JSCalendar](https://www.ietf.org/archive/id/draft-ietf-calext-jscalendarbis-25.html), its [conversion](https://www.ietf.org/archive/id/draft-ietf-calext-jscalendar-icalendar-33.html) and [JMAP Calendars](https://www.ietf.org/archive/id/draft-ietf-jmap-calendars-36.html), and against RFC 5545, RFC 4791 and RFC 7809.

**What is stored**

- An event keeps its local start, the name of its time zone from the IANA database, its duration and, if it differs, the zone of its end. "9:00 in Berlin" stays 9:00 in Berlin. The time in UTC is calculated from it and never the original.
- An event with a date only (`VALUE=DATE` in iCalendar) or with a time but no zone keeps none. Nobody's zone is added when it is written. A birthday stays on its date everywhere.
- "All day" is a property of its own in JSCalendar (`showWithoutTime`). A JMAP program can set it together with a zone; both are kept.
- Times that a DAV program writes in UTC have the zone `Etc/UTC`. If a JMAP program sets `utcStart`, the time is converted to the zone of the event. If it has none, it gets the common zone of its calendars, or `Etc/UTC`, and the answer names it.

**Clock changes**

- A series is calculated in the local time of its zone, only then converted. Its occurrences, exceptions and deletions are identified by that local time. What a DAV program writes in UTC or in another zone (`RECURRENCE-ID`, `EXDATE`, `RDATE`, `UNTIL`) is converted to it. In the night of the repeated hour that can lose the moment. An `UNTIL` in the second pass of that hour therefore becomes the end of the hour, so that no occurrence before it is lost. After an `UNTIL` near a clock change was converted, the occurrences around it are compared as moments. If they differ from what the original means, the last one that belongs to the series becomes the `UNTIL`; if that does not help either, the write is refused. An additional occurrence (`RDATE`) in the second pass cannot be named and is refused, and an exception for it names no occurrence.
- Some rules cost much to calculate, such as one for every second of a century. An event is stored only if its first three years, or all of it if it has a count, can be calculated with bounded work. If a stored one still fails, for example far in the future, it is left out of a search or answered with an error of its own. It never hides the others.
- A local time that the change skips counts with the offset before the change: 2:30 becomes 3:30 that day, and the occurrence is not lost. A local time that occurs twice means the first one. Both standards say so, RFC 5545 after its erratum on section 3.3.10. The function `time.Date` of Go does not promise either, so SyncBinder has its own conversion.
- Days and weeks of a duration follow the calendar, hours and minutes the clock. One day over a clock change is 23 or 25 hours, 24 hours are 24 hours. An event with an end instead of a duration (`DTEND`) has an exact length in hours, which every occurrence of a series keeps, unless the end is a date. That it had an end is remembered for the way back.
- Neither format can name the second of two equal local times within a series. An hourly series therefore has one occurrence fewer in that night. In the night of the skipped hour, two of its occurrences fall on the same moment, such as 2:30 and 3:30. Both stay, each named by its own local time.

**Time zones of other programs**

A DAV program sends the name of a zone and its own rules (`VTIMEZONE`). The IANA zone is found in this order:

1. The name is one from the IANA database, also an old one. It is kept as it is, and the rules of the database count, as the conversion draft demands. The only exception are `EST`, `MST` and `HST`, which have no daylight time: if the rules that came along have one, the name is not trusted and the search goes on.
2. The name ends in one, as `/example.org/20250101_1/Europe/Berlin` does. Programs built on common libraries write such names.
3. The name is one of Windows, such as `W. Europe Standard Time`. The table of Unicode CLDR translates it.

   A name found by step 2 or 3 is only a proposal. If rules came along, they must give the same offsets as the zone until the end of the event, with the same horizon as step 4. The comparison begins with the event, but not more than a year before today, or before the end of an event that is over. Many programs send today's rules for the distant past too, where they were never right; there the zone decides. If the rules differ, the search goes on.
4. The rules that came along equal those of an IANA zone from the start of the event to its end. For a series without an end this means to the end of the time that SyncBinder knows, not only for some years. Several zones often match. The zone of the calendar is taken if it is among them, then that of its owner, then that of the tenant. Otherwise the match counts only if all of them are equal from the start of the event to the end of the time that SyncBinder knows, and the first one in a fixed order is taken. It is never a guess.

If nothing fits, a single event is stored in UTC, which keeps its moment. A series is refused with 403, an error element of SyncBinder's own and a text that names the zone. `CALDAV:valid-calendar-data` would be wrong, because the data is valid.

There is one meaning for all protocols: the zone that was found. DAV programs get its IANA name and its rules, not the name and rules they sent.

Answers to DAV programs always contain the rules of the zones they use. SyncBinder does not offer to leave them out (RFC 7809), because that needs a time zone service.

**Changing rules**

- The rules of one version of the IANA database lie in PostgreSQL, and all instances calculate with them. So the same question gets the same answer everywhere. A program brings a version with it, and an operator can load a newer one. A newer version becomes active through the administration, or by itself when an instance starts that brings it, if the operator allows that. An older one never replaces a newer one by itself. Each request is answered with one version from start to end.
- A new version changes no event and no state of events in JMAP, as the draft says. The state of a query contains the version, because results and their order can change.
- For DAV the content of a resource changes when the rules in it change. Activating a version therefore compares the zones. For resources with a zone that differs it writes new entries with new ETags to the log, account by account. DAV programs then fetch these resources again. Only when this is done for an account does it use the new version.
- The version in use is shown in the administration and as a metric.

**Searching**

- The database holds a rough time span of each event. It covers every occurrence as it really lies, also one that was moved far away from its series, and has no end if the series has none. It is wider by two days on both sides, because it does not depend on the version of the rules. It only preselects; the exact calculation follows. No zone has ever moved by more than a day at once.
- What lies in a period is decided by the rules of each protocol: the table of RFC 4791, section 9.9, for CalDAV, where an event without length counts at its moment, and section 5.11 of the draft for JMAP.
- Free and busy times are calculated when they are asked for. Times of alerts are calculated ahead only for a short period, and again when the rules change.

**Which zone counts for events without one**

Searches, free and busy times and alerts need a point in time for these events too. The first of these that is set counts:

1. the zone in the request, where the standard provides one: `timeZone` in JMAP, whose standard value is UTC, and `CALDAV:timezone` in a calendar query. Free and busy times ignore it.
2. the zone of the calendar, which JMAP and CalDAV share. For an event in several calendars it counts only if they all have the same one. CalDAV sets it with rules instead of a name (`CALDAV:calendar-timezone`); the zone is found as above and refused if nothing fits. Step 4 then compares from today to the end of the time that SyncBinder knows, and asks for the zone of the owner first,
3. the zone of the owner of the calendar, not of the person who asks,
4. the zone of the tenant, a required setting.

Whether an event makes somebody busy at all is a property of the event, also for one that lasts all day.

**Limits.** Events lie between the years 1900 and 2199. The JMAP session names these limits and the longest period a search may expand, as the draft provides. There is also an inner limit on the work for one request; whoever reaches it gets `cannotCalculateOccurrences` in JMAP and `DAV:number-of-matches-within-limits` or a plain refusal in CalDAV. Series in other than the Gregorian calendar are not supported: CalDAV refuses them with `CALDAV:supported-rscale` and names Gregorian as the only one ([RFC 7529](https://www.rfc-editor.org/rfc/rfc7529.html), section 10). JMAP refuses them as well, with `invalidProperties` and a text that says why. A stored one would make every search for a period and every query for free and busy times fail or answer wrongly, in CalDAV too.

**Tests.** Each rule is tested in both directions of the clock change, through JMAP and CalDAV: Berlin, New York (changes on other days than Europe), Sydney (seasons reversed), Lord Howe (half an hour), Kathmandu (offset with minutes), Apia (skipped a whole day in 2011), and a zone without changes. Further cases: a series over several changes with exceptions, an event over midnight and over the change, an all-day event seen from both sides of the date line, an event with a zone that is shown as all day, two equal series with an end and with `P1D`, an hourly series in both nights, zones of Outlook, unknown zones, a zone that leaves Berlin's rules after eleven years, and a new version of the rules that changes the result of a search while two instances run. The expected times are written down from the published rules, not calculated with the code under test.

### 3.5 Invitations

- Mail carries both directions: invitations and cancellations from outside come in and are answered, and SyncBinder's own go out and their answers come in. ShardPost passes all of these on, not only answers.
- A message to be sent is stored in the same transaction as the event, with an ID of its own, and handed to SwitchPost afterwards. A failed instance loses none. SwitchPost must be able to recognize the ID, so that an uncertain handover is neither lost nor sent twice.
- An answer changes only the state of the person who sent it, and only if it fits the event, its occurrence and its version. The time stamp in the answer decides between two answers to the same version, because mail can arrive in the wrong order.
- Without a connection to SwitchPost, SyncBinder does not announce to CalDAV clients that it sends invitations. A JMAP change that asks for a message to somebody is then refused with `noSupportedScheduleMethods`, because the server can reach nobody, and is not saved silently.
- How each of these is done stands under [Chosen for milestone 3](#chosen-for-milestone-3).

## 4. Choices and open questions

### Chosen for milestone 1

Technical choices that follow from the decisions. They were not confirmed one by one, and practice may correct them.

- **Tenant.** The tenant name of Nauthilus holds. Each tenant has its own listener in SyncBinder, and one of the Director in front of it. One Director listener for several tenants can follow later. ShardPost stays as it is: an operator with several tenants gives each its own.
- **JMAP account ID.** The stable identifier, see 2.8. A person without a mailbox has one too. The Director builds a JMAP session without the mail store for it, see 5.3.
- **Files.** The owner of a file is named by its ID: those of SyncBinder begin with a fixed prefix, by which the Director sends a download to it. An upload goes to the mail store if the login is good for mail and the person has a mailbox, otherwise to SyncBinder, because a login for calendars alone must not reach the mail store. If an object refers to a file of the mail store, SyncBinder fetches it with the login of the user, as SwitchPost fetches messages, and keeps a copy in PostgreSQL. The copy has an ID of SyncBinder's own. The object refers to that one, and the answer to the write names it, as RFC 8620, section 6, provides. An ID is good only in the account it was uploaded to. A file that belongs to an event or contact is given only to a login that is good for that kind of data and may see the object; an upload that no object refers to only to the person who uploaded it. RFC 8620 also lets a mail in the same account refer to a file of an event. ShardPost then fetches it the same way (`jmap.file_service`, after 0.58.1).
- **Alerts.** Milestone 1 stores alerts and delivers them to the programs, which show them. Alerts by mail and `CalendarAlert`, which the draft requires (section 6.4), come with milestone 3. News about changes in calendars and address books reach programs through the event stream in milestone 1; web push for them follows with milestone 2.
- **Stored form.** JSCalendar and JSContact lead. What they cannot express stays in the object, in the properties that the conversion standards provide for it. The text that a DAV program wrote is not kept: programs get text that SyncBinder writes from the object. The answer to a write therefore carries no ETag, as RFC 4791, section 5.3.4, demands, and the program fetches the text again. When a program overwrites an object, only what differs between its text and the text it was given counts as a change, so properties that iCalendar or vCard cannot carry survive. When a new version writes the same contact differently, `cardForm` is raised: ETags and sync tokens of contacts change with it, and programs fetch them again.
- **Equal UIDs.** An event or contact can lie in several calendars or address books of an account, as JMAP provides. If a DAV program writes an object with a known UID into a second collection, it is added there if its content is the same, which also covers moving it by a copy and a deletion. Only the name of the program, the form of the text and, for events without an organizer, the time stamps of the last change do not count in the comparison. The version number (`SEQUENCE`), all data for invitations and all unknown properties do. If the content differs, the write is refused with 403 and an error element of SyncBinder's own; `no-uid-conflict` of the standard is only for a conflict within the collection. `COPY` and `MOVE` follow the same rule. An object in two collections is one object: a change in one shows in both, with a new ETag in both, and a deletion removes it from that collection only.
- **News between instances.** An instance that commits a change tells the others through `NOTIFY` of PostgreSQL. That message is only a hint: each instance also reads the change counters regularly, so a lost one delays news and loses none.
- **Backup.** The whole installation with the means of PostgreSQL. A tenant, a person, a calendar or an address book can be exported and read in again as iCalendar and vCard through the administration.
- **Language and license.** Go and GPL-3.0-only, with the layout and tools of the sister projects.

### Chosen for milestone 2

These are technical choices too, not confirmed one by one.

**Shares**

- **Rights.** A calendar and an address book can be shared with a person or a group of Nauthilus, with the rights that JMAP names. Who has `mayShare` can share further, but nobody can give a right that they lack themselves, unless the other one already had it. The owner never stands in the list. SyncBinder accepts only a person that Nauthilus knows, and only a group that one of its users belongs to.
- **Who can find whom.** Nobody, unless the configuration permits it and a rule for the domain in the name of the account allows it. The configuration is the limit, because it is what the operator controls alone; the rules are in the database, so that a change over the administration counts at once for all instances. Two people of different domains need both rules. The rules are checked when somebody is looked for, when a share or a delegate is set, and again at each access, so that a share that they do not allow any more shows nothing. Somebody out of reach gets the same answer as somebody who does not exist, and counts as a wrong guess. A group is found by who belongs to it, and by others only if their rule goes for all domains. In the address book of the organization stand those whose rule goes for all domains, and only they read it: it is a list, so two domains that name each other are not enough. A room with a domain in its name is found by the people of that domain and by those whose rule names it, one without by everybody. Whoever may share something of somebody else sees among its shares only those whom they could find. Domains are compared in one form: small letters, ASCII for an international one, no dot at the end.
- **What others see.** Of a private event only when it takes place, of a secret one nothing, in searches, changes and notices too. The owner can let single persons, groups and delegates read what stands in private events, see below. What was there and changed before somebody could read in a calendar stays unknown to them. Name, color, order, alerts and personal notes of a shared calendar belong to each person who sees it.
- **Subscribed at once.** A new share is visible without further steps, where the draft recommends to leave that to the person. Most CalDAV programs have no way to switch it on. Who deletes a shared calendar in such a program hides it, and only a JMAP program brings it back.
- **Notices.** The notice of a share for a group describes the right that the group got. An event that moves between two calendars makes no notices of its removal and its creation for those who see both.
- **Delegates** have all rights to all calendars and address books of a person, except seeing details of private events and anything of secret ones. The owner appoints them, or the administration, and a delegate never does.
- **Free and busy times.** Over JMAP they are given to everybody who may see them in at least one calendar. Over CalDAV they come with milestone 3.

**In CalDAV and CardDAV**

- A shared calendar appears in the home of the person who got it, because programs look nowhere else. It is there with its rights as WebDAV privileges, and the extension of Apple's Calendar Server for shares names the owner. A share is never offered first and accepted later: it is there.
- That extension also lets the owner share a calendar, for reading or for writing, and names persons by their exact login. Finer rights that somebody has over JMAP stay as long as the kind does not change. If one of the named persons does not exist, nothing changes.
- The method `ACL` (RFC 3744) shares calendars and address books with persons, groups and everybody: to read free and busy times, to read, or to write. Entries that forbid something or mean everybody else are refused, as `DAV:acl-restrictions` announces.
- Nobody can move an event out of the calendar of somebody else, and what somebody else writes there with an organizer has to name the owner of the calendar as such. Both come from the extension for shares.
- The proxy extension for delegates is not offered.

**Links for people without an account**

- **A listener of its own** serves nothing but these addresses, for reading only, so that opening it to everybody opens nothing else. Without `links` in the configuration nobody can make one.
- **The address is the only protection**, as with every calendar that other programs subscribe to. It has 130 random bits, is told only to the owner, and stands neither in the log nor in what the administration lists. The database keeps it readable, because the owner can copy it again; it opens nothing that is not in the same database. A wrong address, one whose time is over and one that never existed get the same answer.
- **What is shown**: the events of the last year and all later ones. Either only when the owner is busy, or also title, place, description and whether the time is free. Private events only ever show their time, and secret ones and drafts do not appear. Participants, files, addresses of conferences, links, categories, notes and alerts are never shown, and of a place only its name, kind and coordinates. A link that only tells when the owner is busy does not tell when an event was changed. Identifiers are other ones for each link, and nobody can calculate them without its secret.
- Nothing is shown any more once the owner cannot log in, or is deleted.

**Persons in JMAP**

- The ID of a person is the stable identifier. A mail address cannot be one: RFC 8620 allows letters, digits, `-` and `_` only, and an address can pass to somebody else. Who has an identifier that JMAP does not allow can use CalDAV and CardDAV, and their shares do not appear in JMAP. An identifier that begins like that of a group or a room gets a prefix; if it is too long for that, the person has no ID for sharing.
- The Director can join the persons of two products only if both use the same ID. ShardPost has to run with `jmap.account_id: unique_user_id`. Up to 0.58.1 it gives persons the account name as ID even then, so `Principal` can become a shared type only with a later version.
- The state of the persons changes with what the user sees of them. Changes in the directory of persons with whom nothing is shared are not noticed.
- Persons are found by their exact name or address. Nobody can read a list of all people. The number of such questions is limited.

**Files in JMAP**

- What somebody uploads is for them alone until an event or a contact refers to it, even in the account of somebody else. It does not count for the quota of the account. Each person may have twenty files of the largest size waiting in an account. For more, the oldest ones go.

**Push**

- A subscription is bound to the login that made it: to the program for a token, to the password otherwise, of which only a keyed fingerprint is kept. It lives for seven days at most, and extending it needs a login. SyncBinder asks Nauthilus at most every hour whether the person still exists. A new push key ends all subscriptions.
- That is less than RFC 8620 demands (section 7.2): a subscription should end at once with the password or the token that made it. Nauthilus does not tell whether a certain password or token is still valid without showing it, and SyncBinder does not keep it. So news can go on for up to seven days after a password was revoked. They name changed types and alerts, and nothing can be read with them.
- The ID of a subscription comes from the server. Only a request that names the extension `https://nauthilus.org/ns/jmap/joined-subscriptions` may choose it, which the Director does to join two products.
- Whether invitations that arrive by mail are entered is a setting of each person. The extension `https://syncbinder.de/jmap/invitation-settings` has the object type `InvitationSettings` with `InvitationSettings/get` and `InvitationSettings/set`, for one object with the ID `singleton` and the property `addToCalendar` (true or false). It works like `VacationResponse` (RFC 8621, section 8), only in the account of the person and only if the operator does not ignore all invitations. A change is no news for push.
- Whether a person can share, and with whom, a program learns from the extension `https://syncbinder.de/jmap/sharing` of their own account: `mayShare`, and `domains` with the domains of the people that they can find, null for all.
- Who acts for a person is a setting of that person too. The extension `https://syncbinder.de/jmap/delegates` has the object type `DelegateSettings` with `/get` and `/set`, for one object with the ID `singleton`. Its property `delegates` has an object for each ID of a principal, with `mayReadPrivate` (true or false, false if missing). It works like the one for invitations, and is there for programs that may use both calendars and contacts. `maxDelegates` in the account says how many somebody can have. It is 0 if the rules for people allow none: then those who are there can only be dismissed.
- The extension `https://syncbinder.de/jmap/private-events` adds the right `mayReadPrivate` to `CalendarRights`: who has it reads what stands in private events, and still cannot change or delete them. Only the owner gives it. The draft (section 5.7) says that a server must not return those details to others, so both the right and the details are there only for a request that names the extension in `using`. A program that begins to name it has to read the account of the other person again, because the states are the same with and without it. CalDAV has no such rule, and shows the details to who has the right. Secret events stay hidden from everybody else.
- The extension `https://syncbinder.de/jmap/calendar-links` has the object type `CalendarLink` with `/get` and `/set`: an address under which people without an account read a calendar. It has `calendarId`, `name`, `showDetails` (false), `expires` (a UTC date or null), and from the server `created`, `lastUsed` and `url`. The owner can change the name, the details and the end. A new address needs a new link.
- The extension `https://syncbinder.de/jmap/calendar-subscriptions` has the object type `CalendarSubscription` with `/get` and `/set`, in the account of the person only: a calendar elsewhere that SyncBinder reads for them. A program creates one with `url` (https or webcal), and with `name` and `color` if it wants others than the calendar brings. SyncBinder reads the calendar at once, and refuses with the error `fetchFailed` and a `reason` if it cannot: `unreachable`, `notFound`, `accessDenied`, `serverError`, `notCalendar` or `tooLarge`. From the server come `accountId` and `calendarId` (where the events lie), `created`, `lastFetched` and `lastError` (one of these reasons, or null). Only `url` can change; an update that names it reads the calendar at once, even with the same address. `maxSubscriptions` in the account says how many somebody can have, and `subscriptionId` in the account of such a calendar which one it belongs to. A set is no transaction, because it asks other servers.
- Each subscription has an account of its own, which is shared with the person for reading. So its events never meet those of the person, even with the same UID, it has a quota of its own, and rights, colors, alerts and CalDAV work as for any calendar of somebody else. It counts in no availability unless the person wants that. Attendees, the organizer, alerts, `CLASS` and files inside an event are left out: they concern the people there. Changes there make no notices.
- A calendar is read again after an hour (configurable), later after failures, with `ETag` and `Last-Modified`. While that fails, what is there stays. Only what changed is written; the time of the request, which many servers write into each event, does not count. Events that cannot be read are left out, the others count. Whoever does not want to see the calendar any more (`isSubscribed`, or `DELETE` with CalDAV) ends the subscription.
- Whoever enters an address makes this server connect. So each connection, also after a redirect, goes to an address on the internet only, checked when it is made; https only, no proxy, at most five redirects, and limits for time and size. The answer to a program does not tell why an address is unreachable. An address can be a secret: it is in no log, and the administration does not show it.
- The extension `https://syncbinder.de/jmap/files` moves whole calendars and address books as files, because the drafts have only `CalendarEvent/parse`. `Calendar/export` and `AddressBook/export` take an `id` and answer with `type` and `text`, an iCalendar file (RFC 5545) or vCards (RFC 6350) with what the user sees. `Calendar/import` and `AddressBook/import` take an `id` and a `text`, and answer with the numbers `added` and `unchanged` and with `refused`, a list of `uid` and `reason`. What has the same UID there already stays as it is, so the same file can be read twice. What comes without a UID gets one from its text. An import sends no messages to attendees. It is the import of the administration, with the rights of the user.
- Messages go only to addresses on the internet, unless the operator names networks, and never to one that did not confirm the code. The code is sent once.
- With the Director in front, the mail store and SyncBinder need the same push key, because a program can subscribe with one key only, and each of the two sends a code of its own.
- `CalendarAlert` comes with milestone 3.

### Chosen for milestone 3

These are technical choices too, not confirmed one by one.

**Messages that go out**

- **One way for everybody.** People of the same organization get their messages by mail too, and ShardPost hands them back. So there is one way with one set of rules, and everybody has the mail as proof. SyncBinder recognizes what it sent itself by the ID of the message.
- **SwitchPost decides about the sender.** The sender is the calendar address of the person whose calendar it is, and SwitchPost checks that the account may use it. If a delegate acts, `SENT-BY` names them. Somebody without an address of their own sends nothing.
- **When.** Over JMAP a message goes out only if the program asks for it, over CalDAV always, as both standards want. Nobody is told about an event that is over. What a program may tell by itself (`SCHEDULE-AGENT=CLIENT`) is left to it.
- **The version number.** SyncBinder raises `SEQUENCE` if the program did not. Over CalDAV it does so when the time or the rule of a series changes, and then asks for new answers, and when somebody is taken out.
- **Addresses.** A mail names participants by mail addresses only (RFC 6047). Who has another calendar address is named by the mail address in the event, or left out of the mail if there is none.
- **Limits.** 1000 messages for one account in a day, and files up to 1 MiB in one mail. Larger ones stay out of the mail.

**Messages that come in**

- **ShardPost hands them over** through the administration of SyncBinder, with a token that is good for nothing else, after the mail has been delivered. What a script discarded, what lies in the junk mailbox and what goes to a public folder is not handed over. If SyncBinder does not answer, ShardPost tries again for three days, also after 401, 403 and 404, because an operator corrects those.
- **Who is believed.** `From` is only a claim. A message from outside counts only if the mail server in front found that it passes DMARC, and the address in `From` is the organizer for an invitation, or the participant for an answer. That somebody sends for another person (`SENT-BY`) is only a claim of the message and does not count. Everything else is left to the person who reads the mail.
- **Entered at once.** An invitation is entered into the default calendar, without an answer. The operator can switch that off for all (`invitations: ignore`), and otherwise each person for themselves. Changes and cancellations of events that are there are entered either way; a cancelled event stays and is marked. An older version or an older time stamp changes nothing.
- **Answers** change the state of the person who gave them, and the other participants are not told by mail.

**In CalDAV**

- Scheduling is automatic (RFC 6638). The inbox exists, because programs look for it, and it is always empty: messages are already entered.
- An attendee may change everything in their own copy, also the title or the time. The organizer hears of the answer only, and the next message of the organizer overwrites the rest. The standard would allow to refuse such changes, but programs then show errors for harmless ones.
- Free and busy times of others are given to those who may see them, as over JMAP. For everybody else the answer is `3.8`, and people outside get no request by mail.

**Alerts**

- An alert rings for the owner of the calendar and for everybody with whom it is shared, each with their own alerts, and never for an event that is cancelled or that they declined.
- It goes out as `CalendarAlert` in the event stream and by push. One with the action `email` is sent as a mail to the own address, and is then marked as acknowledged so that it goes out once.
- Alerts ring up to 400 days before the event and up to 35 days after it. Those further away stay stored and do not ring. One that is more than twelve hours late, for example after an outage, is left out. At most 60 alerts go to one person in an hour.
- Several instances share the work through the database, and each alert belongs to one of them.

### Chosen for milestone 4

These are technical choices too, not confirmed one by one.

**Task lists**

- **A kind of their own.** A task list holds tasks only and a calendar holds events only. CalDAV programs keep them apart the same way (`supported-calendar-component-set`), and a program that wants to create a list for both is refused. Every person gets a first task list.
- **Over JMAP too, since 0.4.0,** after version 07 of the draft from November 2026: lists, tasks, notices about changes by others, and `TaskAlert`. The draft may still change, and SyncBinder follows it then without keeping the older form. `jmap_tasks: false` switches it off, and CalDAV stays as it is. Alerts of tasks ring only while it is on.
- **Alerts.** One that depends on a start or a due time rings only if the task has that time, and none rings for a task that is completed or cancelled.
- **Strictness.** A task with both a length and a due time, with a length and no start, or due before it starts is refused, as RFC 5545 demands. One that is due at its start is accepted, against the letter of the standard, because common programs write that.
- **Time.** A task without a start can repeat by the time it is due. A task without any time belongs to every period that a program asks for.
- **Shares** work as for calendars, over the administration and the sharing extension in CalDAV.

**Rooms and equipment**

- **An account without a person.** A room has one calendar, a mail address that names it in invitations, and nobody can log in as it. The administration creates it. Everybody of the tenant sees when it is taken.
- **Booked by invitation.** Somebody invites the address of the room. The room answers within seconds: accepted if it is free, declined if not. No mail is sent for it, so the address needs no mailbox. Only people of the same tenant can book. The way to SwitchPost (`mail.switchpost`) must be set up all the same: without it SyncBinder invites nobody, so a room would not hear of an event either. A room shows when it is taken also for events that are secret, but not what for.
- **Series.** Conflicts are looked for up to three years ahead. A series that meets another booking in that time is declined as a whole.

**Address book of the organization**

- **From Nauthilus as it is.** SyncBinder asks Nauthilus for the names of all accounts and then for each of them. Both calls exist, and the answer for one person carries the attributes that Nauthilus is set up to return. The operator says which one is the name, the mail address or the telephone number. An addition to Nauthilus is not needed.
- **An address book like others.** It belongs to an account without a person and is shared for reading with all whose rule for people goes for all domains, so all programs show it over CardDAV and JMAP. It is off unless the operator switches it on, because then all of them can read the list of all people.
- **Kept up to date** every six hours by one instance. Only what differs is written. A failure, or an answer that knows less than half of the people it lists, changes nothing and is tried again after a few minutes.

**Import**

- **Files** in iCalendar and vCard are read in through the administration, for one calendar or address book at a time. That also covers systems that can only export, such as Exchange.
- **Other servers.** `syncbinderctl fetch` reads everything of one person from a server with CalDAV or CardDAV, with that person's name and password there, and writes it through the administration. It changes nothing on the other server, can be repeated, and sends no invitations. The password goes only over an encrypted connection and only to the domain that was named.

**Telemetry**

- **OpenTelemetry** over OTLP with HTTP, as in SwitchPost: metrics, traces and, if wanted, a copy of the log. It is off without an address of a collector. What waits is bounded, and what does not fit is dropped and counted, so a collector never holds up a request.
- **Traces** follow a request through the login, each JMAP method, the questions to PostgreSQL and the calls to Nauthilus and SwitchPost, which learn the trace. They name operations, tenants and results, never people or contents. Only a Director in front may continue a trace of its own; what a client sends is ignored.

### Where SyncBinder deviates from the standards

SyncBinder was compared with the standards that it uses line by line, and what differed was corrected. The following stays, on purpose.

| Standard | What it says | What SyncBinder does |
|---|---|---|
| WebDAV, RFC 4918, section 20.1 | Digest authentication must be supported | Basic over TLS and access tokens. Digest needs passwords that can be read, which Nauthilus does not keep. |
| WebDAV, RFC 4918 | `COPY` and `MOVE` of collections | Refused with 403. Objects can be copied and moved. |
| WebDAV, RFC 4918 | Unknown properties can be stored | On calendars and address books only, not on single objects. |
| iMIP, RFC 6047, section 3 | An implementation must support signing and encrypting with S/MIME | Not supported. What comes in is judged by DMARC. |
| iTIP, RFC 5546 | An organizer tells the others who answered | They are not told by mail, so that one answer does not cause many mails. Whoever gets a later change learns the state. |
| JMAP, RFC 8620, section 7.2 | A push subscription ends with the login that made it | At the latest after seven days, see milestone 2 |
| Sharing over CalDAV | The extension offers a share first and tells of it with notices | A share is there at once, and there are no notices over CalDAV |
| vCard 4.0, RFC 6350, section 6.4.1 | Telephone numbers should be URIs | They stay as the person wrote them, because contacts would change on their way otherwise |
| JMAP for tasks, draft 07, section 4.3 | A task that recurs has a start | Over JMAP it must have one. One that came over CalDAV with a due time only is kept, and can be changed otherwise. |
| JMAP for tasks, draft 07, section 3 | A list of somebody else begins without a subscription | It begins with one, as calendars do |
| JMAP for tasks, draft 07, section 4.10 | `Task/parse` may be offered | It is not |
| iCalendar, RFC 5545 | A task is due after its start | It may be due at its start, because common programs write that |

iCalendar cannot say everything that JSCalendar can. An event whose rule combines parts that RFC 5545 forbids, such as days of the month in a weekly rule, is therefore refused over JMAP too. An object with a key (`JSID`, `PROP-ID`) that is no valid one is refused as well, instead of getting another one in silence.

### Later

- **Full comparison with the OAuth draft.** Before its parts are switched on, its current version is compared line by line with Nauthilus, see 5.5.
- **Groups in Nauthilus.** Listing groups and their members, see 2.6. How a change of membership reaches SyncBinder.
- **Rooms for people outside.** An invitation from another organization would need a mailbox for the room and a sender for its answers.
- **Tasks in JMAP** as the finished standard has them, once there is one.
- **People who leave.** What happens to the calendars, shares and future events of a user whom Nauthilus no longer knows.
- **Gaps in the Director.** Which of them are closed there and which are solved in SyncBinder. [Section 6](#6-milestones) proposes the order.
- **Outlook add-in.** Not tested yet, in particular with shared calendars, invitations and task lists.
- **Large attachments.** In PostgreSQL, or later in Ceph.

## 5. Login

A design for decisions 13, 18 and 19. The facts were read in the source of Nauthilus 4.3.5, the Director (after 1.3.0), ShardPost 0.58.1 and SwitchPost 0.3.1. Nothing was tried.

### 5.1 The two ways

| | Access token | Password or app password |
|---|---|---|
| Sent as | `Authorization: Bearer` | `Authorization: Basic` |
| For | Programs that can open a browser for the login, with a second factor | All others, among them many CalDAV and CardDAV programs |
| Limited to calendars and contacts by | Scope | Area of the app password. The main password has no limit. |
| SyncBinder asks Nauthilus | Introspection ([RFC 7662](https://www.rfc-editor.org/rfc/rfc7662.html)), then an identity lookup without a password for its own protocol | A password check for its own protocol |

- The identity lookup gives account, groups and stable identifier the same way for both. The account of the token must be the one the lookup returns, as the Director checks. That is not enough: if an account name passes to another person, an old token of the former one would open the data of the new one. So the subject of the token (`sub`), which is the stable identifier at the time of the login, must also equal the one the lookup returns. A token without a person is refused. The Director gets the same check.
- SyncBinder hands a password on as it came and does not look at its form.
- An operator can switch off either way for each protocol. Refusing the main password and accepting app passwords only is a rule for Nauthilus, not for SyncBinder.
- The login never becomes part of a log, an error or a trace.

**Protocol names.** SyncBinder names `caldav`, `carddav` or `jmap-groupware` to Nauthilus. The last one is a name of its own because `jmap` belongs to mail: with one shared name, an app password for mail would open the calendars, and one for calendars the mail.

### 5.2 App passwords today

Nauthilus has app passwords since 4.3.5 (`server/docs/app_passwords.md`): random, recognized by their form, limited to areas, created with a second factor, each revocable alone. They bypass its password caches, and the browser login refuses them. An area is a configured list of protocol names. SyncBinder needs an area with its three names, which is configuration only.

**No cache.** A revoked app password must stop working at once, which is why Nauthilus does not cache it. SyncBinder does not cache a checked password either. The Director does so today, for 30 seconds unless configured otherwise. From 4.4.0 on Nauthilus says in its answer whether it may be cached, and both follow that. Today it cannot be switched off in the Director. It gets a setting that leaves passwords out of it, which is on for these entrances.

One gap concerns JMAP. The Director asks once, for `jmap`. A password for the calendar area alone is refused there. Until 4.4.0 a person who uses JMAP with an app password needs one for both areas. CalDAV and CardDAV are not affected.

### 5.3 The Director

| Part | Today | Needed |
|---|---|---|
| CalDAV and CardDAV | Not forwarded | Two trees, `/caldav/` and `/carddav/`, each with its own principals, so that the first part of the path decides the protocol. `/.well-known/caldav` and `/.well-known/carddav` redirect there without a login. |
| Finding the login server | Only its MCP endpoint serves RFC 9728 metadata. The JMAP listener sends a `Bearer` challenge without `resource_metadata`. | Metadata for every address below the entrances, and the reference to it in every 401. Served without a login. The public name of the server comes from configuration, never from a header of the request. |
| Resource of a token | One `required_resource` for each listener | For each entrance two: the common one of the whole server, and its own. A token for `/caldav/` is not good at `/carddav/` or for JMAP. |
| JMAP without mail | The session, methods of the core and the event stream always need the mail store | All three work without it if the login is not good for mail or the person has no mailbox. The session then comes from the products that remain. Nauthilus decides who has a mailbox: its search for the protocol `jmap` finds only such people, and the Director asks it for passwords and tokens alike. If the mail store fails or cannot open the account, that stays a temporary failure and never counts as "no mailbox". |
| Identity | Compares the account name of a token with the lookup. The introspection drops the subject. | Keeps account name and subject of a token as two separate values, and compares both, see 5.1 |
| Scope of a token | One `required_scope` for the JMAP listener | One set for each product. A request goes only to products whose scope the token has. Without the scope for mail, no call reaches the mail store. |
| App password | One protocol name for each check | Several, see 5.4 |
| Files | Every upload and download goes to the mail store | A download goes to the service whose prefix the ID has. An upload goes to the mail store, or to SyncBinder if the login is not good for mail or the person has no mailbox. SyncBinder fetches files of the mail store through a listener of the Director that knows no other products, as SwitchPost does. |

**One token, several entrances.** The metadata must name exactly the address the program asked for (RFC 9728, section 3.3), also for an address deep in a calendar. So the Director writes the metadata for each address when asked. Tokens exist only for the resources that are configured: the common one, `https://<host>/`, and the entrances. A program that follows only RFC 9728 and [RFC 8707](https://www.rfc-editor.org/rfc/rfc8707.html) and starts at an entrance (`/.well-known/jmap`, `/caldav/`, `/carddav/`) gets a token that is good there and nowhere else. If it starts deeper, it gets none and has to be given the entrance. A program that follows the draft takes the longest matching entry of the published list. Therefore only the common resource is published, and one token is enough for everything. The draft requires the list where a token without a resource is good for nothing (section 3.3.1), as it is here. So the list and the registration for such programs are switched on together.

**Checks stay double.** The Director decides where a request goes. SyncBinder checks resource and scope itself, by the same rule for each entrance, and does not rely on it. Programs that get their tokens without a resource are let in only with `without_resource: true`, by the rule that the Director calls `introspection_allowlist`: Nauthilus reports the token as active to the introspecting client, its only audience is the program itself, and it belongs to a person. A token for another resource stays refused. Behind a Director with that rule, SyncBinder needs it too. ShardPost and SwitchPost compare with one configured resource, so behind such a Director they need the common one, and a token for the JMAP entrance alone does not open the mail. If that is wanted, both need the second resource too.

### 5.4 Nauthilus 4.4.0

| Part | Today | Planned |
|---|---|---|
| Several readers of one resource | A resource has exactly one owner, and only the owner may introspect its tokens. Director, ShardPost, SwitchPost and SyncBinder would have to share one client and its secret. | A client may be named as reader of a resource (`token_introspection.reads`). It may introspect its tokens and nothing more. The owner still decides who may request the resource. |
| Published resources | The metadata of the login server has no `protected_resources` | The list from RFC 9728, section 4. Each resource has its own setting for being in it. Off by default. |
| App password for several products | A check names one protocol | A check may name further protocols. It succeeds if the password is good for at least one, and the answer lists those it is good for. The first protocol that the password is good for supplies the account and the attributes, so a person without a mailbox can log in although `jmap` finds nobody. Every further one is listed only if its own search finds the same account and the same stable identifier in the same tenant. If the password is good for none, the check fails as today. A search that fails for the moment is not an absence: the whole check then ends as a temporary failure. It counts as one attempt. A caller that names one protocol gets today's answer, so an older product never opens more than before. The answer also says whether it may be cached. |
| Registration for calendar and contacts programs | Open registration ([RFC 7591](https://www.rfc-editor.org/rfc/rfc7591.html)) exists, off by default, profile `mail-client-v1` | The scopes are configuration. A second profile covers what the draft asks beyond that, see below. |

**What depends on it.** The work on milestone 1 starts with 4.3.5. Until 4.4.0 the products can share one introspection client. JMAP with an app password for calendars alone needs the third part and the changes in the Director. It is part of milestone 1 and counts as finished only when it works with both.

**The second registration profile** (`open-client-v1`, off by default; the first profile keeps its behavior). The profile holds from registration to the last refresh: when a stored client is read, at the login, the consent, the exchange, the refresh and the introspection. A tenant has one profile for new registrations. Its access tokens live at least 10 minutes, as section 6.5 of the draft demands; a shorter setting is refused at the start. Clients that are registered already keep theirs. Today a stored client with another profile than the configured one counts as damaged, so this changes too: the profile for new registrations and the list of profiles that are still valid become two settings.

- Accepts `client_uri`, `logo_uri`, `tos_uri` and `policy_uri`, which the first refuses, although the draft wants programs to send them. They are bounded, escaped when shown, and never fetched by the server.
- Accepts redirect addresses with a private scheme that contains a dot, such as `com.example.app:/callback`, which programs on phones use. All rules of the draft for such addresses hold (section 4.2). The first allows loopback addresses only. The page for the login must then name that scheme in its `form-action` rule, for this request only, or the browser stops the redirect.
- Leaves out scopes that are not offered and names the granted ones in its answer, instead of refusing the registration.
- Does not require the scope `openid`, which the first does.
- Always asks for consent and says there that nobody has verified the program. `skip_consent` is not allowed with it.
- Forgives a lost answer when a refresh token is renewed. Today the old token is used up at once, and a repeated request revokes the login. With this profile a repeated request with the previous token gets the same new token until the new one, or the access token issued with it, is first used. After that the old rule applies. The time for it is limited as well. All conditions of section 6.4 of the draft hold.

**Later releases.** Listing groups and their members (2.6) is needed when somebody searches for a group in milestone 2. It becomes a new call with a scope of its own, limited to one tenant and answered in pages. The address book of the organization needs nothing new, see [milestone 4](#chosen-for-milestone-4).

### 5.5 Scope names

SyncBinder has a configured list of scope names that open calendars and one that opens contacts. The operator chooses the names. The names of the draft, `urn:ietf:params:oauth:scope:calendars` and `urn:ietf:params:oauth:scope:contacts`, are added to the lists when the draft is adopted; the syntax check in Nauthilus allows them. The one for mail belongs to ShardPost and SwitchPost.

What the draft asks and Nauthilus has: proof keys (PKCE) with `S256`, public clients, `iss` in the answer, metadata after RFC 8414, codes valid for 10 minutes, access tokens for registered programs of up to 15 minutes. It has no endpoint to revoke a token, which the draft leaves optional. The form of the error answers was not compared.

## 6. Milestones

| No. | Content | Needed in other products |
|---|---|---|
| 1 | Foundation: PostgreSQL, tenants, login with tokens and passwords through Nauthilus, a person's own calendars and address books over CalDAV, CardDAV and JMAP, with the free and busy times of one's own calendars, which CalDAV requires | The Director passes CalDAV and CardDAV on, serves the metadata of RFC 9728, checks scopes for each product, serves JMAP without a mailbox and finds the owner of a file, see 5.3. Nauthilus 4.4.0, see 5.4 |
| 2 | Working together: sharing, delegation, free and busy times | Shared accounts, free and busy times, notices about shares and web push in the Director, see 2.2. A share with a person or group works by exact name through Nauthilus today; searching for them needs an addition there, see 2.6 |
| 3 | Invitations and alerts by mail, `CalendarAlert` | `CalendarAlert` in the event stream and web push of the Director. Submission through SwitchPost. ShardPost passes incoming invitations, cancellations and answers on and fetches files of SyncBinder for a mail |
| 4 | Rooms, address book of the organization, task lists, import of existing data | Nothing: Nauthilus lists the accounts and describes each of them |

Free and busy times of others come over JMAP in milestone 2. The query for free and busy times within a calendar (RFC 4791, section 7.10) belongs to CalDAV itself and comes with milestone 1. CalDAV programs ask for the times of other people through the same feature that announces invitations ([RFC 6638](https://www.rfc-editor.org/rfc/rfc6638.html), section 5), so they get them with milestone 3.

The data model has tenants, shares and task lists in mind from milestone 1 on (decisions 5, 6 and 9), even where they are offered later.
