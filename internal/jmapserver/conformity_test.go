// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package jmapserver_test

import (
	"strings"
	"testing"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
)

// These tests follow what the standards demand of every server, mostly where a
// client is wrong.

func TestWrongArguments(t *testing.T) {
	f := newFixture(t)

	for _, c := range [][2]string{
		{"Calendar/get", `{"accountId":"a@example.org","ids":null}`},
		{"Calendar/get", `{"ids":["bad.id"]}`},
		{"Calendar/get", `{"ids":[null]}`},
		{"Calendar/set", `{"create":{"bad.key":{"name":"Team"}}}`},
		{"Calendar/set", `{"update":{"bad.id":{}}}`},
		{"Calendar/set", `{"update":{"a":null}}`},
		{"Calendar/set", `{"destroy":["bad.id"]}`},
		{"Calendar/set", `{"onDestroyRemoveEvents":null}`},
		{"CalendarEvent/parse", `{"blobIds":["bad.id"]}`},
		{"CalendarEvent/parse", `{}`},
		{"CalendarEvent/get", `{"ids":[],"reduceParticipants":null}`},
		{"CalendarEvent/get", `{"ids":[],"recurrenceOverridesBefore":"2029-01-01T00:00:00.000Z"}`},
		{"CalendarEvent/query", `{"filter":{"inCalendar":"bad.id"}}`},
		{"CalendarEvent/query", `{"filter":{"title":null}}`},
		{"ContactCard/query", `{"calculateTotal":null}`},
		{"ContactCard/query", `{"limit":9007199254740992}`},
		{"ContactCard/query", `{"position":9007199254740992}`},
		{"ContactCard/query", `{"anchor":"bad.id"}`},
		{"ContactCard/query", `{"sort":[{}]}`},
		{"ContactCard/query", `{"filter":{"operator":"AND"}}`},
		{"ContactCard/query", `{"filter":{"updatedAfter":"2026-01-01T10:00:00+01:00"}}`},
		{"ContactCard/copy", `{"fromAccountId":"bad.id","create":{}}`},
		{"Blob/copy", `{"fromAccountId":"eva"}`},
		{"ShareNotification/get", `{"ids":null,"properties":["notAProperty"]}`},
		{"CalendarEventNotification/get", `{"ids":null,"properties":["notAProperty"]}`},
	} {
		if got := f.call(c[0], c[1]).get("type"); got != "invalidArguments" {
			t.Errorf("%s %s: %v", c[0], c[1], got)
		}
	}

	f.call("ContactCard/query", `{"limit":9007199254740991}`).want("ids = []")
	f.call("CalendarEventNotification/get", `{"ids":null,"properties":["type","comment","isDraft"]}`).want("list = []")
}

