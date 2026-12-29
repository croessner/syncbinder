// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"context"
	"errors"
	"maps"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/davxml"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/itip"
	"github.com/croessner/syncbinder/internal/store"
)

// Scheduling by the server (RFC 6638). What arrives gets into the calendar at
// once, so the inbox is always empty.

const (
	mailboxes = "scheduling"
	inboxName = "inbox"
	outName   = "outbox"

	// maxFreeBusy bounds a request for the free time of others.
	maxFreeBusy = 1 << 20
)

// schedules limits a property to a server that sends messages.
func schedules(where func(*resource) bool, p property) property {
	return func(q *request, s *resource) (*node, error) {
		if !q.scheduling || !where(s) {
			return nil, nil //nolint:nilnil // the resource has no such property
		}

		return p(q, s)
	}
}

// mine is the principal of the user.
func mine(q *request, s *resource) bool {
	return s.at.level == atPrincipal && s.at.account == q.person.Account
}

func mailbox(local string, l level) property {
	return schedules(at(atPrincipal), func(q *request, s *resource) (*node, error) {
		if !mine(q, s) {
			return nil, nil //nolint:nilnil // the resource has no such property
		}

		return davxml.New(davxml.CalDAV, local, davxml.Href(own(q, l))), nil
	})
}

var schedulingProperties = map[davxml.Name]property{
	name(davxml.CalDAV, "schedule-inbox-URL"):  mailbox("schedule-inbox-URL", atInbox),
	name(davxml.CalDAV, "schedule-outbox-URL"): mailbox("schedule-outbox-URL", atOutbox),
	name(davxml.CalDAV, "schedule-default-calendar-URL"): schedules(at(atInbox), func(q *request, s *resource) (*node, error) {
		c, err := s.r.Home(q.ctx)
		if err != nil || c == nil {
			return nil, err
		}

		return davxml.New(davxml.CalDAV, "schedule-default-calendar-URL", davxml.Href(q.href(address{level: atCollection, account: q.person.Account, collection: c.Name}))), nil
	}),
	name(davxml.CalDAV, "schedule-tag"): schedules(at(atObject), fixed(func(_ *request, s *resource) *node {
		return davxml.Text(davxml.CalDAV, "schedule-tag", scheduleTag(s.r.Access(), s.entry))
	})),
}

var allCalendarProperties = func() map[davxml.Name]property {
	all := maps.Clone(calendarProperties)
	maps.Copy(all, schedulingProperties)

	return all
}()

// scheduleTag stays the same while only others answer.
func scheduleTag(access string, e *store.Entry) string {
	n := strconv.FormatInt(e.Tag, 36)
	if access != "" {
		n += "." + access
	}

	return `"` + n + `"`
}

func (q *request) tagged(e *store.Entry, access string) {
	if q.scheduling && e != nil {
		q.w.Header().Set("Schedule-Tag", scheduleTag(access, e))
	}
}

// tagAt tells the tag of the resource that a change left at an address.
func (q *request) tagAt(w *groupware.Writer, a address) error {
	if !q.scheduling {
		return nil
	}

	s, err := q.open(&w.Reader, a)
	if errors.Is(err, store.ErrNotFound) {
		return nil // others do not see what is private
	} else if err != nil {
		return err
	}

	q.tagged(s.entry, w.Access())

	return nil
}

// unchanged checks the header If-Schedule-Tag-Match.
func (q *request) unchanged(e *store.Entry) error {
	want := strings.TrimSpace(q.r.Header.Get("If-Schedule-Tag-Match"))
	if !q.scheduling || want == "" {
		return nil
	}

	if e == nil || want != scheduleTag(q.access, e) {
		return groupware.ErrPrecondition
	}

	return nil
}

// organize says what the server has to do for the messages of a change.
func (q *request) organize(w *groupware.Writer) {
	if q.scheduling {
		w.Sending = &itip.Wish{Decline: !strings.EqualFold(strings.TrimSpace(q.r.Header.Get("Schedule-Reply")), "F")}
		w.Unaware = q.r.Header.Get("If-Schedule-Tag-Match") != ""
	}
}

// instructions takes what a program says to the server about messages out of a
// text, and notes it for the change.
func instructions(w *groupware.Writer, text string) string {
	if !strings.Contains(strings.ToUpper(text), "SCHEDULE-") {
		return text
	}

	all, err := contentline.Parse(text, contentline.DefaultLimits)
	if err != nil {
		return text // the converter says what is wrong
	}

	var b strings.Builder

	for _, c := range all {
		for _, e := range c.Components {
			for i := range e.Properties {
				p := &e.Properties[i]
				if p.Name != "ATTENDEE" && p.Name != "ORGANIZER" {
					continue
				}

				if w.Sending != nil {
					instruct(w.Sending, p)
				}

				p.Params = slices.DeleteFunc(p.Params, func(q contentline.Param) bool { return q.Name == "SCHEDULE-STATUS" || q.Name == "SCHEDULE-FORCE-SEND" })
			}
		}

		b.WriteString(c.String())
	}

	return b.String()
}

