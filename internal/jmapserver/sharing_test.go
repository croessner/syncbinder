// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package jmapserver_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
)

// as is somebody else at the same server.
func (f *fixture) as(subject string, groups ...string) *fixture {
	f.Helper()

	u := *f.u
	u.Subject, u.Name, u.DisplayName, u.Groups = subject, subject+"@example.org", strings.ToUpper(subject), groups

	if err := f.s.Open(f.Context(), &u, nil); err != nil {
		f.Fatal(err)
	}

	o := *f
	o.u = &u

	return &o
}

func (f *fixture) deliver() {
	f.Helper()

	if _, err := f.s.Deliver(f.Context()); err != nil {
		f.Fatal(err)
	}
}

const (
	reading = `"mayReadFreeBusy":true,"mayReadItems":true`
	writing = reading + `,"mayWriteAll":true,"mayWriteOwn":true,"mayUpdatePrivate":true,"mayRSVP":true,"mayDelete":true`
)

func TestShares(t *testing.T) {
	f := newFixture(t)
	eva, tom := f.as("eva"), f.as("tom")

	at := `{"accountId":"max-1",`

	f.call("Calendar/set", `{"create":{"c":{"name":"Team","shareWith":{"eva":{`+reading+`}}},"d":{"name":"Own"},"x":{"name":"X","shareWith":{"nobody":{`+reading+`}}}}}`).
		want(`notCreated/x/properties = ["shareWith"]`, "notCreated/c = -", `created/c/myRights/mayShare = true`).
		keep("c = created/c/id", "d = created/d/id")

	eva.call("Calendar/get", at+`"ids":null}`).
		want("list/1 = -", `list/0/id = "$c"`, `list/0/name = "Team"`, "list/0/shareWith = null", "list/0/myRights/mayReadItems = true", "list/0/myRights/mayWriteAll = false").
		keep("before = state")
	tom.call("Calendar/get", at+`"ids":null}`).want(`type = "accountNotFound"`)
	eva.call("ContactCard/get", at+`"ids":null}`).want(`type = "accountNotSupportedByMethod"`)

	f.call("CalendarEvent/set", `{"create":{"e":{"calendarIds":{"$c":true},"title":"Plan","start":"2026-02-01T10:00:00","timeZone":"Europe/Berlin","duration":"PT1H"},
		"p":{"calendarIds":{"$c":true},"title":"Doctor","privacy":"private","start":"2026-02-01T12:00:00","timeZone":"Europe/Berlin","duration":"PT1H"},
		"s":{"calendarIds":{"$c":true},"title":"Gift","privacy":"secret","start":"2026-02-01T14:00:00","timeZone":"Europe/Berlin","duration":"PT1H"},
		"o":{"calendarIds":{"$d":true},"title":"Other","start":"2026-02-01T16:00:00","timeZone":"Europe/Berlin","duration":"PT1H"}}}`).
		want("notCreated = {}").keep("e = created/e/id", "p = created/p/id", "s = created/s/id", "o = created/o/id")

	eva.call("CalendarEvent/get", at+`"ids":["$e","$p","$s","$o"]}`).
		want(`list/0/title = "Plan"`, "list/1/title = -", `list/1/privacy = "private"`, `notFound = ["$s","$o"]`)
	eva.call("CalendarEvent/query", at+`"filter":{"text":"doctor"}}`).want("ids = []")
	eva.call("CalendarEvent/query", at+`"filter":{"after":"2026-02-01T00:00:00","before":"2026-02-02T00:00:00"},"sort":[{"property":"start"}]}`).want(`ids = ["$e","$p"]`)
	eva.call("CalendarEvent/set", at+`"update":{"$e":{"title":"x"}},"destroy":["$s"]}`).
		want(`notUpdated/$e/type = "forbidden"`, `notDestroyed/$s/type = "notFound"`)
	eva.call("Calendar/set", at+`"update":{"$c":{"shareWith":{"tom":{`+reading+`}}}},"create":{"n":{"name":"x"}}}`).
		want(`notUpdated/$c/type = "forbidden"`, `notCreated/n/type = "forbidden"`)

	// Her name for the calendar and her private note are hers.
	eva.call("Calendar/set", at+`"update":{"$c":{"name":"Max","isSubscribed":true}}}`).want("notUpdated = {}")
	f.call("Calendar/get", `{"ids":["$c"]}`).want(`list/0/name = "Team"`, "list/0/shareWith/eva/mayReadItems = true", "list/0/shareWith/eva/mayDelete = false")

	// News of the share.
	f.deliver()
	eva.call("ShareNotification/get", `{"accountId":"eva","ids":null}`).
		want(`list/0/objectId = "$c"`, `list/0/objectAccountId = "max-1"`, "list/0/oldRights = null", "list/0/newRights/mayReadItems = true", `list/0/changedBy/principalId = "max-1"`, "list/1 = -").
		keep("n = list/0/id", "news = state")
	eva.call("ShareNotification/changes", `{"accountId":"eva","sinceState":"$news"}`).want("created = []", "hasMoreChanges = false")
	eva.call("ShareNotification/query", `{"accountId":"eva","filter":{"objectType":"AddressBook"}}`).want("ids = []")
	eva.call("ShareNotification/query", `{"accountId":"eva","filter":{"operator":"NOT","conditions":[{"objectType":"AddressBook"}]}}`).want(`ids = ["$n"]`)
	eva.call("ShareNotification/get", at+`"ids":null}`).want(`type = "accountNotSupportedByMethod"`)
	eva.call("ShareNotification/set", `{"accountId":"eva","destroy":["$n"],"create":{"a":{}}}`).want(`destroyed = ["$n"]`, `notCreated/a/type = "forbidden"`)
	eva.call("ShareNotification/changes", `{"accountId":"eva","sinceState":"$news"}`).want(`destroyed = ["$n"]`, "created = []")
	eva.call("ShareNotification/queryChanges", `{"accountId":"eva","sinceQueryState":"$news"}`).want(`removed = ["$n"]`, "added = []")

	// More rights change what she sees, so a state from before says nothing.
	f.call("Calendar/set", `{"update":{"$c":{"shareWith/eva":{`+writing+`}}}}`).want("notUpdated = {}")
	eva.call("Calendar/changes", at+`"sinceState":"$before"}`).want(`type = "cannotCalculateChanges"`)
	eva.call("CalendarEvent/set", at+`"update":{"$e":{"title":"New plan"}},"create":{"e2":{"calendarIds":{"$c":true},"title":"By Eva","start":"2026-02-03T10:00:00","timeZone":"Europe/Berlin","duration":"PT1H"}}}`).
		want("notUpdated = {}", "notCreated = {}")

	f.call("CalendarEventNotification/get", `{"ids":null}`).
		want(`list/0/type = "updated"`, `list/0/changedBy/calendarAddress = "mailto:eva@example.org"`, `list/1/type = "created"`, "list/2 = -").
		keep("u = list/0/id")
	f.call("CalendarEventNotification/query", `{"filter":{"calendarEventIds":["$e"]},"sort":[{"property":"created","isAscending":false}]}`).want(`ids = ["$u"]`)
	eva.call("CalendarEventNotification/get", at+`"ids":null}`).want(`list/0/changedBy/name = "Max"`, "list/1 = -")

	// The end of the share.
	f.call("Calendar/set", `{"update":{"$c":{"shareWith":null}}}`).want("notUpdated = {}")
	eva.call("Calendar/get", at+`"ids":null}`).want(`type = "accountNotFound"`)
}

