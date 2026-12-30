// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package davserver_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/imip/imiptest"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/storetest"
)

// sent are the recipients and methods of the mails that wait. They count as
// delivered from now on.
func (f *fixture) sent(want ...string) (found []imiptest.Mail) {
	f.Helper()

	all, err := f.s.Store.TakeMails(f.Context(), "t", time.Hour, 1000)
	if err != nil {
		f.Fatal(err)
	}

	var got []string

	for _, m := range all {
		got = append(got, m.Method+" "+m.Recipient)
		found = append(found, imiptest.Read(f, m.Content))

		m.Phase, m.Status = store.Ended, "1.2"
		if err := f.s.Store.PutMail(f.Context(), "t", m, 0); err != nil {
			f.Fatal(err)
		}

		if err := f.s.Noted(f.Context(), "t", m); err != nil {
			f.Fatal(err)
		}
	}

	slices.Sort(got)

	if !slices.Equal(got, want) {
		f.Errorf("sent %q instead of %q", got, want)
	}

	return found
}

func newScheduling(t *testing.T) *fixture {
	t.Helper()

	f := newFixture(t)
	f.u.Tenant.Mail, f.u.Tenant.Enter = &groupware.Mailing{Language: "en", ProdID: "-//Test//EN", PerDay: 100}, true
	f.serve()

	return f
}

// receive hands in a mail for the person.
func (f *fixture) receive(m imiptest.Mail, want string) {
	f.Helper()

	o, err := f.s.Receive(f.Context(), f.u.Tenant, groupware.Letter{Account: f.u.Name, MessageID: m.ID, From: m.From, Calendar: m.Calendar})
	if err != nil {
		f.Fatal(err)
	}

	if got := strings.TrimSpace(o.Result + " " + o.Reason); got != want {
		f.Errorf("%q instead of %q", got, want)
	}
}

// only is the address of the only event in the default calendar.
func (f *fixture) only() string {
	f.Helper()

	text := f.want(207, "PROPFIND", cal2, "", depth1)

	all := regexp.MustCompile(`<D:href>([^<]+\.ics)</D:href>`).FindAllStringSubmatch(text, -1)
	if len(all) != 1 {
		f.Fatal(text)
	}

	return all[0][1]
}

const cal2 = "/caldav/calendars/2/default/"

const meeting = "DTSTART:21000105T100000Z\nDTEND:21000105T110000Z\nSUMMARY:Plan\nORGANIZER:mailto:max@example.org\n" +
	"ATTENDEE;PARTSTAT=ACCEPTED:mailto:max@example.org\nATTENDEE:mailto:eva@example.org\nATTENDEE;SCHEDULE-AGENT=CLIENT:mailto:own@example.net\n"

func TestSchedulingDiscovery(t *testing.T) {
	f := newScheduling(t)
	eva := f.as("eva")

	f.want(207, "PROPFIND", "/caldav/principals/1/", `<propfind`+xmlns+`><prop><C:schedule-inbox-URL/><C:schedule-outbox-URL/></prop></propfind>`, depth0,
		"<C:schedule-inbox-URL><D:href>/caldav/scheduling/1/inbox/</D:href>", "/caldav/scheduling/1/outbox/")
	f.want(207, "PROPFIND", "/caldav/scheduling/1/inbox/", `<propfind`+xmlns+`><prop><resourcetype/><C:schedule-default-calendar-URL/><current-user-privilege-set/></prop></propfind>`, depth1,
		"<C:schedule-inbox/>", "<D:href>"+cal+"</D:href>", "<C:schedule-deliver/>")
	f.want(207, "PROPFIND", "/caldav/scheduling/1/outbox/", `<propfind`+xmlns+`><prop><resourcetype/></prop></propfind>`, depth1, "<C:schedule-outbox/>")
	f.want(207, "REPORT", "/caldav/scheduling/1/inbox/", `<C:calendar-query`+xmlns+`><prop><getetag/></prop><C:filter><C:comp-filter name="VCALENDAR"/></C:filter></C:calendar-query>`, depth1, "!<D:response>")
	f.want(207, "REPORT", "/caldav/scheduling/1/inbox/", `<C:calendar-multiget`+xmlns+`><prop><getetag/></prop><href>/caldav/scheduling/1/inbox/x.ics</href></C:calendar-multiget>`, depth0, "404")
	f.want(405, "DELETE", "/caldav/scheduling/1/inbox/", "", nil)
	f.want(404, "PROPFIND", "/caldav/scheduling/1/other/", "", depth0)
	eva.want(404, "PROPFIND", "/caldav/scheduling/1/inbox/", "", depth0)

	if w := f.do("PROPFIND", home, "", depth0...); !strings.Contains(w.Header().Get("DAV"), "calendar-auto-schedule") {
		t.Error(w.Header())
	}

	quiet := newFixture(t)
	quiet.want(404, "PROPFIND", "/caldav/scheduling/1/inbox/", "", depth0)
	quiet.want(207, "PROPFIND", "/caldav/principals/1/", `<propfind`+xmlns+`><prop><C:schedule-inbox-URL/></prop></propfind>`, depth0, "404")
}

