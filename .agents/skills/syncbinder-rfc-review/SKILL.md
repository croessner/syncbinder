---
name: syncbinder-rfc-review
description: Review SyncBinder protocol changes or designs against the applicable calendar, contacts and JMAP standards and derive wire-level acceptance cases. Use for JMAP, CalDAV, CardDAV, iCalendar, vCard, JSCalendar, JSContact, iTIP, iMIP and OAuth discovery.
---

# Review a protocol change

1. Identify the protocol, the actor, the object and its owner, and the trust boundary. Trace the relevant [architecture section](../../../ARCHITECTURE.md) to the implementation or design under review.
2. Check the RFC Editor record for updates, obsolescence and relevant errata. Cite the applicable section. Separate mandatory behavior, recommendations with exceptions, optional features and local policy. Pin Internet-Draft revisions and label them as drafts.
3. Derive an independent exchange with expected status, body and stored effect. Include a valid case and a boundary or negative case. Where relevant, vary the preconditions (`If-Match`, `ifInState`), the depth, the size and an interruption before and after the commit.
4. Check every value that crosses the border by the letter of the standard: the allowed characters and length of each ID, state, blob ID and creation ID ([RFC 8620, section 1.2](https://www.rfc-editor.org/rfc/rfc8620.html#section-1.2)), date forms, UTF-8, URI and `href` escaping, ETags, upper and lower case. For each ID, name where it comes from, whether anybody can put another kind of value there (a mail address is no JMAP ID), whether it stays the same when a name or address changes, and whether the sister products give the same one. A value that breaks the rule is refused, never passed on or silently changed.
5. Check the same object through the other protocols: what one writes, the others must show, and nothing may get lost on the way back.
6. Check what another person, another tenant and a token without the scope see. An error must not reveal what is hidden.
7. Report each discrepancy with its source section, observed or designed behavior, impact and smallest corrective test. Mark untested cases explicitly. A design review alone cannot establish runtime conformance.

## The whole server

Before a milestone is finished and before a release, go through each standard section by section, not only through the change. For every MUST, MUST NOT and REQUIRED note the code that fulfills it and the test that shows it. What is left out on purpose stands in the architecture with its reason. A discrepancy with a MUST holds the release up.
