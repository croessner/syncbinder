//go:build pgtest

// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// carry hands on all messages that are no mails, until none waits.
func (f *fixture) carry() (methods []string) {
	f.Helper()

	for {
		found, err := f.s.Store.TakeMails(f.Context(), f.u.Tenant.Name, time.Hour, 1000)
		if err != nil {
			f.Fatal(err)
		}

		if len(found) == 0 {
			return methods
		}

		for _, m := range found {
			if m.Inside == 0 {
				f.Errorf("a mail to %s", m.Recipient)

				continue
			}

			ok, err := f.s.Hand(f.Context(), f.u.Tenant, m)
			if err != nil || !ok {
				f.Fatal(m.Method, ok, err)
			}

			methods = append(methods, m.Method)
		}
	}
}

const booking = `,"title":"Plan","organizerCalendarAddress":"mailto:%me%","participants":{
	"m":{"@type":"Participant","calendarAddress":"mailto:%me%","isOwner":true,"participationStatus":"accepted"},
	"r":{"@type":"Participant","kind":"location","calendarAddress":"mailto:Berlin@example.org","expectReply":true}}`

func (f *fixture) book(uid, more, want string) {
	f.Helper()

	if err := f.send(&groupware.Draft{New: event(f, uid, strings.ReplaceAll(booking, "%me%", f.u.Name)+more, f.collections(store.Calendar)[0].ID)}); err != nil {
		f.Fatal(err)
	}

	if got := f.carry(); !slices.Equal(got, []string{"request", "reply"}) {
		f.Errorf("%s: messages %q", uid, got)
	}

	if got := statusOf(f.one(uid), "Berlin@example.org"); got != want {
		f.Errorf("%s: %q instead of %q", uid, got, want)
	}
}