func TestScheduling(t *testing.T) {
	f := newScheduling(t)
	eva := f.as("eva")

	w := f.do("PUT", cal+"a.ics", vevent("a", meeting))
	tag := w.Header().Get("Schedule-Tag")

	if w.Code != 201 || tag == "" {
		t.Fatal(w.Code, w.Header())
	}

	invitation := f.sent("request eva@example.org")[0]
	if strings.Contains(invitation.Calendar, "SCHEDULE-") {
		t.Error(invitation)
	}

	text := f.want(200, "GET", cal+"a.ics", "", nil, "SCHEDULE-STATUS=1.2:mailto:eva@example.org", "SCHEDULE-AGENT=CLIENT:mailto:own@example.net")
	if got := f.do("GET", cal+"a.ics", "").Header().Get("Schedule-Tag"); got != tag {
		t.Error("the delivery changed the tag", got, tag)
	}

	// What the server wrote into the text changes nothing when it comes back.
	f.want(204, "PUT", cal+"a.ics", text, nil)
	f.sent()

	tag = f.do("GET", cal+"a.ics", "").Header().Get("Schedule-Tag")

	eva.receive(invitation, "entered")

	name := eva.only()
	theirs := eva.want(200, "GET", name, "", nil, "SUMMARY:Plan", "!SCHEDULE-")
	before := eva.do("GET", name, "").Header().Get("Schedule-Tag")
	yes := strings.Replace(theirs, "ATTENDEE:mailto:eva", "ATTENDEE;PARTSTAT=ACCEPTED:mailto:eva", 1)

	if yes == theirs {
		yes = strings.Replace(theirs, "PARTSTAT=NEEDS-ACTION", "PARTSTAT=ACCEPTED", 1)
	}

	eva.want(204, "PUT", name, yes, []string{"If-Schedule-Tag-Match: " + before})

	answer := eva.sent("reply max@example.org")[0]
	eva.want(200, "GET", name, "", nil, "SCHEDULE-STATUS=1.2:mailto:max@example.org")

	etag := f.do("GET", cal+"a.ics", "").Header().Get("ETag")
	f.receive(answer, "updated")
	f.want(200, "GET", cal+"a.ics", "", nil, "PARTSTAT=ACCEPTED;SCHEDULE-STATUS=1.2:mailto:eva@example.org")

	if w := f.do("GET", cal+"a.ics", ""); w.Header().Get("Schedule-Tag") != tag || w.Header().Get("ETag") == etag {
		t.Error("an answer changes the ETag and not the tag", w.Header())
	}

	// A program that has not heard of the answer does not undo it.
	f.want(412, "PUT", cal+"a.ics", text, []string{`If-Schedule-Tag-Match: "x"`})
	f.want(204, "PUT", cal+"a.ics", strings.Replace(text, "SUMMARY:Plan", "SUMMARY:New", 1), []string{"If-Schedule-Tag-Match: " + tag})
	f.want(200, "GET", cal+"a.ics", "", nil, "SUMMARY:New", "PARTSTAT=ACCEPTED;SCHEDULE-STATUS=1.0:mailto:eva@example.org")
	eva.receive(f.sent("request eva@example.org")[0], "updated")

	// Another time asks again.
	f.want(204, "PUT", cal+"a.ics", strings.Replace(f.want(200, "GET", cal+"a.ics", "", nil), "T110000Z", "T120000Z", 1), nil)
	f.want(200, "GET", cal+"a.ics", "", nil, "SEQUENCE:1", "PARTSTAT=NEEDS-ACTION;SCHEDULE-STATUS=1.0:mailto:eva@example.org", "PARTSTAT=ACCEPTED:mailto:max@example.org")
	eva.receive(f.sent("request eva@example.org")[0], "updated")
	eva.want(200, "GET", name, "", nil, "T120000Z", "!PARTSTAT=ACCEPTED;SCHEDULE-STATUS=1.2:mailto:eva")

	forced := strings.Replace(f.want(200, "GET", cal+"a.ics", "", nil), "SCHEDULE-STATUS=1.2:mailto:eva", "SCHEDULE-FORCE-SEND=REQUEST:mailto:eva", 1)
	f.want(204, "PUT", cal+"a.ics", forced, nil)
	f.sent("request eva@example.org")
	f.want(200, "GET", cal+"a.ics", "", nil, "!FORCE")

	eva.want(204, "DELETE", name, "", []string{"Schedule-Reply: F"})
	eva.sent()

	eva.receive(invitation, "entered")
	eva.want(204, "DELETE", eva.only(), "", nil)
	eva.sent("reply max@example.org")

	f.want(204, "DELETE", cal+"a.ics", "", nil)
	f.sent("cancel eva@example.org")
}

