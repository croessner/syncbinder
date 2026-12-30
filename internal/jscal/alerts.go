// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jscal

import (
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/jsobj"
)

// Alert is one time at which an alert of an event rings.
type Alert struct {
	ID         string
	At         time.Time
	Email      bool
	Occurrence Occurrence
}

const (
	triggerName = "trigger"
	// near is how far the occurrence may be that an alert at a fixed time is
	// about.
	near = 35 * 24 * time.Hour
)

// WithDefaults returns the alerts of an event or an occurrence, where defaults
// are those of its calendars. If the event uses the default ones, its own alerts
// only say when a default one was dismissed, or that it rings again later
// (draft-ietf-jmap-calendars, section 6.1).
func WithDefaults(e, defaults Object) Object {
	own, _ := e["alerts"].(Object)
	if e["useDefaultAlerts"] != true {
		return own
	}

	all := make(Object, len(defaults))

	for id, a := range defaults {
		all[id] = a

		if at := jsobj.Get(own, id, "acknowledged"); at != nil {
			o := jsobj.Clone(a.(Object))
			o["acknowledged"] = at
			all[id] = o
		}
	}

	for id, a := range own {
		if of := snoozed(a); defaults[of] != nil {
			all[id] = a
		}
	}

	return all
}

// snoozed is the ID of the alert that this one repeats, "" if it is none of that
// kind.
func snoozed(alert any) string {
	for _, id := range jsobj.Keys(jsobj.Inner(alert, "relatedTo")) {
		if jsobj.Get(jsobj.Inner(alert, "relatedTo"), id, "relation", "snooze") == true {
			return id
		}
	}

	return ""
}

// ring is when an alert rings that depends on the time of an occurrence. A
// zero time means that it does not.
func (s *Series) ring(o Occurrence, alert any) time.Time {
	t := jsobj.Inner(alert, triggerName)
	if kind := t["@type"]; kind != nil && kind != "OffsetTrigger" {
		return time.Time{}
	}

	d, err := caltime.ParseDuration(jsobj.Text(t, "offset"), true)
	if err != nil {
		return time.Time{}
	}

	from, needed := o.Start, "start"
	if t["relativeTo"] == "end" {
		from, needed = o.End, "due"
	}

	if IsTask(o.Event) && o.Event[needed] == nil {
		return time.Time{}
	}

	if d.Days == 0 {
		if d.Negative {
			d.Seconds = -d.Seconds
		}

		return from.Add(time.Duration(d.Seconds) * time.Second)
	}

	loc := s.location(o.Event)

	return caltime.Of(from, loc).After(d, loc)
}

// when is the time of an alert that does not depend on the event.
func when(alert any) (time.Time, bool) {
	if jsobj.Inner(alert, triggerName)["@type"] != "AbsoluteTrigger" {
		return time.Time{}, false
	}

	return moment(jsobj.Text(jsobj.Inner(alert, triggerName), "when"))
}

func moment(text string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, text)

	return t, err == nil
}

// alarm collects the alerts of a series.
type alarm struct {
	*Series

	from, to time.Time
	of       func(Object) Object
	base     Object // the alerts of the series
	each     func(Alert)
	// last has, for each alert at a time of its own, the occurrence that it is
	// about, as far as that is known, and how well it fits.
	last map[string]fitting
}

type fitting struct {
	Occurrence

	at  time.Time
	fit bool
}

// Alerts calls each with the alerts that ring from one time on and before
// another one, in any order. of returns the alerts of an occurrence. Those that
// the user has seen do not count. More than limit occurrences are ErrCalculate.
func (s *Series) Alerts(from, to time.Time, limit int, of func(Object) Object, each func(Alert)) error {
	a := &alarm{Series: s, from: from, to: to, of: of, base: of(s.event), each: each, last: map[string]fitting{}}

	before, after := a.distance()
	if before < 0 {
		return nil // there are none
	}

	visited := 0
	many := false

	err := s.Each(from.Add(-after), to.Add(before), func(o Occurrence) bool {
		a.visit(o)

		visited++
		many = visited > limit

		return !many
	})
	if err != nil {
		return err
	}

	if many {
		return ErrCalculate
	}

	return a.absolute()
}

// distance is how long before an occurrence its alerts can ring, and how long after
// it. Without any alert before is negative.
func (a *alarm) distance() (before, after time.Duration) {
	before = -1

	add := func(alerts Object) {
		for _, v := range alerts {
			before = max(before, 0)

			if at, fixed := when(v); fixed && a.has(at) {
				before, after = max(before, near), max(after, near)
			}

			d, err := caltime.ParseDuration(jsobj.Text(jsobj.Inner(v, triggerName), "offset"), true)
			if err != nil {
				continue
			}

			if length := time.Duration(d.Days)*24*time.Hour + time.Duration(d.Seconds)*time.Second; d.Negative {
				before = max(before, length)
			} else {
				after = max(after, length)
			}
		}
	}

	add(a.base)

	for id, patch := range a.patches {
		if one, err := occurrence(a.event, id.String(), patch); err == nil && !excluded(patch) {
			add(a.of(one))
		}
	}

	return before, after
}

func (a *alarm) has(at time.Time) bool { return !at.Before(a.from) && at.Before(a.to) }

func (a *alarm) tell(id string, alert any, at time.Time, o Occurrence) {
	if !a.has(at) {
		return
	}

	if seen, ok := moment(jsobj.Text(alert.(Object), "acknowledged")); ok && !seen.Before(at) {
		return
	}

	a.each(Alert{ID: id, At: at, Email: jsobj.Text(alert.(Object), "action") == "email", Occurrence: o})
}

func (a *alarm) visit(o Occurrence) {
	all := a.of(o.Event)

	for id, v := range all {
		at, fixed := when(v)

		switch {
		case !fixed:
			if at := a.ring(o, v); !at.IsZero() {
				a.tell(id, v, at, o)
			}
		case !a.Recurs() || jsobj.Get(a.base, id, triggerName, "when") != jsobj.Inner(v, triggerName)["when"]:
			a.tell(id, v, at, o)
		default:
			a.fit(id, at, o, all[snoozed(v)])
		}
	}
}

// fit finds the occurrence that an alert of a series at a fixed time is about:
// the last one that the alert before it rang for, or else the next one that has
// not ended.
func (a *alarm) fit(id string, at time.Time, o Occurrence, before any) {
	n := fitting{Occurrence: o}

	if n.at = a.rang(o, before); !n.at.IsZero() && !n.at.After(at) {
		n.fit = true
	} else if n.at = o.End; !n.at.After(at) {
		return
	}

	have, ok := a.last[id]
	if !ok || n.fit && !have.fit || n.fit == have.fit && (n.fit && n.at.After(have.at) || !n.fit && n.at.Before(have.at)) {
		a.last[id] = n
	}
}

func (a *alarm) rang(o Occurrence, alert any) time.Time {
	if alert == nil {
		return time.Time{}
	}

	return a.ring(o, alert)
}

// absolute tells of the alerts of a series at fixed times.
func (a *alarm) absolute() error {
	if !a.Recurs() {
		return nil
	}

	for id, v := range a.base {
		at, fixed := when(v)
		if !fixed || !a.has(at) {
			continue
		}

		o := a.last[id].Occurrence

		if o.Event == nil { // none is near
			var err error
			if o, err = a.at(a.event, a.start.String()); err != nil {
				return err
			}
		}

		a.tell(id, v, at, o)
	}

	return nil
}
