// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package jmapserver_test

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/davserver"
	"github.com/croessner/syncbinder/internal/feeds"
	"github.com/croessner/syncbinder/internal/jmapserver"
	"github.com/croessner/syncbinder/internal/store"
)

const feedsURI = `,"https://syncbinder.de/jmap/calendar-subscriptions"`

// elsewhere is a server with a calendar.
type elsewhere struct {
	*httptest.Server

	mu     sync.Mutex
	status int
	name   string
	events []string
	asked  int
}

func newElsewhere(t *testing.T) *elsewhere {
	t.Helper()

	e := &elsewhere{status: http.StatusOK, name: "Holidays"}
	e.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()

		e.asked++
		w.WriteHeader(e.status)
		// Like many servers it writes the time of the request into each event.
		text := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//X//X//EN\r\nX-WR-CALNAME:" + e.name + "\r\n" + strings.Join(e.events, "") + "END:VCALENDAR\r\n"
		_, _ = w.Write([]byte(strings.ReplaceAll(text, "STAMP", fmt.Sprintf("DTSTAMP:20260101T%06dZ", e.asked%60))))
	}))
	t.Cleanup(e.Close)

	return e
}

func (e *elsewhere) set(status int, events ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.status, e.events = status, events
}

func vevent(uid, day, title, more string) string {
	return "BEGIN:VEVENT\r\nUID:" + uid + "\r\nSTAMP\r\nDTSTART;VALUE=DATE:" + day + "\r\nSUMMARY:" + title + "\r\n" + more + "END:VEVENT\r\n"
}

// subscribing gives the tenant subscriptions.
func (f *fixture) subscribing(e *elsewhere, most int) *feeds.Keeper {
	f.u.Tenant.Feeds = true
	log := slog.New(slog.NewTextHandler(f.Output(), nil))
	client := feeds.NewClient("Test/1", []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, &tls.Config{RootCAs: e.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}, 1<<20)
	f.Cleanup(client.Close)

	k := &feeds.Keeper{Service: f.s, Files: davserver.Files{Service: f.s, ProdID: "-//Test//EN"}, Tenant: f.u.Tenant, Client: client, Most: most, Refresh: time.Hour, Log: log}
	f.srv = jmapserver.New(f.s, jmapserver.Options{PublicURL: "https://dav.example.org", Requests: 8, Streams: 10, StreamsEach: 2, ProdID: "-//Test//EN", Feeds: k, Log: log})

	return k
}

// hurry makes all subscriptions due and reads them.
func (f *fixture) hurry(k *feeds.Keeper, ids ...string) {
	f.Helper()

	for _, id := range ids {
		a, err := f.s.Store.Find(f.Context(), "t", id)
		if err != nil {
			f.Fatal(err)
		}

		if err := f.s.Store.Change(f.Context(), "t", a.ID, func(c *store.Change) error { return c.HurryFeed(f.Context()) }); err != nil {
			f.Fatal(err)
		}
	}

	f.round(k)
}

// round lets the keeper do what is due.
func (f *fixture) round(k *feeds.Keeper) {
	f.Helper()

	ctx, cancel := context.WithTimeout(f.Context(), 1500*time.Millisecond)
	defer cancel()

	if err := k.Run(ctx); err != nil {
		f.Fatal(err)
	}
}

