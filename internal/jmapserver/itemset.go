// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"
	"maps"
	"slices"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/itip"
	"github.com/croessner/syncbinder/internal/jscard"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

func itemSet(d *dataType) method {
	return func(ctx context.Context, t *turn, args object) (any, *methodError) {
		var (
			messages bool
			more     map[string]any
		)

		if d.kind == store.Event {
			more = map[string]any{"sendSchedulingMessages": &messages}
		}

		q, merr := t.readSet(args, more)
		if merr != nil {
			return nil, merr
		}

		files, merr := t.fetch(ctx, q)
		if merr != nil {
			return nil, merr
		}

		s := &itemRun{turn: t, dataType: d, setRequest: q, messages: messages, files: files, out: t.newSet(), works: map[string]*work{}}

		return s.out, t.write(ctx, func(w *groupware.Writer) error {
			s.w = w

			return s.run(ctx)
		})
	}
}

// itemRun is a /set of events, tasks or contacts.
type itemRun struct {
	*turn
	*dataType
	*setRequest

	w        *groupware.Writer
	messages bool
	files    map[string]*file // those of the mail store, by their ID there
	out      *setResponse
	items    map[string]*store.Item
	works    map[string]*work // by the ID of the item
	order    []*work
	// collections are those that an item can lie in.
	collections []*store.Collection
}

// work is what one request does to one item.
type work struct {
	old     *store.Item
	view    groupware.Object // as the changes leave it
	destroy bool
	asked   []asked
	draft   *groupware.Draft
}

// asked is one wish of the client.
type asked struct {
	id         string // the ID that the client used, or the creation ID
	recurrence string
	destroy    bool
	expected   groupware.Object
}

func (s *itemRun) run(ctx context.Context) error {
	s.out.OldState = stateIn(&s.w.Reader, s.kind)
	if err := s.check(s.out.OldState); err != nil {
		return err
	}

	if err := s.store(ctx); err != nil {
		return err
	}

	if err := s.load(ctx); err != nil {
		return err
	}

	if err := s.collect(); err != nil {
		return err
	}

	drafts := []*groupware.Draft{}

	for _, k := range s.order {
		n, err := s.finish(k)
		if err != nil {
			why := refusal(err)
			if why == nil {
				return err
			}

			s.refuse(k, why)

			continue
		}

		k.draft = n
		drafts = append(drafts, n)
	}

	if err := s.w.Apply(ctx, s.kind, drafts); err != nil {
		return err
	}

	for _, k := range s.order {
		if k.draft == nil {
			continue
		}

		if k.draft.Err != nil {
			s.refuse(k, refusal(k.draft.Err))
		} else if err := s.tell(k); err != nil {
			return err
		}
	}

	s.out.NewState = stateIn(&s.w.Reader, s.kind)

	return nil
}

// load reads the items that the request names.
func (s *itemRun) load(ctx context.Context) error {
	ids := []string{}

	for _, id := range slices.Concat(jsobj.SortedKeys(s.update), s.destroy) {
		if base, _ := s.split(id); !slices.Contains(ids, base) {
			ids = append(ids, base)
		}
	}

	var err error
	if s.collections, err = s.w.Collections(ctx, s.kind-1); err != nil {
		return err
	}

	items, err := s.w.Items(ctx, s.kind, ids)
	s.items = map[string]*store.Item{}

	for _, i := range items {
		s.items[i.ID] = i
	}

	return err
}

func (s *itemRun) split(id string) (base, recurrence string) {
	if s.kind.Scheduled() {
		return splitID(id)
	}

	return id, ""
}

// collect finds out what the request wants of each item.
func (s *itemRun) collect() error {
	for _, id := range s.destroy {
		if err := noted(s.wantDestroyed(id), s.out.NotDestroyed, id); err != nil {
			return err
		}
	}

	for _, id := range jsobj.SortedKeys(s.update) {
		if err := noted(s.wantUpdated(id), s.out.NotUpdated, id); err != nil {
			return err
		}
	}

	for _, name := range jsobj.SortedKeys(s.create) {
		// A value of null means that the property is not there.
		o := s.named(s.create[name])
		maps.DeleteFunc(o, func(_ string, v any) bool { return v == nil })

		k := &work{view: o, asked: []asked{{id: name, expected: withoutUTC(jsobj.Clone(o))}}}

		if err := s.setTimes(o, o); err == nil {
			s.order = append(s.order, k)
		} else if err := noted(err, s.out.NotCreated, name); err != nil {
			return err
		}
	}

	return nil
}

func (s *itemRun) work(id string) (*work, error) {
	i := s.items[id]
	if i == nil {
		return nil, groupware.ErrNotFound
	}

	k := s.works[id]
	if k == nil {
		k = &work{old: i, view: s.view(i)}
		s.works[id], s.order = k, append(s.order, k)
	}

	return k, nil
}

