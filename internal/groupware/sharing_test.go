// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package groupware_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

const all = groupware.MayReadFreeBusy | groupware.MayReadItems | groupware.MayWriteAll | groupware.MayWriteOwn | groupware.MayUpdatePrivate | groupware.MayRSVP

// person is somebody else in the same tenant, who visits the account of f.
func (f *fixture) person(subject string, groups ...string) *fixture {
	f.Helper()

	u := *f.u
	u.Subject, u.Name, u.Groups = subject, subject+"@example.org", groups

	if err := f.s.Open(f.Context(), &u, nil); err != nil {
		f.Fatal(err)
	}

	return &fixture{f.T, f.s, &u}
}

func (f *fixture) at(host *fixture) *fixture {
	f.Helper()

	u, err := f.s.Visit(f.Context(), f.u, host.u.Subject)
	if err != nil {
		f.Fatal(err)
	}

	return &fixture{f.T, f.s, u}
}

func (f *fixture) share(c *store.Collection, who string, rights groupware.Rights) error {
	return f.write(func(ctx context.Context, w *groupware.Writer) error {
		return w.Share(ctx, c, map[string]groupware.Rights{who: rights})
	})
}

func (f *fixture) try(d *groupware.Draft) error {
	f.Helper()
	f.apply(store.Event, d)

	return d.Err
}

func (f *fixture) edit(i *store.Item, change func(o object)) error {
	f.Helper()

	n := *i
	n.Data = jsobj.Clone(i.Data)
	change(n.Data)

	return f.try(&groupware.Draft{Old: i, New: &n})
}

func (f *fixture) one(uid string) *store.Item {
	f.Helper()

	for _, i := range f.items(store.Event) {
		if i.UID == uid {
			return i
		}
	}

	return nil
}

func (f *fixture) news(k store.Kind) (all []*store.Notice) {
	f.Helper()
	f.read(func(ctx context.Context, r *groupware.Reader) (err error) {
		all, err = r.Notices(ctx, k)

		return err
	})

	return all
}

func (f *fixture) deliver() {
	f.Helper()

	if _, err := f.s.Deliver(f.Context()); err != nil {
		f.Fatal(err)
	}
}

func refused(t *testing.T, err, kind error) {
	t.Helper()

	if !errors.Is(err, kind) {
		t.Errorf("%v instead of %v", err, kind)
	}
}

func TestShare(t *testing.T) {
	owner := newFixture(t)
	eve, tom := owner.person("eve"), owner.person("tom", "staff")
	home := owner.collections(store.Calendar)[0]

	if _, err := owner.s.Visit(t.Context(), eve.u, "s"); !errors.Is(err, groupware.ErrNotFound) && !errors.Is(err, store.ErrNotFound) {
		t.Errorf("nothing shared: %v", err)
	}

	refused(t, owner.share(home, "p:s", all), groupware.ErrInvalid)
	refused(t, owner.share(home, "p:nobody", all), groupware.ErrInvalid)

	if err := errors.Join(owner.share(home, "p:eve", groupware.MayReadItems|groupware.MayReadFreeBusy|groupware.MayShare), owner.share(home, "g:staff", all)); err != nil {
		t.Fatal(err)
	}

	there := eve.at(owner)
	refused(t, there.share(home, "p:tom", all), groupware.ErrForbidden)

	if err := there.share(home, "p:tom", groupware.MayReadFreeBusy|groupware.MayReadItems); err != nil {
		t.Error(err)
	}

	refused(t, tom.at(owner).share(home, "p:eve", 0), groupware.ErrForbidden)

	hosts, err := owner.s.Hosts(t.Context(), tom.u)
	if err != nil || len(hosts) != 1 || !hosts[0].Calendars || hosts[0].Contacts || !hosts[0].Subscribed || hosts[0].Subject != "s" {
		t.Errorf("%+v, %v", hosts, err)
	}

	// News about both ways in which the calendar is shared becomes one.
	owner.deliver()

	if err := owner.share(home, "g:staff", groupware.MayReadFreeBusy); err != nil {
		t.Fatal(err)
	}

	owner.deliver()

	news := tom.news(store.ShareNotice)
	if len(news) != 1 || news[0].Data["oldRights"] != nil || news[0].Data["name"] != "Calendar" {
		t.Errorf("%+v", news)
	}

	if err := owner.share(home, "p:eve", 0); err != nil {
		t.Fatal(err)
	}

	owner.deliver()

	if news := eve.news(store.ShareNotice); len(news) != 0 {
		t.Errorf("a share that is gone again: %v", news[0].Data)
	}

	if err := there.s.Read(t.Context(), there.u, func(*groupware.Reader) error { return nil }); !errors.Is(err, groupware.ErrNotFound) {
		t.Errorf("after the end: %v", err)
	}
}

