// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package jmapserver_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/davserver"
	"github.com/croessner/syncbinder/internal/groupware"
)

const (
	delegatesURI = `,"https://syncbinder.de/jmap/delegates"`
	privateURI   = `,"https://syncbinder.de/jmap/private-events"`
	linksURI     = `,"https://syncbinder.de/jmap/calendar-links"`
)

// with is the same person with a program that knows more.
func (f *fixture) with(more string) *fixture {
	o := *f
	o.more = more

	return &o
}

const synthetic = `{"create":{
	"e":{"calendarIds":{"$c":true},"title":"Plan","description":"Text","start":"2026-02-01T10:00:00","timeZone":"Europe/Berlin","duration":"PT1H","mainLocationId":"2","locations":{"1":{"@type":"Location","name":"Annex"},"2":{"@type":"Location","name":"Room 1","example.org:key":"Door 4711","links":{"1":{"@type":"Link","href":"https://rooms.example.org/key"}}}},"links":{"1":{"@type":"Link","href":"https://files.example.org/x"}},"virtualLocations":{"1":{"@type":"VirtualLocation","uri":"https://meet.example.org/key"}},"alerts":{"1":{"@type":"Alert","trigger":{"@type":"OffsetTrigger","offset":"-PT5M"}}}},
	"p":{"calendarIds":{"$c":true},"title":"Doctor","privacy":"private","start":"2026-02-01T12:00:00","timeZone":"Europe/Berlin","duration":"PT1H"},
	"s":{"calendarIds":{"$c":true},"title":"Gift","privacy":"secret","start":"2026-02-01T14:00:00","timeZone":"Europe/Berlin","duration":"PT1H"},
	"f":{"calendarIds":{"$c":true},"title":"Vacant","freeBusyStatus":"free","start":"2026-02-01T16:00:00","timeZone":"Europe/Berlin","duration":"PT1H"},
	"r":{"calendarIds":{"$c":true},"title":"Weekly","start":"2026-02-02T10:00:00","timeZone":"Europe/Berlin","duration":"PT1H","recurrenceRule":{"@type":"RecurrenceRule","frequency":"weekly","count":4},"recurrenceOverrides":{"2026-02-09T10:00:00":{"title":"Moved","start":"2026-02-09T11:00:00"},"2026-02-16T10:00:00":{"freeBusyStatus":"free"},"2026-02-23T10:00:00":{"excluded":true}}},
	"o":{"calendarIds":{"$c":true},"title":"Mostly free","freeBusyStatus":"free","start":"2026-02-03T18:00:00","timeZone":"Europe/Berlin","duration":"PT1H","recurrenceRule":{"@type":"RecurrenceRule","frequency":"weekly","count":4},"recurrenceOverrides":{"2026-02-10T18:00:00":{"freeBusyStatus":"busy"}}}}}`

