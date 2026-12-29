// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/imip"
	"github.com/croessner/syncbinder/internal/itip"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// A room has an account with one calendar, and an address by which events name
// it. It answers invitations by itself: it accepts if it is free all the time
// that the event takes, and declines otherwise. Neither message is a mail.
// Equipment, such as a projector or a car, is the same.

// Place is what is said about a room or a piece of equipment.
type Place struct {
	Subject  string
	Kind     store.AccountKind
	Address  string // a mail address, by which events name it
	Name     string
	About    string
	TimeZone string
}

var placeForm = regexp.MustCompile(`^` + roomID + `[A-Za-z0-9_-]{1,200}$`)

// PutPlace creates or changes a room or a piece of equipment. Everybody can see
// when a new one is free, and book it.
func (s *Service) PutPlace(ctx context.Context, t *Tenant, p Place) error {
	if !placeForm.MatchString(p.Subject) {
		return invalid("subject", "it begins with %s, followed by up to 200 letters, digits, - and _", roomID)
	}

	if !p.Kind.Bookable() {
		return invalid("kind", "neither a room nor equipment")
	}

	address, err := imip.Address(p.Address)
	if err != nil || address != p.Address {
		return invalid("address", "not a mail address")
	}

	if p.Name == "" {
		return invalid("name", "it is needed")
	}

	if err := errors.Join(s.unused(ctx, t, p), s.zoneKnown(ctx, p.TimeZone)); err != nil {
		return err
	}

	a, err := s.Store.PutPlace(ctx, t.Name, &store.Account{Person: store.Person{Subject: p.Subject, Name: p.Address, Display: p.Name}, Kind: p.Kind, About: p.About})
	if errors.Is(err, store.ErrAttribute) {
		return &Refusal{Kind: ErrExists, Property: "kind", Text: "it is something else already"}
	} else if errors.Is(err, store.ErrTaken) {
		return addressTaken
	} else if err != nil {
		return err
	}

	if err := s.Store.PutPrincipals(ctx, t.Name, Everybody, store.Principal{ID: a.PrincipalID(), Name: a.Name, Display: a.Display}); err != nil {
		return err
	}

	return s.Write(ctx, ownerOf(t, a), func(w *Writer) error {
		w.TimeZone = p.TimeZone

		if !w.Empty() {
			return nil
		}

		c, err := w.AddCollection(ctx, store.Calendar, "default", Object{"name": p.Name})
		if err != nil {
			return err
		}

		w.General = true

		return w.Share(ctx, c, map[string]Rights{store.Everybody: MayReadFreeBusy})
	})
}

func (s *Service) zoneKnown(ctx context.Context, name string) error {
	if name == "" {
		return nil
	}

	active, _, _, err := s.Store.ZoneVersions(ctx)
	if err != nil {
		return err
	}

	z, err := s.Store.Zones(ctx, active)
	if err != nil {
		return err
	}

	if _, ok := z.Get(name); !ok {
		return invalid("time_zone", "not known")
	}

	return nil
}

// unused refuses an address that belongs to somebody else, and another one for a
// room that has one: the events it takes part in name it by that.
func (s *Service) unused(ctx context.Context, t *Tenant, p Place) error {
	if _, err := s.Store.AccountNamed(ctx, t.Name, p.Address); err == nil {
		return addressTaken
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}

	all, err := s.Store.Places(ctx, t.Name)
	if slices.ContainsFunc(all, func(a *store.Account) bool { return (a.Subject == p.Subject) != strings.EqualFold(a.Name, p.Address) }) {
		return addressTaken
	}

	return err
}

var addressTaken = &Refusal{Kind: ErrExists, Property: "address", Text: "it belongs to somebody else, or the subject to another address"}

// Hand gives a message that is no mail to the account that it is for: to a
// room, or to the organizer whom a room answers. It reports whether it arrived.
func (s *Service) Hand(ctx context.Context, t *Tenant, m *store.Mail) (bool, error) {
	all, err := s.Store.ByIDs(ctx, t.Name, []int64{m.Account, m.Inside})
	if err != nil {
		return false, err
	}

	from, to := all[m.Account], all[m.Inside]
	if from == nil || to == nil {
		return false, nil // it was deleted in the meantime
	}

	if !to.Kind.Bookable() {
		_, err = s.receive(ctx, ownerOf(t, to), string(m.Content), m.Origin)
	} else {
		err = s.Write(ctx, ownerOf(t, to), func(w *Writer) error { return w.book(ctx, string(m.Content), m.Origin, ownerOf(t, from)) })
	}

	if err != nil && isRefusal(err) {
		return false, nil
	}

	return err == nil, err
}

