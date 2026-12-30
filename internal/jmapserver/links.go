// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"
	"slices"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// CalendarLink is an extension: an address under which people without an account
// read a calendar. Links are in the account of the person only.

var linkProperties = []string{"id", "calendarId", "name", "showDetails", "expires", "created", "lastUsed", "url"}

func orTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}

	return t.UTC().Format("2006-01-02T15:04:05.999999Z")
}

func viewLink(t *groupware.Tenant, l *store.Link) groupware.Object {
	return groupware.Object{
		"id": l.ID, "calendarId": l.Collection, "name": l.Name, "showDetails": l.Details, "expires": orTime(l.Expires), "created": utc(l.Created),
		"lastUsed": orTime(l.Used), "url": t.LinkAddress(l),
	}
}

func viewLinks(ctx context.Context, r *groupware.Reader) (views []groupware.Object, byID map[string]*store.Link, state string, err error) {
	all, err := r.Links(ctx)
	byID = map[string]*store.Link{}

	for _, l := range all {
		byID[l.ID] = l
		views = append(views, viewLink(r.User.Tenant, l))
	}

	return views, byID, short(string(asDeterministic(views))), err
}

func linkGet(ctx context.Context, t *turn, args object) (any, *methodError) {
	var (
		all   []groupware.Object
		state string
	)

	merr := t.read(ctx, func(r *groupware.Reader) (err error) {
		all, _, state, err = viewLinks(ctx, r)

		return err
	})
	if merr != nil {
		return nil, merr
	}

	return t.fixedGet(args, linkProperties, all, state)
}

func linkSet(ctx context.Context, t *turn, args object) (any, *methodError) {
	q, merr := t.readSet(args, nil)
	if merr != nil {
		return nil, merr
	}

	out := t.newSet()

	return out, t.write(ctx, func(w *groupware.Writer) error {
		_, known, state, err := viewLinks(ctx, &w.Reader)
		if err != nil {
			return err
		}

		out.OldState = state
		if err := q.check(state); err != nil {
			return err
		}

		for _, name := range jsobj.SortedKeys(q.create) {
			if err := noted(t.makeLink(ctx, w, name, q.create[name], out), out.NotCreated, name); err != nil {
				return err
			}
		}

		for _, id := range jsobj.SortedKeys(q.update) {
			if slices.Contains(q.destroy, id) {
				out.NotUpdated[id] = &setError{Type: "willDestroy"}

				continue
			}

			if err := noted(changeLink(ctx, w, known[id], q.update[id], out), out.NotUpdated, id); err != nil {
				return err
			}
		}

		for _, id := range q.destroy {
			err := w.DeleteLink(ctx, id)
			if err == nil {
				out.Destroyed = append(out.Destroyed, id)
			}

			if err := noted(err, out.NotDestroyed, id); err != nil {
				return err
			}
		}

		_, _, out.NewState, err = viewLinks(ctx, &w.Reader)

		return err
	})
}

func (t *turn) makeLink(ctx context.Context, w *groupware.Writer, name string, o groupware.Object, out *setResponse) error {
	for _, set := range []string{"id", "created", "lastUsed", "url"} {
		if _, given := o[set]; given {
			return wrongProperty(set, "only the server sets it")
		}
	}

	l := &store.Link{Collection: t.creationID(jsobj.Text(o, "calendarId"))}
	if err := fillLink(l, o); err != nil {
		return err
	}

	if err := w.PutLink(ctx, l); err != nil {
		return err
	}

	t.created[name] = l.ID
	out.Created[name] = news(o, viewLink(w.User.Tenant, l))

	return nil
}

func changeLink(ctx context.Context, w *groupware.Writer, l *store.Link, patch groupware.Object, out *setResponse) error {
	if l == nil {
		return groupware.ErrNotFound
	}

	before := viewLink(w.User.Tenant, l)

	o, err := jsobj.Apply(before, patch)
	if err != nil {
		return err
	}

	for _, name := range []string{"id", "calendarId", "created", "lastUsed", "url"} {
		if !jsobj.Equal(o[name], before[name]) {
			return wrongProperty(name, "it cannot change")
		}
	}

	n := *l
	if err := fillLink(&n, o); err != nil {
		return err
	}

	if err := w.PutLink(ctx, &n); err != nil {
		return err
	}

	out.Updated[l.ID] = orNil(news(o, viewLink(w.User.Tenant, &n)))

	return nil
}

// fillLink reads what a client can set. What is missing or null has its default.
func fillLink(l *store.Link, o groupware.Object) error {
	l.Name, l.Details, l.Expires = "", false, time.Time{}

	for name, v := range o {
		ok := v == nil

		switch name {
		case "name":
			if s, is := v.(string); is {
				l.Name, ok = s, true
			}
		case "showDetails":
			if b, is := v.(bool); is {
				l.Details, ok = b, true
			}
		case "expires":
			if s, is := v.(string); is {
				at, err := caltime.ParseUTC(s)
				l.Expires, ok = at.Truncate(time.Microsecond), err == nil // as the database keeps it
			}
		case "calendarId":
			_, ok = v.(string)
		case "id", "created", "lastUsed", "url":
			ok = true
		default:
			return wrongProperty(name, "there is no such property")
		}

		if !ok {
			return wrongProperty(name, "it has the wrong type")
		}
	}

	return nil
}