// Only the administration decides what everybody may.
func TestShareWithEverybody(t *testing.T) {
	max := newFixture(t)
	c := max.collections(store.Calendar)[0]

	give := func(rights groupware.Rights) error {
		return max.write(func(ctx context.Context, w *groupware.Writer) error {
			w.General = true

			return w.Share(ctx, c, map[string]groupware.Rights{store.Everybody: rights})
		})
	}

	if err := give(groupware.MayReadFreeBusy); err != nil {
		t.Fatal(err)
	}

	refused(t, max.share(c, store.Everybody, all), groupware.ErrForbidden)
	refused(t, max.share(c, store.Everybody, 0), groupware.ErrForbidden)

	if err := give(0); err != nil {
		t.Error(err)
	}
}

func TestSharedCollection(t *testing.T) {
	owner := newFixture(t)
	eve := owner.person("eve")
	home := owner.collections(store.Calendar)[0]

	if err := owner.share(home, "p:eve", groupware.MayReadItems); err != nil {
		t.Fatal(err)
	}

	there := eve.at(owner)
	c := there.collections(store.Calendar)[0]

	if c.Data["includeInAvailability"] != "none" {
		t.Error(c.Data)
	}

	set := func(name string, v any) error {
		return there.write(func(ctx context.Context, w *groupware.Writer) error {
			data := maps.Clone(c.Data)
			if data[name] = v; v == nil {
				delete(data, name)
			}

			_, err := w.UpdateCollection(ctx, c, data)

			return err
		})
	}

	if err := errors.Join(set("color", "#ff0000"), set("name", "Of Max"), set("includeInAvailability", "all"), set("isSubscribed", false)); err != nil {
		t.Fatal(err)
	}

	refused(t, set("description", "x"), groupware.ErrForbidden)

	c = there.collections(store.Calendar)[0]
	if c.Data["name"] != "Of Max" || c.Data["color"] != "#ff0000" || c.Data["includeInAvailability"] != "all" || c.Data["isSubscribed"] != false {
		t.Error(c.Data)
	}

	if c := owner.collections(store.Calendar)[0]; c.Data["name"] != "Calendar" || c.Data["color"] != nil {
		t.Error(c.Data)
	}

	refused(t, there.write(func(ctx context.Context, w *groupware.Writer) error { return w.DeleteCollection(ctx, c, true) }), groupware.ErrForbidden)
	refused(t, there.write(func(ctx context.Context, w *groupware.Writer) error {
		_, err := w.AddCollection(ctx, store.Calendar, "", object{"name": "x"})

		return err
	}), groupware.ErrForbidden)
}

