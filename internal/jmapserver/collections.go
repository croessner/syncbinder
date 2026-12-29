// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"
	"errors"
	"slices"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// rights are those of the owner. Nothing can be shared yet.
var rights = map[store.Kind]groupware.Object{
	store.Calendar: {
		"mayReadFreeBusy": true, "mayReadItems": true, "mayWriteAll": true, "mayWriteOwn": true, "mayUpdatePrivate": true, "mayRSVP": true,
		"mayShare": false, "mayDelete": true,
	},
	store.AddressBook: {"mayRead": true, "mayWrite": true, "mayShare": false, "mayDelete": true},
}

// viewCollection is a calendar or an address book as the client sees it.
func viewCollection(c *store.Collection) groupware.Object {
	o := groupware.Object{"id": c.ID, "isDefault": groupware.IsDefault(c), "shareWith": nil, "myRights": jsobj.Clone(rights[c.Kind])}

	for name, standard := range groupware.Properties(c.Kind) {
		if v, ok := c.Data[name]; ok {
			o[name] = v
		} else {
			o[name] = standard
		}
	}

	return o
}

// serverSet are the properties of a collection that a client cannot set.
var serverSet = []string{"id", "isDefault", "myRights"}

// stored turns the view of a client into what is stored. before is the view
// that it changed and old what was stored, both nil for a new collection.
func stored(k store.Kind, o, before, old groupware.Object) (groupware.Object, error) {
	data := groupware.Object{}
	if dav := old[groupware.DAVProperties]; dav != nil {
		data[groupware.DAVProperties] = dav
	}

	for _, name := range serverSet {
		if v, given := o[name]; given && (before == nil || !jsobj.Equal(v, before[name])) {
			return nil, wrongProperty(name, "only the server sets it")
		}
	}

	if with, _ := o["shareWith"].(groupware.Object); len(with) > 0 {
		return nil, &setError{Type: "forbidden", Properties: []string{"shareWith"}, Description: "sharing is not possible"}
	}

	settable := groupware.Properties(k)

	for name, v := range o {
		standard, ok := settable[name]

		switch {
		case ok && !jsobj.Equal(v, standard):
			data[name] = v
		case !ok && name != "shareWith" && !slices.Contains(serverSet, name):
			return nil, wrongProperty(name, "no such property")
		}
	}

	return data, nil
}

func collectionProperties(k store.Kind) []string {
	return append(jsobj.SortedKeys(groupware.Properties(k)), "id", "isDefault", "shareWith", "myRights")
}

func collectionGet(d *dataType) method {
	return func(ctx context.Context, t *turn, args object) (any, *methodError) {
		q, merr := t.readGet(args, collectionProperties(d.kind), nil)
		if merr != nil {
			return nil, merr
		}

		var out *getResponse

		merr = t.read(ctx, func(r *groupware.Reader) error {
			out = t.newGet(stateOf(r.State(d.kind)))

			all, err := r.Collections(ctx, d.kind)
			if err != nil {
				return err
			}

			known := map[string]groupware.Object{}

			for _, c := range all {
				known[c.ID] = viewCollection(c)
				if q.ids == nil {
					out.List = append(out.List, q.pick(known[c.ID]))
				}
			}

			for _, id := range q.ids {
				if o := known[id]; o != nil {
					out.List = append(out.List, q.pick(o))
				} else {
					out.NotFound = append(out.NotFound, id)
				}
			}

			return nil
		})

		return out, merr
	}
}

func collectionSet(d *dataType) method {
	return func(ctx context.Context, t *turn, args object) (any, *methodError) {
		var (
			contents bool
			standard *string
		)

		q, merr := t.readSet(args, map[string]any{
			map[store.Kind]string{store.Calendar: "onDestroyRemoveEvents", store.AddressBook: "onDestroyRemoveContents"}[d.kind]: &contents,
			"onSuccessSetIsDefault": &standard,
		})
		if merr != nil {
			return nil, merr
		}

		s := &collectionRun{turn: t, dataType: d, setRequest: q, contents: contents, out: t.newSet()}

		return s.out, t.write(ctx, func(w *groupware.Writer) error { return s.run(ctx, w, standard) })
	}
}

// collectionRun is a /set of calendars or address books.
type collectionRun struct {
	*turn
	*dataType
	*setRequest

	contents bool
	out      *setResponse
}

