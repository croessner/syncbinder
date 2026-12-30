// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// noticeType is a type of news, which only the server creates: changes of
// events and tasks by others (draft-ietf-jmap-calendars, section 7,
// draft-ietf-jmap-tasks, section 6) and of what the user
// may do with a collection of somebody else (RFC 9670, section 3).
type noticeType struct {
	*dataType

	properties []string
	// texts are the conditions that compare a property.
	texts []string
	// ids is the condition that lists values of idOf.
	ids, idOf string
}

var (
	eventNoticeType = &noticeType{&dataType{"CalendarEventNotification", capCalendars, store.EventNotice}, []string{"id", "created", "changedBy", "comment", "type", "calendarEventId", "isDraft", "event", "eventPatch"}, []string{"type"}, "calendarEventIds", "calendarEventId"}
	taskNoticeType  = &noticeType{&dataType{"TaskNotification", capTasks, store.TaskNotice}, []string{"id", "created", "changedBy", "type", "taskId", "task", "taskPatch"}, []string{"type"}, "taskIds", "taskId"}
	shareNoticeType = &noticeType{&dataType{"ShareNotification", capPrincipals, store.ShareNotice}, []string{"id", "created", "changedBy", "objectType", "objectAccountId", "objectId", "oldRights", "newRights", "name"}, []string{"objectType", "objectAccountId"}, "", ""}
)

func viewNotice(n *store.Notice) groupware.Object {
	o := jsobj.Clone(n.Data)
	o["id"], o["created"] = n.ID, utc(n.At)

	if n.Kind == store.EventNotice {
		o["comment"] = nil

		if by, ok := o["changedBy"].(groupware.Object); ok {
			by["calendarAddress"] = nil
			if email := jsobj.Text(by, "email"); email != "" {
				by["calendarAddress"] = "mailto:" + email
			}
		}
	}

	return o
}

func (d *noticeType) get(ctx context.Context, t *turn, args object) (any, *methodError) {
	q, merr := t.readGet(args, d.properties, nil)
	if merr != nil {
		return nil, merr
	}

	var out *getResponse

	merr = t.read(ctx, func(r *groupware.Reader) error {
		out = t.newGet(stateIn(r, d.kind))

		all, err := r.Notices(ctx, d.kind)
		if err != nil {
			return err
		}

		for _, n := range all {
			if q.ids == nil || slices.Contains(q.ids, n.ID) {
				out.List = append(out.List, q.pick(viewNotice(n)))
			}
		}

		for _, id := range q.ids {
			if !slices.ContainsFunc(all, func(n *store.Notice) bool { return n.ID == id }) {
				out.NotFound = append(out.NotFound, id)
			}
		}

		return nil
	})

	return out, merr
}

func (d *noticeType) changes(ctx context.Context, t *turn, args object) (any, *methodError) {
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

		c, err := r.NoticesSince(ctx, d.kind, from, limit)
		if err != nil {
			return err
		}

		out.fill(r, c)

		return nil
	})
}

func (d *noticeType) set(ctx context.Context, t *turn, args object) (any, *methodError) {
	q, merr := t.readSet(args, nil)
	if merr != nil {
		return nil, merr
	}

	out := t.newSet()

	return out, t.write(ctx, func(w *groupware.Writer) error {
		out.OldState = stateIn(&w.Reader, d.kind)
		if err := q.check(out.OldState); err != nil {
			return err
		}

		for name := range q.create {
			out.NotCreated[name] = &setError{Type: errForbidden}
		}

		all, err := w.Notices(ctx, d.kind)
		if err != nil {
			return err
		}

		find := func(id string) *store.Notice {
			if at := slices.IndexFunc(all, func(n *store.Notice) bool { return n.ID == id }); at >= 0 {
				return all[at]
			}

			return nil
		}

		for id := range q.update {
			if out.NotUpdated[id] = (&setError{Type: errForbidden}); find(id) == nil {
				out.NotUpdated[id].Type = errNotFound
			}
		}

		for _, id := range q.destroy {
			n := find(id)
			if n == nil {
				out.NotDestroyed[id] = &setError{Type: errNotFound}

				continue
			}

			if err := w.Dismiss(ctx, n); err != nil {
				return err
			}

			out.Destroyed = append(out.Destroyed, id)
		}

		out.NewState = stateIn(&w.Reader, d.kind)

		return nil
	})
}

// noticeSearch is what a /query of news asks for.
type noticeSearch struct {
	*noticeType

	Filter     jsonFilter
	Sort       []*comparator
	accepts    func(groupware.Object) bool
	descending bool
}

func (s *noticeSearch) args() map[string]any {
	return map[string]any{"filter": &s.Filter, "sort": &s.Sort}
}