func TestSharedEvents(t *testing.T) {
	owner := newFixture(t)
	eve, tom := owner.person("eve"), owner.person("tom")
	home := owner.collections(store.Calendar)[0]

	if err := errors.Join(owner.share(home, "p:eve", all), owner.share(home, "p:tom", groupware.MayReadItems)); err != nil {
		t.Fatal(err)
	}

	owner.apply(store.Event,
		&groupware.Draft{New: event(t, "open", `,"title":"Open","color":"red","keywords":{"a":true}`, home.ID)},
		&groupware.Draft{New: event(t, "private", `,"title":"Doctor","privacy":"private"`, home.ID)},
		&groupware.Draft{New: event(t, "secret", `,"title":"Party","privacy":"secret"`, home.ID)})

	there := eve.at(owner)
	if n := len(there.items(store.Event)); n != 2 {
		t.Errorf("%d events", n)
	}

	private := there.one("private")
	if private.Data["title"] != nil || private.Data["start"] == nil {
		t.Error(private.Data)
	}

	refused(t, there.edit(private, func(o object) { o["title"] = "x" }), groupware.ErrForbidden)
	refused(t, there.try(groupware.Leave(private, home.ID)), groupware.ErrForbidden)
	refused(t, there.try(&groupware.Draft{New: event(t, "secret", "", home.ID)}), groupware.ErrForbidden)
	refused(t, there.try(&groupware.Draft{New: event(t, "new", `,"privacy":"secret"`, home.ID)}), groupware.ErrInvalid)

	open := there.one("open")
	if open.Data["color"] != nil || open.Data["keywords"] != nil {
		t.Error(open.Data)
	}

	if err := there.edit(open, func(o object) { o["title"], o["color"] = "Changed", "blue" }); err != nil {
		t.Fatal(err)
	}

	if o := there.one("open").Data; o["title"] != "Changed" || o["color"] != "blue" {
		t.Error(o)
	}

	if o := owner.one("open").Data; o["title"] != "Changed" || o["color"] != "red" || o["keywords"] == nil {
		t.Error(o)
	}

	// Who may only read changes nothing, not even for themselves.
	reader := tom.at(owner)
	refused(t, reader.edit(reader.one("open"), func(o object) { o["color"] = "green" }), groupware.ErrForbidden)

	if o := reader.one("open").Data; o["color"] != nil {
		t.Error(o)
	}

	news := owner.news(store.EventNotice)
	if len(news) != 1 || news[0].Data["type"] != "updated" || !jsobj.Equal(news[0].Data["eventPatch"], object{"title": "Changed"}) || jsobj.Get(news[0].Data, "event", "color") != nil {
		t.Errorf("%v", news)
	}

	if got := there.news(store.EventNotice); len(got) != 1 { // of the creation by the owner
		t.Errorf("%v", got)
	}

	if got := reader.news(store.EventNotice); len(got) != 2 {
		t.Errorf("%v", got)
	}
}

func TestAnswers(t *testing.T) {
	owner := newFixture(t)
	eve := owner.person("eve")
	home := owner.collections(store.Calendar)[0]

	if err := owner.share(home, "p:eve", groupware.MayReadItems|groupware.MayRSVP); err != nil {
		t.Fatal(err)
	}

	if err := owner.try(&groupware.Draft{New: event(t, "m", `,"color":"red","organizerCalendarAddress":"mailto:max@example.org","hideAttendees":true,"mayInviteSelf":true,"recurrenceRule":{"@type":"RecurrenceRule","frequency":"daily","count":5},
		"participants":{"o":{"@type":"Participant","calendarAddress":"mailto:max@example.org","isOwner":true},"x":{"@type":"Participant","calendarAddress":"mailto:x@example.org"}}`, home.ID)}); err != nil {
		t.Fatal(err)
	}

	there := eve.at(owner)
	m := there.one("m")

	if keys := jsobj.Keys(m.Data["participants"]); !slices.Equal(keys, []string{"o"}) {
		t.Error(keys)
	}

	me := func() object {
		return object{"@type": "Participant", "calendarAddress": "mailto:eve@example.org", "participationStatus": "accepted"}
	}

	refused(t, there.edit(m, func(o object) { o["title"] = "x" }), groupware.ErrForbidden)

	// The ID is taken by somebody that eve does not see.
	if err := there.edit(m, func(o object) { o["participants"].(object)["x"] = me() }); err != nil {
		t.Fatal(err)
	}

	if o := owner.one("m").Data; len(jsobj.Keys(o["participants"])) != 3 || o["color"] != "red" || jsobj.Get(o, "participants", "x", "calendarAddress") != "mailto:x@example.org" {
		t.Error(o)
	}

	m = there.one("m")
	if err := there.edit(m, func(o object) {
		o["recurrenceOverrides"] = object{"2026-01-06T09:00:00": object{"participants/x-1/participationStatus": "declined"}}
	}); err != nil {
		t.Fatal(err)
	}

	m = there.one("m")
	refused(t, there.edit(m, func(o object) { o["recurrenceOverrides"] = object{"2026-01-07T09:00:00": object{"title": "x"}} }), groupware.ErrForbidden)

	if v := jsobj.Get(owner.one("m").Data, "recurrenceOverrides", "2026-01-06T09:00:00", "participants/x-1/participationStatus"); v != "declined" {
		t.Errorf("%v", v)
	}
}