// Who is taken out of an event learns it with a new number, which the event has
// then as well.
func TestTakenOut(t *testing.T) {
	f := newScheduling(t)
	text := vevent("a", "DTSTART:21000105T110000Z\nDTEND:21000105T120000Z\nORGANIZER:mailto:max@example.org\nATTENDEE;PARTSTAT=ACCEPTED:mailto:max@example.org\n"+
		"ATTENDEE:mailto:eva@example.org\nATTENDEE:mailto:kim@example.net\n")

	f.want(201, "PUT", cal+"a.ics", text, nil)
	f.sent("request eva@example.org", "request kim@example.net")

	f.want(204, "PUT", cal+"a.ics", strings.Replace(text, "ATTENDEE:mailto:eva@example.org\r\n", "", 1), nil)

	if mail := f.sent("cancel eva@example.org")[0]; strings.Contains(mail.Calendar, "STATUS:CANCELLED") {
		t.Error(mail)
	}

	f.want(200, "GET", cal+"a.ics", "", nil, "SEQUENCE:1", "!eva@")
}

func TestFreeTimeOfOthers(t *testing.T) {
	f := newScheduling(t)
	eva := f.as("eva")

	f.want(201, "PUT", cal+"b.ics", vevent("b", "DTSTART:21000105T100000Z\nDTEND:21000105T110000Z\n"), nil)
	eva.want(201, "PUT", "/caldav/calendars/2/default/c.ics", vevent("c", "DTSTART:21000105T120000Z\nDTEND:21000105T130000Z\nSTATUS:TENTATIVE\n"), nil)

	ask := func(more string) string {
		return strings.ReplaceAll("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:x\nMETHOD:REQUEST\nBEGIN:VFREEBUSY\nUID:q\nDTSTAMP:21000101T000000Z\nDTSTART:21000105T000000Z\nDTEND:21000106T000000Z\n"+
			more+"END:VFREEBUSY\nEND:VCALENDAR\n", "\n", "\r\n")
	}

	const (
		out    = "/caldav/scheduling/1/outbox/"
		people = "ORGANIZER:mailto:max@example.org\nATTENDEE:mailto:max@example.org\nATTENDEE:mailto:eva@example.org\nATTENDEE:mailto:nobody@example.net\n"
	)

	kind := []string{"Content-Type: text/calendar; charset=utf-8"}

	f.want(200, "POST", out, ask(people), kind, "FBTYPE=BUSY:21000105T100000Z/21000105T110000Z", "METHOD:REPLY", "3.8;No authority", "3.7;Invalid calendar user", "!T120000Z")

	if err := eva.s.Write(t.Context(), eva.u, func(w *groupware.Writer) error {
		c, err := w.Home(t.Context())
		if err != nil {
			return err
		}

		return w.Share(t.Context(), c, map[string]groupware.Rights{store.PersonPrefix + "s": groupware.MayReadFreeBusy})
	}); err != nil {
		t.Fatal(err)
	}

	f.want(200, "POST", out, ask(people), kind, "FBTYPE=BUSY-TENTATIVE:21000105T120000Z/21000105T130000Z", "!3.8")

	// Without a rule for people nobody hears that she is there.
	if err := f.s.PutPeopleRule(t.Context(), f.u.Tenant, &store.PeopleRule{}); err != nil {
		t.Fatal(err)
	}

	f.want(200, "POST", out, ask(people), kind, "3.7;Invalid calendar user", "!3.8", "!T120000Z", "FBTYPE=BUSY:21000105T100000Z")
	storetest.LetShare(t, f.s.Store, "t")

	f.want(403, "POST", out, ask(strings.Replace(people, "ORGANIZER:mailto:max", "ORGANIZER:mailto:eva", 1)), kind, "valid-organizer")
	f.want(400, "POST", out, ask("ORGANIZER:mailto:max@example.org\n"), kind, "valid-scheduling-message")
	f.want(403, "POST", out, "nonsense", kind, "valid-calendar-data")
	f.want(403, "POST", out, ask(people), nil, "supported-calendar-data")
	f.want(405, "POST", "/caldav/scheduling/1/inbox/", ask(people), kind)
}