func instruct(w *itip.Wish, p *contentline.Property) {
	if agent := p.Param("SCHEDULE-AGENT"); agent != "" && !strings.EqualFold(agent, "SERVER") {
		w.Without = append(w.Without, p.Value)
	} else if force := p.Param("SCHEDULE-FORCE-SEND"); strings.EqualFold(force, map[string]string{"ATTENDEE": "REQUEST", "ORGANIZER": "REPLY"}[p.Name]) {
		w.Force = append(w.Force, p.Value)
	}
}

// delivered writes into a text what became of the messages about its event.
func delivered(ctx context.Context, r *groupware.Reader, uid, text string) (string, error) {
	if r.User.Tenant.Mail == nil || !r.IsOwner() || !strings.Contains(text, "ATTENDEE") {
		return text, nil
	}

	found, err := r.Deliveries(ctx, []string{uid})
	if err != nil || len(found) == 0 {
		return text, err
	}

	all, err := contentline.Parse(text, contentline.DefaultLimits)
	if err != nil {
		return "", err
	}

	for _, e := range all[0].Components {
		for i, p := range e.Properties {
			if p.Name != "ATTENDEE" && p.Name != "ORGANIZER" {
				continue
			}

			for _, d := range found {
				if len(p.Value) > 7 && strings.EqualFold(p.Value[7:], d.Recipient) {
					e.Properties[i] = p.With("SCHEDULE-STATUS", d.Status)
				}
			}
		}
	}

	return all[0].String(), nil
}

// freeTime answers a request for the free time of others at the outbox.
func (q *request) freeTime() error {
	if t, _, _ := mime.ParseMediaType(q.r.Header.Get("Content-Type")); t != calendarType {
		return condition(http.StatusForbidden, davxml.New(davxml.CalDAV, "supported-calendar-data"), "the type has to be "+calendarType)
	}

	text, err := q.readBody(maxFreeBusy)
	if err != nil {
		return err
	}

	ask, p, err := q.question(text)
	if err != nil {
		return err
	}

	out := davxml.New(davxml.CalDAV, "schedule-response")

	for _, a := range ask.Properties {
		if a.Name != "ATTENDEE" {
			continue
		}

		one := davxml.New(davxml.CalDAV, "response", davxml.New(davxml.CalDAV, "recipient", davxml.Href(a.Value)))
		out.Add(one)

		status, times, err := q.timesOf(a.Value, p)
		if err != nil {
			return err
		}

		if one.Add(davxml.Text(davxml.CalDAV, "request-status", status)); times != nil {
			one.Add(davxml.Text(davxml.CalDAV, "calendar-data", reply(q.prodID, ask, a, p, times)))
		}
	}

	q.xml(http.StatusOK, out)

	return nil
}

// question reads the request.
func (q *request) question(text string) (*contentline.Component, period, error) {
	wrong := condition(http.StatusBadRequest, davxml.New(davxml.CalDAV, "valid-scheduling-message"), "a VFREEBUSY of the method REQUEST with UID, DTSTAMP, ORGANIZER, ATTENDEE, DTSTART and DTEND in UTC is needed")

	all, err := contentline.Parse(text, contentline.DefaultLimits)
	if err != nil || len(all) != 1 {
		return nil, period{}, condition(http.StatusForbidden, davxml.New(davxml.CalDAV, "valid-calendar-data"), "the text is no iCalendar object")
	}

	parts := slices.DeleteFunc(slices.Clone(all[0].Components), func(c *contentline.Component) bool { return c.Name == "VTIMEZONE" })
	if !strings.EqualFold(all[0].Value("METHOD"), "REQUEST") || len(parts) != 1 || parts[0].Name != "VFREEBUSY" {
		return nil, period{}, wrong
	}

	ask := parts[0]
	_, err = utc(ask.Value("DTSTAMP"))

	// RFC 5546, section 3.3.2.
	if err != nil || slices.ContainsFunc([]string{"UID", "DTSTAMP", "DTSTART", "DTEND", "ORGANIZER"}, func(one string) bool {
		return len(named(ask.Properties, one)) != 1 || ask.Value(one) == ""
	}) {
		return nil, period{}, wrong
	}

	from, err1 := utc(ask.Value("DTSTART"))
	to, err2 := utc(ask.Value("DTEND"))
	people := len(slices.DeleteFunc(slices.Clone(ask.Properties), func(p contentline.Property) bool { return p.Name != "ATTENDEE" }))

	p := period{from, to}

	switch {
	case err1 != nil || err2 != nil || !to.After(from) || people == 0:
		return nil, p, wrong
	case people > q.user.Tenant.Limits.Participants:
		return nil, p, condition(http.StatusForbidden, davxml.New(davxml.CalDAV, "max-attendees-per-instance"), "too many attendees")
	case !q.isMe(ask.Value("ORGANIZER")):
		return nil, p, condition(http.StatusForbidden, davxml.New(davxml.CalDAV, "valid-organizer"), "the organizer has to be the user")
	}

	return ask, p, p.within(q.user.Tenant.Limits.SearchedDuration)
}

