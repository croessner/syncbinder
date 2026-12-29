// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// view is an event or a contact as the client sees it.
func (t *turn) view(i *store.Item) groupware.Object {
	o := jsobj.Clone(i.Data)
	o["id"], o[placesOf(i.Kind)] = i.ID, jsobj.Set(i.In)

	if i.Kind == store.Event {
		t.complete(o)
	}

	return o
}

// complete sets the properties that every event has in JMAP.
func (t *turn) complete(o groupware.Object) {
	o["isOrigin"] = t.isOrigin(o)

	for _, name := range []string{"isDraft", "useDefaultAlerts"} {
		if o[name] == nil {
			o[name] = false
		}
	}
}

// isOrigin reports whether the messages about an event come to this account.
func (t *turn) isOrigin(o groupware.Object) bool {
	organizer := jsobj.Text(o, "organizerCalendarAddress")

	return organizer == "" || t.isUser(organizer)
}

func (t *turn) isUser(address string) bool {
	return slices.ContainsFunc(t.user.Addresses(), func(a string) bool { return strings.EqualFold(a, address) })
}

func cardGet(ctx context.Context, t *turn, args object) (any, *methodError) {
	q, merr := t.readGet(args, nil, nil)
	if merr != nil {
		return nil, merr
	}

	var out *getResponse

	merr = t.read(ctx, func(r *groupware.Reader) error {
		out = t.newGet(stateOf(r.State(store.Contact)))

		items, err := t.items(ctx, r, store.Contact, q.ids)
		if err != nil {
			return err
		}

		for _, i := range items {
			out.List = append(out.List, q.pick(t.view(i)))
		}

		out.NotFound = missing(q.ids, items)

		return nil
	})

	return out, merr
}

// items reads the items with these IDs, or all without any.
func (t *turn) items(ctx context.Context, r *groupware.Reader, k store.Kind, ids []string) ([]*store.Item, error) {
	if ids != nil {
		return r.Items(ctx, k, ids)
	}

	if n, err := r.Count(ctx, k); err != nil {
		return nil, err
	} else if n > maxObjectsInGet {
		return nil, tooMany()
	}

	return r.ItemsIn(ctx, k, store.Range{})
}

func missing(ids []string, items []*store.Item) []string {
	out := []string{}

	for _, id := range ids {
		if !slices.ContainsFunc(items, func(i *store.Item) bool { return i.ID == id }) {
			out = append(out, id)
		}
	}

	return out
}

// The ID of one occurrence of a series is that of the series with the
// recurrence id behind it.

func instanceID(base, recurrence string) string {
	return base + "_" + strings.NewReplacer("-", "", ":", "").Replace(recurrence)
}

func splitID(id string) (base, recurrence string) {
	base, short, ok := strings.Cut(id, "_")
	if !ok {
		return id, ""
	}

	at, err := time.Parse("20060102T150405", short)
	if err != nil {
		return id, ""
	}

	return base, caltime.Of(at, time.UTC).String()
}

// eventRequest is what a client wants to know about events.
type eventRequest struct {
	*getRequest

	before, after *string
	reduce        bool
	zone          string
	floating      *time.Location
}

func (q *eventRequest) wants(name string) bool { return slices.Contains(q.properties, name) }

func eventGet(ctx context.Context, t *turn, args object) (any, *methodError) {
	q := &eventRequest{zone: caltime.UTC}

	var merr *methodError
	if q.getRequest, merr = t.readGet(args, nil, map[string]any{
		"recurrenceOverridesBefore": &q.before, "recurrenceOverridesAfter": &q.after, "reduceParticipants": &q.reduce, "timeZone": &q.zone,
	}); merr != nil {
		return nil, merr
	}

	if (q.wants("utcStart") || q.wants("utcEnd")) && q.wants("recurrenceOverrides") {
		return nil, invalidArguments("recurrenceOverrides cannot be read together with utcStart or utcEnd")
	}

	for _, s := range []*string{q.before, q.after} {
		if s != nil {
			if _, err := time.Parse(time.RFC3339, *s); err != nil || !strings.HasSuffix(*s, "Z") {
				return nil, invalidArguments("a time has to be in UTC")
			}
		}
	}

	var out *getResponse

	merr = t.read(ctx, func(r *groupware.Reader) (err error) {
		out, err = t.events(ctx, r, q)

		return err
	})

	return out, merr
}