func TestSharedSession(t *testing.T) {
	f := newFixture(t)
	eva := f.as("eva")

	session := func() *result {
		var s object
		if err := json.Unmarshal(eva.do("GET", "/.well-known/jmap", "").Body.Bytes(), &s); err != nil {
			t.Fatal(err)
		}

		return &result{f, s}
	}

	session().keep("before = state")
	f.call("Calendar/set", `{"create":{"c":{"name":"Team","shareWith":{"eva":{`+writing+`}}}}}`).keep("c = created/c/id")

	// Who does not subscribe finds the account by its principal only.
	eva.call("Calendar/set", `{"accountId":"max-1","update":{"$c":{"isSubscribed":false}}}`).want("notUpdated = {}")
	session().want(`state = "$before"`, "accounts/max-1 = -")
	eva.call("Principal/get", `{"accountId":"eva","ids":["max-1"]}`).want(`list/0/accounts/max-1/name = "max@example.org"`)

	eva.call("Calendar/set", `{"accountId":"max-1","update":{"$c":{"isSubscribed":true}}}`).want("notUpdated = {}")

	path := "accounts/max-1/accountCapabilities/urn:ietf:params:jmap:"
	session().want("accounts/max-1/isPersonal = false", path+"calendars/mayCreateCalendar = false", path+"contacts = -", path+"principals = -",
		path+`principals:owner/principalId = "max-1"`, `accounts/eva/accountCapabilities/urn:ietf:params:jmap:principals/currentUserPrincipalId = "eva"`)

	// Files go where the event is.
	w := eva.do("POST", "/jmap/upload/max-1/", "hello", "Content-Type: text/plain")
	if w.Code != http.StatusCreated {
		t.Fatal(w.Code, w.Body)
	}

	if w := f.as("tom").do("POST", "/jmap/upload/max-1/", "hello"); w.Code != http.StatusNotFound {
		t.Error("a stranger uploads:", w.Code)
	}

	f.call("Calendar/set", `{"update":{"$c":{"shareWith/eva":{`+reading+`}}}}`).want("notUpdated = {}")

	if w := eva.do("POST", "/jmap/upload/max-1/", "hello"); w.Code != http.StatusForbidden {
		t.Error("a reader uploads:", w.Code)
	}
}