func TestPrivateEvents(t *testing.T) {
	f := newFixture(t)
	eva := f.as("eva")
	full, seeing := f.with(privateURI), eva.with(privateURI)

	at := `{"accountId":"max-1",`

	// Without the extension there is no such right.
	f.call("Calendar/set", `{"create":{"x":{"name":"X","shareWith":{"eva":{`+reading+`,"mayReadPrivate":true}}}}}`).want(`notCreated/x/properties = ["shareWith"]`)
	f.call("Calendar/set", `{"create":{"c":{"name":"Team","shareWith":{"eva":{`+writing+`,"mayShare":true}}}}}`).want("created/c/myRights/mayReadPrivate = -").keep("c = created/c/id")
	f.call("CalendarEvent/set", synthetic).want("notCreated = {}").keep("p = created/p/id", "s = created/s/id")

	full.call("Calendar/get", `{"ids":["$c"]}`).want("list/0/myRights/mayReadPrivate = true", "list/0/shareWith/eva/mayReadPrivate = false")
	seeing.call("CalendarEvent/get", at+`"ids":["$p","$s"]}`).want("list/0/title = -", `notFound = ["$s"]`).keep("before = state")

	// Who may share the calendar cannot give what the owner did not.
	seeing.call("Calendar/set", at+`"update":{"$c":{"shareWith/eva/mayReadPrivate":true}}}`).want(`notUpdated/$c/type = "forbidden"`)
	full.call("Calendar/set", `{"update":{"$c":{"shareWith/eva/mayReadPrivate":true}}}`).want("notUpdated = {}")

	seeing.call("CalendarEvent/get", at+`"ids":["$p","$s"]}`).want(`list/0/title = "Doctor"`, `notFound = ["$s"]`).keep("after = state")

	if f.vars["after"] == f.vars["before"] {
		t.Error("the state does not tell of the right")
	}

	seeing.call("CalendarEvent/query", at+`"filter":{"text":"doctor"}}`).want(`ids = ["$p"]`)
	seeing.call("Calendar/get", at+`"ids":["$c"]}`).want("list/0/myRights/mayReadPrivate = true")

	// The standard holds for a program that does not ask for more.
	eva.call("CalendarEvent/get", at+`"ids":["$p","$s"]}`).want("list/0/title = -", `list/0/privacy = "private"`, `notFound = ["$s"]`, `state = "$after"`)
	eva.call("CalendarEvent/query", at+`"filter":{"text":"doctor"}}`).want("ids = []")
	eva.call("Calendar/get", at+`"ids":["$c"]}`).want("list/0/myRights/mayReadPrivate = -", "list/0/myRights/mayReadItems = true")

	// Nobody else changes a private event.
	seeing.call("CalendarEvent/set", at+`"update":{"$p":{"title":"x"}}}`).want(`notUpdated/$p/type = "forbidden"`)
	seeing.call("CalendarEvent/set", at+`"destroy":["$p"]}`).want(`notDestroyed/$p/type = "forbidden"`)

	// The right survives a change by a program that does not know it, but not the
	// loss of what it needs.
	f.call("Calendar/set", `{"update":{"$c":{"shareWith/eva/mayDelete":false}}}`).want("notUpdated = {}")
	full.call("Calendar/get", `{"ids":["$c"]}`).want("list/0/shareWith/eva/mayReadPrivate = true", "list/0/shareWith/eva/mayDelete = false")
	f.call("Calendar/set", `{"update":{"$c":{"shareWith/eva":{"mayReadFreeBusy":true}}}}`).want("notUpdated = {}")
	full.call("Calendar/get", `{"ids":["$c"]}`).want("list/0/shareWith/eva/mayReadPrivate = false")

	// A file belongs to the event: who reads what stands there reads it too.
	blob := upload(f, "of the doctor")
	f.vars["blob"] = blob
	f.call("CalendarEvent/set", `{"update":{"$p":{"links":{"1":{"@type":"Link","rel":"enclosure","blobId":"$blob"}}}}}`).want("notUpdated = {}")
	full.call("Calendar/set", `{"update":{"$c":{"shareWith/eva":{`+reading+`}}}}`).want("notUpdated = {}")

	file := "/jmap/download/max-1/" + blob + "/x?accept=text/plain"
	if w := eva.do("GET", file, ""); w.Code != 404 {
		t.Error("the file of a private event:", w.Code)
	}

	f.deliver()

	news := func() int {
		s := eva.do("POST", "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:principals"],"methodCalls":[["ShareNotification/get",{"accountId":"eva","ids":null},"0"]]}`).Body.String()

		return strings.Count(s, `"changedBy"`)
	}

	// The standard has no word for this right, so there is no notice of it.
	before := news()

	full.call("Calendar/set", `{"update":{"$c":{"shareWith/eva/mayReadPrivate":true}}}`).want("notUpdated = {}")
	f.deliver()

	if after := news(); before == 0 || after != before {
		t.Error("notices:", before, after)
	}

	if w := eva.do("GET", file, ""); w.Code != 200 {
		t.Error("the file of an event that she may read:", w.Code)
	}

	// The notices are those of the standard.

	if s := eva.do("POST", "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:principals","urn:ietf:params:jmap:calendars"],"methodCalls":[["ShareNotification/get",{"accountId":"eva","ids":null},"0"]]}`).Body.String(); !strings.Contains(s, "mayReadItems") || strings.Contains(s, "mayReadPrivate") {
		t.Error(s)
	}
}