func TestRooms(t *testing.T) {
	max := newFixture(t)
	max.u.Tenant.Mail = &groupware.Mailing{Language: "en", ProdID: "-//Test//EN", PerDay: 1}
	max.s.Now = func() time.Time { return time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC) }
	eva := max.person("eva")

	berlin := groupware.Place{Subject: "room_berlin", Kind: store.Room, Address: "berlin@example.org", Name: "Berlin", About: "12 seats", TimeZone: "Europe/Berlin"}

	for name, change := range map[string]func(p *groupware.Place){
		"subject": func(p *groupware.Place) { p.Subject = "berlin" }, "kind": func(p *groupware.Place) { p.Kind = store.Human }, "address": func(p *groupware.Place) { p.Address = "x" },
		"name": func(p *groupware.Place) { p.Name = "" }, "zone": func(p *groupware.Place) { p.TimeZone = "Mars" }, "taken": func(p *groupware.Place) { p.Address = "EVA@example.org" },
	} {
		p := berlin
		if change(&p); max.s.PutPlace(t.Context(), max.u.Tenant, p) == nil {
			t.Error(name, "accepted")
		}
	}

	for range 2 {
		if err := max.s.PutPlace(t.Context(), max.u.Tenant, berlin); err != nil {
			t.Fatal(err)
		}
	}

	a, err := max.s.Store.Find(t.Context(), "t", berlin.Subject)
	if err != nil {
		t.Fatal(err)
	}

	room := &fixture{t, max.s, &groupware.User{Tenant: max.u.Tenant, Subject: a.Subject, Name: a.Name, Account: a.ID, Calendars: true}}

	// A series, a clash with one of its days, and the time after it.
	max.book("series", `,"start":"2026-01-05T09:00:00","timeZone":"Europe/Berlin","duration":"PT1H","recurrenceRule":{"@type":"RecurrenceRule","frequency":"weekly"}`, "accepted")
	eva.book("clash", `,"start":"2027-03-01T08:30:00","timeZone":"Etc/UTC","duration":"PT2H","freeBusyStatus":"free"`, "declined")
	eva.book("after", `,"start":"2026-01-12T10:00:00","timeZone":"Europe/Berlin","duration":"PT1H"`, "accepted")
	eva.book("other", `,"start":"2026-01-11T10:00:00","timeZone":"Europe/Berlin","duration":"PT1H","recurrenceRule":{"@type":"RecurrenceRule","frequency":"daily"}`, "declined")

	// A request that arrives after the cancellation books nothing.
	if err := eva.send(&groupware.Draft{New: event(eva, "late", strings.ReplaceAll(booking, "%me%", eva.u.Name)+`,"start":"2026-03-10T10:00:00","duration":"PT1H"`, eva.collections(store.Calendar)[0].ID)}); err != nil {
		t.Fatal(err)
	}

	late, err := max.s.Store.TakeMails(t.Context(), "t", time.Hour, 10)
	if err != nil || len(late) != 1 {
		t.Fatal(late, err)
	}

	if err := eva.send(&groupware.Draft{Old: eva.one("late")}); err != nil {
		t.Fatal(err)
	}

	eva.carry()

	if ok, err := max.s.Hand(t.Context(), max.u.Tenant, late[0]); err != nil || !ok {
		t.Error(ok, err)
	}

	eva.carry()

	if got := len(room.items(store.Event)); got != 2 {
		t.Error(got, "bookings")
	}

	// It moves to where the series is and loses the room, and back.
	for n, step := range [][2]string{{"2026-01-19T09:30:00", "declined"}, {"2026-01-19T10:00:00", "accepted"}} {
		more := fmt.Sprintf(`,"sequence":%d,"start":"%s","timeZone":"Europe/Berlin","duration":"PT1H"`, n+1, step[0])
		old := eva.one("after")
		moved := *old
		moved.Data = event(t, "after", strings.ReplaceAll(booking, "%me%", eva.u.Name)+more).Data

		if err := eva.send(&groupware.Draft{Old: old, New: &moved}); err != nil {
			t.Fatal(err)
		}

		eva.carry()

		if got := statusOf(eva.one("after"), "Berlin@example.org"); got != step[1] {
			t.Errorf("%s: %q", step[0], got)
		}
	}

	// A deleted event leaves the room.
	if err := max.send(&groupware.Draft{Old: max.one("series")}); err != nil {
		t.Fatal(err)
	}

	max.carry()

	if all := room.items(store.Event); slices.ContainsFunc(all, func(i *store.Item) bool { return i.UID == "series" }) {
		t.Error("the series is still there")
	}

	// Everybody sees when it is free, and nothing else.
	hosts, err := eva.s.Hosts(t.Context(), eva.u)
	if err != nil || len(hosts) != 1 || !hosts[0].FreeBusy || hosts[0].Calendars || hosts[0].About != "12 seats" {
		t.Fatal(hosts, err)
	}

	around, err := eva.s.Around(t.Context(), eva.u)
	if err != nil || !slices.ContainsFunc(around, func(p store.Principal) bool { return p.ID == "r:room_berlin" }) {
		t.Error(around, err)
	}

	// Only the administration shares with everybody, and nobody with a room.
	for _, who := range []string{store.Everybody, "r:room_berlin"} {
		refused(t, eva.share(eva.collections(store.Calendar)[0], who, groupware.MayReadFreeBusy), groupware.ErrForbidden)
	}

	// Whoever may not see when it is free cannot book it.
	if err := room.write(func(ctx context.Context, w *groupware.Writer) error {
		w.General = true

		return w.Share(ctx, room.collections(store.Calendar)[0], map[string]groupware.Rights{store.Everybody: 0})
	}); err != nil {
		t.Fatal(err)
	}

	max.book("closed", `,"start":"2026-02-05T09:00:00","timeZone":"Europe/Berlin","duration":"PT1H"`, "declined")

	// Nobody can log in as a room.
	if err := max.s.Open(t.Context(), &groupware.User{Tenant: max.u.Tenant, Subject: "room_berlin", Attribute: "uid", Name: "berlin@example.org"}, func(string) error { return nil }); err == nil {
		t.Error("a person is a room")
	}
}

