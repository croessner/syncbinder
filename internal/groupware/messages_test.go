//go:build pgtest

// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware_test

import (
	"bytes"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/imip/imiptest"
	"github.com/croessner/syncbinder/internal/itip"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

const guests = `,"title":"Plan","organizerCalendarAddress":"mailto:%me%","participants":{
	"m":{"@type":"Participant","calendarAddress":"mailto:%me%","isOwner":true,"participationStatus":"accepted"},
	"e":{"@type":"Participant","name":"Eva","calendarAddress":"mailto:eva@example.net","expectReply":true},
	"t":{"@type":"Participant","calendarAddress":"mailto:tom@example.net"}}`

func (f *fixture) meeting(uid, more string) *store.Item {
	f.Helper()

	return event(f, uid, strings.ReplaceAll(guests, "%me%", f.u.Name)+more, f.collections(store.Calendar)[0].ID)
}

func (f *fixture) send(d *groupware.Draft) error {
	f.Helper()

	d.Send, d.SendAll = &itip.Wish{}, true

	return f.try(d)
}

// mails returns those that wait, as method and recipient, and their text.
func (f *fixture) mails() (all []string, text string) {
	f.Helper()

	found, err := f.s.Store.TakeMails(f.Context(), f.u.Tenant.Name, time.Hour, 1000)
	if err != nil {
		f.Fatal(err)
	}

	for _, m := range found {
		all = append(all, m.Method+" "+m.Recipient)
		text += string(m.Content)

		if m.Sender != f.u.Name || m.Origin != f.u.Name || m.Dispatched == nil || !bytes.Contains(m.Content, []byte("Message-ID: <"+m.ID+"@example.org>")) {
			f.Errorf("%+v", m)
		}
	}

	slices.Sort(all)

	return all, text
}

func (f *fixture) sent(want ...string) string {
	f.Helper()

	got, text := f.mails()
	if !slices.Equal(got, want) {
		f.Errorf("sent %q instead of %q", got, want)
	}

	return text
}

func TestMessages(t *testing.T) {
	f := newFixture(t)
	f.u.Name, f.u.DisplayName = "max@example.org", "Max"

	if err := f.s.Open(t.Context(), f.u, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}

	f.s.Now = func() time.Time { return time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC) }

	refused(t, f.send(&groupware.Draft{New: f.meeting("a", "")}), groupware.ErrNoMessage)

	// CalDAV programs hear of it later.
	if err := f.try(&groupware.Draft{New: f.meeting("late", ""), Send: &itip.Wish{}}); err != nil {
		t.Fatal(err)
	}

	f.u.Tenant.Mail = &groupware.Mailing{Language: "en", ProdID: "-//Test//EN", PerDay: 12}
	called := 0
	f.s.Mailed = func(string) { called++ }

	if err := f.send(&groupware.Draft{New: f.meeting("a", "")}); err != nil {
		t.Fatal(err)
	}

	if text := f.sent("request eva@example.net", "request tom@example.net"); !strings.Contains(text, "Subject: Invitation: Plan") || !strings.Contains(text, `To: "Eva" <eva@example.net>`) {
		t.Error(text)
	}

	if called != 1 {
		t.Error("nobody is called")
	}

	// Without the wish nothing is sent.
	if err := f.edit(f.one("a"), func(o object) { o["title"] = "Quiet" }); err != nil {
		t.Fatal(err)
	}

	f.sent()

	change := func(uid string, do func(o object)) error {
		i := f.one(uid)
		n := *i
		n.Data = jsobj.Clone(i.Data)
		do(n.Data)

		return f.send(&groupware.Draft{Old: i, New: &n})
	}

	if err := change("a", func(o object) {
		delete(o["participants"].(object), "t")
		o["start"] = "2026-01-05T10:00:00"
		o["sequence"] = 1.0
	}); err != nil {
		t.Fatal(err)
	}

	f.sent("cancel tom@example.net", "request eva@example.net")

	refused(t, change("a", func(o object) { o["participants"].(object)["e"].(object)["calendarAddress"] = "tel:+4912345" }), groupware.ErrNoMessage)

	if err := f.send(&groupware.Draft{Old: f.one("a")}); err != nil {
		t.Fatal(err)
	}

	f.sent("cancel eva@example.net")

	// What is over concerns nobody.
	past := f.meeting("past", "")
	past.Data["start"] = "2025-01-05T10:00:00"

	if err := f.send(&groupware.Draft{New: past}); err != nil {
		t.Fatal(err)
	}

	f.sent()

	// It ended yesterday, or only the rule goes on.
	for uid, patch := range map[string]object{
		"yesterday": {"start": "2026-01-01T10:00:00"},
		"rule":      {"start": "2020-01-05T10:00:00", "recurrenceRule": object{"@type": "RecurrenceRule", "frequency": "yearly", "until": "2026-01-04T10:00:00"}},
	} {
		past := f.meeting(uid, "")
		maps.Copy(past.Data, patch)

		if err := f.send(&groupware.Draft{New: past}); err != nil {
			t.Fatal(uid, err)
		}

		f.sent()
	}

	// A refused change sends nothing.
	twice := f.meeting("late", "")
	if err := f.send(&groupware.Draft{New: twice}); !errors.Is(err, groupware.ErrExists) {
		t.Error(err)
	}

	f.sent()

	// Not more than so many in a day.
	for _, uid := range []string{"b", "c", "d"} {
		if err := f.send(&groupware.Draft{New: f.meeting(uid, "")}); err != nil {
			t.Fatal(uid, err)
		}
	}

	refused(t, f.send(&groupware.Draft{New: f.meeting("x", "")}), groupware.ErrTooMany)
}

