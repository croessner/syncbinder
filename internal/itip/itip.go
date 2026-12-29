// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package itip finds out which scheduling messages (RFC 5546) a change of an
// event needs, and what a message that arrives changes in an event. Events are
// objects of JSCalendar.
package itip

import (
	"math"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/jsschema"
)

// Object is a JSON object.
type Object = jsobj.Object

// The methods that are used.
const (
	Request = "request"
	Cancel  = "cancel"
	Reply   = "reply"
	add     = "add"
)

const (
	organizer      = "organizerCalendarAddress"
	participants   = "participants"
	overrides      = "recurrenceOverrides"
	status         = "participationStatus"
	address        = "calendarAddress"
	needsAction    = "needs-action"
	declined       = "declined"
	accepted       = "accepted"
	cancelled      = "cancelled"
	excluded       = "excluded"
	sequence       = "sequence"
	updated        = "updated"
	recurrenceID   = "recurrenceId"
	recurrenceZone = "recurrenceIdTimeZone"
	hidden         = "hideAttendees"
	stampFormat    = "2006-01-02T15:04:05Z"
)

// Message is one message to one participant.
type Message struct {
	Method string
	To     string // a calendar address
	Events []Object
	// Quiet says that a person need not read it, because it only tells who
	// takes part.
	Quiet bool
}

// Side is one of the two sides of an event: the calendar whose event it is.
type Side struct {
	Rules *caltime.Zones
	Now   time.Time
	// Own are the calendar addresses of the person whose calendar it is.
	Own []string
	// SentBy is the mail address of the person who acts for them, if there is
	// one.
	SentBy string
}

// Wish is what a program wants beyond the rules.
type Wish struct {
	// Decline sends a refusal for an event that is deleted without an answer.
	Decline bool
	// Without holds addresses that the program tells by itself, or that nobody
	// is to tell.
	Without []string
	// Force holds addresses that get a message even if nothing changed.
	Force []string
}

// Same reports whether two calendar addresses are equal.
func Same(a, b string) bool { return strings.EqualFold(a, b) }

func among(all []string, one string) bool {
	return slices.ContainsFunc(all, func(a string) bool { return Same(a, one) })
}

// IsOrigin reports whether the organizer is the person whose calendar it is.
func (s *Side) IsOrigin(e Object) bool {
	at := jsobj.Text(e, organizer)

	return at == "" || among(s.Own, at)
}

func (s *Side) stamp() string { return s.Now.UTC().Format(stampFormat) }

// Messages returns the messages that a change needs. before is nil for a new
// event and after for one that is gone.
func (s *Side) Messages(before, after Object, w Wish) ([]Message, error) {
	if after["isDraft"] == true || before != nil && before["isDraft"] == true && after == nil {
		return nil, nil
	}

	if before["isDraft"] == true {
		before = nil
	}

	kept := after
	if kept == nil {
		kept = before
	}

	if !s.IsOrigin(kept) {
		m, err := s.answer(before, after, w)
		if m == nil || err != nil || among(w.Without, m.To) {
			return nil, err
		}

		return []Message{*m}, nil
	}

	var all []Message

	for _, to := range s.others(before, after) {
		if among(w.Without, to) {
			continue
		}

		found, err := s.tell(before, after, to, among(w.Force, to))
		if err != nil {
			return nil, err
		}

		all = append(all, found...)
	}

	return all, nil
}

// People calls f with every set of participants of an event: that of the event
// and those that patches name.
func People(e Object, f func(p Object)) {
	each := func(v any) {
		for _, key := range jsobj.Keys(v) {
			if p := jsobj.Inner(v, key); p != nil {
				f(p)
			}
		}
	}

	each(e[participants])

	for _, id := range jsobj.Keys(e[overrides]) {
		patch := jsobj.Inner(e[overrides], id)
		for _, pointer := range jsobj.Keys(patch) {
			switch path := jsobj.Path(pointer); {
			case path[0] != participants:
			case len(path) == 1:
				each(patch[pointer])
			case len(path) == 2:
				if p, ok := patch[pointer].(Object); ok {
					f(p)
				}
			}
		}
	}
}

