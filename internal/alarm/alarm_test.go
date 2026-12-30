//go:build pgtest

// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package alarm_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/croessner/syncbinder/internal/alarm"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/storetest"
)

type object = groupware.Object

type fixture struct {
	*testing.T

	db     *pgxpool.Config
	s      *groupware.Service
	clock  *alarm.Clock
	banned atomic.Bool
	rung   chan string

	mu     sync.Mutex
	counts map[string]int
	log    bytes.Buffer
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	db := storetest.Config(t, false)

	st, err := store.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(st.Close)

	f := &fixture{T: t, db: db, s: groupware.New(st), rung: make(chan string, 100), counts: map[string]int{}}
	storetest.LetShare(t, st, "t")

	f.clock = &alarm.Clock{
		Service: f.s, Log: slog.New(slog.NewTextHandler(&f.log, nil)),
		Tenant: &groupware.Tenant{
			Name: "t", TimeZone: "UTC", CalendarName: "Calendar", Tasks: true, TaskListName: "Tasks", AddressBookName: "Contacts", Limits: groupware.DefaultLimits, Mail: &groupware.Mailing{Language: "en", PerDay: 2},
			People: groupware.People{Sharing: groupware.WholeTenant, Delegates: true},
		},
		Still: func(context.Context, *groupware.User) (bool, error) { return !f.banned.Load(), nil },
		Count: func(result string) {
			f.mu.Lock()
			defer f.mu.Unlock()

			f.counts[result]++
		},
	}

	return f
}

// start lets the clock run until the end of the test.
func (f *fixture) start() {
	ctx, cancel := context.WithCancel(f.Context())
	ready := make(chan struct{}, 1)

	var work sync.WaitGroup

	work.Go(func() { _ = f.clock.Run(ctx) })
	work.Go(func() {
		_ = f.s.Store.Listen(ctx, func() { ready <- struct{}{} }, f.clock.Changed, func(_ int64, alert string) { f.rung <- alert })
	})

	f.Cleanup(func() {
		cancel()
		work.Wait()

		if f.log.Len() > 0 {
			f.Log(f.log.String())
		}
	})

	<-ready
}

func (f *fixture) person(name string) *groupware.User {
	f.Helper()

	u := &groupware.User{Tenant: f.clock.Tenant, Subject: name, Attribute: "uid", Name: name + "@example.org", Calendars: true, Tasks: true, Contacts: true}
	if err := f.s.Open(f.Context(), u, nil); err != nil {
		f.Fatal(err)
	}

	return u
}

func (f *fixture) write(u *groupware.User, do func(ctx context.Context, w *groupware.Writer) error) {
	f.Helper()

	if err := f.s.Write(f.Context(), u, func(w *groupware.Writer) error { return do(f.Context(), w) }); err != nil {
		f.Fatal(err)
	}
}

func calendar(ctx context.Context, w *groupware.Writer) *store.Collection {
	all, err := w.Collections(ctx, store.Calendar)
	if err != nil || len(all) == 0 {
		panic(fmt.Sprint("no calendar: ", err))
	}

	return all[0]
}

func parse(s string) (o object) {
	if err := json.Unmarshal([]byte(s), &o); err != nil {
		panic(err)
	}

	return o
}

// event makes one that starts at a time.
func (f *fixture) event(u *groupware.User, uid string, start time.Time, more string) {
	f.Helper()
	f.write(u, func(ctx context.Context, w *groupware.Writer) error {
		d := &groupware.Draft{New: &store.Item{In: []string{calendar(ctx, w).ID}, Data: parse(`{"@type":"Event","version":"2.0","uid":"` + uid + `","title":"Plan ` + uid + `",
			"updated":"2026-01-01T00:00:00Z","start":"` + start.UTC().Format("2006-01-02T15:04:05") + `","timeZone":"Etc/UTC","duration":"PT1H"` + more + `}`)}}
		if err := w.Apply(ctx, store.Event, []*groupware.Draft{d}); err != nil {
			return err
		}

		return d.Err
	})
}

func (f *fixture) set(u *groupware.User, data string) {
	f.Helper()
	f.write(u, func(ctx context.Context, w *groupware.Writer) error {
		c := calendar(ctx, w)
		n := maps.Clone(c.Data)
		maps.Copy(n, parse(data))

		_, err := w.UpdateCollection(ctx, c, n)

		return err
	})
}

