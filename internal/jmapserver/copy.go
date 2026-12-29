// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"
	"encoding/json/v2"
	"errors"
	"maps"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// Copies between two accounts (RFC 8620, sections 5.4 and 6.3).

// source finds the account that something is copied from.
func (t *turn) source(ctx context.Context, from *string, capability string) (*groupware.User, *methodError) {
	if from == nil {
		return nil, invalidArguments("fromAccountId is missing")
	}

	if *from == t.account {
		return nil, invalidArguments("both accounts are the same")
	}

	u, _, err := t.visit(ctx, *from)

	switch {
	case err != nil:
		return nil, t.explain(err)
	case u == nil:
		return nil, &methodError{Type: errFromNotFound}
	case !may(u, capability):
		return nil, &methodError{Type: errFromNotSupported}
	}

	return u, nil
}

type copyResponse struct {
	From       string                      `json:"fromAccountId"`
	AccountID  string                      `json:"accountId"`
	OldState   string                      `json:"oldState"`
	NewState   string                      `json:"newState"`
	Created    map[string]groupware.Object `json:"created"`
	NotCreated map[string]*setError        `json:"notCreated"`
}

// copying is one /copy of events or contacts.
type copying struct {
	*turn
	*dataType

	from   *groupware.User
	wanted map[string]groupware.Object
	// create has the objects that arise, ids where they come from.
	create map[string]groupware.Object
	ids    map[string]string
	failed map[string]*setError
	files  map[string]*file
	left   int
}

func itemCopy(d *dataType) method {
	return func(ctx context.Context, t *turn, args object) (any, *methodError) {
		var (
			from, ifFrom, ifIn, ifDestroy *string
			wanted                        map[string]groupware.Object
			destroy                       bool
		)

		if merr := args.take(map[string]any{
			"fromAccountId": &from, "ifFromInState": &ifFrom, "ifInState": &ifIn, "create": &wanted, "onSuccessDestroyOriginal": &destroy, "destroyFromIfInState": &ifDestroy,
		}); merr != nil {
			return nil, merr
		}

		if len(wanted) > maxObjectsInSet {
			return nil, tooManySet()
		}

		if merr := checkCreated(wanted); merr != nil {
			return nil, merr
		}

		u, merr := t.source(ctx, from, d.capability)
		if merr != nil {
			return nil, merr
		}

		c := &copying{turn: t, dataType: d, from: u, wanted: wanted, create: map[string]groupware.Object{}, ids: map[string]string{}, failed: map[string]*setError{}, files: map[string]*file{}, left: maxFetchedBytes}
		if merr := c.collect(ctx, ifFrom); merr != nil {
			return nil, merr
		}

		s := &itemRun{turn: t, dataType: d, setRequest: &setRequest{ifInState: ifIn, create: c.create}, files: c.files, out: t.newSet(), works: map[string]*work{}}

		if merr := t.write(ctx, func(w *groupware.Writer) error {
			s.w = w

			return s.run(ctx)
		}); merr != nil {
			return nil, merr
		}

		maps.Copy(s.out.NotCreated, c.failed)

		out := &copyResponse{From: *from, AccountID: t.account, OldState: s.out.OldState, NewState: s.out.NewState, Created: s.out.Created, NotCreated: s.out.NotCreated}

		if ids := c.copied(s.out); destroy && len(ids) > 0 {
			t.after(d.name+"/set", object{"accountId": asDeterministic(*from), "ifInState": asDeterministic(ifDestroy), "destroy": asDeterministic(ids)})
		}

		return out, nil
	}
}

// copied lists the originals of what arose.
func (c *copying) copied(out *setResponse) (ids []string) {
	for _, name := range jsobj.SortedKeys(out.Created) {
		ids = append(ids, c.ids[name])
	}

	return ids
}