func TestPrincipals(t *testing.T) {
	f := newFixture(t)
	f.as("tom")
	eva := f.as("eva", "Sales Team")

	asked := 0
	f.u.Tenant.Directory = func(_ context.Context, _ *groupware.User, name string) (*store.Person, error) {
		if asked++; name == "new@example.org" {
			return &store.Person{Subject: "new", Name: name, Display: "New"}, nil
		} else if strings.EqualFold(name, "tom@example.org") {
			return &store.Person{Subject: "tom", Name: "tom@example.org", Display: "TOM"}, nil
		}

		return nil, nil
	}

	eva.call("Principal/get", `{"accountId":"eva","ids":null}`).
		want(`list/0/id = "eva"`, `list/0/type = "individual"`, `list/0/email = "eva@example.org"`, "list/0/accounts/eva/isPersonal = true", `list/1/type = "group"`, `list/1/name = "Sales Team"`, "list/1/accounts = null", "list/2 = -").
		keep("g = list/1/id")
	f.call("Principal/get", `{"ids":["tom","$g","g_x","max-1"],"properties":["name"]}`).
		want(`list/0 = {"id":"max-1","name":"Max"}`, "list/3 = -", `notFound = ["g_x"]`)

	f.call("Principal/query", `{"filter":{"text":"to"}}`).want("ids = []")
	f.call("Principal/query", `{"filter":{"email":"tom@example.org"}}`).want(`ids = ["tom"]`, "canCalculateChanges = false")
	f.call("Principal/query", `{"filter":{"calendarAddress":"mailto:Tom@example.org"}}`).want(`ids = ["tom"]`)
	f.call("Principal/query", `{"filter":{"text":"new@example.org"}}`).want(`ids = ["new"]`)
	f.call("Principal/query", `{"filter":{"operator":"AND","conditions":[{"type":"group"},{"name":"Sales Team"}]}}`).want(`ids = ["$g"]`)
	f.call("Principal/query", `{"filter":{"shoe":"1"}}`).want(`type = "unsupportedFilter"`)
	f.call("Principal/query", `{"filter":{"operator":"OR","conditions":[{"name":"1"},{"name":"2"},{"name":"3"},{"name":"4"},{"name":"5"},{"name":"6"}]}}`).want(`type = "requestTooLarge"`)
	f.call("Principal/set", `{"create":{"a":{}},"destroy":["max-1"]}`).want(`notCreated/a/type = "forbidden"`, `notDestroyed/max-1/type = "forbidden"`)
	f.call("Principal/changes", `{"sinceState":"0"}`).want(`type = "cannotCalculateChanges"`)
	f.call("Principal/queryChanges", `{"sinceQueryState":"0"}`).want(`type = "cannotCalculateChanges"`)

	// A group gets a share, and so do those in it.
	f.call("Calendar/set", `{"create":{"c":{"name":"Team","shareWith":{"$g":{"mayReadFreeBusy":true}}}}}`).want("notCreated = {}").keep("c = created/c/id")
	f.call("CalendarEvent/set", `{"create":{"e":{"calendarIds":{"$c":true},"title":"Plan","start":"2026-02-01T10:00:00","timeZone":"Europe/Berlin","duration":"PT1H"}}}`).want("notCreated = {}")

	period := `"utcStart":"2026-02-01T00:00:00Z","utcEnd":"2026-02-02T00:00:00Z","showDetails":true}`
	eva.call("Principal/getAvailability", `{"accountId":"eva","id":"max-1",`+period).
		want(`list = [{"utcStart":"2026-02-01T09:00:00Z","utcEnd":"2026-02-01T10:00:00Z","busyStatus":"confirmed","event":null,"accountId":null}]`)
	f.call("Principal/getAvailability", `{"id":"max-1","eventProperties":["title"],`+period).
		want(`list/0/event/title = "Plan"`, `list/0/accountId = "max-1"`)
	f.call("Principal/getAvailability", `{"id":"eva",`+period).want(`type = "forbidden"`)
	f.call("Principal/getAvailability", `{"id":"nobody",`+period).want(`type = "notFound"`)
	f.call("Principal/getAvailability", `{"id":"max-1","utcStart":"2026-02-01T00:00:00Z","utcEnd":"2126-02-01T00:00:00Z"}`).want(`type = "tooLarge"`)

	// Nobody can try names for long.
	for range 7 {
		f.call("Principal/query", `{"filter":{"operator":"OR","conditions":[{"name":"1"},{"name":"2"},{"name":"3"},{"name":"4"},{"name":"5"}]}}`)
	}

	f.call("Principal/query", `{"filter":{"name":"tom@example.org"}}`).want(`type = "rateLimit"`)
}