func TestCalendarSubscriptions(t *testing.T) {
	f := newFixture(t)
	e := newElsewhere(t)
	own := f.with(feedsURI)

	own.call("CalendarSubscription/get", `{"ids":null}`).want(`type = "accountNotSupportedByMethod"`)

	k := f.subscribing(e, 3)
	own = f.with(feedsURI)
	eva := f.as("eva").with(feedsURI)

	e.set(200, vevent("a", "20260201", "New Year", "ORGANIZER:mailto:x@example.net\r\nATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:max@example.org\r\nCLASS:PRIVATE\r\nBEGIN:VALARM\r\nACTION:DISPLAY\r\nDESCRIPTION:x\r\nTRIGGER:-PT5M\r\nEND:VALARM\r\n"),
		vevent("b", "20260202", "Second", ""), vevent("c", "20260203", "Third", "RRULE:FREQ=YEARLY\r\n"))

	// The person has an event with the same UID, which has nothing to do with it.
	f.call("Calendar/get", `{"ids":null}`).keep("c = list/0/id", "before = state")
	f.call("CalendarEvent/set", `{"create":{"e":{"calendarIds":{"$c":true},"uid":"a","title":"Mine","start":"2026-02-01T10:00:00","timeZone":"Europe/Berlin","duration":"PT1H"}}}`).want("notCreated = {}").keep("e = created/e/id")

	url := "webcal" + e.URL[5:] + "/x.ics?key=1"

	own.call("CalendarSubscription/set", `{"create":{"1":{},"2":{"url":"http://example.org/"},"3":{"url":"`+url+`","other":1},"4":{"url":"https://localhost:1/x"}}}`).
		want(`notCreated/1/properties = ["url"]`, `notCreated/2/properties = ["url"]`, `notCreated/3/properties = ["other"]`, `notCreated/4/type = "fetchFailed"`, `notCreated/4/reason = "unreachable"`)
	own.call("CalendarSubscription/set", `{"create":{"s":{"url":"`+url+`","color":"#ff8800"}}}`).want("notCreated = {}", "created/s/lastError = null", `created/s/url = "https`+url[6:]+`"`).
		keep("s = created/s/id", "sc = created/s/calendarId", "at = created/s/accountId", "fetched = created/s/lastFetched")

	at := `{"accountId":"$at",`
	f.call("Calendar/get", at+`"ids":null}`).want(`list/0/id = "$sc"`, `list/0/name = "Holidays"`, `list/0/color = "#ff8800"`, "list/0/myRights/mayReadItems = true", "list/0/myRights/mayWriteAll = false", "list/0/myRights/mayDelete = false", "list/0/myRights/mayShare = false", `list/0/includeInAvailability = "none"`)
	f.call("CalendarEvent/query", at+`"sort":[{"property":"start"}]}`).want("total = -").keep("first = ids/0", "second = ids/1", "third = ids/2")
	f.call("CalendarEvent/get", at+`"ids":["$first","$third"]}`).want(`list/0/title = "New Year"`, "list/0/participants = -", "list/0/alerts = -", `list/1/title = "Third"`, `list/1/recurrenceRule/frequency = "yearly"`).keep("state = state")
	f.call("CalendarEvent/get", `{"ids":["$e"]}`).want(`list/0/title = "Mine"`)

	// It is for reading, but the person decides how it looks.
	f.call("CalendarEvent/set", at+`"destroy":["$first"]}`).want(`notDestroyed/$first/type = "forbidden"`)
	f.call("CalendarEvent/set", at+`"create":{"x":{"calendarIds":{"$sc":true},"title":"X","start":"2026-02-01T10:00:00"}}}`).want(`notCreated/x/type = "forbidden"`)
	f.call("Calendar/set", at+`"update":{"$sc":{"name":"Free days","color":"#00ff00"}}}`).want("notUpdated = {}")
	f.call("Calendar/set", at+`"destroy":["$sc"]}`).want(`notDestroyed/$sc/type = "forbidden"`)

	// Nobody else has anything to do with it, and nobody hears of its changes.
	eva.call("Calendar/get", at+`"ids":null}`).want(`type = "accountNotFound"`)
	eva.call("CalendarSubscription/get", `{"accountId":"eva","ids":null}`).want("list = []")
	own.call("CalendarSubscription/get", at+`"ids":null}`).want(`type = "accountNotSupportedByMethod"`)
	f.call("ShareNotification/get", `{"ids":null}`).want("list = []")

	// The programs of the person look again.
	if f.call("Calendar/get", `{"ids":null}`).keep("after = state"); f.vars["after"] == f.vars["before"] {
		t.Error("the account of the person does not tell")
	}

	session := f.do("GET", "/jmap/session", "").Body.String()
	if !strings.Contains(session, `"subscriptionId":"`+f.vars["s"]+`"`) || !strings.Contains(session, `"maxSubscriptions":3`) {
		t.Error(session)
	}

	// Nothing changed but the time of the request.
	f.now = f.now.Add(time.Hour)
	f.hurry(k, f.vars["s"])
	f.call("CalendarEvent/get", at+`"ids":[]}`).want(`state = "$state"`)

	own.call("CalendarSubscription/get", `{"ids":null}`).want("list/0/lastError = null").keep("now = list/0/lastFetched")

	if f.vars["now"] == f.vars["fetched"] {
		t.Error("it was not read again")
	}

	// One is new, one is other, one is gone.
	e.set(200, vevent("a", "20260201", "New Year", ""), vevent("b", "20260204", "Second", ""), vevent("d", "20260205", "Fourth", ""))
	f.hurry(k, f.vars["s"])
	f.call("CalendarEvent/changes", at+`"sinceState":"$state"}`).want(`updated = ["$second"]`, `destroyed = ["$third"]`).keep("fourth = created/0")
	f.call("CalendarEvent/get", at+`"ids":["$second","$fourth"]}`).want(`list/0/start = "2026-02-04T00:00:00"`, `list/1/title = "Fourth"`).keep("state = state")
	f.call("CalendarEventNotification/get", at+`"ids":null}`).want("list = []")
	f.call("Calendar/get", at+`"ids":null}`).want(`list/0/name = "Free days"`)

	// What was there stays while the other server has trouble.
	for status, reason := range map[int]string{500: "serverError", 404: "notFound", 403: "accessDenied"} {
		e.set(status)
		f.hurry(k, f.vars["s"])
		own.call("CalendarSubscription/get", `{"ids":["$s"]}`).want(`list/0/lastError = "`+reason+`"`, `list/0/lastFetched = "$now"`)
		f.call("CalendarEvent/get", at+`"ids":[]}`).want(`state = "$state"`)
	}

	// A bad event does not keep the others out.
	e.set(200, vevent("a", "20260201", "New Year", ""), "BEGIN:VEVENT\r\nUID:bad\r\nSUMMARY:No time\r\nEND:VEVENT\r\n", vevent("f", "20260206", "Sixth", ""))
	f.hurry(k, f.vars["s"])
	f.call("CalendarEvent/query", at+`"sort":[{"property":"start"}]}`).want(`ids/0 = "$first"`, "ids/2 = -")
	own.call("CalendarSubscription/get", `{"ids":["$s"]}`).want("list/0/lastError = null")

	// Another address, with other events.
	own.call("CalendarSubscription/set", `{"update":{"$s":{"calendarId":"x"},"nothing":{}}}`).want(`notUpdated/$s/properties = ["calendarId"]`, `notUpdated/nothing/type = "notFound"`)
	own.call("CalendarSubscription/set", `{"update":{"$s":{"url":"https://localhost:1/"}}}`).want(`notUpdated/$s/reason = "unreachable"`)
	e.set(200, vevent("z", "20260301", "Other", ""))
	own.call("CalendarSubscription/set", `{"update":{"$s":{"url":"`+e.URL+`/y"}}}`).want("notUpdated = {}")
	own.call("CalendarSubscription/get", `{"ids":["$s"]}`).want(`list/0/url = "` + e.URL + `/y"`)
	f.call("CalendarEvent/query", at+`"filter":{"text":"other"}}`).want("ids/1 = -").keep("z = ids/0")
	f.call("CalendarEvent/query", at+`"filter":{}}`).want(`ids = ["$z"]`)

	// No more than allowed.
	own.call("CalendarSubscription/set", `{"create":{"1":{"url":"`+url+`","name":"One"},"2":{"url":"`+url+`"},"3":{"url":"`+url+`"}}}`).want(`created/1/lastError = null`, `notCreated/3/type = "overQuota"`).keep("one = created/1/id", "two = created/2/id")

	// It ends by any program: with this extension, or as a calendar that nobody
	// wants to see any more.
	own.call("CalendarSubscription/set", `{"destroy":["$s","nothing"]}`).want(`destroyed = ["$s"]`, `notDestroyed/nothing/type = "notFound"`)
	f.call("Calendar/get", at+`"ids":null}`).want(`type = "accountNotFound"`)
	f.call("Calendar/get", `{"accountId":"$one","ids":null}`).keep("oc = list/0/id")
	f.call("Calendar/set", `{"accountId":"$one","update":{"$oc":{"isSubscribed":false}}}`).want("notUpdated = {}")
	f.round(k)
	own.call("CalendarSubscription/get", `{"ids":null}`).want(`list/0/id = "$two"`, "list/1 = -")

	// It ends with the person.
	a, err := f.s.Store.Find(t.Context(), "t", "max-1")
	if err != nil {
		t.Fatal(err)
	}

	if err := f.s.Store.DeleteAccount(t.Context(), a); err != nil {
		t.Fatal(err)
	}

	lost, err := f.s.Store.LostFeeds(t.Context(), "t", 0)
	if err != nil || !slices.ContainsFunc(lost, func(a *store.Account) bool { return a.Subject == f.vars["two"] }) || len(lost) != 1 {
		t.Error(lost, err)
	}
}
