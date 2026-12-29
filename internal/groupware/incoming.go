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

	u := &User{
		Tenant: t, Subject: a.Subject, Attribute: a.Attribute, Name: a.Name, DisplayName: a.Display, Groups: a.Groups, Account: a.ID, Calendars: true, Contacts: true,
	}

	var o *Outcome

	err = s.Write(ctx, u, func(w *Writer) (err error) {
		o, err = w.receive(ctx, m.Calendar, from)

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
	home, err := w.Home(ctx)
	if err != nil {
		return nil, err
	}

	if home == nil {
		return ignored("no_calendar"), nil
	}

	c := &icalconv.Converter{Zones: w.Rules, Prefer: w.Prefer(home), Now: func() time.Time { return w.Now }}

	events, err := c.Parse(calendar)
	if err != nil {
		return ignored("invalid"), nil //nolint:nilerr // it is the message that is wrong
	}

	method := jsobj.Text(events[0], "method")
	uid := jsobj.Text(events[0], "uid")

	for _, e := range events {
		delete(e, "method")
	}

	items, err := w.whole.ItemsWith(ctx, store.Event, uid)
	if err != nil {
		return nil, err
	}

	stored := make([]Object, 0, len(items))
	for _, i := range items {
		stored = append(stored, i.Data)
	}

	edits, err := w.side().Take(method, "mailto:"+from, events, stored)
	for _, r := range reasons {
		if errors.Is(err, r.err) {
			return ignored(r.name), nil
		}
	}

	if err != nil {
		return nil, err
	}

	if len(items) == 0 && !w.User.Tenant.Enter {
		return ignored("not_entered"), nil
	}

	w.from = &sender{nameOf(events[0], "mailto:"+from), from}

	return w.enter(ctx, edits, items, home)
}

// enter does what a message changes.
func (w *Writer) enter(ctx context.Context, edits []itip.Edit, items []*store.Item, home *store.Collection) (*Outcome, error) {
	var drafts []*Draft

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

	if err := w.Apply(ctx, store.Event, drafts); err != nil {
		return nil, err
	}

	for _, d := range drafts {
		if d.Err != nil {
			return nil, d.Err // all or nothing
		}
	}

	if len(items) == 0 {
		return &Outcome{Result: Entered}, nil
	}

	return &Outcome{Result: Updated}, nil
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
