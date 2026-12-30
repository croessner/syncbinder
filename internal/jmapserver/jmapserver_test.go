// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package jmapserver_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jmapserver"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/storetest"
)

type object = map[string]any

type fixture struct {
	*testing.T
	s    *groupware.Service
	u    *groupware.User
	srv  *jmapserver.Server
	vars map[string]string
	now  time.Time
	db   *pgxpool.Config
	// more are capabilities that a program names besides the usual ones.
	more string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	db := storetest.Config(t, false)

	st, err := store.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(st.Close)

	f := &fixture{T: t, db: db, s: groupware.New(st), vars: map[string]string{}, now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	f.s.Now = func() time.Time { return f.now }

	limits := groupware.DefaultLimits
	limits.FileBytes = 100_000

	f.u = &groupware.User{Subject: "max-1", Attribute: "uid", Name: "max@example.org", DisplayName: "Max", Calendars: true, Tasks: true, Contacts: true, Tenant: &groupware.Tenant{
		Name: "t", TimeZone: "Europe/Berlin", CalendarName: "Calendar", Tasks: true, TaskListName: "Tasks", AddressBookName: "Contacts", Limits: limits, People: groupware.People{Sharing: groupware.WholeTenant, Delegates: true},
	}}

	storetest.LetShare(t, st, "t")

	if err := f.s.Open(t.Context(), f.u, nil); err != nil {
		t.Fatal(err)
	}

	f.serve(nil)

	return f
}

func (f *fixture) serve(mail *jmapserver.MailStore) {
	f.srv = jmapserver.New(f.s, jmapserver.Options{PublicURL: "https://dav.example.org", Requests: 8, Streams: 10, StreamsEach: 2, Mail: mail, ProdID: "-//Test//EN", Log: slog.New(slog.NewTextHandler(f.Output(), nil))})
}

func (f *fixture) do(method, path, body string, headers ...string) *httptest.ResponseRecorder {
	f.Helper()

	r := httptest.NewRequestWithContext(f.Context(), method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Basic x")

	for _, h := range headers {
		name, value, _ := strings.Cut(h, ": ")
		r.Header.Set(name, value)
	}

	w := httptest.NewRecorder()
	f.srv.Serve(w, r, f.u)

	return w
}

// fill replaces $name by what was remembered.
func (f *fixture) fill(s string) string {
	names := jsobj.SortedKeys(f.vars)
	slices.Reverse(names) // the longer ones first

	for _, name := range names {
		s = strings.ReplaceAll(s, "$"+name, f.vars[name])
	}

	return s
}

// call sends method calls, given as name and arguments, and returns the
// arguments of the last response. Lines in want are "path = JSON"; the value
// "?" means any but none, and "-" none.
func (f *fixture) call(calls ...string) *result {
	f.Helper()

	var all []string

	for i := 0; i < len(calls); i += 2 {
		args := calls[i+1]
		if !strings.HasPrefix(calls[i], "PushSubscription") && !strings.Contains(args, `"accountId"`) {
			args = `{"accountId":"max-1",` + args[1:]
		}

		all = append(all, fmt.Sprintf(`[%q,%s,"%d"]`, calls[i], strings.ReplaceAll(args, ",}", "}"), i/2))
	}

	body := f.fill(`{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:calendars","urn:ietf:params:jmap:calendars:parse","urn:ietf:params:jmap:contacts","urn:ietf:params:jmap:principals","urn:ietf:params:jmap:principals:availability"` + f.more + `],"methodCalls":[` + strings.Join(all, ",") + `]}`)

	w := f.do("POST", "/jmap/api", body)
	if w.Code != http.StatusOK {
		f.Fatalf("status %d for %s: %s", w.Code, body, w.Body)
	}

	var out struct {
		MethodResponses [][]any `json:"methodResponses"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		f.Fatal(err)
	}

	last := out.MethodResponses[len(out.MethodResponses)-1]
	args, _ := last[1].(object)
	args["method"] = last[0]

	return &result{f, args}
}

type result struct {
	f    *fixture
	args object
}

func (r *result) get(path string) any {
	var v any = r.args

	for _, p := range jsobj.Path(path) {
		switch at := v.(type) {
		case object:
			v = at[p]
		case []any:
			i := 0
			if _, err := fmt.Sscan(p, &i); err != nil || i >= len(at) {
				return nil
			}

			v = at[i]
		default:
			return nil
		}
	}

	return v
}

func (r *result) want(lines ...string) *result {
	r.f.Helper()

	for _, line := range lines {
		path, text, _ := strings.Cut(r.f.fill(line), " = ")
		got := r.get(path)

		switch text {
		case "?":
			if got == nil {
				r.f.Errorf("no %s in %s", path, r)
			}

			continue
		case "-":
			if got != nil {
				r.f.Errorf("%s is %v", path, got)
			}

			continue
		}

		var wanted any
		if err := json.Unmarshal([]byte(text), &wanted); err != nil {
			r.f.Fatalf("%s: %v", line, err)
		}

		if !reflect.DeepEqual(got, wanted) {
			raw, _ := json.Marshal(got)
			r.f.Errorf("%s is %s, not %s, in %s", path, raw, text, r)
		}
	}

	return r
}

// keep remembers values as "name = path".
func (r *result) keep(lines ...string) *result {
	r.f.Helper()

	for _, line := range lines {
		name, path, _ := strings.Cut(line, " = ")

		s, ok := r.get(path).(string)
		if !ok {
			r.f.Fatalf("no %s in %s", path, r)
		}

		r.f.vars[name] = s
	}

	return r
}

func (r *result) String() string {
	raw, _ := json.MarshalIndent(r.args, "", " ")

	return string(raw)
}

func TestSession(t *testing.T) {
	f := newFixture(t)

	var s object

	w := f.do("GET", "/.well-known/jmap", "")
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil || w.Code != 200 {
		t.Fatal(w.Code, err)
	}

	(&result{f, s}).want(`primaryAccounts = {"https://syncbinder.de/jmap/delegates":"max-1","https://syncbinder.de/jmap/files":"max-1","https://syncbinder.de/jmap/private-events":"max-1","https://syncbinder.de/jmap/sharing":"max-1","urn:ietf:params:jmap:calendars":"max-1","urn:ietf:params:jmap:calendars:parse":"max-1","urn:ietf:params:jmap:contacts":"max-1","urn:ietf:params:jmap:principals":"max-1","urn:ietf:params:jmap:principals:availability":"max-1","urn:ietf:params:jmap:tasks":"max-1"}`,
		`accounts/max-1/accountCapabilities/urn:ietf:params:jmap:tasks/mayCreateTaskList = true`, `apiUrl = "https://dav.example.org/jmap/api"`, `capabilities/urn:ietf:params:jmap:calendars = {}`,
		`accounts/max-1/accountCapabilities/urn:ietf:params:jmap:calendars/minDateTime = "1900-01-01T00:00:00Z"`,
		`accounts/max-1/accountCapabilities/urn:ietf:params:jmap:contacts/mayCreateAddressBook = true`, `accounts/max-1/name = "max@example.org"`)

	for _, c := range []struct {
		method, path, body, header string
		status                     int
	}{
		{"GET", "/jmap/other", "", "", 404},
		{"GET", "/jmap/api", "", "", 405},
		{"POST", "/jmap/api", "{}", "Content-Type: text/plain", 400},
		{"POST", "/jmap/api", "{", "", 400},
		{"POST", "/jmap/api", `{"using":["urn:x"],"methodCalls":[]}`, "", 400},
		{"GET", "/jmap/eventsource", "", "", 400},
		{"GET", "/jmap/eventsource/", "", "", 400},
		{"POST", "/jmap/api/", "{", "", 400},
		{"GET", "/jmap/download/other/x/y", "", "", 404},
		{"GET", "/jmap/download/max-1/x/y", "", "", 404},
		{"POST", "/jmap/upload/other/", "x", "", 404},
	} {
		if w := f.do(c.method, c.path, c.body, c.header); w.Code != c.status {
			t.Errorf("%s %s: %d instead of %d", c.method, c.path, w.Code, c.status)
		}
	}

	f.call("Core/echo", `{"a":1}`).want(`method = "Core/echo"`, "a = 1")
	f.call("Email/get", `{}`).want(`method = "error"`, `type = "unknownMethod"`)
	f.call("Calendar/get", `{"accountId":"other"}`).want(`type = "accountNotFound"`)
	f.call("Calendar/get", `{"other":1}`).want(`type = "invalidArguments"`)
	f.call("CalendarEvent/copy", `{"fromAccountId":"b","create":{}}`).want(`type = "fromAccountNotFound"`)

	f.u.Contacts = false
	f.call("ContactCard/get", `{}`).want(`type = "accountNotSupportedByMethod"`)

	f.u.Subject = "a b"
	if w := f.do("GET", "/jmap/session", ""); w.Code != 403 {
		t.Error(w.Code)
	}
}

func TestCollections(t *testing.T) {
	f := newFixture(t)

	f.call("Calendar/get", `{}`).keep("old = state", "first = list/0/id").want(`list/0/name = "Calendar"`, `list/0/isDefault = true`, `list/0/myRights/mayDelete = true`, `list/0/myRights/mayShare = true`)
	f.call("Calendar/set", `{"ifInState":"$old","create":{"a":{"name":"Work","color":"red"}},"update":{"$first":{"name":"Home"}},"onSuccessSetIsDefault":"#a"}`).
		keep("new = newState", "a = created/a/id").
		want("notCreated = {}", "created/a/isDefault = true", "created/a/color = -", "created/a/sortOrder = 0", "updated/$first/isDefault = false")
	f.call("Calendar/get", `{"ids":["$a","x"],"properties":["name","color","isDefault"]}`).want(`list = [{"id":"$a","name":"Work","color":"red","isDefault":true}]`, `notFound = ["x"]`)
	f.call("Calendar/changes", `{"sinceState":"$old"}`).want(`created = ["$a"]`, `updated = ["$first"]`, `newState = "$new"`, "hasMoreChanges = false")
	f.call("Calendar/changes", `{"sinceState":"zzzzz"}`).want(`type = "cannotCalculateChanges"`)
	f.call("Calendar/set", `{"ifInState":"$old","destroy":["$a"]}`).want(`type = "stateMismatch"`)
	f.call("Calendar/set", `{"create":{"b":{"color":"red"},"c":{"name":"C","isDefault":true},"d":{"name":"D","shareWith":{"x":{"mayReadItems":true}}},"e":{"name":"E","strange":1}},"update":{"$a":{"myRights/mayDelete":false},"q":{}}}`).
		want(`notCreated/b/type = "invalidProperties"`, `notCreated/c/properties = ["isDefault"]`, `notCreated/d/properties = ["shareWith"]`, `notCreated/e/properties = ["strange"]`,
			`notUpdated/$a/properties = ["myRights"]`, `notUpdated/q/type = "notFound"`)
	f.call("Calendar/get", `{"properties":["nothing"]}`).want(`type = "invalidArguments"`)

	f.call("CalendarEvent/set", `{"create":{"e":{"calendarIds":{"$a":true},"title":"x","start":"2026-01-05T09:00:00"}}}`).want("created/e/id = ?")
	f.call("Calendar/set", `{"destroy":["$a"]}`).want(`notDestroyed/$a/type = "calendarHasEvent"`)
	f.call("Calendar/set", `{"destroy":["$a"],"onDestroyRemoveEvents":true}`).want(`destroyed = ["$a"]`)
	f.call("CalendarEvent/get", `{}`).want("list = []")
	f.call("Calendar/get", `{}`).want("list/0/isDefault = true", "list/1 = -")

	f.call("AddressBook/set", `{"create":{"a":{"name":"Friends"}}}`).keep("b = created/a/id")
	f.call("ContactCard/set", `{"create":{"e":{"addressBookIds":{"$b":true},"name":{"full":"A"}}}}`).want("created/e/id = ?")
	f.call("AddressBook/set", `{"destroy":["$b"]}`).want(`notDestroyed/$b/type = "addressBookHasContents"`)

	f.call("ParticipantIdentity/get", `{}`).keep("i = list/0/id", "s = state").want(`list/0/calendarAddress = "mailto:max@example.org"`, "list/0/isDefault = true", `list/0/name = "Max"`)
	f.call("ParticipantIdentity/changes", `{"sinceState":"$s"}`).want("created = []")
	f.call("ParticipantIdentity/set", `{"destroy":["$i"],"create":{"a":{}}}`).want(`notDestroyed/$i/type = "forbidden"`, `notCreated/a/type = "forbidden"`)
	f.call("CalendarEventNotification/get", `{}`).want("list = []")
	f.call("CalendarEventNotification/query", `{}`).want("ids = []", `queryState = ?`)
}

// One calendar is always the default one, whatever goes away at once.
func TestDestroySeveral(t *testing.T) {
	f := newFixture(t)
	f.call("Calendar/get", `{}`).keep("a = list/0/id")
	f.call("Calendar/set", `{"create":{"b":{"name":"B"},"c":{"name":"C"}}}`).keep("b = created/b/id", "c = created/c/id")
	f.call("Calendar/set", `{"destroy":["$a","$b"]}`).want("destroyed/1 = \"$b\"")
	f.call("Calendar/get", `{}`).want("list/0/id = \"$c\"", "list/0/isDefault = true", "list/1 = -")
}

func TestEvents(t *testing.T) {
	f := newFixture(t)
	f.call("Calendar/get", `{}`).keep("c = list/0/id")

	f.call("CalendarEvent/set", `{"create":{"e":{"calendarIds":{"$c":true},"title":"Weekly","start":"2026-01-05T09:00:00","timeZone":"Europe/Berlin","duration":"PT1H","description":null,
		"recurrenceRule":{"@type":"RecurrenceRule","frequency":"weekly"}}}}`).
		keep("e = created/e/id", "old = newState").
		want(`created/e/uid = ?`, `created/e/updated = "2026-01-02T03:04:05Z"`, `created/e/isOrigin = true`, "created/e/title = -", "created/e/isDraft = false")

	f.now = f.now.Add(time.Hour)

	f.call("CalendarEvent/set", `{"update":{"$e":{"title":"Every week"}}}`).want(`updated/$e = {"updated":"2026-01-02T04:04:05Z","sequence":1}`)
	f.call("CalendarEvent/set", `{"update":{"$e":{"color":"red"}}}`).want("notUpdated = {}", `updated/$e = -`)
	f.call("CalendarEvent/set", `{"update":{"$e":{"sequence":7,"title":"Weekly"}}}`).want("notUpdated = {}", `updated/$e = -`)
	f.call("CalendarEvent/get", `{"ids":["$e","$e_20260112T090000","$e_20260113T090000"],"properties":["title","start","sequence","baseEventId","recurrenceRule","recurrenceId","utcStart","utcEnd"]}`).
		want(`list/0/sequence = 7`, `list/0/utcStart = "2026-01-05T08:00:00Z"`, `list/1/id = "$e_20260112T090000"`, `list/1/baseEventId = "$e"`, `list/1/start = "2026-01-12T09:00:00"`,
			`list/1/recurrenceId = "2026-01-12T09:00:00"`, `list/1/utcEnd = "2026-01-12T09:00:00Z"`, `list/1/recurrenceRule = -`, `notFound = ["$e_20260113T090000"]`)
	f.call("CalendarEvent/get", `{"properties":["utcStart","recurrenceOverrides"]}`).want(`type = "invalidArguments"`)

	// Changes of single occurrences.
	f.call("CalendarEvent/set", `{"update":{"$e_20260112T090000":{"title":"Moved","utcStart":"2026-01-12T10:00:00Z"}},"destroy":["$e_20260119T090000"]}`).
		want(`updated/$e_20260112T090000/start = "2026-01-12T11:00:00"`, `destroyed = ["$e_20260119T090000"]`)
	f.call("CalendarEvent/set", `{"update":{"$e_20260112T090000":{"title":"Moved again","locations":{"l":{"@type":"Location","name":"A"}}}}}`).want("notUpdated = {}")
	f.call("CalendarEvent/set", `{"update":{"$e_20260112T090000":{"locations/l/name":"B"}}}`).want("notUpdated = {}")
	f.call("CalendarEvent/get", `{"ids":["$e","$e_20260119T090000"]}`).
		want(`list/0/recurrenceOverrides = {"2026-01-12T09:00:00":{"title":"Moved again","start":"2026-01-12T11:00:00","locations":{"l":{"@type":"Location","name":"B"}}},"2026-01-19T09:00:00":{"excluded":true}}`,
			`notFound = ["$e_20260119T090000"]`)
	f.call("CalendarEvent/get", `{"recurrenceOverridesBefore":"2026-01-15T00:00:00Z"}`).want(`list/0/recurrenceOverrides/2026-01-19T09:00:00 = -`, `list/0/recurrenceOverrides/2026-01-12T09:00:00 = ?`)
	f.call("CalendarEvent/set", `{"update":{"$e_20260112T090000":{"calendarIds":{"x":true}},"$e_20260113T090000":{"title":"x"},"$e":{"recurrenceOverrides/2026-01-26T09:00:00":{"isDraft":true}}}}`).
		want(`notUpdated/$e_20260112T090000/properties = ["calendarIds"]`, `notUpdated/$e_20260113T090000/type = "notFound"`, `notUpdated/$e/properties = ["recurrenceOverrides"]`)

	// What the server refuses.
	f.call("CalendarEvent/set", `{"create":{"a":{"calendarIds":{"$c":true},"start":"2026-01-05T09:00:00","uid":"u","timeZone":"Nowhere"},
		"b":{"calendarIds":{"$c":true},"start":"2026-01-05T09:00:00","utcStart":"2026-01-05T09:00:00Z"},
		"c":{"calendarIds":{},"start":"2026-01-05T09:00:00"},"d":{"calendarIds":{"$c":true},"start":"2026-01-05T09:00:00","method":"request"},
		"e":{"calendarIds":{"$c":true},"start":"2026-01-05T09:00:00","id":"x"},
		"f":{"calendarIds":{"$c":true},"start":"2026-01-05T09:00:00","isDraft":1}},
		"update":{"$e":{"isDraft":true},"none":{}},"destroy":["none"]}`).
		want(`notCreated/a/properties = ["timeZone"]`, `notCreated/b/type = "invalidProperties"`, `notCreated/c/properties = ["calendarIds"]`, `notCreated/d/properties = ["method"]`,
			`notCreated/e/properties = ["id"]`, `notCreated/f/properties = ["isDraft"]`, `notUpdated/$e/properties = ["isDraft"]`, `notUpdated/none/type = "notFound"`, `notDestroyed/none/type = "notFound"`)

	// A time in UTC, participants, and the same uid twice.
	f.call("CalendarEvent/set", `{"create":{"a":{"calendarIds":{"$c":true},"uid":"u","utcStart":"2026-02-05T09:00:00Z","utcEnd":"2026-02-05T09:30:00Z",
		"participants":{"p":{"@type":"Participant","calendarAddress":"mailto:eva@example.org"}}}}}`).
		keep("a = created/a/id").
		want(`created/a/timeZone = "Etc/UTC"`, `created/a/start = "2026-02-05T09:00:00"`, `created/a/duration = "PT30M"`, `created/a/organizerCalendarAddress = "mailto:max@example.org"`)
	f.call("CalendarEvent/set", `{"create":{"a":{"calendarIds":{"$c":true},"uid":"u","start":"2026-02-05T09:00:00"}}}`).want(`notCreated/a/type = "alreadyExists"`, `notCreated/a/existingId = "$a"`)
	f.call("CalendarEvent/set", `{"sendSchedulingMessages":true,"destroy":["$a"],"update":{"$e":{"title":"y"}}}`).want(`notDestroyed/$a/type = "noSupportedScheduleMethods"`, `updated/$e = ?`)
	f.call("CalendarEvent/get", `{"ids":["$a"],"reduceParticipants":true}`).want("list/0/participants = {}")

	f.call("CalendarEvent/changes", `{"sinceState":"$old"}`).want(`created = ["$a"]`, `updated = ["$e"]`)
	f.call("CalendarEvent/changes", `{"sinceState":"$old","maxChanges":1}`).want("hasMoreChanges = true")
	f.call("CalendarEvent/set", `{"destroy":["$a","$e"]}`).want(`destroyed = ["$a","$e"]`)

	// A calendar and an event in it in one request.
	f.call("Calendar/set", `{"create":{"n":{"name":"N","timeZone":"America/New_York"}}}`, "CalendarEvent/set", `{"create":{"x":{"calendarIds":{"#n":true},"utcStart":"2026-07-01T16:00:00Z"}}}`).
		want(`created/x/timeZone = "America/New_York"`, `created/x/start = "2026-07-01T12:00:00"`)
	f.call("CalendarEvent/query", `{}`, "CalendarEvent/get", `{"#ids":{"resultOf":"0","name":"CalendarEvent/query","path":"/ids"}}`).want("list/0/id = ?")
}

func TestQueryEvents(t *testing.T) {
	f := newFixture(t)
	f.call("Calendar/get", `{}`).keep("c = list/0/id")
	f.call("CalendarEvent/set", `{"create":{
		"w":{"calendarIds":{"$c":true},"title":"Weekly meeting","uid":"w","start":"2026-01-05T09:00:00","timeZone":"Europe/Berlin","duration":"PT1H","recurrenceRule":{"@type":"RecurrenceRule","frequency":"weekly"},
			"recurrenceOverrides":{"2026-01-12T09:00:00":{"title":"Party"}}},
		"d":{"calendarIds":{"$c":true},"title":"Day off","uid":"d","start":"2026-01-12T00:00:00","duration":"P1D","showWithoutTime":true,"locations":{"l":{"@type":"Location","name":"Köln"}}}}}`).
		keep("w = created/w/id", "d = created/d/id")

	f.call("CalendarEvent/query", `{"sort":[{"property":"start"}],"calculateTotal":true}`).want(`ids = ["$w","$d"]`, "total = 2", "position = 0").keep("q = queryState")
	f.call("CalendarEvent/query", `{"sort":[{"property":"start","isAscending":false}],"limit":1}`).want(`ids = ["$d"]`)
	f.call("CalendarEvent/query", `{"sort":[{"property":"start"}],"anchor":"$d","anchorOffset":-1,"limit":1}`).want(`ids = ["$w"]`)
	f.call("CalendarEvent/query", `{"anchor":"x"}`).want(`type = "anchorNotFound"`)
	f.call("CalendarEvent/query", `{"position":-1,"sort":[{"property":"start"}]}`).want(`ids = ["$d"]`, "position = 1")
	f.call("CalendarEvent/query", `{"filter":{"text":"party"}}`).want(`ids = ["$w"]`)
	f.call("CalendarEvent/query", `{"filter":{"title":"party weekly"}}`).want(`ids = []`)
	f.call("CalendarEvent/query", `{"filter":{"operator":"AND","conditions":[{"title":"party"},{"title":"weekly"}]}}`).want(`ids = ["$w"]`)
	f.call("CalendarEvent/query", `{"filter":{"text":"%"}}`).want(`ids = []`)
	f.call("CalendarEvent/query", `{"filter":{"title":"meeting week"}}`).want(`ids = ["$w"]`)
	f.call("CalendarEvent/query", `{"filter":{"title":"\"meeting week\""}}`).want(`ids = []`)
	f.call("CalendarEvent/query", `{"filter":{"location":"KÖLN"}}`).want(`ids = ["$d"]`)
	f.call("CalendarEvent/query", `{"filter":{"operator":"NOT","conditions":[{"uid":"w"},{"title":"x"}]}}`).want(`ids = ["$d"]`)
	f.call("CalendarEvent/query", `{"filter":{"operator":"OR","conditions":[{"uid":"w"},{"title":"x"}]}}`).want(`ids = ["$w"]`)
	f.call("CalendarEvent/query", `{"filter":{"operator":"AND","conditions":[{"uid":"w"},{"title":"day"}]}}`).want(`ids = []`)
	f.call("CalendarEvent/query", `{"filter":{"inCalendar":"x"}}`).want(`ids = []`)
	f.call("CalendarEvent/query", `{"filter":{"kind":"x"}}`).want(`type = "unsupportedFilter"`)
	f.call("CalendarEvent/query", `{"sort":[{"property":"title"}]}`).want(`type = "unsupportedSort"`)
	f.call("CalendarEvent/query", `{"filter":{"after":"2026-01-06T00:00:00","before":"2026-01-11T00:00:00"}}`).want(`ids = []`)
	f.call("CalendarEvent/query", `{"filter":{"after":"2031-01-06T00:00:00"}}`).want(`ids = ["$w"]`)
	f.call("CalendarEvent/query", `{"timeZone":"Europe/Berlin","expandRecurrences":true,"sort":[{"property":"start"}],"filter":{"after":"2026-01-12T00:00:00","before":"2026-01-20T00:00:00"}}`).
		want(`ids = ["$d","$w_20260112T090000","$w_20260119T090000"]`).keep("x = queryState")
	f.call("CalendarEvent/query", `{"expandRecurrences":true,"filter":{"title":"party","after":"2026-01-01T00:00:00","before":"2026-02-20T00:00:00"}}`).want(`ids = ["$w_20260112T090000"]`)
	f.call("CalendarEvent/query", `{"expandRecurrences":true,"filter":{"after":"2026-01-01T00:00:00"}}`).want(`type = "invalidArguments"`)
	f.call("CalendarEvent/query", `{"expandRecurrences":true,"filter":{"after":"2026-01-01T00:00:00","before":"2096-01-01T00:00:00"}}`).want(`type = "expandDurationTooLarge"`)

	f.call("CalendarEvent/set", `{"update":{"$d":{"title":"Free"}},"create":{"n":{"calendarIds":{"$c":true},"title":"New","start":"2026-01-01T00:00:00"}}}`).keep("n = created/n/id")
	f.call("CalendarEvent/queryChanges", `{"sinceQueryState":"$q","sort":[{"property":"start"}]}`).
		want(`added = [{"id":"$n","index":0},{"id":"$d","index":2}]`).want("removed/1 = ?", "removed/2 = -")
	f.call("CalendarEvent/queryChanges", `{"sinceQueryState":"$q","maxChanges":1}`).want(`type = "tooManyChanges"`)
	f.call("CalendarEvent/queryChanges", `{"sinceQueryState":"1.other"}`).want(`type = "cannotCalculateChanges"`)
	f.call("CalendarEvent/queryChanges", `{"sinceQueryState":"$x","expandRecurrences":true,"filter":{"after":"2026-01-12T00:00:00","before":"2026-01-20T00:00:00"}}`).want(`type = "cannotCalculateChanges"`)
}

func TestContacts(t *testing.T) {
	f := newFixture(t)
	f.call("AddressBook/get", `{}`).keep("b = list/0/id")
	f.call("ContactCard/set", `{"create":{
		"a":{"addressBookIds":{"$b":true},"name":{"components":[{"kind":"given","value":"Eva"},{"kind":"surname","value":"Zimmer"}]},"emails":{"e":{"address":"eva@example.org"}}},
		"b":{"addressBookIds":{"$b":true},"uid":"g","kind":"group","name":{"full":"Team"},"members":{"m":true}},
		"c":{"addressBookIds":{"$b":true},"name":{"full":"X"},"media":{"p":{"kind":"photo","uri":"data:image/png;base64,iVBORw0KGgo="}}},
		"d":{"addressBookIds":{"x":true},"name":{"full":"X"}}}}`).
		keep("a = created/a/id", "g = created/b/id", "p = created/c/id", "blob = created/c/media/p/blobId", "s = newState").
		want(`created/a/uid = ?`, `created/a/version = ?`, `created/b/uid = -`, `created/c/media/p/uri = -`, `created/c/media/p/mediaType = "image/png"`, `notCreated/d/properties = ["addressBookIds"]`)

	w := f.do("GET", f.fill("/jmap/download/max-1/$blob/pic.png?accept=image%2Fpng"), "")
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || !strings.HasPrefix(w.Body.String(), "\x89PNG") || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Error(w.Code, w.Header())
	}

	f.now = f.now.Add(time.Hour)
	f.call("ContactCard/set", `{"update":{"$a":{"emails/e/address":"eva@example.net"}}}`).want(`updated/$a = {"updated":"2026-01-02T04:04:05Z"}`)
	f.call("ContactCard/get", `{"ids":["$a"],"properties":["emails","addressBookIds"]}`).want(`list = [{"id":"$a","addressBookIds":{"$b":true},"emails":{"e":{"address":"eva@example.net"}}}]`)
	f.call("ContactCard/changes", `{"sinceState":"$s"}`).want(`updated = ["$a"]`)

	for filter, want := range map[string]string{
		`{"text":"eva example.net"}`: `["$a"]`, `{"name/surname":"zim"}`: `["$a"]`, `{"name/given":"zim"}`: `[]`, `{"name":"\"eva zimmer\""}`: `["$a"]`,
		`{"kind":"group"}`: `["$g"]`, `{"hasMember":"m"}`: `["$g"]`, `{"uid":"g"}`: `["$g"]`, `{"updatedAfter":"2026-01-02T04:00:00Z"}`: `["$a"]`,
		`{"email":"example.net","inAddressBook":"$b"}`: `["$a"]`, `{"inAddressBook":"x"}`: `[]`,
	} {
		f.call("ContactCard/query", `{"filter":`+filter+`}`).want("ids = " + want)
	}

	// A property that means something for events only.
	f.call("ContactCard/set", `{"create":{"o":{"addressBookIds":{"$b":true},"name":{"full":"Odd"},"recurrenceOverrides":{"2026-01-01T00:00:00":{}}}}}`).keep("o = created/o/id")
	f.call("ContactCard/query", `{"filter":{"text":"odd"}}`).want(`ids = ["$o"]`)
	f.call("ContactCard/set", `{"destroy":["$o"]}`).want(`destroyed = ["$o"]`)

	f.call("ContactCard/query", `{"sort":[{"property":"name/surname","isAscending":false},{"property":"updated"}]}`).want(`ids/0 = "$a"`)
	f.call("ContactCard/query", `{"filter":{"other":"x"}}`).want(`type = "unsupportedFilter"`)

	f.u.Contacts = false
	if w := f.do("GET", f.fill("/jmap/download/max-1/$blob/x"), ""); w.Code != 404 {
		t.Error("a login for calendars reads the photo of a contact")
	}
}

func TestFiles(t *testing.T) {
	f := newFixture(t)
	f.call("Calendar/get", `{}`).keep("c = list/0/id")

	upload := func(body string) *result {
		w := f.do("POST", "/jmap/upload/max-1/", body, "Content-Type: text/calendar; charset=utf-8")
		if w.Code != 201 {
			t.Fatal(w.Code, w.Body)
		}

		out := object{}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}

		return &result{f, out}
	}

	if w := f.do("POST", "/jmap/upload/max-1/", strings.Repeat("x", 100_001)); w.Code != 413 {
		t.Error(w.Code)
	}

	event := "BEGIN:VEVENT\nUID:%s\nDTSTAMP:20260101T000000Z\nDTSTART:20260105T090000Z\nSUMMARY:Hi\nEND:VEVENT\n"
	upload("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:x\nMETHOD:REQUEST\n" + fmt.Sprintf(event, "a") + fmt.Sprintf(event, "b") + "BEGIN:VTODO\nUID:c\nEND:VTODO\nEND:VCALENDAR\n").
		keep("ics = blobId").want(`type = "text/calendar; charset=utf-8"`)
	upload("nothing").keep("bad = blobId")
	f.call("CalendarEvent/parse", `{"blobIds":["$ics","$bad","none"]}`).
		want(`parsed/$ics/0/uid = "a"`, `parsed/$ics/1/uid = "b"`, `parsed/$ics/0/method = "request"`, `parsed/$ics/0/title = "Hi"`, `notParsable = ["$bad"]`, `notFound = ["none"]`)
	f.call("CalendarEvent/parse", `{"blobIds":["$ics"],"properties":["id","title"]}`).want(`parsed/$ics/0 = {"id":null,"title":"Hi"}`)

	link := `{"create":{"e":{"calendarIds":{"$c":true},"start":"2026-01-05T09:00:00","links":{"l":{"@type":"Link","blobId":"%s"}}}}}`
	f.call("CalendarEvent/set", fmt.Sprintf(link, "$ics")).want(`created/e/links/l/contentType = "text/calendar; charset=utf-8"`)
	f.call("CalendarEvent/set", fmt.Sprintf(link, "M1")).want(`notCreated/e/properties = ["links"]`)

	// Files of the mail store.
	mail := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Basic x" {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		switch r.URL.Path {
		case "/jmap/session":
			_, _ = w.Write([]byte(`{"primaryAccounts":{"urn:ietf:params:jmap:mail":"m"},"downloadUrl":"https://elsewhere.example/d/{accountId}/{blobId}/{name}?t={type}"}`))
		case "/d/m/M1/file":
			_, _ = w.Write([]byte("%PDF-1.7"))
		case "/d/m/M3/file":
			_, _ = w.Write(make([]byte, 100_001))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mail.Close()

	client, _ := mail.Client().Transport.(*http.Transport)

	m, err := jmapserver.NewMailStore(mail.URL+"/jmap/session", client.TLSClientConfig, time.Second)
	if err != nil {
		t.Fatal(err)
	}

	f.serve(m)
	f.call("CalendarEvent/set", fmt.Sprintf(link, "M1")).want(`created/e/links/l/contentType = "application/pdf"`, `created/e/links/l/blobId = ?`)
	f.call("CalendarEvent/set", fmt.Sprintf(link, "M2")).want(`notCreated/e/properties = ["links"]`)
	f.call("CalendarEvent/set", fmt.Sprintf(link, "M3")).want(`notCreated/e/type = "tooLarge"`)
	mail.Close()
	f.call("CalendarEvent/set", fmt.Sprintf(link, "M1")).want(`type = "serverUnavailable"`)
}

// ring lets an alert of the user ring.
func (f *fixture) ring(id string) {
	f.Helper()

	st := f.s.Store
	if err := st.StirClocks(f.Context(), f.u.Tenant.Name, []int64{f.u.Account}); err != nil {
		f.Fatal(err)
	}

	f.sql("UPDATE clocks SET due = now()")

	all, err := st.TakeClocks(f.Context(), f.u.Tenant.Name, time.Minute, 1)
	if err != nil || len(all) != 1 {
		f.Fatal(all, err)
	}

	r := store.Ring{Shown: []string{`{"alertId":"` + id + `"}`}, Next: time.Now().Add(time.Hour)}
	if err := st.PutClock(f.Context(), f.u.Tenant.Name, all[0], r); err != nil {
		f.Fatal(err)
	}

	if err := st.PutClock(f.Context(), f.u.Tenant.Name, all[0], r); !errors.Is(err, store.ErrNotFound) {
		f.Error("rings twice:", err)
	}
}

func TestEventSource(t *testing.T) {
	f := newFixture(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.srv.Serve(w, r, f.u) }))

	defer server.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	ready := make(chan struct{}, 1)

	go func() {
		_ = f.s.Store.Listen(ctx, func() { ready <- struct{}{} }, f.srv.Changed, f.srv.Rung)
	}()

	<-ready

	r, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/jmap/eventsource?types=Calendar,ContactCard,Email,CalendarAlert&closeafter=state&ping=0", nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.DefaultClient.Do(r)
	if err != nil || resp.StatusCode != 200 {
		t.Fatal(resp, err)
	}

	defer func() { _ = resp.Body.Close() }()

	lines := bufio.NewScanner(resp.Body)
	lines.Scan()

	if f.srv.OpenStreams() != 1 {
		t.Error("not counted")
	}

	f.ring("one")

	for want := "event: calendarAlert"; lines.Scan() && lines.Text() != want; {
	}

	if lines.Scan(); lines.Text() != `data: {"alertId":"one"}` {
		t.Error(lines.Text())
	}

	f.call("Calendar/set", `{"create":{"a":{"name":"Work"}}}`).keep("s = newState")

	all := ""
	for lines.Scan() {
		all += lines.Text() + "\n"
	}

	if !strings.Contains(all, f.fill(`data: {"@type":"StateChange","changed":{"max-1":{"Calendar":"$s"}}}`)) {
		t.Error(all)
	}
}
