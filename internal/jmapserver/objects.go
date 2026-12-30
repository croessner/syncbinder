// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// The arguments and results of the standard methods (RFC 8620, section 5).

type getRequest struct {
	ids        []string // nil: all
	properties []string // nil: the usual ones
}

// readGet reads the arguments of a /get and those in more. known are the
// properties that exist, nil if there may be any.
func (t *turn) readGet(args object, known []string, more map[string]any) (*getRequest, *methodError) {
	var ids, props *[]string

	want := map[string]any{"ids": &ids, "properties": &props}
	for k, v := range more {
		want[k] = v
	}

	if err := args.take(want); err != nil {
		return nil, err
	}

	q := &getRequest{}

	if ids != nil {
		if len(*ids) > maxObjectsInGet {
			return nil, tooMany()
		}

		q.ids = []string{}

		// An ID given twice is answered once.
		for _, id := range *ids {
			id, err := t.readID(id)
			if err != nil {
				return nil, err
			}

			if !slices.Contains(q.ids, id) {
				q.ids = append(q.ids, id)
			}
		}
	}

	if props != nil {
		for _, p := range *props {
			if known != nil && !slices.Contains(known, p) {
				return nil, invalidArguments("there is no property %s", clip(p))
			}
		}

		q.properties = append([]string{"id"}, *props...)
	}

	return q, nil
}

func tooMany() *methodError {
	return &methodError{Type: errRequestTooLarge, Description: "at most " + strconv.Itoa(maxObjectsInGet) + " objects"}
}

// pick reduces an object to the properties that were asked for.
func (q *getRequest) pick(o groupware.Object) groupware.Object {
	if q.properties == nil {
		return o
	}

	out := groupware.Object{}

	for _, p := range q.properties {
		if v, ok := o[p]; ok {
			out[p] = v
		}
	}

	return out
}

type getResponse struct {
	AccountID string             `json:"accountId"`
	State     string             `json:"state"`
	List      []groupware.Object `json:"list"`
	NotFound  []string           `json:"notFound"`
}

func (t *turn) newGet(state string) *getResponse {
	return &getResponse{AccountID: t.account, State: state, List: []groupware.Object{}, NotFound: []string{}}
}

// stateOf writes the number of a change as a state.
func stateOf(n int64) string { return strconv.FormatInt(n, 36) }

// stateIn is the state of a type in an account. In that of somebody else it
// also depends on what the user may see.
func stateIn(r *groupware.Reader, k store.Kind) string { return stateOf(r.State(k)) + suffix(r) }

func suffix(r *groupware.Reader) string {
	if a := r.Access(); a != "" {
		return "." + a
	}

	return ""
}

// numberIn reads the number in a state that ends as it would now. With another
// end nobody knows what changed.
func numberIn(state, end string) (int64, error) {
	number, ok := strings.CutSuffix(state, end)

	n, known := parseState(number)
	if !ok || !known {
		return 0, &methodError{Type: errCannotCalculate}
	}

	return n, nil
}

func parseState(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 36, 64)

	return n, err == nil && n >= 0 && stateOf(n) == s
}

type changesResponse struct {
	AccountID string   `json:"accountId"`
	OldState  string   `json:"oldState"`
	NewState  string   `json:"newState"`
	HasMore   bool     `json:"hasMoreChanges"`
	Created   []string `json:"created"`
	Updated   []string `json:"updated"`
	Destroyed []string `json:"destroyed"`
}

// readChanges reads the arguments of a /changes; a limit of 0 is none.
func readChanges(args object) (since string, limit int, _ *methodError) {
	var (
		state *string
		most  *int
	)

	switch err := args.take(map[string]any{"sinceState": &state, "maxChanges": &most}); {
	case err != nil:
		return "", 0, err
	case state == nil:
		return "", 0, invalidArguments("sinceState is missing")
	case most != nil && *most <= 0:
		return "", 0, invalidArguments("maxChanges is a number above 0")
	case most != nil:
		limit = *most
	}

	return *state, limit, nil
}

func filled(ids []string) []string {
	if ids == nil {
		return []string{}
	}

	return ids
}

func changesOf(d *dataType) method {
	return func(ctx context.Context, t *turn, args object) (any, *methodError) {
		since, limit, merr := readChanges(args)
		if merr != nil {
			return nil, merr
		}

		out := &changesResponse{AccountID: t.account, OldState: since}

		return out, t.read(ctx, func(r *groupware.Reader) error {
			from, err := numberIn(since, suffix(r))
			if err != nil {
				return err
			}

			c, err := r.Since(ctx, d.kind, from, limit)
			if err != nil {
				return err
			}

			out.fill(r, c)

			return nil
		})
	}
}

func (c *changesResponse) fill(r *groupware.Reader, found *store.Changes) {
	c.NewState, c.HasMore = stateOf(found.To)+suffix(r), found.More
	c.Created, c.Updated, c.Destroyed = filled(found.Created), filled(found.Updated), filled(found.Destroyed)
}