func TestMessagesOfDelegate(t *testing.T) {
	owner := newFixture(t)
	owner.u.Name = "max@example.org"

	if err := owner.s.Open(t.Context(), owner.u, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}

	owner.s.Now = func() time.Time { return time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC) }
	owner.u.Tenant.Mail = &groupware.Mailing{Language: "de", ProdID: "-//Test//EN", PerDay: 100}
	eve := owner.person("eve")

	if err := owner.share(owner.collections(store.Calendar)[0], "p:eve", all); err != nil {
		t.Fatal(err)
	}

	there := eve.at(owner)
	i := event(t, "a", strings.ReplaceAll(guests, "%me%", "max@example.org"), owner.collections(store.Calendar)[0].ID)

	d := &groupware.Draft{New: i, Send: &itip.Wish{}, SendAll: true}
	if err := there.try(d); err != nil {
		t.Fatal(err)
	}

	owner.sent("request eva@example.net", "request tom@example.net")
}

// letter returns the mail that waits for somebody as its mail server gets it.
func (f *fixture) letter(to *fixture) groupware.Letter {
	f.Helper()

	found, err := f.s.Store.TakeMails(f.Context(), f.u.Tenant.Name, time.Hour, 1000)
	if err != nil || len(found) != 1 || found[0].Recipient != to.u.Name {
		f.Fatal(len(found), err)
	}

	m := imiptest.Read(f, found[0].Content)

	return groupware.Letter{Account: to.u.Name, MessageID: m.ID, From: m.From, Calendar: m.Calendar}
}

func (f *fixture) receive(m groupware.Letter, want string) {
	f.Helper()

	o, err := f.s.Receive(f.Context(), f.u.Tenant, m)
	if err != nil {
		f.Fatal(err)
	}

	if got := strings.TrimSpace(o.Result + " " + o.Reason); got != want {
		f.Errorf("%q instead of %q", got, want)
	}
}

func statusOf(i *store.Item, address string) string {
	for _, p := range i.Data["participants"].(object) {
		if p.(object)["calendarAddress"] == "mailto:"+address {
			s, _ := p.(object)["participationStatus"].(string)

			return s
		}
	}

	return "nobody"
}

func (f *fixture) enter(yes bool) {
	f.Helper()

	if err := f.s.EnterInvitations(f.Context(), f.u, yes); err != nil {
		f.Fatal(err)
	}
}

