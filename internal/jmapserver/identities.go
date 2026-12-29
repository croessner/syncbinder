// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
)

// The identities follow from the addresses that the login service names. Nobody
// can change them here.

func short(s string) string {
	sum := sha256.Sum256([]byte(s))

	return hex.EncodeToString(sum[:10])
}

// identities returns those by which the user acts in the account: a delegate as
// its owner, and everybody else whom it is shared with has none there.
func (t *turn) identities() (all []groupware.Object, state string) {
	name, addresses := t.user.DisplayName, t.user.OwnerAddresses()

	if t.guest != nil {
		if name = t.guest.Display; !t.guest.Delegate {
			addresses = nil
		}
	}

	for i, a := range addresses {
		all = append(all, groupware.Object{"id": short(a), "name": name, "calendarAddress": a, "isDefault": i == 0})
	}

	return all, short(string(asDeterministic(all)))
}

func identityGet(_ context.Context, t *turn, args object) (any, *methodError) {
	all, state := t.identities()

	return t.fixedGet(args, []string{"id", "name", "calendarAddress", "isDefault"}, all, state)
}

// fixedGet answers the /get of a type that is not in the store.
func (t *turn) fixedGet(args object, known []string, all []groupware.Object, state string) (any, *methodError) {
	q, merr := t.readGet(args, known, nil)
	if merr != nil {
		return nil, merr
	}

	out := t.newGet(state)
	byID := map[string]groupware.Object{}

	for _, o := range all {
		byID[jsobj.Text(o, "id")] = o
		if q.ids == nil {
			out.List = append(out.List, q.pick(o))
		}
	}

	for _, id := range q.ids {
		if o := byID[id]; o != nil {
			out.List = append(out.List, q.pick(o))
		} else {
			out.NotFound = append(out.NotFound, id)
		}
	}

	return out, nil
}

func identityChanges(_ context.Context, t *turn, args object) (any, *methodError) {
	_, state := t.identities()

	return t.fixedChanges(args, state)
}

func (t *turn) fixedChanges(args object, state string) (any, *methodError) {
	since, _, merr := readChanges(args)
	if merr != nil {
		return nil, merr
	}

	if since != state {
		return nil, &methodError{Type: errCannotCalculate}
	}

	return &changesResponse{AccountID: t.account, OldState: state, NewState: state, Created: []string{}, Updated: []string{}, Destroyed: []string{}}, nil
}

func identitySet(_ context.Context, t *turn, args object) (any, *methodError) {
	all, state := t.identities()

	var standard *string // ignored, as is allowed where the policy says so

	return t.fixedSet(args, map[string]any{"onSuccessSetIsDefault": &standard}, all, state)
}

// fixedSet refuses every change.
func (t *turn) fixedSet(args object, more map[string]any, all []groupware.Object, state string) (any, *methodError) {
	q, merr := t.readSet(args, more)
	if merr != nil {
		return nil, merr
	}

	if merr := t.explain(q.check(state)); merr != nil {
		return nil, merr
	}

	out := t.newSet()
	out.OldState, out.NewState = state, state

	why := func(id string) *setError {
		for _, o := range all {
			if o["id"] == id {
				return &setError{Type: "forbidden"}
			}
		}

		return &setError{Type: "notFound"}
	}

	for name := range q.create {
		out.NotCreated[name] = &setError{Type: "forbidden"}
	}

	for id := range q.update {
		out.NotUpdated[id] = why(id)
	}

	for _, id := range q.destroy {
		out.NotDestroyed[id] = why(id)
	}

	return out, nil
}