// Messages arrive in any order. What the organizer says by now counts.
func TestRoomOrder(t *testing.T) {
	max := newFixture(t)
	max.u.Tenant.Mail = &groupware.Mailing{Language: "en", ProdID: "-//Test//EN", PerDay: 1}
	max.s.Now = func() time.Time { return time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC) }

	if err := max.s.PutPlace(t.Context(), max.u.Tenant, groupware.Place{Subject: "room_berlin", Kind: store.Room, Address: "berlin@example.org", Name: "Berlin"}); err != nil {
		t.Fatal(err)
	}

	a, err := max.s.Store.Find(t.Context(), "t", "room_berlin")
	if err != nil {
		t.Fatal(err)
	}

	room := &fixture{t, max.s, &groupware.User{Tenant: max.u.Tenant, Subject: a.Subject, Name: a.Name, Account: a.ID, Calendars: true}}
	booked := func() int { return len(room.items(store.Event)) }

	change := func(edit func(o object)) {
		t.Helper()

		old := max.one("a")
		n := *old
		n.Data = jsobj.Clone(old.Data)
		edit(n.Data)

		if err := max.send(&groupware.Draft{Old: old, New: &n}); err != nil {
			t.Fatal(err)
		}
	}

	backwards := func(want int) {
		t.Helper()

		waiting, err := max.s.Store.TakeMails(t.Context(), "t", time.Hour, 10)
		if err != nil || len(waiting) != want {
			t.Fatal(len(waiting), err)
		}

		slices.SortFunc(waiting, func(a, b *store.Mail) int { return b.Created.Compare(a.Created) })

		for _, m := range waiting {
			if ok, err := max.s.Hand(t.Context(), max.u.Tenant, m); err != nil || !ok {
				t.Error(m.Method, ok, err)
			}
		}

		max.carry()
	}

	max.book("a", `,"start":"2026-01-05T09:00:00","timeZone":"Europe/Berlin","duration":"PT1H"`, "accepted")

	// The room is taken out and comes back.
	there := jsobj.Inner(max.one("a").Data["participants"], "r")

	change(func(o object) { delete(jsobj.Inner(o, "participants"), "r") })
	change(func(o object) {
		there["participationStatus"], there["expectReply"] = "needs-action", true
		jsobj.Inner(o, "participants")["r"] = there
	})
	backwards(2)

	if got := statusOf(max.one("a"), "Berlin@example.org"); got != "accepted" || booked() != 1 {
		t.Error(got, booked())
	}

	// It is taken out for good.
	change(func(o object) { o["start"] = "2026-01-06T09:00:00" })
	change(func(o object) { delete(jsobj.Inner(o, "participants"), "r") })
	backwards(2)

	if booked() != 0 {
		t.Error(booked(), "bookings")
	}
}

// That a room is taken is no secret, but what for is.
func TestRoomSecret(t *testing.T) {
	max := newFixture(t)
	max.u.Tenant.Mail = &groupware.Mailing{Language: "en", ProdID: "-//Test//EN", PerDay: 1}
	max.s.Now = func() time.Time { return time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC) }
	eva := max.person("eva")

	if err := max.s.PutPlace(t.Context(), max.u.Tenant, groupware.Place{Subject: "room_berlin", Kind: store.Room, Address: "berlin@example.org", Name: "Berlin"}); err != nil {
		t.Fatal(err)
	}

	max.book("a", `,"privacy":"secret","start":"2026-01-05T09:00:00","timeZone":"Etc/UTC","duration":"PT1H"`, "accepted")

	a, err := max.s.Store.Find(t.Context(), "t", "room_berlin")
	if err != nil {
		t.Fatal(err)
	}

	room := &fixture{t, max.s, &groupware.User{Tenant: max.u.Tenant, Subject: a.Subject, Name: a.Name, Account: a.ID, Calendars: true}}

	eva.at(room).read(func(ctx context.Context, r *groupware.Reader) error {
		if all, err := r.Available(ctx, time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC), false); err != nil || len(all) != 1 {
			t.Error(all, err)
		}

		return nil
	})
}

// Several calls at once make one room.
func TestRoomOnce(t *testing.T) {
	max := newFixture(t)

	var (
		all  sync.WaitGroup
		made atomic.Int32
	)

	for i := range 8 {
		all.Go(func() {
			err := max.s.PutPlace(t.Context(), max.u.Tenant, groupware.Place{Subject: fmt.Sprint("room_", i), Kind: store.Room, Address: "attic@example.org", Name: "Attic"})
			if err == nil {
				made.Add(1)
			} else if !errors.Is(err, groupware.ErrExists) {
				t.Error(err)
			}
		})
	}

	all.Wait()

	if places, err := max.s.Store.Places(t.Context(), "t"); err != nil || len(places) != 1 || made.Load() != 1 {
		t.Error(len(places), made.Load(), err)
	}
}