func (t *turn) events(ctx context.Context, r *groupware.Reader, q *eventRequest) (*getResponse, error) {
	var ok bool
	if q.floating, ok = r.Rules.Get(q.zone); !ok {
		return nil, invalidArguments("the time zone is not known")
	}

	out := t.newGet(stateOf(r.State(store.Event)))

	if q.ids == nil {
		items, err := t.items(ctx, r, store.Event, nil)
		if err != nil {
			return nil, err
		}

		q.ids = []string{}
		for _, i := range items {
			q.ids = append(q.ids, i.ID)
		}
	}

	bases := []string{}

	for _, id := range q.ids {
		if base, _ := splitID(id); !slices.Contains(bases, base) {
			bases = append(bases, base)
		}
	}

	items, err := r.Items(ctx, store.Event, bases)
	if err != nil {
		return nil, err
	}

	for _, id := range q.ids {
		base, recurrence := splitID(id)

		at := slices.IndexFunc(items, func(i *store.Item) bool { return i.ID == base })
		if at < 0 {
			out.NotFound = append(out.NotFound, id)

			continue
		}

		o, err := t.occurrence(r, items[at], recurrence)
		if err != nil {
			return nil, err
		}

		if o == nil {
			out.NotFound = append(out.NotFound, id)

			continue
		}

		if o, err = q.show(t, r, o); err != nil {
			return nil, err
		}

		out.List = append(out.List, o)
	}

	return out, nil
}

// occurrence returns the view of an event, or of one occurrence of it, nil if
// there is no such occurrence.
func (t *turn) occurrence(r *groupware.Reader, i *store.Item, recurrence string) (groupware.Object, error) {
	if recurrence == "" {
		return t.view(i), nil
	}

	s, err := jscal.Open(i.Data, r.Rules, time.UTC)
	if err != nil {
		return nil, err
	}

	o, ok, err := s.Occurrence(recurrence)
	if err != nil || !ok || !s.Recurs() {
		return nil, err
	}

	return t.instanceView(o, i, recurrence), nil
}

func (t *turn) instanceView(o groupware.Object, i *store.Item, recurrence string) groupware.Object {
	o = jsobj.Clone(o)
	o["id"], o["baseEventId"], o["calendarIds"] = instanceID(i.ID, recurrence), i.ID, jsobj.Set(i.In)
	o["recurrenceRule"], o["recurrenceOverrides"] = nil, nil

	t.complete(o)

	return o
}

// show reduces an event to what the client asked for.
func (q *eventRequest) show(t *turn, r *groupware.Reader, o groupware.Object) (groupware.Object, error) {
	if q.wants("utcStart") || q.wants("utcEnd") {
		start, end, err := times(r, o, q.floating)
		if err != nil {
			return nil, err
		}

		o["utcStart"], o["utcEnd"] = utc(start), utc(end)
	}

	if q.wants("baseEventId") && o["baseEventId"] == nil {
		o["baseEventId"] = nil
	}

	if err := q.limit(r, o); err != nil {
		return nil, err
	}

	if q.reduce {
		t.reduce(o)
	}

	if q.properties == nil {
		delete(o, "iCalendar")
	}

	return q.pick(o), nil
}

// limit leaves out the overrides that lie outside of the period asked for.
func (q *eventRequest) limit(r *groupware.Reader, o groupware.Object) error {
	all, ok := o["recurrenceOverrides"].(groupware.Object)
	if !ok || q.before == nil && q.after == nil {
		return nil
	}

	zone, ok := r.Rules.Get(jsobj.Text(o, "timeZone"))
	if !ok {
		zone = q.floating
	}

	for id := range all {
		l, err := caltime.ParseLocal(id)
		if err != nil {
			return err
		}

		if at := utc(l.In(zone)); q.before != nil && at >= *q.before || q.after != nil && at < *q.after {
			delete(all, id)
		}
	}

	return nil
}

func utc(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

// times are the start and the end of an event, or of the first occurrence.
func times(r *groupware.Reader, o groupware.Object, floating *time.Location) (start, end time.Time, err error) {
	one := groupware.Object{}

	for _, name := range []string{"start", "timeZone", "duration"} {
		if o[name] != nil {
			one[name] = o[name]
		}
	}

	s, err := jscal.Open(one, r.Rules, floating)
	if err != nil {
		return start, end, err
	}

	return s.Times()
}

// reduce leaves out the participants that are neither owners nor the user.
func (t *turn) reduce(o groupware.Object) {
	keep := func(p any) bool {
		one, _ := p.(groupware.Object)

		return one["isOwner"] == true || t.isUser(jsobj.Text(one, "calendarAddress"))
	}

	filter := func(all groupware.Object) {
		for id, p := range all {
			if !keep(p) {
				delete(all, id)
			}
		}
	}

	all, _ := o["participants"].(groupware.Object)
	filter(all)

	overrides, _ := o["recurrenceOverrides"].(groupware.Object)

	for _, v := range overrides {
		patch, _ := v.(groupware.Object)

		for pointer, v := range patch {
			path := jsobj.Path(pointer)

			switch {
			case path[0] != "participants":
			case len(path) == 1:
				set, _ := v.(groupware.Object)
				filter(set)
			case all[path[1]] == nil && (len(path) > 2 || !keep(v)):
				delete(patch, pointer)
			}
		}
	}
}
