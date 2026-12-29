// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package itip

import (
	"errors"
	"slices"

	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
)

// Why a message changes nothing.
var (
	ErrMessage   = errors.New("not a usable scheduling message")
	ErrMethod    = errors.New("the method is not supported")
	ErrStale     = errors.New("a newer version is there")
	ErrStranger  = errors.New("the sender may not say this")
	ErrUninvited = errors.New("nobody here is addressed")
	ErrUnknown   = errors.New("the event is not there")
	ErrOwn       = errors.New("the event belongs to this calendar")
)

// Edit changes one stored event: it replaces Old, or removes it if New is nil.
// Without Old it is new.
type Edit struct{ Old, New Object }

// Take finds out what a message changes. sender is the calendar address of the
// person who proved to have sent it. stored are the events of the calendar with
// the UID of the message.
func (s *Side) Take(method, sender string, events, stored []Object) ([]Edit, error) {
	if len(events) == 0 {
		return nil, ErrMessage
	}

	for _, e := range events {
		if jsobj.Text(e, organizer) == "" || !Same(jsobj.Text(e, organizer), jsobj.Text(events[0], organizer)) || e["uid"] != events[0]["uid"] {
			return nil, ErrMessage
		}
	}

	if method == Reply {
		return s.takeReply(sender, events, stored)
	}

	if !slices.Contains([]string{Request, Cancel, add}, method) {
		return nil, ErrMethod
	}

	from := jsobj.Text(events[0], organizer)

	switch {
	case among(s.Own, from):
		return nil, ErrOwn
	case !maySpeak(events[0], from, sender):
		return nil, ErrStranger
	case !slices.ContainsFunc(events, func(e Object) bool { return invited(e, s.Own) }):
		return nil, ErrUninvited
	case slices.ContainsFunc(stored, func(e Object) bool { return !Same(jsobj.Text(e, organizer), from) }):
		return nil, ErrStranger
	}

	b := &book{side: s, stored: stored}

	take := b.request
	if method == Cancel {
		take = b.cancel
	}

	for _, e := range events {
		if err := take(jsobj.Clone(e)); err != nil {
			return nil, err
		}
	}

	return b.edits, nil
}

// maySpeak reports whether a sender is the one that an address belongs to, or
// whom the event names as the one who sends for them.
func maySpeak(e Object, who, sender string) bool {
	return Same(who, sender) || Same("mailto:"+jsobj.Text(e, "sentBy"), sender)
}

// book collects the edits of the events with one UID.
type book struct {
	side   *Side
	stored []Object
	edits  []Edit
}

// now is a stored event with the edits so far.
func (b *book) series() (Object, int) {
	for n, edit := range b.edits {
		if edit.New != nil && edit.New[recurrenceID] == nil {
			return edit.New, n
		}
	}

	for _, e := range b.stored {
		if e[recurrenceID] == nil {
			return e, -1
		}
	}

	return nil, -1
}

func (b *book) single(id string) Object {
	for _, e := range b.stored {
		if jsobj.Text(e, recurrenceID) == id {
			return e
		}
	}

	return nil
}

// put notes a new state of the series.
func (b *book) put(old, e Object, at int) {
	if at >= 0 {
		b.edits[at].New = e
	} else {
		b.edits = append(b.edits, Edit{Old: old, New: e})
	}
}

// older reports whether a message is about a version before the one that is
// there.
func older(message, have Object) bool {
	if a, b := numberOf(message), numberOf(have); a != b {
		return a < b
	}

	return jsobj.Text(message, updated) < jsobj.Text(have, updated)
}

func (b *book) request(e Object) error {
	arrived(e)

	id := jsobj.Text(e, recurrenceID)
	series, n := b.series()

	if id == "" {
		if series != nil {
			if older(e, series) {
				return ErrStale
			}

			b.side.keep(e, series)
			b.put(series, e, n)

			return nil
		}

		// The whole series takes the place of single occurrences.
		for _, old := range b.stored {
			b.edits = append(b.edits, Edit{Old: old})
		}

		if len(b.stored) > 0 {
			b.side.keepOwn(e, b.stored[0])

			for _, old := range b.stored {
				b.side.copyAnswer(e, jsobj.Text(old, recurrenceID), old)
			}
		}

		b.edits = append(b.edits, Edit{New: e})

		return nil
	}

	if series != nil {
		return b.occurrence(series, n, e, id)
	}

	old := b.single(id)
	if old != nil {
		if older(e, old) {
			return ErrStale
		}

		b.side.keep(e, old)
	}

	b.edits = append(b.edits, Edit{Old: old, New: e})

	return nil
}