func TestPrincipalsByName(t *testing.T) {
	f := newFixture(t)
	f.u.Tenant.ByName = true
	eva := f.as("eva", "Sales")

	names := map[string]string{"new@example.org": "new", "tom@example.org": "tom2", "eva@example.org": "eva"}
	f.u.Tenant.Directory = func(_ context.Context, _ *groupware.User, name string) (*store.Person, error) {
		if names[name] == "" {
			return nil, nil
		}

		return &store.Person{Subject: names[name], Name: name}, nil
	}

	f.as("tom") // whose name belongs to somebody else by now

	f.call("Principal/query", `{"filter":{"email":"tom@example.org"}}`).want(`ids = ["tom@example.org"]`)
	f.call("Principal/get", `{"ids":["max@example.org","new@example.org","max-1","NEW@example.org","nobody@example.org"],"properties":["email"]}`).
		want(`list/0/id = "max@example.org"`, `list/1/id = "new@example.org"`, "list/2 = -", `notFound = ["max-1","NEW@example.org","nobody@example.org"]`)

	f.call("Calendar/set", `{"create":{"c":{"name":"Team","shareWith":{"new@example.org":{`+reading+`},"tom@example.org":{`+reading+`},"g_U2FsZXM":{`+reading+`}}},
		"x":{"name":"X","shareWith":{"nobody@example.org":{`+reading+`}}}}}`).
		want(`notCreated/x/properties = ["shareWith/nobody@example.org"]`, "notCreated/c = -").keep("c = created/c/id")
	f.call("Calendar/get", `{"ids":["$c"]}`).
		want("list/0/shareWith/new@example.org/mayReadItems = true", "list/0/shareWith/tom@example.org/mayReadItems = true", "list/0/shareWith/g_U2FsZXM/mayReadItems = true")
	f.call("Calendar/set", `{"update":{"$c":{"shareWith/new@example.org":null,"shareWith/eva@example.org":{`+writing+`}}}}`).want("notUpdated = {}")
	f.call("Calendar/get", `{"ids":["$c"]}`).want("list/0/shareWith/new@example.org = -", "list/0/shareWith/eva@example.org/mayWriteAll = true")

	f.as("tom2").call("Calendar/get", `{"accountId":"max-1","ids":null}`).want(`list/0/id = "$c"`)
	eva.call("Calendar/get", `{"accountId":"max-1","ids":null}`).want("list/0/shareWith = null")
	f.as("tom").call("Calendar/get", `{"accountId":"max-1","ids":null}`).want(`type = "accountNotFound"`)

	// The name of somebody known goes to another person, who was never here.
	f.call("Principal/query", `{"filter":{"email":"new@example.org"}}`).want(`ids = ["new@example.org"]`)

	names["new@example.org"] = "new2"

	f.call("Calendar/set", `{"update":{"$c":{"shareWith/new@example.org":{`+reading+`}}}}`).want("notUpdated = {}")
	f.as("new2").call("Calendar/get", `{"accountId":"max-1","ids":null}`).want(`list/0/id = "$c"`)
	f.call("Calendar/set", `{"update":{"$c":{"shareWith/new@example.org":null}}}`).want("notUpdated = {}")

	f.deliver()
	eva.call("ShareNotification/get", `{"accountId":"eva","ids":null}`).want(`list/0/changedBy/principalId = "max@example.org"`)
	eva.call("Principal/getAvailability", `{"accountId":"eva","id":"max@example.org","utcStart":"2026-02-01T00:00:00Z","utcEnd":"2026-02-02T00:00:00Z"}`).want("list = []")

	f.call("Calendar/set", `{"update":{"$c":{"shareWith":null}}}`).want("notUpdated = {}")
	eva.call("Calendar/get", `{"accountId":"max-1","ids":null}`).want(`type = "accountNotFound"`)
}

