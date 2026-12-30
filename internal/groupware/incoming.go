// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/icalconv"
	"github.com/croessner/syncbinder/internal/imip"
	"github.com/croessner/syncbinder/internal/itip"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// Letter is a message about an event that arrived by mail.
type Letter struct {
	Account   string // the account name whose mail it is
	MessageID string
	// From is the mail address of the sender, and Authenticated says that the
	// mail server found out that the mail really comes from there.
	From          string
	Authenticated bool
	Calendar      string // the part of the kind text/calendar
}

// Outcome is what became of a message.
type Outcome struct {
	Result string // Entered, Updated or Ignored
	Reason string // for the last one
}

// What becomes of a message.
const (
	Entered = "entered"
	Updated = "updated"
	Ignored = "ignored"
)

func ignored(reason string) *Outcome { return &Outcome{Ignored, reason} }

// reasons are those that are no errors.
var reasons = []struct {
	err  error
	name string
}{
	{itip.ErrMessage, "invalid"}, {itip.ErrMethod, "method"}, {itip.ErrStale, "stale"}, {itip.ErrStranger, "sender"}, {itip.ErrUninvited, "not_addressed"},
	{itip.ErrUnknown, "unknown_event"}, {itip.ErrOwn, "own_event"},
}

// sender is a person outside who changes an event by a mail.
type sender struct{ name, address string }

func (s *sender) entity() Object {
	o := Object{"name": s.name, "email": s.address, "principalId": nil, "calendarAddress": "mailto:" + s.address}
	if s.name == "" {
		o["name"] = s.address
	}

	return o
}

// Receive enters what a mail says into the calendar of the person who got it.
func (s *Service) Receive(ctx context.Context, t *Tenant, m Letter) (*Outcome, error) {
	a, err := s.Store.AccountNamed(ctx, t.Name, m.Account)
	if errors.Is(err, store.ErrNotFound) {
		return ignored("no_calendar"), nil
	} else if err != nil {
		return nil, err
	}

	from, err := s.author(ctx, t, m)
	if err != nil {
		return nil, err
	}

	if from == "" {
		return ignored("sender"), nil
	}

	return s.receive(ctx, ownerOf(t, a), m.Calendar, from)
}

// ownerOf is the owner of an account as a user.
func ownerOf(t *Tenant, a *store.Account) *User {
	return &User{
		Tenant: t, Subject: a.Subject, Attribute: a.Attribute, Name: a.Name, DisplayName: a.Display, Groups: a.Groups, Account: a.ID, Calendars: true, Tasks: true, Contacts: true,
	}
}

func (s *Service) receive(ctx context.Context, u *User, calendar, from string) (o *Outcome, err error) {
	err = s.Write(ctx, u, func(w *Writer) (err error) {
		o, err = w.receive(ctx, calendar, from)

		return err
	})
	if err != nil && isRefusal(err) {
		return ignored("refused"), nil
	}

	return o, err
}

// author returns the address of the person who really wrote a message, nothing
// if that is not known. A message of this server proves itself: only who got it
// knows its random ID, and its content is known here.
func (s *Service) author(ctx context.Context, t *Tenant, m Letter) (string, error) {
	id, _, _ := strings.Cut(strings.Trim(strings.TrimSpace(m.MessageID), "<>"), "@")

	own, err := s.Store.MailWith(ctx, t.Name, id)

	switch {
	case err == nil && bytes.Equal(own.Calendar, Digest(m.Calendar)):
		return own.Origin, nil
	case err != nil && !errors.Is(err, store.ErrNotFound):
		return "", err
	case !m.Authenticated:
		return "", nil
	}

	from, _ := imip.Address(m.From)

	return from, nil
}

func (w *Writer) receive(ctx context.Context, calendar, from string) (*Outcome, error) {
	m, why, err := w.understand(ctx, calendar, from)
	if m == nil {
		return why, err
	}

	if len(m.items) == 0 && (!w.User.Tenant.Enter || !w.Enter) {
		return ignored("not_entered"), nil
	}

	w.from = &sender{nameOf(m.event, "mailto:"+from), from}

	return w.enter(ctx, m.edits, m.items, m.home)
}

