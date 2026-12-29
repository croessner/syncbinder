// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package itip

import (
	"slices"

	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
)

// moved reports whether two versions of an event differ in their times, or the
// later one has occurrences that the first one did not have. A series that only
// ends earlier asks nobody again.
func moved(before, after Object) bool {
	before, after = jscal.Simplify(before), jscal.Simplify(after)

	if slices.ContainsFunc([]string{"start", "timeZone", "duration"}, func(name string) bool { return !jsobj.Equal(before[name], after[name]) }) {
		return true
	}

	was, is := jsobj.Clone(Object{"r": before["recurrenceRule"]}), jsobj.Clone(Object{"r": after["recurrenceRule"]})
	if jsobj.Equal(was, is) {
		return false
	}

	a, _ := was["r"].(Object)
	b, _ := is["r"].(Object)

	if a == nil || b == nil || a["count"] != nil {
		return true
	}

	old, end := jsobj.Text(a, "until"), jsobj.Text(b, "until")

	delete(a, "until")
	delete(b, "until")

	return end == "" || old != "" && end > old || !jsobj.Equal(a, b)
}

// inEither returns the keys of two objects.
func inEither(a, b any) []string {
	all := append(jsobj.Keys(a), jsobj.Keys(b)...)
	slices.Sort(all)

	return slices.Compact(all)
}

// Reschedule asks the participants again for what a new version of an event
// changes in its times (RFC 6638, section 3.2.8), as the program of an
// organizer has to do it. It reports whether there is such a change.
func (s *Side) Reschedule(before, after Object) (bool, error) {
	if !s.IsOrigin(after) {
		return false, nil
	}

	if moved(before, after) {
		s.ask(after)

		for _, id := range jsobj.Keys(after[overrides]) {
			s.forget(jsobj.Inner(after[overrides], id))
		}

		return true, nil
	}

	any, was, is := false, &regular{rules: s.Rules, e: before}, &regular{rules: s.Rules, e: after}

	for _, id := range inEither(before[overrides], after[overrides]) {
		if !is.has(id) {
			continue
		}

		one, err := at(after, id)
		if err != nil {
			return false, err
		}

		if was.has(id) {
			had, err := at(before, id)
			if err != nil {
				return false, err
			}

			if !moved(had, one) {
				continue
			}
		}

		one = jsobj.Clone(one)
		s.ask(one)

		next, err := with(after, id, one)
		if err != nil {
			return false, err
		}

		after[overrides], any = next[overrides], true
	}

	return any, nil
}

// ask sets everybody but the own person back to having given no answer.
func (s *Side) ask(e Object) { s.askAll(e[participants]) }

func (s *Side) askAll(all any) {
	for _, key := range jsobj.Keys(all) {
		p := jsobj.Inner(all, key)
		if p[address] == nil || among(s.Own, jsobj.Text(p, address)) {
			continue
		}

		p[status] = needsAction

		for _, name := range answersOnly {
			delete(p, name)
		}
	}
}

// forget removes the answers from the patch of an occurrence. Those of the
// series take their place.
func (s *Side) forget(patch Object) {
	for _, pointer := range jsobj.Keys(patch) {
		switch path := jsobj.Path(pointer); {
		case path[0] != participants:
		case len(path) == 1:
			s.askAll(patch[pointer])
		case len(path) == 2:
			s.askAll(Object{path[1]: patch[pointer]})
		case path[2] == status || slices.Contains(answersOnly, path[2]):
			delete(patch, pointer)
		}
	}
}

// answered are what an answer changes in the entry of a participant.
var answered = append([]string{status, "expectReply", "delegatedTo"}, answersOnly...)

// KeepAnswers takes the answers of others from the version of an event that is
// stored, for a program that has written the event without knowing them.
func (s *Side) KeepAnswers(stored, e Object) error {
	s.take(stored, e)

	was, is := &regular{rules: s.Rules, e: stored}, &regular{rules: s.Rules, e: e}

	for _, id := range inEither(stored[overrides], e[overrides]) {
		if was.has(id) && is.has(id) {
			if err := s.takeOne(stored, e, id); err != nil {
				return err
			}
		}
	}

	if len(jsobj.Keys(e[overrides])) == 0 {
		delete(e, overrides)
	}

	return nil
}

// has reports whether an occurrence takes place.
func (r *regular) has(id string) bool {
	patch := jsobj.Inner(r.e[overrides], id)

	return patch[excluded] != true && (patch != nil || r.is(id))
}

func (s *Side) takeOne(stored, e Object, id string) error {
	from, err := at(stored, id)
	if err != nil {
		return err
	}

	to, err := at(e, id)
	if err != nil {
		return err
	}

	to = jsobj.Clone(to)
	s.take(from, to)

	next, err := with(e, id, to)
	if err != nil {
		return err
	}

	all, _ := next[overrides].(Object)
	if jsobj.Inner(e[overrides], id) == nil && len(jsobj.Inner(all, id)) == 0 {
		delete(all, id)
	}

	e[overrides] = all

	return nil
}

func (s *Side) take(from, to Object) {
	for _, key := range jsobj.Keys(to[participants]) {
		p := jsobj.Inner(to[participants], key)
		if at := jsobj.Text(p, address); at == "" || among(s.Own, at) {
			continue
		}

		_, old := find(from, jsobj.Text(p, address))
		if old == nil {
			continue
		}

		for _, name := range answered {
			if delete(p, name); old[name] != nil {
				p[name] = old[name]
			}
		}
	}
}

// OnlyAnswers reports whether two versions of an event differ in nothing but
// the answers of participants.
func OnlyAnswers(before, after Object) bool {
	strip := func(o Object) Object {
		o = jsobj.Clone(o)
		delete(o, updated)
		delete(o, sequence)
		People(o, func(p Object) {
			for _, name := range answered {
				delete(p, name)
			}
		})

		all, _ := o[overrides].(Object)
		for _, id := range jsobj.Keys(all) {
			patch := jsobj.Inner(all, id)
			for pointer := range patch {
				if path := jsobj.Path(pointer); path[0] == participants && len(path) == 3 && slices.Contains(answered, path[2]) {
					delete(patch, pointer)
				}
			}

			if len(patch) == 0 {
				delete(all, id)
			}
		}

		if len(all) == 0 {
			delete(o, overrides)
		}

		return o
	}

	return jsobj.Equal(strip(before), strip(after))
}