func (s *itemRun) wantDestroyed(id string) error {
	base, recurrence := s.split(id)

	k, err := s.work(base)
	if err != nil {
		return err
	}

	if recurrence == "" {
		k.destroy = true
	} else if err := s.exclude(k, recurrence); err != nil {
		return err
	}

	k.asked = append(k.asked, asked{id: id, recurrence: recurrence, destroy: true})

	return nil
}

func (s *itemRun) wantUpdated(id string) error {
	base, recurrence := s.split(id)

	k, err := s.work(base)
	if err != nil {
		return err
	}

	if k.destroy {
		return &setError{Type: "willDestroy"}
	}

	var expected groupware.Object

	if recurrence == "" {
		view, err := s.expect(k.view, s.update[id])
		if err != nil {
			return err
		}

		expected = withoutUTC(jsobj.Clone(view))

		if err := s.setTimes(view, s.update[id]); err != nil {
			return err
		}

		k.view = view
	} else if expected, err = s.patchInstance(k, recurrence, s.named(s.update[id])); err != nil {
		return err
	}

	k.asked = append(k.asked, asked{id: id, recurrence: recurrence, expected: expected})

	return nil
}

func (s *itemRun) refuse(k *work, why *setError) {
	for _, a := range k.asked {
		switch {
		case k.old == nil:
			s.out.NotCreated[a.id] = why
		case a.destroy:
			s.out.NotDestroyed[a.id] = why
		default:
			s.out.NotUpdated[a.id] = why
		}
	}
}

// finish makes the draft of a work. A refusal is also in the draft.
func (s *itemRun) finish(k *work) (*groupware.Draft, error) {
	d := &groupware.Draft{Old: k.old}
	if s.messages {
		d.Send, d.SendAll = &itip.Wish{}, true
	}

	if k.destroy {
		return d, nil
	}

	if len(k.asked) == 0 { // everything it wanted was refused
		d.New = k.old

		return d, nil
	}

	d.New = &store.Item{}
	d.New.Data, d.New.In, d.Err = s.data(k)

	if d.Err == nil {
		d.Err = s.replaceFiles(d.New.Data)
	}

	if d.Err == nil {
		if s.kind.Scheduled() {
			d.Err = s.finishEvent(k, d.New)
		} else {
			d.Err = s.finishCard(k, d.New)
		}
	}

	return d, d.Err
}

// data takes the view of an item apart into what is stored and the collections.
func (s *itemRun) data(k *work) (groupware.Object, []string, error) {
	data := jsobj.Clone(k.view)
	places := placesOf(s.kind)

	var before groupware.Object
	if k.old != nil {
		before = s.view(k.old)
	}

	set := map[store.Kind][]string{store.Event: {"id", "baseEventId", "isOrigin"}, store.Task: {"id", "baseTaskId"}, store.Contact: {"id"}}[s.kind]
	for _, name := range set {
		if !jsobj.Equal(data[name], before[name]) {
			return nil, nil, wrongProperty(name, "only the server sets it")
		}

		delete(data, name)
	}

	in, ok := data[places].(groupware.Object)
	if !ok {
		return nil, nil, wrongProperty(places, "at least one is needed")
	}

	for _, on := range in {
		if on != true {
			return nil, nil, wrongProperty(places, "every value has to be true")
		}
	}

	delete(data, places)

	return data, jsobj.Keys(in), nil
}

func (s *itemRun) finishCard(k *work, n *store.Item) error {
	now := utc(s.w.Now)

	if k.old == nil {
		setDefaults(n.Data, groupware.Object{"@type": "Card", "version": jscard.Version, "uid": "urn:uuid:" + newUID(), "created": now, "updated": now})
	} else if !jsobj.Equal(n.Data, k.old.Data) && jsobj.Equal(n.Data["updated"], k.old.Data["updated"]) {
		n.Data["updated"] = now
	}

	n.UID = jsobj.Text(n.Data, "uid")
	keep(n, k.old)

	return nil
}

func setDefaults(o, defaults groupware.Object) {
	for name, v := range defaults {
		if o[name] == nil {
			o[name] = v
		}
	}
}

// keep gives an unchanged item what the store calculated for it.
func keep(n, old *store.Item) {
	if old != nil && jsobj.Equal(n.Data, old.Data) {
		n.UID, n.Occurrence, n.Starts, n.Ends = old.UID, old.Occurrence, old.Starts, old.Ends
	}
}

// tell puts what became of a work into the response.
func (s *itemRun) tell(k *work) error {
	if k.old == nil {
		name := k.asked[0].id
		s.created[name] = k.draft.New.ID
		s.out.Created[name] = news(k.asked[0].expected, s.view(k.draft.New))

		return nil
	}

	for _, a := range k.asked {
		if a.destroy {
			s.out.Destroyed = append(s.out.Destroyed, a.id)

			continue
		}

		o, err := s.occurrence(&s.w.Reader, k.draft.New, a.recurrence)
		if err != nil {
			return err
		}

		s.out.Updated[a.id] = orNil(news(a.expected, o))
	}

	return nil
}