// changed returns the IDs that changes since a state name.
func (f *fixture) changed(k store.Kind, since int64) (created, updated, destroyed []string, state int64) {
	f.Helper()
	f.read(func(ctx context.Context, r *groupware.Reader) error {
		c, err := r.Since(ctx, k, since, 100)
		if err == nil {
			created, updated, destroyed, state = c.Created, c.Updated, c.Destroyed, c.To
		}

		return err
	})

	return created, updated, destroyed, state
}

func TestSharedChanges(t *testing.T) {
	owner := newFixture(t)
	eve := owner.person("eve")
	home := owner.collections(store.Calendar)[0]

	var other *store.Collection

	if err := errors.Join(owner.share(home, "p:eve", all), owner.write(func(ctx context.Context, w *groupware.Writer) (err error) {
		other, err = w.AddCollection(ctx, store.Calendar, "", object{"name": "Other"})

		return err
	})); err != nil {
		t.Fatal(err)
	}

	owner.apply(store.Event, &groupware.Draft{New: event(t, "a", "", home.ID)}, &groupware.Draft{New: event(t, "b", "", other.ID)}, &groupware.Draft{New: event(t, "c", "", home.ID)})

	there := eve.at(owner)

	var state int64

	there.read(func(_ context.Context, r *groupware.Reader) error {
		state = r.State(store.Event)

		return nil
	})

	a, b, c := owner.one("a"), owner.one("b"), owner.one("c")
	moved, back := *a, *b
	moved.In, back.In = []string{other.ID}, []string{home.ID}

	owner.apply(store.Event, &groupware.Draft{Old: a, New: &moved}, &groupware.Draft{Old: b, New: &back})

	if err := owner.edit(c, func(o object) { o["privacy"] = "secret" }); err != nil {
		t.Fatal(err)
	}

	owner.apply(store.Event, &groupware.Draft{New: event(t, "d", `,"privacy":"secret"`, home.ID)})

	created, updated, destroyed, _ := there.changed(store.Event, state)
	slices.Sort(destroyed)

	if !slices.Equal(created, []string{b.ID}) || len(updated) != 0 || !slices.Equal(destroyed, []string{a.ID, c.ID}) {
		t.Errorf("created %v, updated %v, destroyed %v of %s, %s, %s", created, updated, destroyed, a.ID, b.ID, c.ID)
	}

	if got := there.items(store.Event); len(got) != 1 || len(there.entries(home.ID)) != 1 || len(there.entries(other.ID)) != 0 {
		t.Errorf("%d", len(got))
	}
}