const (
	// bookedAhead is how far a room looks into the future, from now or from the
	// start of what is to be booked. Where two series without an end meet later
	// than that, nobody hears of it.
	bookedAhead = 3 * 366 * 24 * time.Hour
	// maxBooked bounds the occurrences that one booking calculates.
	maxBooked = 200_000
)

// book is what a room does with a message.
func (w *Writer) book(ctx context.Context, calendar, from string, organizer *User) error {
	m, _, err := w.understand(ctx, calendar, from)
	if m == nil {
		return err
	}

	if old, err := w.overtaken(ctx, m, organizer); err != nil || old {
		return err
	}

	w.quiet = true
	drafts := draftsOf(m.edits, m.items, m.home)

	var answers []message

	if m.method == itip.Request {
		if answers, err = w.decide(ctx, drafts, m, organizer); err != nil {
			return err
		}
	}

	for _, d := range drafts {
		switch {
		case d.New == nil:
		case d.New.Data["status"] == "cancelled":
			d.New = nil // nobody needs to know what did not take place here
		case d.New.Data["privacy"] == "secret":
			d.New.Data = jsobj.Clone(d.New.Data)
			d.New.Data["privacy"] = "private" // that the room is taken is no secret
		}
	}

	drafts = slices.DeleteFunc(drafts, func(d *Draft) bool { return d.Old == nil && d.New == nil })
	if err := w.all(ctx, drafts); err != nil {
		return err
	}

	p := &postman{w: w}

	for _, a := range answers {
		if err := p.post(ctx, a); err != nil {
			return err
		}
	}

	w.mailed = w.mailed || len(answers) > 0

	return nil
}

// overtaken reports whether the event of the organizer says something else by
// now than the message. The room forgets what it does not take part in, and a
// message can arrive late, twice or before an older one.
func (w *Writer) overtaken(ctx context.Context, m *understood, organizer *User) (bool, error) {
	if m.method != itip.Request && m.method != itip.Cancel {
		return false, nil
	}

	v, err := w.whole.Beside(ctx, organizer.Account)
	if errors.Is(err, store.ErrNotFound) {
		return m.method == itip.Request, nil
	} else if err != nil {
		return false, err
	}

	now, err := v.ItemsWith(ctx, store.Event, jsobj.Text(m.event, "uid"))
	if err != nil {
		return false, err
	}

	if m.method == itip.Cancel {
		return m.event["recurrenceId"] == nil && slices.ContainsFunc(now, w.invites), nil
	}

	i := slices.IndexFunc(now, func(i *store.Item) bool { return i.Occurrence == jsobj.Text(m.event, "recurrenceId") })
	if i < 0 {
		i = slices.IndexFunc(now, func(i *store.Item) bool { return i.Occurrence == "" })
	}

	if i < 0 || now[i].Data["status"] == "cancelled" {
		return true, nil
	}

	then, _ := m.event["sequence"].(float64)
	current, _ := now[i].Data["sequence"].(float64)

	return current > then, nil
}

// invites reports whether an event takes place and names the room.
func (w *Writer) invites(i *store.Item) bool {
	if i.Occurrence != "" || i.Data["status"] == "cancelled" {
		return false
	}

	return slices.ContainsFunc(jsobj.Keys(i.Data["participants"]), func(id string) bool {
		at := jsobj.Text(jsobj.Inner(i.Data["participants"], id), "calendarAddress")

		return slices.ContainsFunc(w.OwnerAddresses(), func(own string) bool { return itip.Same(at, own) })
	})
}