func (f *fixture) expect(want ...string) {
	f.Helper()

	left := map[string]bool{}
	for _, w := range want {
		left[w] = true
	}

	for len(left) > 0 {
		select {
		case raw := <-f.rung:
			o := parse(raw)

			got := fmt.Sprint(o["accountId"], " ", o["uid"], " ", o["alertId"], " ", o["recurrenceId"])
			if !left[got] || (o["@type"] != "CalendarAlert" || o["calendarEventId"] == nil) && (o["@type"] != "TaskAlert" || o["taskId"] == nil) {
				f.Errorf("unexpected: %s", raw)
			}

			delete(left, got)
		case <-time.After(10 * time.Second):
			f.Fatal("did not ring: ", left)
		}
	}
}

func (f *fixture) quiet(d time.Duration) {
	f.Helper()

	select {
	case raw := <-f.rung:
		f.Error("unexpected: ", raw)
	case <-time.After(d):
	}
}

func (f *fixture) count(result string, want int) {
	f.Helper()

	got := 0

	for range 50 {
		f.mu.Lock()
		got = f.counts[result]
		f.mu.Unlock()

		if got == want {
			return
		}

		time.Sleep(100 * time.Millisecond)
	}

	f.Errorf("%s: %d instead of %d", result, got, want)
}

func (f *fixture) item(u *groupware.User, uid string) (i *store.Item) {
	f.Helper()

	if err := f.s.Read(f.Context(), u, func(r *groupware.Reader) error {
		all, err := r.ItemsWith(f.Context(), store.Event, uid)
		if err == nil {
			i = all[0]
		}

		return err
	}); err != nil {
		f.Fatal(err)
	}

	return i
}

func TestClock(t *testing.T) {
	f := newFixture(t)
	max, eva := f.person("max"), f.person("eva")
	f.start()

	// Eva sees the calendar of Max with alerts of her own.
	f.write(max, func(ctx context.Context, w *groupware.Writer) error {
		return w.Share(ctx, calendar(ctx, w), map[string]groupware.Rights{"p:eva": groupware.MayReadFreeBusy | groupware.MayReadItems | groupware.MayUpdatePrivate})
	})

	there, err := f.s.Visit(t.Context(), eva, "max")
	if err != nil {
		t.Fatal(err)
	}

	f.set(there, `{"isSubscribed":true,"defaultAlertsWithTime":{"e":{"trigger":{"offset":"-PT1S"}}}}`)

	time.Sleep(3 * time.Second) // all of that is known then

	soon := time.Now().Add(5 * time.Second)
	recurrence := soon.UTC().Format("2006-01-02T15:04:05")

	f.event(max, "one", soon, `,"alerts":{"now":{"trigger":{"offset":"PT0S"}},"past":{"trigger":{"offset":"-PT1H"}},"later":{"trigger":{"offset":"PT1H"}}}`)
	f.event(max, "row", soon, `,"recurrenceRule":{"frequency":"daily"},"alerts":{"m":{"trigger":{"offset":"-PT1S"},"action":"email"},"p":{"trigger":{"offset":"-PT1S"}}}`)
	f.event(max, "off", soon, `,"status":"cancelled","alerts":{"x":{"trigger":{"offset":"PT0S"}}}`)

	f.expect("max one now <nil>", "max row p "+recurrence)
	f.count("mail", 1)

	mails, err := f.s.Store.TakeMails(t.Context(), "t", time.Hour, 10)
	if err != nil || len(mails) != 1 {
		t.Fatal(mails, err)
	}

	if m, text := mails[0], string(mails[0].Content); m.Sender != "max@example.org" || m.Origin != m.Recipient || m.Recipient != "max@example.org" ||
		!strings.Contains(text, "Subject: Reminder: Plan row\r\n") || !strings.Contains(text, "Content-Type: text/plain") || !strings.Contains(text, "When: ") {
		t.Errorf("%+v %s", m, text)
	}

	// That alert is done, for the whole series.
	for range 50 {
		if text, _ := f.item(max, "row").Data["alerts"].(object)["m"].(object)["acknowledged"].(string); text >= soon.UTC().Add(-time.Second).Format(time.RFC3339) {
			break
		}

		time.Sleep(100 * time.Millisecond)
	}

	if e := f.item(max, "row").Data; e["alerts"].(object)["m"].(object)["acknowledged"] == nil || e["recurrenceOverrides"] != nil {
		t.Error(e)
	}

	// Eva wants the default alerts for one of them.
	soon = time.Now().Add(6 * time.Second)
	f.event(max, "two", soon, "")
	f.write(there, func(ctx context.Context, w *groupware.Writer) error {
		all, err := w.ItemsWith(ctx, store.Event, "two")
		if err != nil {
			return err
		}

		n := *all[0]
		n.Data = maps.Clone(n.Data)
		n.Data["useDefaultAlerts"] = true
		d := &groupware.Draft{Old: all[0], New: &n}

		if err := w.Apply(ctx, store.Event, []*groupware.Draft{d}); err != nil {
			return err
		}

		return d.Err
	})

	f.expect("max two e <nil>")

	// Nothing rings twice, and who may not log in any more hears nothing.
	f.banned.Store(true)
	f.event(max, "three", time.Now().Add(4*time.Second), `,"alerts":{"x":{"trigger":{"offset":"PT0S"}}}`)
	f.quiet(6 * time.Second)
	f.count("no_login", 1)
}

