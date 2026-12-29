// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// viewCollection is a calendar or an address book as the client sees it. shares
// are the rights of others, nil if the user may not know them.
func (t *turn) viewCollection(r *groupware.Reader, c *store.Collection, shares map[string]groupware.Rights) groupware.Object {
	rights := r.Rights(c)
	o := groupware.Object{"id": c.ID, "isDefault": groupware.IsDefault(c), "shareWith": nil, "myRights": rights.Object(c.Kind)}

	if rights&groupware.MayShare != 0 && len(shares) > 0 {
		with := groupware.Object{}

		for who, rights := range shares {
			if id := t.login.Tenant.PublicID(t.principal(who)); id != "" {
				with[id] = rights.Object(c.Kind)
			}
		}

		o["shareWith"] = with
	}

	for name, standard := range groupware.Properties(c.Kind) {
		if v, ok := c.Data[name]; ok {
			o[name] = v
		} else {
			o[name] = standard
		}
	}

	return o
}

// principal is one that learn or identify met.
func (t *turn) principal(who string) store.Principal {
	for _, p := range t.met {
		if p.ID == who {
			return p
		}
	}

	return store.Principal{ID: who}
}

// learn reads the names of those with whom the account shares, if IDs need them.
func (t *turn) learn(ctx context.Context, r *groupware.Reader) error {
	if !t.login.Tenant.ByName {
		return nil
	}

	all, err := r.Sharees(ctx)
	t.met = all

	return err
}

// identify finds those whom a /set names. That can take a while, so it happens
// before the change begins.
func (t *turn) identify(ctx context.Context, q *setRequest) error {
	if !t.login.Tenant.ByName {
		return nil
	}

	var ids []string

	for _, all := range []map[string]groupware.Object{q.create, q.update} {
		for _, o := range all {
			ids = append(ids, jsobj.Keys(o["shareWith"])...)

			for path := range o {
				if key, ok := strings.CutPrefix(path, "shareWith/"); ok {
					key, _, _ = strings.Cut(key, "/")
					ids = append(ids, strings.NewReplacer("~1", "/", "~0", "~").Replace(key))
				}
			}
		}
	}

	slices.Sort(ids)

	found, err := t.srv.service.Identify(ctx, t.login, slices.Compact(ids), true)
	for id, p := range found {
		t.ids[id] = p.ID
	}

	return err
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

// sharesOf reads the property shareWith. The result has the principals whose
// rights change.
func (t *turn) sharesOf(k store.Kind, o, before groupware.Object) (map[string]groupware.Rights, error) {
	want := map[string]groupware.Rights{}

	if jsobj.Equal(o["shareWith"], before["shareWith"]) {
		return want, nil
	}

	with, ok := o["shareWith"].(groupware.Object)
	if !ok && o["shareWith"] != nil {
		return nil, wrongProperty("shareWith", "not an object")
	}

	for _, id := range jsobj.Keys(before["shareWith"]) {
		if with[id] == nil {
			want[t.whose(id)] = 0
		}
	}

	for _, id := range jsobj.Keys(with) {
		if with[id] == nil {
			continue
		}

		rights, err := groupware.ReadRights(k, with[id])
		if err != nil {
			return nil, wrongProperty("shareWith", err.Error())
		}

		who := t.whose(id)
		if who == "" {
			return nil, wrongProperty("shareWith/"+jsobj.Pointer(id), "does not exist")
		}

		want[who] = rights
	}

	return want, nil
}

// whose is the principal with an ID, empty if there is none.
func (t *turn) whose(id string) string {
	if !t.login.Tenant.ByName {
		return groupware.PrincipalOf(id)
	}

	if who := t.ids[id]; who != "" {
		return who
	}

	for _, p := range t.met {
		if t.login.Tenant.PublicID(p) == id {
			return p.ID
		}
	}

	return ""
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
			out = t.newGet(stateIn(r, d.kind))

			all, err := r.Collections(ctx, d.kind)
			if err != nil {
				return err
			}

			shares, err := r.ShareWith(ctx)
			if err := errors.Join(err, t.learn(ctx, r)); err != nil {
				return err
			}

			known := map[string]groupware.Object{}

			for _, c := range all {
				known[c.ID] = t.viewCollection(r, c, shares[c.ID])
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

		if err := t.identify(ctx, q); err != nil {
			return nil, t.limited(err)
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
	shares   map[string]map[string]groupware.Rights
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
	s.out.OldState = stateIn(&w.Reader, s.kind)
	if err := s.check(s.out.OldState); err != nil {
		return err
	}

	all, err := w.Collections(ctx, s.kind)
	if err != nil {
		return err
	}

	if s.shares, err = w.ShareWith(ctx); err != nil {
		return err
	}

	if err := s.learn(ctx, &w.Reader); err != nil {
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

	s.out.NewState = stateIn(&w.Reader, s.kind)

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

	want, err := s.sharesOf(s.kind, s.create[name], nil)
	if err != nil {
		return err
	}

	c, err := w.AddCollection(ctx, s.kind, "", data)
	if err != nil {
		return err
	}

	if err := s.share(ctx, w, c, want); err != nil {
		return errors.Join(err, w.DeleteCollection(ctx, c, true))
	}

	s.created[name] = c.ID
	s.out.Created[name] = news(s.create[name], s.viewCollection(&w.Reader, c, s.shares[c.ID]))

	return nil
}

func (s *collectionRun) share(ctx context.Context, w *groupware.Writer, c *store.Collection, want map[string]groupware.Rights) error {
	if len(want) == 0 {
		return nil
	}

	err := w.Share(ctx, c, want)
	if err == nil {
		s.shares, err = w.ShareWith(ctx)
		err = errors.Join(err, s.learn(ctx, &w.Reader))
	}

	return err
}

func (s *collectionRun) change(ctx context.Context, w *groupware.Writer, c *store.Collection, patch groupware.Object) error {
	if c == nil {
		return groupware.ErrNotFound
	}

	before := s.viewCollection(&w.Reader, c, s.shares[c.ID])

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

	want, err := s.sharesOf(s.kind, n, before)
	if err != nil {
		return err
	}

	// A refusal must leave nothing behind.
	if len(want) > 0 {
		if _, _, err := w.MayGive(ctx, c, want); err != nil {
			return err
		}
	}

	if _, err := w.UpdateCollection(ctx, c, data); err != nil {
		return err
	}

	if err := s.share(ctx, w, c, want); err != nil {
		return err
	}

	s.out.Updated[c.ID] = orNil(news(n, s.viewCollection(&w.Reader, c, s.shares[c.ID])))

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