func TestWrongRequests(t *testing.T) {
	f := newFixture(t)

	const using = `{"using":["urn:ietf:params:jmap:core"],`

	for body, want := range map[string]string{
		using + `"methodCalls":[],"createdIds":{"bad.key":"a"}}`:          "notRequest",
		using + `"methodCalls":[],"createdIds":{"a":"a@example.org"}}`:    "notRequest",
		using + `"methodCalls":[["Core/echo",{"x":"\uFFFF"},"a"]]}`:       "notJSON",
		using + `"methodCalls":[["Core/echo",{"x\uFDD0":1},"a"]]}`:        "notJSON",
		using + `"methodCalls":[["Core/echo",{"x":"\uD83F\uDFFE"},"a"]]}`: "notJSON",
	} {
		w := f.do("POST", "/jmap/api", body)
		if w.Code != 400 || !strings.Contains(w.Body.String(), want) || w.Header().Get("Content-Language") != "en" {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}

	f.call("Core/echo", `{"foo":1}`, "Core/echo", `{"#bar":{"resultOf":"0","name":"Core/echo"}}`).want(`type = "invalidResultReference"`)
	f.call("Core/echo", `{"foo":1}`, "Core/echo", `{"#bar":{"resultOf":"0","name":"Core/echo","path":""}}`).want("bar/foo = 1")
}

// The identifier of an account may be fine for CalDAV but not for JMAP.
func TestOtherIdentifiers(t *testing.T) {
	f := newFixture(t)
	eva := f.as("eva")

	for _, subject := range []string{"bad.id", "g_" + strings.Repeat("x", 253)} {
		u := f.as(subject)
		share(u, "eva")

		w := eva.do("GET", "/jmap/session", "")
		if has := strings.Contains(w.Body.String(), subject); has != groupware.ValidID(subject) {
			t.Errorf("the session has %s: %v", subject, has)
		}

		if got := eva.call("Principal/query", `{"accountId":"eva"}`).get("ids"); len(got.([]any)) != 1 {
			t.Error(got)
		}
	}

	eva.call("Calendar/get", `{"accountId":"bad.id","ids":null}`).want(`type = "invalidArguments"`)

	for n, want := range map[int]string{253: `"p_$"`, 254: "null"} {
		subject := "p_" + strings.Repeat("x", n-2)
		want = strings.ReplaceAll(want, "$", subject)

		if w := f.as(subject).do("GET", "/jmap/session", ""); !strings.Contains(w.Body.String(), `"currentUserPrincipalId":`+want) {
			t.Errorf("%d: %s", n, w.Body)
		}
	}
}

// share gives somebody the first calendar of the user.
func share(f *fixture, with string) {
	f.Helper()

	if err := f.s.Write(f.Context(), f.u, func(w *groupware.Writer) error {
		all, err := w.Collections(f.Context(), store.Calendar)
		if err != nil {
			return err
		}

		return w.Share(f.Context(), all[0], map[string]groupware.Rights{groupware.PrincipalOf(with): groupware.MayReadItems})
	}); err != nil {
		f.Fatal(err)
	}
}

func TestPrincipalState(t *testing.T) {
	f := newFixture(t)
	f.as("eva")

	f.call("Principal/query", `{}`).keep("q = queryState")
	f.call("Principal/get", `{"ids":null}`).keep("s = state")
	f.call("Principal/changes", `{"sinceState":"$s"}`).want("updated = []", `newState = "$s"`)

	share(f, "eva")

	f.call("Principal/query", `{}`).want(`ids = ["eva","max-1"]`)

	if f.call("Principal/query", `{}`).get("queryState") == f.vars["q"] || f.call("Principal/get", `{"ids":[]}`).get("state") == f.vars["s"] {
		t.Error("a state did not change")
	}

	f.call("Principal/changes", `{"sinceState":"$s"}`).want(`type = "cannotCalculateChanges"`)
	f.call("Principal/query", `{"filter":{"calendarAddress":"mailto:max@example.org"}}`).want(`ids = ["max-1"]`)

	w := f.do("POST", "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:principals"],"methodCalls":[["Principal/query",{"accountId":"max-1","filter":{"calendarAddress":"mailto:max@example.org"}},"a"]]}`)
	if !strings.Contains(w.Body.String(), "unsupportedFilter") {
		t.Error(w.Body)
	}
}

func TestSettings(t *testing.T) {
	f := newFixture(t)
	eva := f.as("eva")
	share(f, "eva")

	f.call("Calendar/get", `{"ids":null}`).keep("c = list/0/id")
	eva.call("Calendar/set", `{"accountId":"max-1","onSuccessSetIsDefault":"$c"}`).want("type = -", "updated = {}")

	f.call("Calendar/set", `{"create":{"a":{"name":"A","color":"notacolor"},"b":{"name":"B","color":"DarkSalmon"},"c":{"name":"C","color":"#abc"}}}`).
		want(`notCreated/a/properties = ["color"]`, "created/b/id = ?", "created/c/id = ?")

	event := `"calendarIds":{"$c":true},"title":"X","start":"2026-02-01T10:00:00","organizerCalendarAddress":"mailto:other@example.org",
		"participants":{"p":{"@type":"Participant","calendarAddress":"mailto:max@example.org"}}`
	f.call("CalendarEvent/set", `{"create":{"a":{`+event+`},"b":{`+event+`,"updated":"2026-01-01T00:00:00Z"},"c":{"calendarIds":{"$c":true},"title":"Y","start":"2026-02-01T10:00:00"}}}`).
		want(`notCreated/a/properties = ["updated"]`, "created/c/updated = ?", "created/b/updated = -").keep("e = created/b/id")
	f.call("CalendarEvent/get", `{"ids":["$e"]}`).want("list/0/isOrigin = false", `list/0/updated = "2026-01-01T00:00:00Z"`)
}

// Whether invitations are entered is one object in the account of the person.
func TestInvitationSettings(t *testing.T) {
	f := newFixture(t)
	eva := f.as("eva")
	share(f, "eva")

	f.more = `,"https://syncbinder.de/jmap/invitation-settings"`
	eva.more = f.more

	f.call("InvitationSettings/get", `{"ids":null}`).want(`type = "accountNotSupportedByMethod"`)

	f.u.Tenant.Enter = true
	eva.u.Tenant.Enter = true

	f.call("InvitationSettings/get", `{"ids":null}`).want(`list = [{"addToCalendar":true,"id":"singleton"}]`).keep("s = state")
	f.call("InvitationSettings/set", `{"ifInState":"$s","create":{"a":{}},"destroy":["singleton","other"],"update":{"singleton":{"addToCalendar":false},"other":{}}}`).
		want(`updated = {"singleton":null}`, `notCreated/a/type = "singleton"`, `notDestroyed/singleton/type = "singleton"`, `notDestroyed/other/type = "notFound"`, `notUpdated/other/type = "notFound"`, `oldState = "$s"`)
	f.call("InvitationSettings/get", `{"ids":["singleton","x"],"properties":["addToCalendar"]}`).want(`list = [{"addToCalendar":false,"id":"singleton"}]`, `notFound = ["x"]`)
	f.call("InvitationSettings/set", `{"ifInState":"$s","update":{"singleton":{"addToCalendar":true}}}`).want(`type = "stateMismatch"`)

	for _, bad := range []string{`{"addToCalendar":"no"}`, `{"other":true}`, `{"id":"x","addToCalendar":true}`} {
		f.call("InvitationSettings/set", `{"update":{"singleton":`+bad+`}}`).want(`notUpdated/singleton/type = "invalidProperties"`)
	}

	f.call("InvitationSettings/get", `{"ids":null}`).want("list/0/addToCalendar = false")
	eva.call("InvitationSettings/get", `{"accountId":"max-1","ids":null}`).want(`type = "accountNotSupportedByMethod"`)
	eva.call("InvitationSettings/get", `{"accountId":"eva","ids":null}`).want("list/0/addToCalendar = true")
}

// Files that nothing refers to make room for new ones, and are for those only
// who uploaded them.
func TestWaitingFiles(t *testing.T) {
	f := newFixture(t)
	f.u.Tenant.Limits.Bytes = 6

	first := upload(f, "aaaa")
	upload(f, "bb")
	third := upload(f, "cccc")

	for blob, want := range map[string]int{first: 404, third: 200} {
		if w := f.do("GET", "/jmap/download/max-1/"+blob+"/x", ""); w.Code != want {
			t.Errorf("%s: %d", blob, w.Code)
		}
	}

	f.u.Tenant.Limits.Bytes = 1 << 20
	f.call("Calendar/set", `{"create":{"c":{"name":"Team","shareWith":{"eva":{`+writing+`}}}}}`)

	eva := f.as("eva")
	f.call("Calendar/set", `{"create":{"c":{"name":"Team","shareWith":{"eva":{`+writing+`}}}}}`).want("notCreated = {}")

	blob := upload(eva, "of eva")
	if w := f.do("GET", "/jmap/download/max-1/"+blob+"/x", ""); w.Code != 404 {
		t.Error("the owner may read what somebody else uploaded:", w.Code)
	}
}

func upload(f *fixture, text string) string {
	f.Helper()

	w := f.do("POST", "/jmap/upload/max-1/", text, "Content-Type: text/plain")
	if w.Code != 201 {
		f.Fatal(w.Code, w.Body)
	}

	_, id, _ := strings.Cut(w.Body.String(), `"blobId":"`)
	id, _, _ = strings.Cut(id, `"`)

	return id
}
