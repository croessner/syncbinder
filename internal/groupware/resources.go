// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"errors"
	"slices"

	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// Incoming is an object that a program wrote as a part of a resource. Item is
// the one it changes, or one of another collection that has the same contents
// and gets into this one too. Without it, the object is new.
type Incoming struct {
	Data Object
	Item *store.Item
}

// Resource returns the items that a resource shows.
func (r *Reader) Resource(ctx context.Context, c *store.Collection, e *store.Entry) ([]*store.Item, error) {
	all, err := r.ItemsWith(ctx, c.Kind.Of(), e.UID)
	here, _ := divide(all, c.ID)

	return here, err
}

func divide(all []*store.Item, collection string) (here, elsewhere []*store.Item) {
	for _, i := range all {
		if slices.Contains(i.In, collection) {
			here = append(here, i)
		} else {
			elsewhere = append(elsewhere, i)
		}
	}

	return here, elsewhere
}

func (r *Reader) entry(ctx context.Context, collection, name string) (*store.Entry, error) {
	e, err := r.Entry(ctx, collection, name)
	if !errors.Is(err, store.ErrNotFound) {
		return e, err
	}

	// Somebody else must not take the place of what they do not see.
	if _, err := r.whole.Entry(ctx, collection, name); err == nil {
		return nil, errRights
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}

	return nil, nil //nolint:nilnil // there is none
}

// PutResource stores what a program wrote to a resource. match checks the
// resource as it is, nil if there is none. convert turns the text into
// objects; it gets the items of the UID in this collection and those that lie
// only in others.
func (w *Writer) PutResource(ctx context.Context, c *store.Collection, name, uid string, match func(*store.Entry) error,
	convert func(here, elsewhere []*store.Item) ([]Incoming, error),
) (created bool, err error) {
	e, err := w.entry(ctx, c.ID, name)
	if err != nil {
		return false, err
	}

	if err := match(e); err != nil {
		return false, err
	}

	if e != nil && e.UID != uid {
		return false, &Refusal{Kind: ErrExists, Property: "uid", Text: "a resource keeps its UID", Entry: e}
	}

	if e == nil {
		all, err := w.EntriesWith(ctx, c.Kind, uid)
		if err != nil {
			return false, err
		}

		for _, other := range all {
			if other.Collection == c.ID {
				return false, &Refusal{Kind: ErrExists, Property: "uid", Entry: other}
			}
		}
	}

	all, err := w.ItemsWith(ctx, c.Kind.Of(), uid)
	if err != nil {
		return false, err
	}

	here, elsewhere := divide(all, c.ID)

	objects, err := convert(here, elsewhere)
	if err != nil {
		return false, err
	}

	return e == nil, w.putResource(ctx, c, name, here, objects)
}

func (w *Writer) putResource(ctx context.Context, c *store.Collection, name string, here []*store.Item, objects []Incoming) error {
	var drafts []*Draft

	for _, o := range objects {
		d := &Draft{Old: o.Item, New: &store.Item{Data: o.Data, In: []string{c.ID}}, Names: map[string]string{c.ID: name}}
		if o.Item != nil {
			d.New.UID, d.New.Occurrence = o.Item.UID, o.Item.Occurrence
			d.New.Starts, d.New.Ends = o.Item.Starts, o.Item.Ends
			d.New.In = append(d.New.In, o.Item.In...)
		}

		drafts = append(drafts, d)
	}

	for _, i := range here {
		if !slices.ContainsFunc(objects, func(o Incoming) bool { return o.Item != nil && o.Item.ID == i.ID }) {
			drafts = append(drafts, Leave(i, c.ID))
		}
	}

	return w.together(ctx, c.Kind.Of(), drafts)
}

// together applies drafts that count only all or none.
func (w *Writer) together(ctx context.Context, k store.Kind, drafts []*Draft) error {
	if err := w.Apply(ctx, k, drafts); err != nil {
		return err
	}

	for _, d := range drafts {
		if errors.Is(d.Err, ErrExists) {
			return &Refusal{Kind: ErrOtherContents}
		} else if d.Err != nil {
			return d.Err
		}
	}

	return nil
}

// DeleteResource takes everything in a resource out of the collection.
func (w *Writer) DeleteResource(ctx context.Context, c *store.Collection, e *store.Entry) error {
	items, err := w.Resource(ctx, c, e)
	if err != nil {
		return err
	}

	drafts := make([]*Draft, len(items))
	for i, item := range items {
		drafts[i] = Leave(item, c.ID)
	}

	return w.together(ctx, c.Kind.Of(), drafts)
}

// rename gives a resource a new name in its collection.
func (w *Writer) rename(ctx context.Context, c *store.Collection, e, old *store.Entry, name string, move bool) error {
	if !move || e.Name == name {
		return &Refusal{Kind: ErrExists, Property: "uid", Entry: e}
	}

	if old != nil {
		if err := w.DeleteResource(ctx, c, old); err != nil {
			return err
		}
	}

	if w.Rights(c)&MayWriteAll == 0 {
		return errRights
	}

	secret := e.Secret()

	return errors.Join(w.c.DeleteEntry(ctx, c.Kind.Of(), e), w.c.PutEntry(ctx, c.Kind.Of(), &store.Entry{Collection: c.ID, Name: name, UID: e.UID}, secret))
}

// Transfer copies or moves a resource. A resource that is there already is
// replaced if match allows it.
func (w *Writer) Transfer(ctx context.Context, from *store.Collection, e *store.Entry, to *store.Collection, name string, move bool, match func(*store.Entry) error) (created bool, err error) {
	old, err := w.entry(ctx, to.ID, name)
	if err != nil {
		return false, err
	}

	if err := match(old); err != nil {
		return false, err
	}

	if from.ID == to.ID {
		return old == nil, w.rename(ctx, from, e, old, name, move)
	}

	all, err := w.EntriesWith(ctx, to.Kind, e.UID)
	if err != nil {
		return false, err
	}

	for _, other := range all {
		if other.Collection == to.ID && other.Name != name {
			return false, &Refusal{Kind: ErrExists, Property: "uid", Entry: other}
		}
	}

	if old != nil && old.UID != e.UID {
		if err := w.DeleteResource(ctx, to, old); err != nil {
			return false, err
		}
	}

	items, err := w.Resource(ctx, from, e)
	if err != nil {
		return false, err
	}

	drafts := make([]*Draft, len(items))

	for i, item := range items {
		n := *item
		n.In = append(slices.Clone(item.In), to.ID)

		if move {
			n.In = slices.DeleteFunc(n.In, func(id string) bool { return id == from.ID })
		}

		drafts[i] = &Draft{Old: item, New: &n, Names: map[string]string{to.ID: name}}
	}

	return old == nil, w.together(ctx, from.Kind.Of(), drafts)
}

// zonesOf are the names of all time zones in an event.
func zonesOf(v any, found map[string]bool) {
	switch v := v.(type) {
	case []any:
		for _, e := range v {
			zonesOf(e, found)
		}
	case Object:
		for name, e := range v {
			if path := jsobj.Path(name); len(path) > 0 && slices.Contains([]string{"timeZone", "endTimeZone", "recurrenceIdTimeZone"}, path[len(path)-1]) {
				if s, ok := e.(string); ok {
					found[s] = true
				}
			}

			zonesOf(e, found)
		}
	}
}
