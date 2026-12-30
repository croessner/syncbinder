// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"

	"github.com/croessner/syncbinder/internal/groupware"
)

// InvitationSettings is an extension with one object for each person, in their
// own account only. It works like VacationResponse (RFC 8621, section 8). There
// is no news about it: only the person changes it, or the administration.

const (
	singleton  = "singleton"
	addMember  = "addToCalendar"
	errOneOnly = "singleton" // the set error for a second one
)

// settings returns the one object and its state.
func settings(enter bool) (groupware.Object, string) {
	o := groupware.Object{"id": singleton, addMember: enter}

	return o, short(string(asDeterministic(o)))
}

func settingsGet(ctx context.Context, t *turn, args object) (any, *methodError) {
	var enter bool

	merr := t.read(ctx, func(r *groupware.Reader) error {
		enter = r.Enter

		return nil
	})
	if merr != nil {
		return nil, merr
	}

	o, state := settings(enter)

	return t.fixedGet(args, []string{"id", addMember}, []groupware.Object{o}, state)
}

func settingsSet(ctx context.Context, t *turn, args object) (any, *methodError) {
	q, merr := t.readSet(args, nil)
	if merr != nil {
		return nil, merr
	}

	out := t.newSet()

	for name := range q.create {
		out.NotCreated[name] = &setError{Type: errOneOnly}
	}

	for _, id := range q.destroy {
		out.NotDestroyed[id] = &setError{Type: "notFound"}
		if id == singleton {
			out.NotDestroyed[id].Type = errOneOnly
		}
	}

	return out, t.write(ctx, func(w *groupware.Writer) error {
		o, state := settings(w.Enter)
		out.OldState = state

		if err := q.check(state); err != nil {
			return err
		}

		for id, patch := range q.update {
			if id != singleton {
				out.NotUpdated[id] = &setError{Type: "notFound"}

				continue
			}

			if err := changeSettings(o, patch); err != nil {
				out.NotUpdated[id] = err

				continue
			}

			w.Enter, _ = o[addMember].(bool)
			out.Updated[id] = nil
		}

		_, out.NewState = settings(w.Enter)

		return nil
	})
}

// changeSettings applies a patch, all of it or nothing.
func changeSettings(o, patch groupware.Object) *setError {
	enter := o[addMember]

	for name, v := range patch {
		switch name {
		case "id":
			if v != singleton {
				return wrongProperty(name, "it cannot change")
			}
		case addMember:
			if v == nil {
				v = true // the default
			}

			if _, ok := v.(bool); !ok {
				return wrongProperty(name, "it is true or false")
			}

			enter = v
		default:
			return wrongProperty(name, "there is no such property")
		}
	}

	o[addMember] = enter

	return nil
}