func TestDelegateSettings(t *testing.T) {
	f := newFixture(t)
	eva, tom := f.as("eva"), f.as("tom")
	own := f.with(delegatesURI)
	at := `{"accountId":"max-1",`

	f.call("DelegateSettings/get", `{"ids":null}`).want(`type = "unknownMethod"`)

	f.call("Calendar/get", `{"ids":null}`).keep("c = list/0/id")
	f.call("CalendarEvent/set", synthetic).want("notCreated = {}").keep("p = created/p/id", "s = created/s/id")

	own.call("DelegateSettings/get", `{"ids":null}`).want(`list = [{"delegates":{},"id":"singleton"}]`).keep("s0 = state")
	own.call("DelegateSettings/set", `{"ifInState":"$s0","create":{"a":{}},"destroy":["singleton","x"],"update":{"y":{},"singleton":{"delegates/eva":{}}}}`).
		want(`updated = {"singleton":null}`, `notCreated/a/type = "singleton"`, `notDestroyed/singleton/type = "singleton"`, `notDestroyed/x/type = "notFound"`, `notUpdated/y/type = "notFound"`)
	own.call("DelegateSettings/set", `{"ifInState":"$s0","update":{}}`).want(`type = "stateMismatch"`)

	for patch, wrong := range map[string]string{
		`{"delegates/nobody":{}}`:                "invalidProperties",
		`{"delegates/max-1":{}}`:                 "invalidProperties",
		`{"delegates/tom":true}`:                 "invalidProperties",
		`{"delegates/tom":{"mayReadPrivate":1}}`: "invalidProperties",
		`{"delegates/tom":{"mayDelete":true}}`:   "invalidProperties",
		`{"delegates":[]}`:                       "invalidProperties",
		`{"other":1}`:                            "invalidProperties",
		`{"id":"x"}`:                             "invalidProperties",
		`{"delegates/tom/mayReadPrivate":true}`:  "invalidPatch",
	} {
		own.call("DelegateSettings/set", `{"update":{"singleton":`+patch+`}}`).want(`notUpdated/singleton/type = "`+wrong+`"`, "updated = {}")
	}

	// Eva acts in everything, but private events stay what they are.
	seeing := eva.with(privateURI + delegatesURI)
	seeing.call("Calendar/get", at+`"ids":null}`).want(`list/0/id = "$c"`, "list/0/myRights/mayWriteAll = true", "list/0/myRights/mayReadPrivate = false")
	seeing.call("CalendarEvent/get", at+`"ids":["$p","$s"]}`).want("list/0/title = -", `notFound = ["$s"]`)
	seeing.call("DelegateSettings/get", at+`"ids":null}`).want(`type = "accountNotSupportedByMethod"`)
	seeing.call("DelegateSettings/set", at+`"update":{"singleton":{"delegates/tom":{}}}}`).want(`type = "accountNotSupportedByMethod"`)

	own.call("DelegateSettings/set", `{"update":{"singleton":{"delegates/eva/mayReadPrivate":true}}}`).want("notUpdated = {}")
	own.call("DelegateSettings/get", `{"ids":["singleton"]}`).want(`list = [{"delegates":{"eva":{"mayReadPrivate":true}},"id":"singleton"}]`)
	seeing.call("CalendarEvent/get", at+`"ids":["$p","$s"]}`).want(`list/0/title = "Doctor"`, `notFound = ["$s"]`)
	eva.call("CalendarEvent/get", at+`"ids":["$p","$s"]}`).want("list/0/title = -")
	seeing.call("CalendarEvent/set", at+`"update":{"$p":{"title":"x"}}}`).want(`notUpdated/$p/type = "forbidden"`)

	own.call("DelegateSettings/set", `{"update":{"singleton":{"delegates":{"tom":{}}}}}`).want("notUpdated = {}")
	eva.call("Calendar/get", at+`"ids":null}`).want(`type = "accountNotFound"`)
	tom.call("Calendar/get", at+`"ids":null}`).want(`list/0/id = "$c"`)
	own.call("DelegateSettings/set", `{"update":{"singleton":{"delegates":null}}}`).want("notUpdated = {}")
	tom.call("Calendar/get", at+`"ids":null}`).want(`type = "accountNotFound"`)
}

