# SyncBinder architecture

Planning state of December 28, 2026. Nothing here is implemented.

[Decisions](#1-decisions) are made. [Facts](#2-facts) were checked on the date above against the named source. [Open questions](#4-open-questions) are not decided, and nothing in this document should be read as an answer to them.

## 1. Decisions

| No. | Decision | Reason | Status |
|---|---|---|---|
| 1 | SyncBinder is one product for calendars and contacts, separate from the mail store and the mail transport. | Each product owns its data. | Decided |
| 2 | It is reached over JMAP through the Nauthilus Director, which joins it with the other products to one JMAP session. | A client knows one server. | Decided |
| 3 | It speaks JMAP, CalDAV and CardDAV. JMAP is the core. | The calendar and contacts programs in common use speak only CalDAV and CardDAV today, see [clients](#23-clients). | Decided 2026-12-28 |
| 4 | It stores its data in PostgreSQL. | Events and contacts are many small records that are searched by time range and name. | Decided 2026-12-28, open to revision if reasons against it appear |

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
| Accounts | A calendar of a person who shares no mail with the user stays invisible. | The joined session has the accounts of the primary only. |
| Blobs | A contact photo or an event attachment kept by SyncBinder cannot be downloaded, and an upload lands in the mail store. | Upload, download and `Blob/*` go to the primary. |
| Free and busy times | `Principal/getAvailability` reaches the mail store, which does not know the calendars. `Principal` also needs a calendar entry in its `capabilities`. | One data type has one owner, and `Principal` belongs to the mail store. |
| Notices about shares | `ShareNotification` for calendars and address books has the same problem. | As above |
| Alerts | The event `calendarAlert`, which the draft makes mandatory (section 6.4), is dropped. | Of the stream of a service only state events are passed on. |
| Web push | No push to a sleeping device for calendars and contacts. | `PushSubscription` belongs to the primary and covers its types only. |
| CalDAV and CardDAV | Not reachable through the Director. | It forwards the JMAP paths and nothing else. |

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

When a client asks for it, the server itself must send invitations and answers ([JMAP for calendars](https://datatracker.ietf.org/doc/draft-ietf-jmap-calendars/), section 5.9.2). By mail that is iMIP ([RFC 6047](https://www.rfc-editor.org/rfc/rfc6047.html)). Refusing is allowed only with an error for the whole change.

## 3. Parts and their owners

This follows from the decisions and leaves the open questions aside.

| Part | Owner |
|---|---|
| Joining the JMAP sessions, dividing requests | Nauthilus Director |
| Login | Nauthilus |
| Calendars, events, address books, contacts | SyncBinder |
| Mail, mailboxes | ShardPost |
| Mail transport, submission | SwitchPost |

## 4. Open questions

- **Sharing.** Read or write, single persons or groups, acting for somebody else.
- **Invitations by mail.** Who sends them, and how an answer in the mailbox reaches the calendar.
- **Stored form.** JSCalendar and JSContact as the only form, or the original iCalendar and vCard text beside it, so that nothing a DAV client wrote is lost.
- **Tasks.** CalDAV programs such as Apple Reminders use them; JMAP has only a draft.
- **Import** of existing calendars and address books.
- **Login of CalDAV and CardDAV programs.** Which credentials they use, and the public address they connect to.
- **Gaps in the Director.** Which of them are closed there, which are solved in SyncBinder, and in what order.
- **First milestone.**
- **Large attachments.** In PostgreSQL, or later in Ceph.
- **License, language and program layout.** The sister projects are written in Go; neither is decided for SyncBinder.
