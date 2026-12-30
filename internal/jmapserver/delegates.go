// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// DelegateSettings is an extension with one object for each person, in their own
// account only: who acts for them in everything. It works like VacationResponse
// (RFC 8621, section 8).

const delegatesMember = "delegates"

func delegatesObject(all []*store.Delegate) (groupware.Object, string) {
	acting := groupware.Object{}

	for _, d := range all {
		if id := groupware.IDOf(d.ID); id != "" {
			acting[id] = groupware.Object{groupware.ReadPrivate: d.Private}
		}
	}

	o := groupware.Object{"id": singleton, delegatesMember: acting}

	return o, short(string(asDeterministic(o)))
}

func delegatesGet(ctx context.Context, t *turn, args object) (any, *methodError) {
	var (
		o     groupware.Object
		state string
	)

	merr := t.read(ctx, func(r *groupware.Reader) error {
		all, err := r.Delegates(ctx)
		o, state = delegatesObject(all)

		return err
	})
	if merr != nil {
		return nil, merr
	}

	return t.fixedGet(args, []string{"id", delegatesMember}, []groupware.Object{o}, state)
}

func delegatesSet(ctx context.Context, t *turn, args object) (any, *methodError) {
	q, merr := t.readSet(args, nil)
	if merr != nil {
		return nil, merr
	}

	out := t.newSet()
	onlyOne(q, out)

	return out, t.write(ctx, func(w *groupware.Writer) error {
		have, err := w.Delegates(ctx)
		if err != nil {
			return err
		}

		o, state := delegatesObject(have)
		out.OldState, out.NewState = state, state

		if err := q.check(state); err != nil {
			return err
		}

		for id, patch := range q.update {
			if id != singleton {
				continue
			}

			if err := noted(setDelegates(ctx, w, have, o, patch), out.NotUpdated, id); err != nil {
				return err
			}

			if out.NotUpdated[id] == nil {
				out.Updated[id] = nil
			}
		}

		if have, err = w.Delegates(ctx); err == nil {
			_, out.NewState = delegatesObject(have)
		}

		return err
	})
}

// onlyOne refuses what is not about the one object of a type.
func onlyOne(q *setRequest, out *setResponse) {
	for name := range q.create {
		out.NotCreated[name] = &setError{Type: errOneOnly}
	}

	for _, id := range q.destroy {
		out.NotDestroyed[id] = &setError{Type: "notFound"}
		if id == singleton {
			out.NotDestroyed[id].Type = errOneOnly
		}
	}

	for id := range q.update {
		if id != singleton {
			out.NotUpdated[id] = &setError{Type: "notFound"}
		}
	}
}

func setDelegates(ctx context.Context, w *groupware.Writer, have []*store.Delegate, o, patch groupware.Object) error {
	n, err := jsobj.Apply(o, patch)
	if err != nil {
		return err
	}

	with, err := delegatesIn(n)
	if err != nil {
		return err
	}

	want := map[string]bool{}

	// Those that JMAP cannot name stay.
	for _, d := range have {
		if groupware.IDOf(d.ID) == "" {
			want[d.ID] = d.Private
		}
	}

	for id, private := range with {
		want[groupware.PrincipalOf(id)] = private
	}

	return w.SetDelegates(ctx, want)
}

// delegatesIn reads the object that a client wants, by the ID of the principal.
func delegatesIn(n groupware.Object) (map[string]bool, error) {
	for name := range n {
		if name != "id" && name != delegatesMember {
			return nil, wrongProperty(name, "there is no such property")
		}
	}

	if n["id"] != singleton {
		return nil, wrongProperty("id", "it cannot change")
	}

	with, ok := n[delegatesMember].(groupware.Object)
	if !ok && n[delegatesMember] != nil {
		return nil, wrongProperty(delegatesMember, "not an object")
	}

	out := map[string]bool{}

	for _, id := range jsobj.Keys(with) {
		who, one := groupware.PrincipalOf(id), jsobj.Inner(with, id)
		private, isBool := one[groupware.ReadPrivate].(bool)

		if one == nil || len(one) > 1 || len(one) == 1 && !isBool || who == "" || groupware.IDOf(who) != id {
			return nil, wrongProperty(delegatesMember+"/"+jsobj.Pointer(id), "it is an ID of a principal with an object that may have "+groupware.ReadPrivate)
		}

		out[id] = private
	}

	return out, nil
}