// feed reads what the address of a link shows, empty if nothing.
func (f *fixture) feed(url string) string {
	f.Helper()

	path, ok := strings.CutPrefix(url, "https://calendars.example.org")
	if !ok {
		f.Fatal(url)
	}

	l, u, err := f.s.Shown(f.Context(), f.u.Tenant, path)
	if errors.Is(err, groupware.ErrNotFound) {
		return ""
	} else if err != nil {
		f.Fatal(err)
	}

	var text string

	if err := f.s.Read(f.Context(), u, func(r *groupware.Reader) (err error) {
		text, err = davserver.Files{Service: f.s, ProdID: "-//Test//EN"}.Feed(context.Background(), r, l, "Belegt")

		return err
	}); err != nil {
		f.Fatal(err)
	}

	return text
}

func (f *fixture) shows(text string, there, missing []string) {
	f.Helper()

	for _, s := range there {
		if !strings.Contains(text, s) {
			f.Errorf("%q is missing in\n%s", s, text)
		}
	}

	for _, s := range missing {
		if strings.Contains(text, s) {
			f.Errorf("%q is in\n%s", s, text)
		}
	}
}

func TestCalendarLinks(t *testing.T) {
	f := newFixture(t)
	f.as("eva")

	own := f.with(linksURI)
	own.call("CalendarLink/get", `{"ids":null}`).want(`type = "accountNotSupportedByMethod"`)

	f.u.Tenant.Links = "https://calendars.example.org"

	f.call("Calendar/get", `{"ids":null}`).keep("c = list/0/id")
	f.call("CalendarEvent/set", synthetic).want("notCreated = {}").keep("e = created/e/id")
	f.call("AddressBook/get", `{"ids":null}`).keep("b = list/0/id")
	f.call("Calendar/set", `{"create":{"n":{"name":"Empty"}}}`).keep("b2 = created/n/id")

	own.call("CalendarLink/set", `{"create":{"a":{"calendarId":"$c","name":"Family"},"d":{"calendarId":"$c","showDetails":true,"expires":"2026-03-01T00:00:00Z"},
		"1":{"calendarId":"nothing"},"2":{"calendarId":"$b"},"3":{"calendarId":"$c","url":"x"},"4":{"calendarId":"$c","name":1},"5":{"calendarId":"$c","expires":"tomorrow"},"6":{"calendarId":"$c","other":true},"7":{}}}`).
		want("created/a/showDetails = false", "created/a/expires = null", `notCreated/1/properties = ["calendarId"]`, `notCreated/2/properties = ["calendarId"]`, `notCreated/3/properties = ["url"]`,
			`notCreated/4/properties = ["name"]`, `notCreated/5/properties = ["expires"]`, `notCreated/6/properties = ["other"]`, `notCreated/7/properties = ["calendarId"]`).
		keep("a = created/a/id", "d = created/d/id", "ua = created/a/url", "ud = created/d/url", "s = newState")
	own.call("CalendarLink/get", `{"ids":["$a"]}`).want(`list/0/name = "Family"`, `list/0/url = "$ua"`, "list/0/lastUsed = null", `state = "$s"`)

	// A time stays as exact as it is, and nothing both changes and ends.
	own.call("CalendarLink/set", `{"create":{"x":{"calendarId":"$b2","expires":"2099-01-01T12:00:00.75Z"}}}`).keep("x = created/x/id", "ux = created/x/url")
	f.shows(f.feed(f.vars["ux"]), []string{"BEGIN:VTIMEZONE", "TZID:Europe/Berlin", "X-WR-CALNAME:Max"}, []string{"VEVENT"})
	own.call("CalendarLink/set", `{"update":{"$x":{"name":"New"}}}`).want("notUpdated = {}")
	own.call("CalendarLink/get", `{"ids":["$x"]}`).want(`list/0/expires = "2099-01-01T12:00:00.75Z"`, `list/0/name = "New"`)
	own.call("CalendarLink/set", `{"update":{"$x":{"name":"Newer"}},"destroy":["$x"]}`).want("updated = {}", `notUpdated/$x/type = "willDestroy"`, `destroyed = ["$x"]`)

	busy, details := f.feed(f.vars["ua"]), f.feed(f.vars["ud"])

	// Only when the owner is busy.
	f.shows(busy, []string{"SUMMARY:Belegt", "DTSTART;TZID=Europe/Berlin:20260201T100000", "20260201T120000", "20260209T110000", "DTSTART;TZID=Europe/Berlin:20260210T180000", "RRULE:", "EXDATE", "X-WR-CALNAME:Max", "REFRESH-INTERVAL;VALUE=DURATION:PT1H"},
		[]string{"Plan", "Doctor", "Gift", "Vacant", "Weekly", "Moved", "Text", "Room 1", "files.example", "meet.example", "VALARM", "20260201T140000", "20260201T160000", "20260203T180000", "Mostly"})
	f.shows(details, []string{"SUMMARY:Plan", "DESCRIPTION:Text", ":Room 1", "SUMMARY:Belegt", "SUMMARY:Vacant", "SUMMARY:Weekly", "SUMMARY:Moved"},
		[]string{"Doctor", "Gift", "20260201T140000", "files.example", "meet.example", "VALARM", "4711", "rooms.example"})

	// The identifiers tell nothing, and differ.
	for _, text := range []string{busy, details} {
		if other := map[bool]string{true: busy, false: details}[text == details]; strings.Contains(other, line(text, "UID:")) {
			t.Error("the same identifier in two links")
		}
	}

	// The same text later, so that a program need not load it again.
	f.now = f.now.Add(time.Hour)

	if again := f.feed(f.vars["ua"]); again != busy {
		t.Errorf("another text without a change:\n%s\n%s", busy, again)
	}

	for _, url := range []string{f.vars["ua"] + "x", strings.Replace(f.vars["ua"], f.vars["a"], f.vars["d"], 1), "https://calendars.example.org/calendar-links/" + f.vars["a"], "https://calendars.example.org/calendar-links/x/y.ics", "https://calendars.example.org/"} {
		if f.feed(url) != "" {
			t.Errorf("%s shows something", url)
		}
	}

	own.call("CalendarLink/set", `{"ifInState":"$s","update":{"$a":{"showDetails":true,"name":null},"$d":{"calendarId":"x"},"nothing":{}}}`).
		want(`notUpdated/$d/properties = ["calendarId"]`, `notUpdated/nothing/type = "notFound"`)
	f.shows(f.feed(f.vars["ua"]), []string{"SUMMARY:Plan"}, []string{"Doctor", "Gift"})

	// It ends.
	f.now = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

	if f.feed(f.vars["ud"]) != "" {
		t.Error("a link shows something after its time")
	}

	own.call("CalendarLink/set", `{"destroy":["$a","nothing"]}`).want(`destroyed = ["$a"]`, `notDestroyed/nothing/type = "notFound"`)

	if f.feed(f.vars["ua"]) != "" {
		t.Error("a link shows something after its end")
	}

	// Nobody else has anything to do with them, and they end with the calendar.
	own.call("CalendarLink/set", `{"create":{"a":{"calendarId":"$c"}}}`).keep("ua = created/a/url")

	for range groupware.MaxLinks - 2 {
		own.call("CalendarLink/set", `{"create":{"a":{"calendarId":"$c"}}}`).want("notCreated = {}")
	}

	own.call("CalendarLink/set", `{"create":{"a":{"calendarId":"$c"}}}`).want(`notCreated/a/type = "overQuota"`)

	f.call("Calendar/set", `{"update":{"$c":{"shareWith":{"eva":{`+writing+`,"mayShare":true}}}}}`).want("notUpdated = {}")
	f.as("eva").with(linksURI).call("CalendarLink/get", `{"accountId":"max-1","ids":null}`).want(`type = "accountNotSupportedByMethod"`)
	f.call("Calendar/set", `{"create":{"n":{"name":"Next"}},"onDestroyRemoveEvents":true,"destroy":["$c"]}`).want(`destroyed = ["$c"]`)
	own.call("CalendarLink/get", `{"ids":null}`).want("list = []")

	if f.feed(f.vars["ua"]) != "" {
		t.Error("a link shows a calendar that is gone")
	}
}

func line(text, begin string) string {
	for l := range strings.SplitSeq(text, "\r\n") {
		if strings.HasPrefix(l, begin) {
			return l
		}
	}

	return "there is none"
}
