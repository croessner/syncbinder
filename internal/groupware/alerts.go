// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/itip"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

const (
	// alertsAfter and alertsBefore are how far an alert may be from its event so
	// that it still rings.
	alertsAfter  = 35 * 24 * time.Hour
	alertsBefore = 400 * 24 * time.Hour
)

// Alert is one that rings for a user.
type Alert struct {
	jscal.Alert

	Item *store.Item
	// User is the person in the account of the event.
	User *User
	// Recurrence is the recurrence id of the occurrence, "" for an event that
	// does not recur.
	Recurrence string

	stored Object // the alert
}

// Subject is the person whose account has the event.
func (a *Alert) Subject() string {
	if a.User.Host != nil {
		return a.User.Host.Subject
	}

	return a.User.Subject
}

// Alerts returns the alerts of a user that ring from one time on and before
// another one, in the order of their time, and the time of the next one, at
// last horizon. An event whose alerts cannot be calculated has none.
func (s *Service) Alerts(ctx context.Context, u *User, from, until, horizon time.Time) (due []*Alert, next time.Time, _ error) {
	next = horizon

	hosts, err := s.Hosts(ctx, u)
	if err != nil {
		return nil, next, err
	}

	in := []*User{u}

	for _, h := range hosts {
		if h.Subscribed && (h.Calendars || h.TaskLists) {
			in = append(in, u.In(h.Account))
		}
	}

	for _, there := range in {
		err := s.Read(ctx, there, func(r *Reader) error {
			each := func(a *Alert) {
				switch {
				case a.At.Before(until):
					due = append(due, a)
				case a.At.Before(next):
					next = a.At
				}
			}

			err := r.alerts(ctx, store.Calendar, from, horizon, each)
			if err == nil && u.Tenant.Tasks {
				err = r.alerts(ctx, store.TaskList, from, horizon, each)
			}

			return err
		})

		// The share may have ended in the meantime.
		if err != nil && (there.Host == nil || !errors.Is(err, ErrNotFound) && !errors.Is(err, store.ErrNotFound)) {
			return nil, next, err
		}
	}

	slices.SortStableFunc(due, func(a, b *Alert) int { return a.At.Compare(b.At) })

	return due, next, nil
}

func (r *Reader) alerts(ctx context.Context, k store.Kind, from, to time.Time, each func(*Alert)) error {
	all, err := r.Collections(ctx, k)
	if err != nil {
		return err
	}

	lists, ids := map[string]*store.Collection{}, []string{}

	for _, c := range all {
		if r.Rights(c)&MayReadItems != 0 && c.Data["isSubscribed"] != false {
			lists[c.ID] = c
			ids = append(ids, c.ID)
		}
	}

	if len(ids) == 0 {
		return nil
	}

	return r.Each(ctx, k.Of(), store.Range{From: from.Add(-alertsAfter), To: to.Add(alertsBefore), Collections: ids}, func(i *store.Item) error {
		in := make([]*store.Collection, 0, len(i.In))

		for _, id := range i.In {
			if c := lists[id]; c != nil {
				in = append(in, c)
			}
		}

		return r.alertsOf(i, in, from, to, each)
	})
}

func (r *Reader) alertsOf(i *store.Item, in []*store.Collection, from, to time.Time, each func(*Alert)) error {
	defaults := map[bool]Object{}

	of := func(e Object) Object {
		if e["status"] == "cancelled" || jscal.Finished(e) || r.declined(e) {
			return nil
		}

		allDay := e["showWithoutTime"] == true
		if e["useDefaultAlerts"] == true && defaults[allDay] == nil {
			defaults[allDay] = defaultsOf(in, allDay)
		}

		return jscal.WithDefaults(e, defaults[allDay])
	}

	s, err := jscal.Open(i.Data, r.Rules, r.Location(in))
	if err != nil {
		return err
	}

	var found []*Alert

	err = s.Alerts(from, to, r.User.Tenant.Limits.Occurrences, of, func(a jscal.Alert) {
		n := &Alert{Alert: a, Item: i, User: r.User, Recurrence: a.Occurrence.ID, stored: jsobj.Inner(of(a.Occurrence.Event), a.ID)}
		if n.Recurrence == "" {
			n.Recurrence = i.Occurrence
		}

		found = append(found, n)
	})
	if errors.Is(err, ErrCalculate) {
		return nil // it has none then
	}

	for _, a := range found {
		each(a)
	}

	return err
}

func defaultsOf(in []*store.Collection, allDay bool) Object {
	name := "defaultAlertsWithTime"
	if allDay {
		name = "defaultAlertsWithoutTime"
	}

	all := Object{}

	for _, c := range in {
		if o, ok := c.Data[name].(Object); ok {
			maps.Copy(all, o)
		}
	}

	return all
}

// declined reports whether the user said that they do not come.
func (r *Reader) declined(e Object) bool {
	own, no := r.User.Addresses(), false

	itip.People(e, func(p Object) {
		no = no || p["participationStatus"] == "declined" && has(own, jsobj.Text(p, "calendarAddress"))
	})

	return no
}

// Acknowledge notes that the user got an alert. It changes the alert where it
// is: that of an occurrence only if the occurrence has alerts of its own.
func (s *Service) Acknowledge(ctx context.Context, a *Alert) error {
	return s.Write(ctx, a.User, func(w *Writer) error {
		items, err := w.Items(ctx, a.Item.Kind, []string{a.Item.ID})
		if err != nil || len(items) == 0 {
			return err
		}

		n := *items[0]
		n.In = slices.Clone(n.In)
		n.Data = jsobj.Clone(n.Data)

		if !a.note(n.Data, w.Now) {
			return nil // it was changed in the meantime
		}

		w.quiet = true
		d := &Draft{Old: items[0], New: &n}

		if err := w.Apply(ctx, a.Item.Kind, []*Draft{d}); err != nil {
			return err
		}

		return d.Err
	})
}

const (
	alertsName   = "alerts"
	acknowledged = "acknowledged"
)

func (a *Alert) note(e Object, now time.Time) bool {
	at := now.UTC().Truncate(time.Second).Format(time.RFC3339)

	if patch := jsobj.Inner(e[overrides], a.Occurrence.ID); patch != nil && a.Occurrence.ID != "" {
		if own, ok := patch[alertsName].(Object); ok {
			if one, ok := own[a.ID].(Object); ok {
				one[acknowledged] = at

				return true
			}

			return false
		}

		// A patch may also be about a part of the alerts.
		prefix := alertsName + "/" + jsobj.Pointer(a.ID)

		for name := range patch {
			if name == prefix {
				one, ok := patch[name].(Object)
				if ok {
					one[acknowledged] = at
				}

				return ok
			}

			if strings.HasPrefix(name, prefix+"/") {
				patch[prefix+"/"+acknowledged] = at

				return true
			}
		}
	}

	all, _ := e[alertsName].(Object)
	if one, ok := all[a.ID].(Object); ok {
		one[acknowledged] = at

		return true
	}

	if e["useDefaultAlerts"] != true {
		return false
	}

	if all == nil {
		all = Object{}
		e[alertsName] = all
	}

	one := jsobj.Clone(a.stored)
	one[acknowledged] = at
	all[a.ID] = one

	return true
}