func TestDelegate(t *testing.T) {
	owner := newFixture(t)
	eve := owner.person("eve")

	if err := owner.write(func(ctx context.Context, w *groupware.Writer) error {
		return w.SetDelegates(ctx, map[string]bool{"p:eve": false})
	}); err != nil {
		t.Fatal(err)
	}

	there := eve.at(owner)

	var made *store.Collection

	if err := there.write(func(ctx context.Context, w *groupware.Writer) (err error) {
		if made, err = w.AddCollection(ctx, store.Calendar, "", object{"name": "New"}); err != nil {
			return err
		}

		d := &groupware.Draft{New: event(t, "e", "", made.ID)}
		err = w.Apply(ctx, store.Event, []*groupware.Draft{d})

		return errors.Join(err, d.Err)
	}); err != nil {
		t.Fatal(err)
	}

	if len(owner.items(store.Event)) != 1 || len(owner.news(store.EventNotice)) != 1 {
		t.Error("the owner does not see it")
	}

	if err := there.write(func(ctx context.Context, w *groupware.Writer) error { return w.DeleteCollection(ctx, made, true) }); err != nil {
		t.Fatal(err)
	}

	if len(owner.collections(store.Calendar)) != 1 || len(owner.items(store.Event)) != 0 {
		t.Error("the calendar is still there")
	}
}

// TestAvailable gives every moment one status and hides from others what they may not see.
func TestAvailable(t *testing.T) {
	f := newFixture(t)
	eva := f.person("eva")
	c := f.collections(store.Calendar)[0]

	at := func(uid, start, more string) *groupware.Draft {
		i := event(t, uid, more, c.ID)
		i.Data["start"] = "2026-01-05T" + start

		return &groupware.Draft{New: i}
	}

	me := func(status string) string {
		return `,"organizerCalendarAddress":"mailto:boss@example.org","participants":{"1":{"@type":"Participant","calendarAddress":"mailto:MAX@example.org"` + status + `}}`
	}

	drafts := []*groupware.Draft{at("sure", "09:00:00", ""), at("maybe", "09:30:00", `,"status":"tentative"`), at("secret", "12:00:00", `,"privacy":"secret"`),
		at("declined", "15:00:00", me(`,"participationStatus":"declined"`)), at("asked", "17:00:00", me(""))}
	if f.apply(store.Event, drafts...); drafts[4].Err != nil {
		t.Fatal(drafts[4].Err)
	}

	if err := f.share(c, "p:eva", groupware.MayReadFreeBusy); err != nil {
		t.Fatal(err)
	}

	for name, c := range map[string]struct {
		who  *fixture
		want string
	}{
		"owner":  {f, "08:00-09:00 confirmed, 09:00-09:30 tentative, 11:00-12:00 confirmed, 16:00-17:00 unavailable"},
		"others": {eva.at(f), "08:00-09:00 confirmed, 09:00-09:30 tentative, 16:00-17:00 unavailable"},
	} {
		c.who.read(func(ctx context.Context, r *groupware.Reader) error {
			all, err := r.Available(ctx, time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC), false)

			var got []string
			for _, s := range all {
				got = append(got, s.Start.UTC().Format("15:04")+"-"+s.End.UTC().Format("15:04 ")+s.Status)
			}

			if text := strings.Join(got, ", "); text != c.want {
				t.Errorf("%s: %s", name, text)
			}

			return err
		})
	}
}

// TestPersonalOccurrences keeps what somebody notes for single occurrences to themselves.
func TestPersonalOccurrences(t *testing.T) {
	f := newFixture(t)
	eva := f.person("eva")
	c := f.collections(store.Calendar)[0]

	f.apply(store.Event, &groupware.Draft{New: event(t, "a", `,"recurrenceRule":{"frequency":"daily","count":3},"recurrenceOverrides":{"2026-01-07T09:00:00":{"title":"Other"}}`, c.ID)})

	if err := f.share(c, "p:eva", groupware.MayReadItems|groupware.MayUpdatePrivate); err != nil {
		t.Fatal(err)
	}

	eva = eva.at(f)
	if err := eva.edit(eva.one("a"), func(o object) {
		o["color"] = "red"
		o["recurrenceOverrides"] = object{"2026-01-06T09:00:00": object{"color": "green"}, "2026-01-07T09:00:00": object{"title": "Other", "color": "blue"}}
	}); err != nil {
		t.Fatal(err)
	}

	hers, his := eva.one("a").Data, f.one("a").Data
	if o := jsobj.Inner(hers["recurrenceOverrides"], "2026-01-07T09:00:00"); hers["color"] != "red" || o["color"] != "blue" || o["title"] != "Other" ||
		jsobj.Inner(hers["recurrenceOverrides"], "2026-01-06T09:00:00")["color"] != "green" {
		t.Errorf("she sees %v", hers)
	}

	if o := his["recurrenceOverrides"].(object); his["color"] != nil || len(o) != 1 || jsobj.Inner(o, "2026-01-07T09:00:00")["color"] != nil {
		t.Errorf("he sees %v", his)
	}
}