// EnterInvitations says whether invitations that arrive by mail are entered for
// a person.
func (s *Service) EnterInvitations(ctx context.Context, u *User, enter bool) error {
	return s.Write(ctx, u, func(w *Writer) error {
		w.Enter = enter

		return nil
	})
}

// understood is what a message means for a calendar.
type understood struct {
	method string
	event  Object // the first one in it
	edits  []itip.Edit
	items  []*store.Item // with its UID
	home   *store.Collection
}

// understand finds out what a message changes, or why it changes nothing.
func (w *Writer) understand(ctx context.Context, calendar, from string) (*understood, *Outcome, error) {
	home, err := w.Home(ctx)
	if err != nil {
		return nil, nil, err
	}

	if home == nil {
		return nil, ignored("no_calendar"), nil
	}

	c := &icalconv.Converter{Zones: w.Rules, Prefer: w.Prefer(home), Now: func() time.Time { return w.Now }}

	events, err := c.Parse(calendar)
	if err != nil {
		return nil, ignored("invalid"), nil //nolint:nilerr // it is the message that is wrong
	}

	m := &understood{method: jsobj.Text(events[0], "method"), event: events[0], home: home}

	for _, e := range events {
		delete(e, "method")
	}

	if m.items, err = w.whole.ItemsWith(ctx, store.Event, jsobj.Text(events[0], "uid")); err != nil {
		return nil, nil, err
	}

	stored := make([]Object, 0, len(m.items))
	for _, i := range m.items {
		stored = append(stored, i.Data)
	}

	m.edits, err = w.side().Take(m.method, "mailto:"+from, events, stored)
	for _, r := range reasons {
		if errors.Is(err, r.err) {
			return nil, ignored(r.name), nil
		}
	}

	if err != nil {
		return nil, nil, err
	}

	return m, nil, nil
}

// enter does what a message changes.
func (w *Writer) enter(ctx context.Context, edits []itip.Edit, items []*store.Item, home *store.Collection) (*Outcome, error) {
	drafts := draftsOf(edits, items, home)

	if err := w.all(ctx, drafts); err != nil {
		return nil, err
	}

	if len(items) == 0 {
		return &Outcome{Result: Entered}, nil
	}

	return &Outcome{Result: Updated}, nil
}

// all changes events, or none of them.
func (w *Writer) all(ctx context.Context, drafts []*Draft) error {
	if err := w.Apply(ctx, store.Event, drafts); err != nil {
		return err
	}

	for _, d := range drafts {
		if d.Err != nil {
			return d.Err
		}
	}

	return nil
}

// draftsOf turns what a message changes into drafts.
func draftsOf(edits []itip.Edit, items []*store.Item, home *store.Collection) (drafts []*Draft) {
	in := []string{home.ID}
	if len(items) > 0 {
		in = items[0].In
	}

	for _, e := range edits {
		d := &Draft{}

		if e.Old != nil {
			n := slices.IndexFunc(items, func(i *store.Item) bool { return i.Occurrence == jsobj.Text(e.Old, "recurrenceId") })
			d.Old = items[n]
		}

		if e.New != nil {
			n := store.Item{In: in}
			if d.Old != nil {
				n = *d.Old
				n.In = slices.Clone(d.Old.In)
			}

			n.Data = e.New
			d.New = &n
		}

		drafts = append(drafts, d)
	}

	return drafts
}

// Home is the calendar for invitations that arrive, nil if there is none.
func (r *Reader) Home(ctx context.Context) (*store.Collection, error) {
	all, err := r.whole.Collections(ctx, store.Calendar)
	if err != nil || len(all) == 0 {
		return nil, err
	}

	if i := slices.IndexFunc(all, IsDefault); i >= 0 {
		return all[i], nil
	}

	return all[0], nil
}