// occurrence puts a single occurrence into its series.
func (b *book) occurrence(series Object, n int, e Object, id string) error {
	have, err := at(series, id)
	if err != nil {
		return ErrMessage
	}

	if older(e, have) {
		return ErrStale
	}

	b.side.keep(e, have)

	next, err := with(series, id, e)
	if err != nil {
		return err
	}

	b.put(series, next, n)

	return nil
}

// with returns a series in which one occurrence is as given.
func with(series Object, id string, one Object) (Object, error) {
	plain, err := jscal.OccurrenceOf(series, id, nil)
	if err != nil {
		return nil, ErrMessage
	}

	patch := jsobj.Diff(plain, one)
	for pointer := range patch {
		if !jscal.Patchable(pointer) {
			delete(patch, pointer)
		}
	}

	next := jsobj.Clone(series)

	all, _ := next[overrides].(Object)
	if all == nil {
		all = Object{}
		next[overrides] = all
	}

	all[id] = patch

	return next, nil
}

// arrived removes what the organizer has no say in.
func arrived(e Object) {
	busy := e["freeBusyStatus"]

	delete(e, "method")
	withoutPersonal(e)

	for _, id := range jsobj.Keys(e[overrides]) {
		withoutPersonal(jsobj.Inner(e[overrides], id))
	}

	e["useDefaultAlerts"] = true
	if busy != nil {
		e["freeBusyStatus"] = busy
	}
}

// keep carries over what the own person set for the event before.
func (s *Side) keep(e, have Object) {
	s.keepOwn(e, have)

	same := sameTimes(e, have)
	if same {
		s.copyAnswer(e, "", have)
	}

	for _, id := range jsobj.Keys(have[overrides]) {
		patch := jsobj.Inner(have[overrides], id)

		if now := jsobj.Inner(e[overrides], id); now != nil && now[excluded] != true {
			for pointer, v := range patch {
				if slices.Contains(personal, jsobj.Path(pointer)[0]) {
					now[pointer] = v
				}
			}
		}

		if one, err := at(have, id); err == nil && same && patch[excluded] != true {
			s.copyAnswer(e, id, one)
		}
	}
}

func (s *Side) keepOwn(e, have Object) {
	for _, name := range personal {
		if name == "mayInviteSelf" || name == "mayInviteOthers" || name == hidden {
			continue
		}

		if delete(e, name); have[name] != nil {
			e[name] = have[name]
		}
	}

	if delete(e, "privacy"); have["privacy"] != nil {
		e["privacy"] = have["privacy"]
	}
}

func sameTimes(a, b Object) bool {
	a, b = jscal.Simplify(a), jscal.Simplify(b)

	return !slices.ContainsFunc([]string{"start", "timeZone", "duration", "recurrenceRule"}, func(name string) bool { return !jsobj.Equal(a[name], b[name]) })
}

// copyAnswer writes the answer of the own person into an event that comes from
// the organizer, who may not know it yet.
func (s *Side) copyAnswer(e Object, id string, from Object) {
	_, p := findOf(from, s.Own)

	is := jsobj.Text(p, status)
	if is == "" || is == needsAction {
		return
	}

	if id != "" {
		s.copyOne(e, id, from, is)

		return
	}

	if _, now := findOf(e, s.Own); now != nil && (now[status] == nil || now[status] == needsAction) {
		now[status] = is
		delete(now, "expectReply")
	}
}

// copyOne does the same for one occurrence.
func (s *Side) copyOne(e Object, id string, from Object, is string) {
	patch := jsobj.Inner(e[overrides], id)
	if patch[excluded] == true || patch == nil && !(&regular{rules: s.Rules, e: e}).is(id) {
		return
	}

	one, err := at(e, id)
	if err != nil || !sameTimes(one, from) {
		return
	}

	one = jsobj.Clone(one)

	_, now := findOf(one, s.Own)
	if now == nil || now[status] == is {
		return
	}

	// What the organizer says about this occurrence alone is newer.
	if patch != nil && now[status] != nil && now[status] != needsAction {
		return
	}

	now[status] = is

	if next, err := with(e, id, one); err == nil {
		e[overrides] = next[overrides]
	}
}