type setRequest struct {
	ifInState *string
	create    map[string]groupware.Object
	update    map[string]groupware.Object
	destroy   []string
}

// readSet reads the arguments of a /set and those in more.
func (t *turn) readSet(args object, more map[string]any) (*setRequest, *methodError) {
	var (
		q       = &setRequest{}
		destroy []string
		update  map[string]groupware.Object
	)

	want := map[string]any{"ifInState": &q.ifInState, "create": &q.create, "update": &update, "destroy": &destroy}
	for k, v := range more {
		want[k] = v
	}

	if err := args.take(want); err != nil {
		return nil, err
	}

	if len(q.create)+len(update)+len(destroy) > maxObjectsInSet {
		return nil, tooManySet()
	}

	return q, cmp.Or(checkCreated(q.create), t.readTargets(q, update, destroy))
}

func checkCreated(create map[string]groupware.Object) *methodError {
	for name, o := range create {
		if o == nil || !groupware.ValidID(name) {
			return invalidArguments("%s is no object, or its name no ID", clip(name))
		}
	}

	return nil
}

// readTargets reads what changes and what goes.
func (t *turn) readTargets(q *setRequest, update map[string]groupware.Object, destroy []string) *methodError {
	q.update = map[string]groupware.Object{}

	for id, patch := range update {
		id, err := t.readID(id)
		if err != nil {
			return err
		}

		if patch == nil {
			return invalidArguments("the change of %s is no object", clip(id))
		}

		q.update[id] = patch
	}

	for _, id := range destroy {
		id, err := t.readID(id)
		if err != nil {
			return err
		}

		if !slices.Contains(q.destroy, id) {
			q.destroy = append(q.destroy, id)
		}
	}

	return nil
}

func tooManySet() *methodError {
	return &methodError{Type: errRequestTooLarge, Description: "at most " + strconv.Itoa(maxObjectsInSet) + " objects"}
}

func (q *setRequest) check(state string) error {
	if q.ifInState != nil && *q.ifInState != state {
		return &methodError{Type: errStateMismatch}
	}

	return nil
}

type setResponse struct {
	AccountID    string                      `json:"accountId"`
	OldState     string                      `json:"oldState"`
	NewState     string                      `json:"newState"`
	Created      map[string]groupware.Object `json:"created"`
	Updated      map[string]any              `json:"updated"`
	Destroyed    []string                    `json:"destroyed"`
	NotCreated   map[string]*setError        `json:"notCreated"`
	NotUpdated   map[string]*setError        `json:"notUpdated"`
	NotDestroyed map[string]*setError        `json:"notDestroyed"`
}

func (t *turn) newSet() *setResponse {
	return &setResponse{
		AccountID: t.account, Created: map[string]groupware.Object{}, Updated: map[string]any{}, Destroyed: []string{},
		NotCreated: map[string]*setError{}, NotUpdated: map[string]*setError{}, NotDestroyed: map[string]*setError{},
	}
}

func (r *setResponse) complete() bool {
	return len(r.NotCreated)+len(r.NotUpdated)+len(r.NotDestroyed) == 0
}

// news returns what differs from what the client expects: what the server set
// or changed. A property that is gone is null.
func news(expected, is groupware.Object) groupware.Object {
	out := groupware.Object{}

	for _, name := range jsobj.Keys(is) {
		if !jsobj.Equal(expected[name], is[name]) {
			out[name] = is[name]
		}
	}

	for _, name := range jsobj.Keys(expected) {
		if _, ok := is[name]; !ok && expected[name] != nil {
			out[name] = nil
		}
	}

	return out
}

// orNil is the value in updated: null if there is nothing to tell.
func orNil(o groupware.Object) any {
	if len(o) == 0 {
		return nil
	}

	return o
}

// expect applies the patch of a client to what it knows of an object.
func (t *turn) expect(o, patch groupware.Object) (groupware.Object, error) {
	return jsobj.Apply(o, t.named(patch))
}

// named replaces references to new collections, which are the keys of a set.
func (t *turn) named(patch groupware.Object) groupware.Object {
	out := make(groupware.Object, len(patch))

	for k, v := range patch {
		path := jsobj.Path(k)

		if len(path) == 2 && isPlaces(path[0]) {
			k = jsobj.Pointer(path[0], t.creationID(path[1]))
		} else if set, ok := v.(groupware.Object); ok && len(path) == 1 && isPlaces(path[0]) {
			ids := groupware.Object{}
			for id, on := range set {
				ids[t.creationID(id)] = on
			}

			v = ids
		}

		out[k] = v
	}

	return out
}

func isPlaces(name string) bool {
	return name == "calendarIds" || name == "taskListIds" || name == "addressBookIds"
}

func placesOf(k store.Kind) string {
	return map[store.Kind]string{store.Event: "calendarIds", store.Task: "taskListIds", store.Contact: "addressBookIds"}[k]
}