func (s *noticeSearch) prepare() *methodError {
	for _, c := range s.Sort {
		if c.property != "created" || c.collation != "" {
			return &methodError{Type: errUnsupportedSort, Description: "only created can be sorted by"}
		}
	}

	s.descending = len(s.Sort) > 0 && !s.Sort[0].ascending

	var err *methodError

	s.accepts, err = readTree(s.Filter, 0, s.condition)

	return err
}

func (s *noticeSearch) condition(fields object) (func(groupware.Object) bool, *methodError) {
	var (
		after, before *string
		ids           *[]string
		texts         = make([]*string, len(s.texts))
	)

	want := map[string]any{"after": &after, "before": &before}
	for i, name := range s.texts {
		want[name] = &texts[i]
	}

	if s.ids != "" {
		want[s.ids] = &ids
	}

	if err := takeKnown(fields, want); err != nil {
		return nil, err
	}

	from, err1 := utcTime(after)
	to, err2 := utcTime(before)

	if err := cmp.Or(err1, err2); err != nil {
		return nil, err
	}

	is := func(want *string, v string) bool { return want == nil || v == *want }

	return func(o groupware.Object) bool {
		created, _ := time.Parse(time.RFC3339, jsobj.Text(o, "created"))
		ok := (after == nil || !created.Before(from)) && (before == nil || created.Before(to)) && (ids == nil || slices.Contains(*ids, jsobj.Text(o, s.idOf)))

		for i, v := range texts {
			ok = ok && is(v, jsobj.Text(o, s.texts[i]))
		}

		return ok
	}, nil
}

// utcTime reads a UTCDate, if there is one.
func utcTime(v *string) (time.Time, *methodError) {
	if v == nil {
		return time.Time{}, nil
	}

	at, err := caltime.ParseUTC(*v)
	if err != nil {
		return at, invalidArguments("a time has to be in UTC")
	}

	return at, nil
}

func (s *noticeSearch) run(ctx context.Context, r *groupware.Reader) ([]string, error) {
	all, err := r.Notices(ctx, s.kind)
	ids := []string{}

	for _, n := range all {
		if s.accepts(viewNotice(n)) {
			ids = append(ids, n.ID)
		}
	}

	if s.descending {
		slices.Reverse(ids)
	}

	return ids, err
}

func (d *noticeType) query(ctx context.Context, t *turn, args object) (any, *methodError) {
	s := &noticeSearch{noticeType: d}

	q, merr := readQuery(args, s.args())
	if merr == nil {
		merr = s.prepare()
	}

	if merr != nil {
		return nil, merr
	}

	var out any

	merr = t.read(ctx, func(r *groupware.Reader) error {
		ids, err := s.run(ctx, r)
		if err != nil {
			return err
		}

		var merr *methodError
		if out, merr = q.answer(t, ids, stateIn(r, d.kind)); merr != nil {
			return merr
		}

		return nil
	})

	return out, merr
}

func (d *noticeType) queryChanges(ctx context.Context, t *turn, args object) (any, *methodError) {
	s := &noticeSearch{noticeType: d}

	q, merr := readQueryChanges(args, s.args())
	if merr == nil {
		merr = s.prepare()
	}

	if merr != nil {
		return nil, merr
	}

	var out any

	merr = t.read(ctx, func(r *groupware.Reader) error {
		since, err := numberIn(q.since, suffix(r))
		if err != nil {
			return err
		}

		c, err := r.NoticesSince(ctx, d.kind, since, 0)
		if err != nil {
			return err
		}

		ids, err := s.run(ctx, r)
		if err != nil {
			return err
		}

		var merr *methodError
		if out, merr = q.answer(t, slices.Concat(c.Created, c.Destroyed), ids, stateIn(r, d.kind)); merr != nil {
			return merr
		}

		return nil
	})

	return out, merr
}

// readTree reads a filter whose conditions are tests of one object.
func readTree(raw jsonFilter, depth int, condition func(object) (func(groupware.Object) bool, *methodError)) (func(groupware.Object) bool, *methodError) {
	if len(raw) == 0 || raw.Kind() == 'n' {
		return func(groupware.Object) bool { return true }, nil
	}

	fields, operator, conditions, merr := readOperator(raw, depth)
	if merr != nil {
		return nil, merr
	}

	if operator == "" {
		return condition(fields)
	}

	var tests []func(groupware.Object) bool

	for _, c := range conditions {
		if c.Kind() == 'n' {
			return nil, invalidArguments("a condition is null")
		}

		test, err := readTree(c, depth+1, condition)
		if err != nil {
			return nil, err
		}

		tests = append(tests, test)
	}

	return func(o groupware.Object) bool {
		is := func(test func(groupware.Object) bool) bool { return test(o) }

		switch operator {
		case "AND":
			return !slices.ContainsFunc(tests, func(test func(groupware.Object) bool) bool { return !test(o) })
		case "OR":
			return slices.ContainsFunc(tests, is)
		}

		return !slices.ContainsFunc(tests, is)
	}, nil
}