// TestAvailableOnce counts an event in several calendars once, in one time zone.
func TestAvailableOnce(t *testing.T) {
	f := newFixture(t)
	f.u.Tenant.Limits.Occurrences = 5

	var in []string

	for _, zone := range []string{"America/New_York", "Asia/Tokyo"} {
		if err := f.write(func(ctx context.Context, w *groupware.Writer) error {
			c, err := w.AddCollection(ctx, store.Calendar, "", parse(t, `{"name":"x","timeZone":"`+zone+`","includeInAvailability":"`+
				map[bool]string{true: "attending", false: "all"}[len(in) == 0]+`"}`))
			if err == nil {
				in = append(in, c.ID)
			}

			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	i := event(t, "a", `,"recurrenceRule":{"frequency":"daily","count":4}`, in...)
	delete(i.Data, "timeZone")
	f.apply(store.Event, &groupware.Draft{New: i})

	f.read(func(ctx context.Context, r *groupware.Reader) error {
		all, err := r.Available(ctx, time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 9, 0, 0, 0, 0, time.UTC), false)
		if len(all) != 4 || !all[0].Start.Equal(time.Date(2026, 1, 5, 8, 0, 0, 0, time.UTC)) {
			t.Errorf("got %v", all)
		}

		return err
	})
}

// TestSharedLater shows nothing of what was before somebody got a share.
func TestSharedLater(t *testing.T) {
	owner := newFixture(t)
	eve, tom := owner.person("eve"), owner.person("tom")
	home := owner.collections(store.Calendar)[0]

	if err := owner.share(home, "p:eve", all); err != nil {
		t.Fatal(err)
	}

	owner.apply(store.Event, &groupware.Draft{New: event(t, "offer", "", home.ID)})

	if err := owner.edit(owner.one("offer"), func(o object) { o["privacy"] = "private" }); err != nil {
		t.Fatal(err)
	}

	var before int64

	owner.read(func(_ context.Context, r *groupware.Reader) error {
		before = r.State(store.Event) - 1

		return nil
	})

	if err := errors.Join(owner.share(home, "p:tom", all), owner.share(home, "p:eve", all|groupware.MayShare)); err != nil {
		t.Fatal(err)
	}

	if len(eve.at(owner).news(store.EventNotice)) != 1 {
		t.Error("news is lost with another right")
	}

	there := tom.at(owner)
	if n := there.news(store.EventNotice); len(n) != 0 {
		t.Errorf("news of before the share: %v", n[0].Data)
	}

	there.read(func(ctx context.Context, r *groupware.Reader) error {
		if _, err := r.Since(ctx, store.Event, before, 0); !errors.Is(err, store.ErrTooOld) {
			t.Errorf("changes of before the share: %v", err)
		}

		if _, err := r.Since(ctx, store.Event, r.State(store.Event), 0); err != nil {
			t.Error(err)
		}

		return nil
	})

	owner.apply(store.Event, &groupware.Draft{New: event(t, "later", "", home.ID)})

	if len(tom.at(owner).news(store.EventNotice)) != 1 {
		t.Error("no news after the share")
	}
}