// decide accepts or declines the events of a request, all or none, and returns
// the answers. What is declined does not stay in the calendar.
func (w *Writer) decide(ctx context.Context, drafts []*Draft, m *understood, organizer *User) (answers []message, err error) {
	free, err := w.mayBook(ctx, organizer)
	if err == nil && free {
		free, err = w.free(ctx, drafts, m.home)
	}

	if err != nil {
		return nil, err
	}

	answer := map[bool]string{true: "accepted", false: "declined"}[free]
	to := jsobj.Text(m.event, "organizerCalendarAddress")

	recipient, err := imip.AddressOf(to)
	if err != nil {
		return nil, err
	}

	for _, d := range drafts {
		if d.New == nil {
			continue
		}

		before := d.New.Data
		d.New.Data = itip.AnswerAll(before, w.OwnerAddresses(), answer)

		all, err := w.side().Messages(before, d.New.Data, itip.Wish{Force: []string{to}})
		if err != nil {
			return nil, err
		}

		for _, one := range all {
			answers = append(answers, message{Message: one, origin: w.Name, recipient: recipient, inside: organizer.Account})
		}

		if !free {
			d.New = nil
		}
	}

	return answers, nil
}

// mayBook reports whether somebody may book the room: those who may see when it
// is free.
func (w *Writer) mayBook(ctx context.Context, who *User) (bool, error) {
	rights, delegate, err := w.whole.Rights(ctx, who.Grantees(), int32(MayReadItems))
	if err != nil || delegate >= 0 {
		return err == nil, err
	}

	for _, r := range rights {
		if Rights(r.Rights)&MayReadFreeBusy != 0 {
			return true, nil
		}
	}

	return false, nil
}

// free reports whether nothing else takes place while the events of the drafts
// do.
func (w *Writer) free(ctx context.Context, drafts []*Draft, home *store.Collection) (bool, error) {
	loc, left := w.Location([]*store.Collection{home}), maxBooked
	until := w.Now.Add(bookedAhead)

	for _, d := range drafts {
		if start, err := time.Parse("2006-01-02T15:04:05", jsobj.Text(dataOf(d.New), "start")); err == nil && start.After(w.Now) {
			until = start.Add(bookedAhead)

			break
		}
	}

	var wanted, taken []*Slot

	add := func(to *[]*Slot, i *store.Item) error {
		found, err := w.slots(i, w.Now, until, loc, false, left)
		*to = append(*to, found...)
		left -= len(found)

		return err
	}

	uid := ""

	for _, d := range drafts {
		if d.New == nil {
			continue
		}

		uid = jsobj.Text(d.New.Data, "uid")
		if err := add(&wanted, &store.Item{Data: itip.AnswerAll(d.New.Data, w.OwnerAddresses(), "accepted")}); err != nil {
			return false, tooMuch(err)
		}
	}

	if len(wanted) == 0 {
		return true, nil // it is over, or takes no time
	}

	byStart := func(a, b *Slot) int { return a.Start.Compare(b.Start) }
	last := slices.MaxFunc(wanted, func(a, b *Slot) int { return a.End.Compare(b.End) }).End
	until = last

	slices.SortFunc(wanted, byStart)

	if err := w.whole.Each(ctx, store.Event, store.Range{From: wanted[0].Start, To: last}, func(some []*store.Item) error {
		for _, i := range some {
			if i.UID == uid {
				continue
			}

			if err := add(&taken, i); err != nil {
				return err
			}
		}

		return nil
	}); err != nil {
		return false, tooMuch(err)
	}

	slices.SortFunc(taken, byStart)

	return !meet(wanted, taken), nil
}

// tooMuch lets a room decline what cannot be calculated.
func tooMuch(err error) error {
	if errors.Is(err, ErrCalculate) {
		return nil
	}

	return err
}

// meet reports whether a time of one list overlaps one of the other. Both are in
// the order of their starts.
func meet(a, b []*Slot) bool {
	var endA, endB time.Time

	later := func(a, b time.Time) time.Time { return map[bool]time.Time{true: a, false: b}[a.After(b)] }

	for len(a) > 0 || len(b) > 0 {
		first := len(b) == 0 || len(a) > 0 && a[0].Start.Compare(b[0].Start) <= 0

		if first {
			if a[0].Start.Before(endB) {
				return true
			}

			endA, a = later(endA, a[0].End), a[1:]
		} else {
			if b[0].Start.Before(endA) {
				return true
			}

			endB, b = later(endB, b[0].End), b[1:]
		}
	}

	return false
}