// Others returns the addresses of all participants except the own ones.
func (s *Side) Others(e Object) []string { return s.others(e) }

func (s *Side) others(events ...Object) (all []string) {
	for _, e := range events {
		People(e, func(p Object) {
			if at := jsobj.Text(p, address); at != "" && !among(s.Own, at) && !among(all, at) {
				all = append(all, at)
			}
		})
	}

	return all
}

// personal are properties that say nothing to others.
var personal = []string{"alerts", "useDefaultAlerts", "keywords", "color", "freeBusyStatus", "isDraft", "mayInviteSelf", "mayInviteOthers", hidden}

func withoutPersonal(o Object) {
	for name := range o {
		if slices.Contains(personal, jsobj.Path(name)[0]) {
			delete(o, name)
		}
	}
}

// answersOnly are what the organizer notes about the answers.
var answersOnly = []string{"scheduleSequence", "scheduleUpdated"}

// at returns an occurrence with the patch that the event has for it.
func at(e Object, id string) (Object, error) {
	return jscal.OccurrenceOf(e, id, jsobj.Inner(e[overrides], id))
}

// parts is what one participant learns of an event, by recurrence id. The whole
// series, or an event that does not recur, has an empty id.
func (s *Side) parts(e Object, to string) (map[string]Object, error) {
	if e == nil || e["status"] == cancelled {
		return map[string]Object{}, nil
	}

	hide := e[hidden] == true

	all, err := s.seen(e, to)
	for _, o := range all {
		onlyFor(o, to, hide)
	}

	return all, err
}

func (s *Side) seen(e Object, to string) (map[string]Object, error) {
	all := map[string]Object{}
	e = jsobj.Clone(e)
	withoutPersonal(e)

	key, _ := find(e, to)
	if key != "" {
		all[""] = e
	}

	g := &regular{rules: s.Rules, e: e}

	for _, id := range jsobj.Keys(e[overrides]) {
		patch := jsobj.Inner(e[overrides], id)
		if patch[excluded] == true {
			continue
		}

		one, err := jscal.OccurrenceOf(e, id, patch)
		if err != nil {
			return nil, err
		}

		there, _ := find(one, to)
		set, _ := e[overrides].(Object)

		withoutPersonal(patch)

		switch {
		case key == "" && there != "":
			all[id] = one
		case key != "" && (there == "" || one["status"] == cancelled):
			// The rule still names the occurrence, so it needs an exception.
			if g.is(id) {
				set[id] = Object{excluded: true}
			} else {
				delete(set, id)
			}
		case len(patch) == 0 && g.is(id):
			delete(set, id)
		}
	}

	return all, nil
}

// onlyFor removes what is only for the organizer, and with hide all others who
// take part.
func onlyFor(o Object, to string, hide bool) {
	People(o, func(p Object) {
		for _, name := range answersOnly {
			delete(p, name)
		}
	})

	h := hiding{to: to, organizer: jsobj.Text(o, organizer), hide: hide, gone: map[string]bool{}}
	h.all(o[participants])

	for _, id := range jsobj.Keys(o[overrides]) {
		h.patch(jsobj.Inner(o[overrides], id))
	}
}

// hiding removes participants whom others are not to see.
type hiding struct {
	to, organizer string
	hide          bool
	gone          map[string]bool // the keys of those who were removed
}

func (h *hiding) shown(p Object) bool {
	at := jsobj.Text(p, address)

	switch {
	case p == nil || at != "" && (Same(at, h.to) || Same(at, h.organizer)):
		return true
	case at != "" && !byMail(p):
		return false
	default:
		return !h.hide || p["isOwner"] == true
	}
}

// byMail gives a participant the calendar address of their mail address if they
// have another one. A mail names participants only like that (RFC 6047,
// section 2.3). It is false if there is no mail address.
func byMail(p Object) bool {
	if scheme, to, _ := strings.Cut(jsobj.Text(p, address), ":"); strings.EqualFold(scheme, "mailto") {
		plain, err := url.PathUnescape(to)

		return err == nil && jsschema.IsEmail(plain)
	}

	at := jsobj.Text(p, "email")
	if at != "" {
		p[address] = "mailto:" + strings.ReplaceAll(url.PathEscape(at), "%40", "@")
	}

	return at != ""
}

