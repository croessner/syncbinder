# Milestones

The content of each milestone stands in the [architecture](../../ARCHITECTURE.md#6-milestones). This page says what is built and how it is tested.

| Milestone | State |
|---|---|
| 1 Foundation | Built and reviewed. Tried together with Nauthilus 4.4.0 and the Director 1.4.0. Apple Calendar and Apple Contacts work since 0.2.2; Thunderbird and DAVx5 have not been tried. |
| 2 Working together | Built and reviewed. Tried together with Nauthilus 4.4.0 and a Director after 1.4.0 that joins `Principal`, `ShareNotification` and `PushSubscription`. |
| 3 Invitations and alerts by mail | Built and reviewed. Tried together with a SwitchPost after 0.3.1 (`jmap.further_services`), a Director after 1.4.0 (`calendarAlert`) and the code of ShardPost after 0.58.1 that hands messages over (`calendar`) and fetches files (`jmap.file_service`). |
| 4 Rooms, address book of the organization, task lists, import | Built and reviewed, and all milestones were compared with the [standards](../../ARCHITECTURE.md#where-syncbinder-deviates-from-the-standards). Import was tried with SyncBinder itself as the other server, not yet with servers of other makers. |