func TestRooms(t *testing.T) {
	f := newScheduling(t)

	if err := f.s.PutPlace(t.Context(), f.u.Tenant, groupware.Place{Subject: "room_b", Kind: store.Room, Address: "berlin@example.org", Name: "Room Berlin"}); err != nil {
		t.Fatal(err)
	}

	f.want(207, "REPORT", "/caldav/principals/", `<principal-property-search`+xmlns+`><property-search><prop><displayname/></prop><match>berlin</match></property-search>`+
		`<prop><displayname/><C:calendar-user-type/><C:calendar-user-address-set/></prop></principal-property-search>`, depth0, "Room Berlin", ">ROOM<", "mailto:berlin@example.org")

	book := func(uid string) {
		f.want(201, "PUT", cal+uid+".ics", vevent(uid, "DTSTART:21000105T100000Z\nDTEND:21000105T110000Z\nSUMMARY:Plan\nORGANIZER:mailto:max@example.org\n"+
			"ATTENDEE;PARTSTAT=ACCEPTED:mailto:max@example.org\nATTENDEE;CUTYPE=ROOM;PARTSTAT=NEEDS-ACTION:mailto:berlin@example.org\n"), nil)

		for range 2 { // the request and the reply
			all, err := f.s.Store.TakeMails(t.Context(), "t", time.Hour, 10)
			if err != nil || len(all) != 1 {
				t.Fatal(len(all), err)
			}

			if ok, err := f.s.Hand(t.Context(), f.u.Tenant, all[0]); !ok || err != nil {
				t.Fatal(ok, err)
			}
		}
	}

	book("a")
	f.want(200, "GET", cal+"a.ics", "", nil, "CUTYPE=ROOM", "PARTSTAT=ACCEPTED;", "berlin@example.org")
	book("b")
	f.want(200, "GET", cal+"b.ics", "", nil, "PARTSTAT=DECLINED")

	f.want(200, "POST", "/caldav/scheduling/1/outbox/", strings.ReplaceAll("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:x\nMETHOD:REQUEST\nBEGIN:VFREEBUSY\nUID:q\nDTSTAMP:21000101T000000Z\n"+
		"DTSTART:21000105T000000Z\nDTEND:21000106T000000Z\nORGANIZER:mailto:max@example.org\nATTENDEE:mailto:berlin@example.org\nEND:VFREEBUSY\nEND:VCALENDAR\n", "\n", "\r\n"),
		[]string{"Content-Type: text/calendar; charset=utf-8"}, "FBTYPE=BUSY:21000105T100000Z/21000105T110000Z")

	// Its calendar is not among those of the people.
	f.want(207, "PROPFIND", home, "", depth1, "!Berlin")
}