func (h *hiding) all(v any) {
	set, _ := v.(Object)
	for _, key := range jsobj.Keys(v) {
		if !h.shown(jsobj.Inner(v, key)) {
			h.gone[key] = true

			delete(set, key)
		}
	}
}

func (h *hiding) patch(patch Object) {
	for _, pointer := range jsobj.Keys(patch) {
		path := jsobj.Path(pointer)
		if path[0] != participants {
			continue
		}

		p, _ := patch[pointer].(Object)

		switch {
		case len(path) == 1:
			h.all(p)
		case h.gone[path[1]], len(path) == 2 && !h.shown(p), len(path) > 2 && slices.Contains(answersOnly, path[2]):
			delete(patch, pointer)
		}
	}
}

// find returns the participant with an address.
func find(e Object, who string) (string, Object) {
	for _, key := range jsobj.Keys(e[participants]) {
		if p := jsobj.Inner(e[participants], key); Same(jsobj.Text(p, address), who) && who != "" {
			return key, p
		}
	}

	return "", nil
}

func findOf(e Object, all []string) (string, Object) {
	for _, a := range all {
		if key, p := find(e, a); key != "" {
			return key, p
		}
	}

	return "", nil
}

// regular tells which occurrences the rule of an event gives.
type regular struct {
	rules *caltime.Zones
	e     Object
	s     *jscal.Series
}

func (g *regular) is(id string) bool {
	if g.s == nil {
		s, err := jscal.Open(Object{"start": g.e["start"], "timeZone": g.e["timeZone"], "recurrenceRule": g.e["recurrenceRule"]}, g.rules, time.UTC)
		if err != nil {
			return false
		}

		g.s = s
	}

	l, err := caltime.ParseLocal(id)
	if err != nil {
		return false
	}

	ok, err := g.s.IsRegular(l)

	return ok && err == nil
}

// tell finds the messages of the organizer to one participant.
func (s *Side) tell(before, after Object, to string, force bool) ([]Message, error) {
	had, err := s.parts(before, to)
	if err != nil {
		return nil, err
	}

	has, err := s.parts(after, to)
	if err != nil {
		return nil, err
	}

	var news, gone []Object

	for _, id := range jsobj.SortedKeys(had) {
		if has[id] == nil {
			gone = append(gone, s.cancel(had[id], to, s.ends(after, id)))
		}
	}

	quiet := !force

	for _, id := range jsobj.SortedKeys(has) {
		lost := s.lost(had[id], has[id])

		for _, r := range lost {
			one, err := at(had[id], r)
			if err != nil {
				return nil, err
			}

			gone = append(gone, s.cancel(one, to, s.ends(after, r)))
		}

		d := differs(had[id], has[id], lost)
		if d != nothing || force {
			news = append(news, has[id])
		}

		quiet = quiet && d != everything
	}

	number := Number(before, after)
	for _, o := range gone {
		o[sequence] = number
	}

	return s.pack(to, gone, news, quiet), nil
}

// Number is the number of the version of an event in which somebody loses it. It
// is higher than the last one (RFC 5546, section 2.1.4), as long as iCalendar
// can express that.
func Number(before, after Object) float64 {
	return min(max(numberOf(before)+1, numberOf(after)), math.MaxInt32)
}

// ends reports whether an event or an occurrence of it takes place no more, for
// anybody.
func (s *Side) ends(after Object, id string) bool {
	if after == nil || after["status"] == cancelled {
		return true
	}

	if id == "" {
		return false
	}

	if after[overrides] == nil && after["recurrenceRule"] == nil {
		return jsobj.Text(after, recurrenceID) != id
	}

	return !(&regular{rules: s.Rules, e: after}).has(id) || jsobj.Inner(after[overrides], id)["status"] == cancelled
}