func TestReceive(t *testing.T) {
	max := newFixture(t)
	max.u.Name = "max@example.org"
	max.u.Tenant.Mail, max.u.Tenant.Enter = &groupware.Mailing{Language: "en", ProdID: "-//Test//EN", PerDay: 100}, true

	if err := max.s.Open(t.Context(), max.u, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}

	max.s.Now = func() time.Time { return time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC) }
	eva := max.person("eva")

	const both = `,"title":"Plan","organizerCalendarAddress":"mailto:max@example.org","participants":{
		"m":{"@type":"Participant","name":"Max","calendarAddress":"mailto:max@example.org","isOwner":true,"participationStatus":"accepted"},
		"e":{"@type":"Participant","calendarAddress":"mailto:eva@example.org","expectReply":true}}`

	if err := max.send(&groupware.Draft{New: event(t, "a", both, max.collections(store.Calendar)[0].ID)}); err != nil {
		t.Fatal(err)
	}

	invitation := max.letter(eva)

	forged := invitation
	forged.Calendar = strings.Replace(forged.Calendar, "SUMMARY:Plan", "SUMMARY:Pay", 1)
	eva.receive(forged, "ignored sender")

	forged.MessageID, forged.From, forged.Authenticated = "<x@example.net>", "mallory@example.net", true
	eva.receive(forged, "ignored sender")

	other := invitation
	other.Account = "nobody@example.org"
	eva.receive(other, "ignored no_calendar")

	other.Account = "max@example.org"
	eva.receive(other, "ignored own_event")

	broken := invitation
	broken.Authenticated, broken.Calendar = true, "BEGIN:VCALENDAR"
	eva.receive(broken, "ignored invalid")

	eva.u.Tenant.Enter = false
	eva.receive(invitation, "ignored not_entered")

	eva.u.Tenant.Enter = true
	eva.enter(false)
	eva.receive(invitation, "ignored not_entered")

	eva.enter(true)
	eva.receive(invitation, "entered")

	// What is there changes also without the wish.
	eva.enter(false)
	eva.receive(invitation, "updated")
	eva.enter(true)

	i := eva.one("a")
	if i == nil || i.Data["title"] != "Plan" || i.Data["useDefaultAlerts"] != true || statusOf(i, "eva@example.org") != "needs-action" && statusOf(i, "eva@example.org") != "" {
		t.Fatalf("%+v", i)
	}

	if n := eva.news(store.EventNotice); len(n) != 1 || n[0].Data["changedBy"].(object)["name"] != "Max" {
		t.Errorf("%+v", n)
	}

	eva.receive(invitation, "updated") // again, without a change

	if n := eva.news(store.EventNotice); len(n) != 1 {
		t.Errorf("%d", len(n))
	}

	accept := *i
	accept.Data = jsobj.Clone(i.Data)

	for _, p := range accept.Data["participants"].(object) {
		if p := p.(object); p["calendarAddress"] == "mailto:eva@example.org" {
			p["participationStatus"] = "accepted"
			delete(p, "expectReply")
		}
	}

	if err := eva.send(&groupware.Draft{Old: i, New: &accept}); err != nil {
		t.Fatal(err)
	}

	answer := eva.letter(max)

	// The mail program of a stranger proves itself by its domain only.
	outside := answer
	outside.MessageID, outside.From = "<y@example.org>", "eva@example.org"
	max.receive(outside, "ignored sender")

	outside.Authenticated = true
	max.receive(outside, "updated")

	if got := statusOf(max.one("a"), "eva@example.org"); got != "accepted" {
		t.Error(got)
	}

	max.receive(answer, "updated")
	max.sent()

	if err := max.send(&groupware.Draft{Old: max.one("a")}); err != nil {
		t.Fatal(err)
	}

	eva.receive(max.letter(eva), "updated")

	if got := eva.one("a").Data["status"]; got != "cancelled" {
		t.Error(got)
	}

	eva.receive(invitation, "ignored stale")
}