func (b *book) cancel(e Object) error {
	id := jsobj.Text(e, recurrenceID)
	series, n := b.series()

	if id == "" {
		if len(b.stored) == 0 {
			return ErrUnknown
		}

		for _, old := range b.stored {
			if older(e, old) {
				return ErrStale
			}

			b.edits = append(b.edits, Edit{Old: old, New: ended(old, e)})
		}

		return nil
	}

	if series == nil {
		old := b.single(id)

		switch {
		case old == nil:
			return ErrUnknown
		case older(e, old):
			return ErrStale
		}

		b.edits = append(b.edits, Edit{Old: old, New: ended(old, e)})

		return nil
	}

	if patch := jsobj.Inner(series[overrides], id); patch[excluded] == true || patch == nil && !(&regular{rules: b.side.Rules, e: series}).is(id) {
		return ErrUnknown
	}

	have, err := at(series, id)

	switch {
	case err != nil:
		return ErrMessage
	case older(e, have):
		return ErrStale
	}

	next, err := with(series, id, ended(have, e))
	if err != nil {
		return err
	}

	b.put(series, next, n)

	return nil
}

func ended(have, message Object) Object {
	o := jsobj.Clone(have)
	o["status"] = cancelled

	if o[updated] = message[updated]; message[sequence] != nil {
		o[sequence] = message[sequence]
	}

	return o
}

// takeReply enters an answer into the event of the own person.
func (s *Side) takeReply(sender string, events, stored []Object) ([]Edit, error) {
	b := &book{side: s, stored: stored}

	for _, e := range events {
		series, n := b.series()

		switch {
		case series == nil:
			return nil, ErrUnknown
		case !s.IsOrigin(series) || !Same(jsobj.Text(series, organizer), jsobj.Text(e, organizer)):
			return nil, ErrStranger
		}

		next, err := s.answered(series, e, sender)
		if err != nil {
			return nil, err
		}

		b.put(series, next, n)
	}

	return b.edits, nil
}

func (s *Side) answered(series, e Object, sender string) (Object, error) {
	var from Object

	People(e, func(p Object) {
		if maySpeak(p, jsobj.Text(p, address), sender) {
			from = p
		}
	})

	if from == nil {
		return nil, ErrStranger
	}

	id := jsobj.Text(e, recurrenceID)
	if id == "" {
		next := jsobj.Clone(series)

		return next, note(next, e, from)
	}

	if patch := jsobj.Inner(series[overrides], id); patch[excluded] == true || patch == nil && !(&regular{rules: s.Rules, e: series}).is(id) {
		return nil, ErrUnknown
	}

	one, err := at(series, id)
	if err != nil {
		return nil, ErrMessage
	}

	one = jsobj.Clone(one)
	if err := note(one, e, from); err != nil {
		return nil, err
	}

	return with(series, id, one)
}

// note writes an answer into an event, if it is to this version of it.
func note(o, reply, from Object) error {
	_, p := find(o, jsobj.Text(from, address))
	if p == nil {
		return ErrUninvited
	}

	number, stamp := numberOf(reply), jsobj.Text(reply, updated)

	// The number also grows with changes that no answer depends on.
	if number < numberOf(o) && (reply["start"] == nil || !sameTimes(short(reply), short(o))) {
		return ErrStale
	}

	if last, _ := p["scheduleSequence"].(float64); number < last || number == last && stamp < jsobj.Text(p, "scheduleUpdated") {
		return ErrStale
	}

	p[status] = from[status]
	if from[status] == nil {
		p[status] = needsAction
	}

	delete(p, "expectReply")

	if p["scheduleUpdated"] = stamp; number > 0 {
		p["scheduleSequence"] = number
	}

	if from["delegatedTo"] != nil {
		p["delegatedTo"] = from["delegatedTo"]
	}

	return nil
}

// short has only the times that an answer names. Many programs leave out the
// rule and the length.
func short(o Object) Object { return Object{"start": o["start"], "timeZone": o["timeZone"]} }
