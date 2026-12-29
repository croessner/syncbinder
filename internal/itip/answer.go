// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package itip

import (
	"cmp"
	"slices"

	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
)

// answers are what the own person says to an event, by recurrence id: to the
// whole with an empty id, and where that is different.
func (s *Side) answers(e Object) (map[string]string, error) {
	all := map[string]string{}
	if e == nil {
		return all, nil
	}

	if key, p := findOf(e, s.Own); key != "" {
		all[""] = cmp.Or(jsobj.Text(p, status), needsAction)
	}

	for _, id := range jsobj.Keys(e[overrides]) {
		if jsobj.Inner(e[overrides], id)[excluded] == true {
			if all[""] != "" {
				all[id] = declined
			}

			continue
		}

		one, err := at(e, id)
		if err != nil {
			return nil, err
		}

		if key, p := findOf(one, s.Own); key != "" {
			all[id] = cmp.Or(jsobj.Text(p, status), needsAction)
		}
	}

	return all, nil
}

// leaving are the answers of a person who deletes an event.
func leaving(before Object, had map[string]string, tell bool) map[string]string {
	has := map[string]string{}

	if before["status"] == cancelled {
		return has // the organizer knows
	}

	open := func(was string) bool { return was != declined && (was != needsAction || tell) }

	if open(had[""]) && had[""] != "" {
		has[""] = declined
	}

	for id, was := range had {
		if open(was) && (id != "" && (has[""] == "" || was != had[""])) {
			has[id] = declined
		}
	}

	return has
}

// answer finds the message of the own person to the organizer.
func (s *Side) answer(before, after Object, w Wish) (*Message, error) {
	had, err := s.answers(before)
	if err != nil {
		return nil, err
	}

	var has map[string]string

	e := after
	if after == nil {
		has, e = leaving(before, had, w.Decline), before
	} else if has, err = s.answers(after); err != nil {
		return nil, err
	} else {
		// An occurrence that is like the others now.
		for id := range had {
			if has[id] == "" && has[""] != "" {
				has[id] = has[""]
			}
		}
	}

	m := &Message{Method: Reply, To: jsobj.Text(e, organizer)}
	force := among(w.Force, m.To)

	for _, id := range jsobj.SortedKeys(has) {
		// What is not said about an occurrence is said about all.
		is, was := has[id], cmp.Or(had[id], had[""])
		if is == needsAction || is == was && !force {
			continue
		}

		o, err := s.reply(e, id, is)
		if err != nil {
			return nil, err
		}

		m.Events = append(m.Events, o)
	}

	if len(m.Events) == 0 {
		return nil, nil //nolint:nilnil // nothing to say
	}

	return m, nil
}

// reply is an event as an answer names it.
func (s *Side) reply(e Object, id, answer string) (Object, error) {
	one := e

	if id != "" {
		patch := jsobj.Inner(e[overrides], id)
		if patch[excluded] == true {
			patch = nil
		}

		var err error
		if one, err = jscal.OccurrenceOf(e, id, patch); err != nil {
			return nil, err
		}
	}

	o := Object{updated: s.stamp()}

	for _, name := range []string{"@type", "version", "uid", sequence, "title", "start", "timeZone", "endTimeZone", "duration", "showWithoutTime", organizer,
		recurrenceID, "recurrenceIdTimeZone"} {
		if v, ok := one[name]; ok {
			o[name] = v
		}
	}

	key, p := findOf(one, s.Own)
	if key == "" {
		key, p = findOf(e, s.Own)
	}

	who := Object{address: p[address], status: answer}

	for _, name := range []string{"name", "email", "kind", "role", "delegatedTo"} {
		if v, ok := p[name]; ok {
			who[name] = v
		}
	}

	if s.SentBy != "" {
		who["sentBy"] = s.SentBy
	}

	o[participants] = Object{key: who}

	return o, nil
}

// StatusOf returns what the participant with one of the addresses answered to an
// event, false if nobody is there.
func StatusOf(e Object, own []string) (string, bool) {
	key, p := findOf(e, own)

	return cmp.Or(jsobj.Text(p, status), needsAction), key != ""
}

// AnswerAll returns an event in which the participant with one of the addresses
// gives the same answer to all occurrences, and is busy for them.
func AnswerAll(e Object, own []string, answer string) Object {
	e = jsobj.Clone(e)
	mine := func(p Object) bool { return among(own, jsobj.Text(p, address)) }

	People(e, func(p Object) {
		if mine(p) {
			p[status] = answer
			delete(p, "expectReply")
		}
	})

	key, _ := findOf(e, own)

	delete(e, "freeBusyStatus")

	for _, id := range jsobj.Keys(e[overrides]) {
		patch := jsobj.Inner(e[overrides], id)
		delete(patch, "freeBusyStatus")

		for _, name := range []string{status, "expectReply"} {
			delete(patch, jsobj.Pointer(participants, key, name))
		}
	}

	return e
}

func invited(e Object, own []string) bool {
	found := false

	People(e, func(p Object) {
		found = found || slices.ContainsFunc(own, func(a string) bool { return Same(a, jsobj.Text(p, address)) })
	})

	return found
}