// noted puts an error that concerns one object where it belongs, and returns
// any other.
func noted(err error, where map[string]*setError, id string) error {
	if err == nil {
		return nil
	}

	s := refusal(err)
	if s == nil {
		return err
	}

	where[id] = s

	return nil
}

func (s *collectionRun) run(ctx context.Context, w *groupware.Writer, standard *string) error {
	s.out.OldState = stateOf(w.State(s.kind))
	if err := s.check(s.out.OldState); err != nil {
		return err
	}

	all, err := w.Collections(ctx, s.kind)
	if err != nil {
		return err
	}

	known := map[string]*store.Collection{}
	for _, c := range all {
		known[c.ID] = c
	}

	if err := s.each(ctx, w, known); err != nil {
		return err
	}

	if standard != nil && s.out.complete() {
		if err := s.setDefault(ctx, w, s.creationID(*standard)); err != nil {
			return err
		}
	}

	s.out.NewState = stateOf(w.State(s.kind))

	return nil
}

func (s *collectionRun) each(ctx context.Context, w *groupware.Writer, known map[string]*store.Collection) error {
	for _, name := range jsobj.SortedKeys(s.create) {
		if err := noted(s.make(ctx, w, name), s.out.NotCreated, name); err != nil {
			return err
		}
	}

	for _, id := range jsobj.SortedKeys(s.update) {
		if err := noted(s.change(ctx, w, known[id], s.update[id]), s.out.NotUpdated, id); err != nil {
			return err
		}
	}

	for _, id := range s.destroy {
		if err := noted(s.drop(ctx, w, known[id]), s.out.NotDestroyed, id); err != nil {
			return err
		}
	}

	return nil
}

func (s *collectionRun) make(ctx context.Context, w *groupware.Writer, name string) error {
	data, err := stored(s.kind, s.create[name], nil, nil)
	if err != nil {
		return err
	}

	c, err := w.AddCollection(ctx, s.kind, "", data)
	if err != nil {
		return err
	}

	s.created[name] = c.ID
	s.out.Created[name] = news(s.create[name], viewCollection(c))

	return nil
}

func (s *collectionRun) change(ctx context.Context, w *groupware.Writer, c *store.Collection, patch groupware.Object) error {
	if c == nil {
		return groupware.ErrNotFound
	}

	before := viewCollection(c)

	n, err := jsobj.Apply(before, patch)
	if err != nil {
		return err
	}

	// A patch cannot tell a value of null from none.
	for name, v := range groupware.Properties(s.kind) {
		if n[name] == nil {
			n[name] = v
		}
	}

	for _, name := range serverSet {
		if _, ok := n[name]; !ok {
			return wrongProperty(name, "only the server sets it")
		}
	}

	data, err := stored(s.kind, n, before, c.Data)
	if err != nil {
		return err
	}

	if _, err := w.UpdateCollection(ctx, c, data); err != nil {
		return err
	}

	s.out.Updated[c.ID] = orNil(news(n, viewCollection(c)))

	return nil
}

func (s *collectionRun) drop(ctx context.Context, w *groupware.Writer, c *store.Collection) error {
	if c == nil {
		return groupware.ErrNotFound
	}

	err := w.DeleteCollection(ctx, c, s.contents)
	if errors.Is(err, groupware.ErrHasContents) {
		return &setError{Type: map[store.Kind]string{store.Calendar: "calendarHasEvent", store.AddressBook: "addressBookHasContents"}[s.kind]}
	}

	if err == nil {
		s.out.Destroyed = append(s.out.Destroyed, c.ID)
	}

	return err
}

// setDefault tells the client which collections changed by it.
func (s *collectionRun) setDefault(ctx context.Context, w *groupware.Writer, id string) error {
	changed, err := w.SetDefault(ctx, s.kind, id)

	for _, c := range changed {
		told := false

		for name, made := range s.created {
			if o := s.out.Created[name]; o != nil && made == c.ID {
				o["isDefault"], told = groupware.IsDefault(c), true
			}
		}

		if !told {
			o, ok := s.out.Updated[c.ID].(groupware.Object)
			if !ok {
				o = groupware.Object{}
				s.out.Updated[c.ID] = o
			}

			o["isDefault"] = groupware.IsDefault(c)
		}
	}

	return err
}