// pack makes messages of the events that a participant loses and gets.
func (s *Side) pack(to string, gone, news []Object, quiet bool) (all []Message) {
	if len(gone) > 0 {
		all = append(all, Message{Method: Cancel, To: to, Events: gone})
	}

	if len(news) > 0 {
		s.sign(news)

		all = append(all, Message{Method: Request, To: to, Events: news, Quiet: quiet})
	}

	return all
}

// sign notes when the events were sent and by whom.
func (s *Side) sign(events []Object) {
	for _, o := range events {
		o[updated] = s.stamp()
		if s.SentBy != "" {
			o["sentBy"] = s.SentBy
		}
	}
}

func numberOf(e Object) float64 {
	n, _ := e[sequence].(float64)

	return n
}

// lost returns the occurrences that a participant had and has no more, although
// the series goes on.
func (s *Side) lost(had, has Object) (ids []string) {
	if had == nil {
		return nil
	}

	before, after := &regular{rules: s.Rules, e: had}, &regular{rules: s.Rules, e: has}

	for _, id := range jsobj.Keys(has[overrides]) {
		if jsobj.Inner(has[overrides], id)[excluded] != true {
			continue
		}

		if patch := jsobj.Inner(had[overrides], id); patch[excluded] != true && (patch != nil || before.is(id)) {
			ids = append(ids, id)
		}
	}

	for _, id := range jsobj.Keys(had[overrides]) {
		if jsobj.Inner(had[overrides], id)[excluded] != true && jsobj.Inner(has[overrides], id) == nil && !after.is(id) && !before.is(id) {
			ids = append(ids, id)
		}
	}

	return ids
}

// cancel is an event as a cancellation names it. The status says whether it ends
// for all, or only for the one who gets this (RFC 5546, section 3.2.5).
func (s *Side) cancel(o Object, to string, ends bool) Object {
	c := Object{updated: s.stamp()}
	if ends {
		c["status"] = cancelled
	}

	for _, name := range []string{"@type", "version", "uid", "title", "start", "timeZone", "endTimeZone", "duration", "showWithoutTime", organizer,
		recurrenceID, "recurrenceIdTimeZone", "locations", "mainLocationId"} {
		if v, ok := o[name]; ok {
			c[name] = v
		}
	}

	if s.SentBy != "" {
		c["sentBy"] = s.SentBy
	}

	// A series is cancelled as a whole, so its rule only matters to a person who
	// reads the message.
	if o["recurrenceRule"] != nil {
		c["recurrenceRule"] = o["recurrenceRule"]
	}

	all := Object{}

	for _, key := range jsobj.Keys(o[participants]) {
		if p := jsobj.Inner(o[participants], key); Same(jsobj.Text(p, address), to) || Same(jsobj.Text(p, address), jsobj.Text(o, organizer)) {
			all[key] = p
		}
	}

	c[participants] = all

	return c
}

// How much two versions of an event differ.
type difference int

const (
	nothing difference = iota
	people             // only who takes part
	everything
)

var bookkeeping = []string{updated, "created", sequence, "prodId", "sentBy", "iCalendar"}

func differs(had, has Object, lost []string) difference {
	if had == nil {
		return everything
	}

	strip := func(o Object) (rest, who Object) {
		rest, who = jsobj.Clone(jscal.Simplify(o)), Object{}
		take := func(at string, from Object) {
			for name, v := range from {
				switch path := jsobj.Path(name); {
				case slices.Contains(bookkeeping, path[0]):
					delete(from, name)
				case path[0] == participants:
					who[at+name] = v
					delete(from, name)
				}
			}
		}

		take("", rest)

		set, _ := rest[overrides].(Object)
		for id := range set {
			patch := jsobj.Inner(set, id)
			some := len(patch) > 0

			if take(id+" ", patch); slices.Contains(lost, id) || some && len(patch) == 0 {
				delete(set, id)
			}
		}

		if len(set) == 0 {
			delete(rest, overrides)
		}

		return rest, who
	}

	rest1, who1 := strip(had)
	rest2, who2 := strip(has)

	switch {
	case !jsobj.Equal(rest1, rest2):
		return everything
	case !jsobj.Equal(who1, who2):
		return people
	default:
		return nothing
	}
}