func TestBounds(t *testing.T) {
	f := newFixture(t)
	max := f.person("max")

	var alerts, mails []string

	for n := range 70 {
		alerts = append(alerts, fmt.Sprintf(`"a%d":{"trigger":{"offset":"PT%dS"}}`, n, n))
	}

	for n := range 4 {
		mails = append(mails, fmt.Sprintf(`"m%d":{"trigger":{"offset":"PT%dS"},"action":"email"}`, n, 100+n))
	}

	// Nothing ran for a while.
	f.event(max, "many", time.Now().Add(-time.Hour), `,"alerts":{`+strings.Join(append(alerts, mails...), ",")+`}`)
	f.event(max, "old", time.Now().Add(-20*time.Hour), `,"alerts":{"a":{"trigger":{"offset":"PT0S"}}}`)

	if err := f.s.Store.StirClocks(t.Context(), "t", []int64{max.Account}); err != nil {
		t.Fatal(err)
	}

	storetest.Exec(t, f.db, `UPDATE clocks SET since = now() - interval '2 days'`)
	f.start()

	f.count("shown", 56)
	f.count("mail", 2)
	f.count("no_mail", 2)
	f.count("too_many", 14)
}

func TestTaskAlerts(t *testing.T) {
	f := newFixture(t)
	max := f.person("max")
	f.start()

	soon := time.Now().Add(2 * time.Second).UTC()
	at := func(t time.Time) string { return `"` + t.Format("2006-01-02T15:04:05") + `","timeZone":"Etc/UTC"` }
	alert := func(id, to string) string {
		return `,"alerts":{"` + id + `":{"@type":"Alert","trigger":{"@type":"OffsetTrigger","offset":"PT0S","relativeTo":"` + to + `"}}}`
	}

	f.write(max, func(ctx context.Context, w *groupware.Writer) error {
		all, err := w.Collections(ctx, store.TaskList)
		if err != nil {
			return err
		}

		var drafts []*groupware.Draft

		for uid, more := range map[string]string{
			"due":       `,"due":` + at(soon) + alert("a", "end"),
			"done":      `,"progress":"completed","due":` + at(soon) + alert("a", "end"),
			"no-start":  `,"due":` + at(soon) + alert("a", "start"),
			"some-time": `,"alerts":{"a":{"@type":"Alert","trigger":{"@type":"AbsoluteTrigger","when":"` + soon.Format("2006-01-02T15:04:05Z") + `"}}}`,
		} {
			drafts = append(drafts, &groupware.Draft{New: &store.Item{In: []string{all[0].ID}, Data: parse(`{"@type":"Task","version":"2.0","uid":"` + uid + `","updated":"2026-01-01T00:00:00Z"` + more + `}`)}})
		}

		err = w.Apply(ctx, store.Task, drafts)
		for _, d := range drafts {
			err = errors.Join(err, d.Err)
		}

		return err
	})

	f.expect("max due a <nil>", "max some-time a <nil>")
	f.quiet(time.Second)
}