func TestCopy(t *testing.T) {
	f := newFixture(t)
	eva := f.as("eva")

	f.call("Calendar/set", `{"create":{"c":{"name":"Team","shareWith":{"eva":{`+writing+`}}}}}`).keep("c = created/c/id")
	f.call("CalendarEvent/set", `{"create":{"e":{"calendarIds":{"$c":true},"title":"Plan","start":"2026-02-01T10:00:00","timeZone":"Europe/Berlin","duration":"PT1H"},
		"p":{"calendarIds":{"$c":true},"title":"Doctor","privacy":"private","start":"2026-02-01T12:00:00","timeZone":"Europe/Berlin","duration":"PT1H"}}}`).keep("e = created/e/id", "p = created/p/id")
	eva.call("Calendar/get", `{"accountId":"eva","ids":null}`).keep("own = list/0/id")

	from := `{"accountId":"eva","fromAccountId":"max-1",`
	eva.call("CalendarEvent/copy", from+`"create":{"k":{"id":"$e","calendarIds":{"$own":true}},"l":{"id":"$p","calendarIds":{"$own":true}},"m":{"id":"none","calendarIds":{"$own":true}}}}`).
		want(`method = "CalendarEvent/copy"`, "created/k/id = ?", `notCreated/l/type = "forbidden"`, `notCreated/m/type = "notFound"`).keep("k = created/k/id")
	eva.call("CalendarEvent/get", `{"accountId":"eva","ids":["$k"]}`).want(`list/0/title = "Plan"`, `list/0/calendarIds = {"$own":true}`)
	eva.call("CalendarEvent/set", `{"accountId":"eva","destroy":["$k"]}`).want(`destroyed = ["$k"]`)

	eva.call("CalendarEvent/copy", from+`"create":{"k":{"id":"$e","calendarIds":{"$own":true}}},"onSuccessDestroyOriginal":true}`).
		want(`method = "CalendarEvent/set"`, `accountId = "max-1"`, `destroyed = ["$e"]`)
	// No way to files that she cannot fetch.
	f.call("Calendar/get", `{"ids":null}`).keep("home = list/0/id")
	f.call("CalendarEvent/set", `{"create":{"s":{"calendarIds":{"$home":true},"title":"S","start":"2026-02-01T10:00:00","links":{"1":{"@type":"Link","href":"data:text/plain,secret"}}},
		"v":{"calendarIds":{"$c":true},"title":"V","start":"2026-02-01T10:00:00"}}}`).want("notCreated = {}").keep("s = created/s/id", "v = created/v/id")
	f.call("CalendarEvent/get", `{"ids":["$s"]}`).keep("b = list/0/links/1/blobId")
	eva.call("CalendarEvent/copy", from+`"create":{"k":{"id":"$v","calendarIds":{"$own":true},"links":{"1":{"@type":"Link","blobId":"$b"}}}}}`).
		want("created = {}", "notCreated/k/type = ?")

	// What she sets for herself has to be right as well, and an event has to stay somewhere.
	eva.call("CalendarEvent/set", `{"accountId":"max-1","update":{"$v":{"alerts":7}}}`).want(`notUpdated/$v/type = "invalidProperties"`)
	eva.call("CalendarEvent/set", `{"accountId":"max-1","update":{"$v":{"color":"red"}}}`).want("notUpdated = {}")
	eva.call("CalendarEvent/set", `{"accountId":"max-1","update":{"$v":{"color":"`+strings.Repeat("x", 2<<20)+`"}}}`).want(`notUpdated/$v/type = "tooLarge"`)
	eva.call("CalendarEvent/set", `{"accountId":"max-1","update":{"$v":{"calendarIds":{}}}}`).want(`notUpdated/$v/properties = ["calendarIds"]`)

	eva.call("CalendarEvent/copy", `{"accountId":"eva","fromAccountId":"tom","create":{}}`).want(`type = "fromAccountNotFound"`)
	eva.call("ContactCard/copy", from+`"create":{}}`).want(`type = "fromAccountNotSupportedByMethod"`)
	eva.call("Blob/copy", from+`"blobIds":["nothing"]}`).want(`notCopied/nothing/type = "notFound"`)
}