// collect reads the originals and their files.
func (c *copying) collect(ctx context.Context, state *string) *methodError {
	original := map[string]string{}

	var ids []string

	for _, name := range jsobj.SortedKeys(c.wanted) {
		id := c.creationID(jsobj.Text(c.wanted[name], "id"))
		if original[name] = id; id != "" {
			ids = append(ids, id)
		}
	}

	return c.explain(c.srv.service.Read(ctx, c.from, func(r *groupware.Reader) error {
		if state != nil && *state != stateIn(r, c.kind) {
			return &methodError{Type: errStateMismatch}
		}

		items, err := r.Items(ctx, c.kind, ids)
		if err != nil {
			return err
		}

		byID := map[string]*store.Item{}
		for _, i := range items {
			byID[i.ID] = i
		}

		for _, name := range jsobj.SortedKeys(c.wanted) {
			i := byID[original[name]]

			switch {
			case i == nil:
				c.failed[name] = &setError{Type: errNotFound}

				continue
			case i.Private && !r.IsOwner():
				c.failed[name] = &setError{Type: errForbidden, Description: "a private event cannot be copied"}

				continue
			}

			if err := c.take(ctx, r, name, i); err != nil {
				return err
			}
		}

		return nil
	}))
}

func (c *copying) take(ctx context.Context, r *groupware.Reader, name string, i *store.Item) error {
	o := jsobj.Clone(i.Data)
	delete(o, "isDraft")

	if i.Data["isDraft"] == true {
		o["isDraft"] = true
	}

	for property, v := range c.wanted[name] {
		if property == "id" {
			continue
		}

		if o[property] = v; v == nil {
			delete(o, property)
		}
	}

	for _, id := range groupware.Files(o) {
		if c.files[id] != nil {
			continue
		}

		f, err := r.File(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			continue // the check of the copy finds it
		} else if err != nil {
			return err
		}

		if ok, err := r.MayFetch(ctx, f); err != nil {
			return err
		} else if !ok {
			continue // likewise
		}

		if c.left -= len(f.Data); c.left < 0 {
			return &methodError{Type: errRequestTooLarge, Description: "the files are too large together"}
		}

		c.files[id] = &file{mediaType: f.Type, data: f.Data}
	}

	c.create[name], c.ids[name] = o, i.ID

	return nil
}

// after answers a call that another one implies, behind it.
func (t *turn) after(name string, args object) {
	raw, _ := json.Marshal(args)
	t.implied = append(t.implied, invocation{Name: name, Args: raw})
}

type blobCopyResponse struct {
	From      string               `json:"fromAccountId"`
	AccountID string               `json:"accountId"`
	Copied    map[string]string    `json:"copied"`
	NotCopied map[string]*setError `json:"notCopied"`
}

func blobCopy(ctx context.Context, t *turn, args object) (any, *methodError) {
	var (
		from *string
		ids  []string
	)

	if merr := args.take(map[string]any{"fromAccountId": &from, "blobIds": &ids}); merr != nil {
		return nil, merr
	}

	if ids == nil {
		return nil, invalidArguments("blobIds is missing")
	}

	if len(ids) > maxFetched {
		return nil, &methodError{Type: errRequestTooLarge, Description: "too many files"}
	}

	u, merr := t.source(ctx, from, capCore)
	if merr != nil {
		return nil, merr
	}

	out, left := &blobCopyResponse{From: *from, AccountID: t.account, Copied: map[string]string{}, NotCopied: map[string]*setError{}}, maxFetchedBytes

	for _, id := range ids {
		f, err := t.srv.file(ctx, u, id)
		if errors.Is(err, store.ErrNotFound) {
			out.NotCopied[id] = &setError{Type: errNotFound}

			continue
		} else if err != nil {
			return nil, t.explain(err)
		}

		if left -= len(f.Data); left < 0 {
			out.NotCopied[id] = &setError{Type: errTooLarge}

			continue
		}

		if merr := t.write(ctx, func(w *groupware.Writer) error {
			made, err := w.Upload(ctx, f.Type, f.Data)
			if err == nil {
				out.Copied[id] = made.ID
			}

			return noted(err, out.NotCopied, id)
		}); merr != nil {
			return nil, merr
		}
	}

	return out, nil
}