func (q *request) isMe(address string) bool {
	return slices.ContainsFunc(q.person.Addresses(), func(a string) bool { return itip.Same(a, address) })
}

// timesOf finds out when somebody is busy. Without times the status says why.
func (q *request) timesOf(address string, p period) (status string, times []*groupware.Slot, err error) {
	u := q.person

	if !q.isMe(address) {
		found, err := q.service.Named(q.ctx, q.person, address)

		var r *groupware.Refusal

		switch at := slices.IndexFunc(found, func(p store.Principal) bool { return !strings.HasPrefix(p.ID, store.GroupPrefix) }); {
		case errors.As(err, &r):
			return "5.1;Service unavailable", nil, nil // too many wrong names
		case err != nil:
			return "", nil, err
		case at < 0:
			return "3.7;Invalid calendar user", nil, nil
		default:
			if u, err = q.hostOf(found[at].ID); err != nil {
				return "", nil, err
			}
		}

		if u == nil {
			return "3.8;No authority", nil, nil
		}
	}

	err = q.service.Read(q.ctx, u, func(r *groupware.Reader) (err error) {
		times, err = r.Available(q.ctx, p.from, p.to, false)

		return err
	})

	switch {
	case errors.Is(err, store.ErrNotFound), errors.Is(err, groupware.ErrForbidden):
		return "3.8;No authority", nil, nil
	case errors.Is(err, groupware.ErrCalculate):
		return "5.1;Service unavailable", nil, nil
	case err != nil:
		return "", nil, err
	}

	if times == nil {
		times = []*groupware.Slot{}
	}

	return "2.0;Success", times, nil
}

// hostOf is the user in the account of a person who shows them the free time,
// nil if there is none.
func (q *request) hostOf(id string) (*groupware.User, error) {
	if err := q.meetAll(); err != nil {
		return nil, err
	}

	for _, h := range q.hosts {
		if h.PrincipalID() == id && h.FreeBusy {
			return q.person.In(h.Account), nil
		}
	}

	return nil, nil //nolint:nilnil // there is none
}

// reply is the answer for one attendee.
func reply(prodID string, ask *contentline.Component, who contentline.Property, p period, times []*groupware.Slot) string {
	cal := &contentline.Component{Name: "VCALENDAR"}
	cal.Add("VERSION", "2.0")
	cal.Add("PRODID", contentline.Escape(prodID))
	cal.Add("METHOD", "REPLY")

	busy := &contentline.Component{Name: "VFREEBUSY"}
	cal.Components = append(cal.Components, busy)

	busy.Add("UID", ask.Value("UID"))
	busy.Add("DTSTAMP", stamp(time.Now()))
	busy.Add("DTSTART", stamp(p.from))
	busy.Add("DTEND", stamp(p.to))
	busy.Add("ORGANIZER", ask.Value("ORGANIZER"))
	busy.Add("ATTENDEE", who.Value)

	for _, k := range []struct{ status, name string }{{groupware.Confirmed, "BUSY"}, {groupware.Unavailable, "BUSY-UNAVAILABLE"}, {groupware.Tentative, "BUSY-TENTATIVE"}} {
		var some []groupware.Period

		for _, t := range times {
			if t.Status == k.status {
				some = append(some, groupware.Period{Start: t.Start, End: t.End})
			}
		}

		for _, b := range join(some, p, false) {
			busy.Append(contentline.Property{Name: "FREEBUSY", Value: stamp(b.from) + "/" + stamp(b.to)}.With("FBTYPE", k.name))
		}
	}

	return cal.String()
}

// reportInbox answers the reports that a client may ask of the inbox, which
// has nothing in it.
func (q *request) reportInbox() error {
	out := dav("multistatus")

	for _, ref := range q.references() {
		out.Add(dav("response", davxml.Href(q.path(ref)), statusLine(http.StatusNotFound)))
	}

	q.xml(http.StatusMultiStatus, out)

	return nil
}