func TestSharedStream(t *testing.T) {
	f := newFixture(t)
	eva := f.as("eva")

	f.call("Calendar/set", `{"create":{"c":{"name":"Team","shareWith":{"eva":{`+reading+`}}}}}`).keep("c = created/c/id")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.srv.Serve(w, r, eva.u) }))
	defer srv.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/jmap/eventsource?types=*&closeafter=state&ping=0", nil)
	req.Header.Set("Last-Event-ID", "old")

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	var text strings.Builder
	for lines := bufio.NewScanner(res.Body); lines.Scan(); {
		text.WriteString(lines.Text())
	}

	if !strings.Contains(text.String(), `"max-1":{`) || !strings.Contains(text.String(), `"eva":{`) || !strings.Contains(text.String(), "ShareNotification") {
		t.Error(text.String())
	}
}

func TestRooms(t *testing.T) {
	f := newFixture(t)

	for _, p := range []groupware.Place{
		{Subject: "room_b", Kind: store.Room, Address: "berlin@example.org", Name: "Berlin", About: "12 seats"}, {Subject: "room_c", Kind: store.Equipment, Address: "car@example.org", Name: "Car"},
	} {
		if err := f.s.PutPlace(t.Context(), f.u.Tenant, p); err != nil {
			t.Fatal(err)
		}
	}

	f.call("Principal/get", `{"ids":["room_b","room_c"]}`).
		want(`list/0/type = "location"`, `list/0/description = "12 seats"`, `list/0/email = "berlin@example.org"`, "list/0/accounts = null", `list/1/type = "resource"`,
			"list/0/capabilities/urn:ietf:params:jmap:calendars/mayGetAvailability = true", "list/0/capabilities/urn:ietf:params:jmap:calendars/mayShareWith = false")
	f.call("Principal/query", `{"filter":{"type":"location"}}`).want(`ids = ["room_b"]`)
	f.call("Principal/query", `{"filter":{"calendarAddress":"mailto:car@example.org"}}`).want(`ids = ["room_c"]`)
	f.call("Principal/getAvailability", `{"id":"room_b","utcStart":"2026-02-01T00:00:00Z","utcEnd":"2026-02-02T00:00:00Z"}`).want("list = []")
	f.call("Calendar/set", `{"create":{"c":{"name":"X","shareWith":{"room_b":{"mayReadItems":true}}}}}`).want(`notCreated/c/type = "forbidden"`)
	f.call("Calendar/get", `{"accountId":"room_b","ids":null}`).want(`type = "accountNotFound"`)
}
