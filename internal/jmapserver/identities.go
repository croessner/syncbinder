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

func identities(u *groupware.User) (all []groupware.Object, state string) {
	for i, a := range u.Addresses() {
		all = append(all, groupware.Object{"id": short(a), "name": u.DisplayName, "calendarAddress": a, "isDefault": i == 0})
	}

	return all, short(string(asDeterministic(all)))
}

func identityGet(_ context.Context, t *turn, args object) (any, *methodError) {
	all, state := identities(t.user)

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
	_, state := identities(t.user)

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

	return &changesResponse{AccountID: t.user.Subject, OldState: state, NewState: state, Created: []string{}, Updated: []string{}, Destroyed: []string{}}, nil
}

func identitySet(_ context.Context, t *turn, args object) (any, *methodError) {
	all, state := identities(t.user)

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

// Notifications tell of changes by others. As long as nobody else can change
// an event, there are none.

const noState = "0"

func notificationGet(_ context.Context, t *turn, args object) (any, *methodError) {
	return t.fixedGet(args, nil, nil, noState)
}

func notificationChanges(_ context.Context, t *turn, args object) (any, *methodError) {
	return t.fixedChanges(args, noState)
}

func notificationSet(_ context.Context, t *turn, args object) (any, *methodError) {
	return t.fixedSet(args, nil, nil, noState)
}

func notificationQuery(_ context.Context, t *turn, args object) (any, *methodError) {
	var filter, sort any

	q, merr := readQuery(args, map[string]any{"filter": &filter, "sort": &sort})
	if merr != nil {
		return nil, merr
	}

	return q.answer(t, nil, noState)
}

func notificationQueryChanges(_ context.Context, t *turn, args object) (any, *methodError) {
	var filter, sort any

	q, merr := readQueryChanges(args, map[string]any{"filter": &filter, "sort": &sort})
	if merr != nil {
		return nil, merr
	}

	if q.since != noState {
		return nil, &methodError{Type: errCannotCalculate}
	}

	return q.answer(t, nil, nil, noState)
}
