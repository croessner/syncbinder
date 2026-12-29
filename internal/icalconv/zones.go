// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package icalconv

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/jcal"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/recur"
)

// A foreign zone holds the rules of a VTIMEZONE that came with an object.
type foreign struct {
	first   int // the offset before the first change
	changes []caltime.Change
	summer  bool // has a DAYLIGHT part
}

func parseOffset(s string) (int, bool) {
	if len(s) != 5 && len(s) != 7 || s[0] != '+' && s[0] != '-' {
		return 0, false
	}

	n := 0

	for i, unit := 1, 3600; i < len(s); i, unit = i+2, unit/60 {
		v, err := strconv.ParseUint(s[i:i+2], 10, 8)
		if err != nil || v > 59 {
			return 0, false
		}

		n += int(v) * unit
	}

	if s[0] == '-' {
		n = -n
	}

	return n, true
}

// maxChanges bounds the changes of the clock in one VTIMEZONE. A zone changes
// twice a year, rarely four times.
const maxChanges = 3000

// An onset is a change with the offset before it.
type onset struct {
	caltime.Change
	before int
}

func parseZone(c *contentline.Component) (*foreign, error) {
	var all []onset

	f := &foreign{}

	for _, part := range c.Components {
		if part.Name != "STANDARD" && part.Name != "DAYLIGHT" {
			continue
		}

		f.summer = f.summer || part.Name == "DAYLIGHT"

		some, err := parseObservance(part)
		if err != nil {
			return nil, err
		}

		if all = append(all, some...); len(all) > maxChanges {
			return nil, invalid("VTIMEZONE", "too many changes")
		}
	}

	if len(all) == 0 {
		return nil, invalid("VTIMEZONE", "no rules")
	}

	slices.SortStableFunc(all, func(a, b onset) int { return a.At.Compare(b.At) })

	f.first = all[0].before
	for _, o := range all {
		f.changes = append(f.changes, o.Change)
	}

	return f, nil
}

func parseObservance(part *contentline.Component) ([]onset, error) {
	before, ok1 := parseOffset(part.Value("TZOFFSETFROM"))
	after, ok2 := parseOffset(part.Value("TZOFFSETTO"))
	start, err := parseTime(part.Value("DTSTART"))

	if !ok1 || !ok2 || err != nil || start.Date || start.UTC {
		return nil, invalid("VTIMEZONE", "incomplete")
	}

	times := []caltime.Local{start.Local}

	if value := part.Value("RRULE"); value != "" {
		if times, err = onsets(value, start.Local, before); err != nil {
			return nil, err
		}
	}

	for i := range part.Properties {
		if part.Properties[i].Name != "RDATE" {
			continue
		}

		for v := range strings.SplitSeq(part.Properties[i].Value, ",") {
			t, err := parseTime(v)
			if err != nil {
				return nil, invalid("VTIMEZONE", "invalid RDATE")
			}

			times = append(times, t.Local)
		}
	}

	all := make([]onset, len(times))
	for i, l := range times {
		at := l.In(time.UTC).Add(-time.Duration(before) * time.Second)
		all[i] = onset{caltime.Change{At: at, Offset: after}, before}
	}

	return all, nil
}

func onsets(value string, start caltime.Local, before int) ([]caltime.Local, error) {
	o, until, err := parseRule(value)
	if err != nil {
		return nil, err
	}

	r, err := jscal.ParseRule(o)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if until != nil {
		l := until.Local
		if until.UTC {
			l = l.Add(caltime.Duration{Seconds: int64(before)}, nil)
		}

		r.Until = &l
	}

	i, err := recur.New(*r, start)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	times := []caltime.Local{start}

	// Rules often begin in 1601. Nothing before this year matters.
	i.Seek(caltime.Date(1969, 1, 1, 0, 0, 0))

	for {
		l, ok := i.Next()
		if !ok || l > caltime.Max {
			break
		}

		if times = append(times, l); len(times) > maxChanges {
			return nil, invalid("VTIMEZONE", "too many changes")
		}
	}

	return times, nil
}

// rules are those of the foreign zone from one time to another, as
// caltime.Zones.Match takes them.
func (f *foreign) rules(from, to time.Time) (offset int, changes []caltime.Change) {
	offset = f.offset(from)
	last := offset

	for _, c := range f.changes {
		if c.At.After(from) && !c.At.After(to) && c.Offset != last {
			changes = append(changes, c)
			last = c.Offset
		}
	}

	return offset, changes
}

func (f *foreign) offset(at time.Time) int {
	offset := f.first

	for _, c := range f.changes {
		if c.At.After(at) {
			break
		}

		offset = c.Offset
	}

	return offset
}

// in is the point in time of l, by the same rules as caltime.Local.In.
func (f *foreign) in(l caltime.Local) time.Time {
	utc := l.In(time.UTC)

	// The offset before a change that is near counts, unless l lies after it.
	before := f.offset(utc.Add(-24 * time.Hour))
	if t := utc.Add(-time.Duration(before) * time.Second); f.offset(t) == before {
		return t
	}

	after := f.offset(utc.Add(24 * time.Hour))
	if t := utc.Add(-time.Duration(after) * time.Second); f.offset(t) == after {
		return t
	}

	return utc.Add(-time.Duration(before) * time.Second)
}

// A place says how a TZID of an object is to be read: as an IANA zone, or, for
// a single event, by its own rules, which gives a time in UTC.
type place struct {
	name string
	loc  *time.Location
	own  *foreign
}

// resolve finds the zone for a TZID (ARCHITECTURE.md, section 3.4). The object
// lies between from and to.
func (c *Converter) resolve(tzid string, own *foreign, from, to time.Time, recurs bool) (place, error) {
	name, known := c.Zones.Named(tzid)
	exact := known && strings.EqualFold(name, tzid)

	if exact && (own == nil || !own.summer || name != "EST" && name != "MST" && name != "HST") {
		return c.place(name), nil
	}

	if own == nil {
		if known {
			return c.place(name), nil
		}

		return place{}, &ZoneError{tzid}
	}

	if known && !exact && c.confirmed(name, own, from, to) {
		return c.place(name), nil
	}

	offset, changes := own.rules(from, to)
	if name, ok := c.Zones.Match(offset, changes, from, to, c.Prefer...); ok {
		return c.place(name), nil
	}

	if recurs {
		return place{}, &ZoneError{tzid}
	}

	return place{name: caltime.UTC, loc: time.UTC, own: own}, nil
}

// confirmed reports whether the rules agree with a zone that the name only
// suggests, from at most a year ago or before the end.
func (c *Converter) confirmed(name string, own *foreign, from, to time.Time) bool {
	begin := to
	if now := c.Now(); now.Before(to) {
		begin = now
	}

	if begin = begin.AddDate(-1, 0, 0); begin.Before(from) {
		begin = from
	}

	offset, changes := own.rules(begin, to)

	return c.Zones.Same(name, offset, changes, begin, to)
}

func (c *Converter) place(name string) place {
	loc, _ := c.Zones.Get(name)

	return place{name: name, loc: loc}
}

// Zone finds the IANA zone of an iCalendar object that holds one VTIMEZONE, as
// CALDAV:calendar-timezone and CALDAV:timezone do.
func (c *Converter) Zone(text string) (string, error) {
	all, err := contentline.Parse(text, contentline.Limits{Bytes: 1 << 18, Properties: 10_000, Depth: 4})
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if len(all) != 1 || all[0].Name != "VCALENDAR" || len(all[0].Components) != 1 || all[0].Components[0].Name != "VTIMEZONE" {
		return "", invalid("VCALENDAR", "not exactly one VTIMEZONE")
	}

	zone := all[0].Components[0]

	own, err := parseZone(zone)
	if err != nil {
		return "", err
	}

	p, err := c.resolve(contentline.Unescape(zone.Value("TZID")), own, c.Now(), caltime.Max.In(time.UTC), true)

	return p.name, err
}

// ZoneText is an iCalendar object with the rules of a zone.
func (c *Converter) ZoneText(name string) (string, error) {
	loc, ok := c.Zones.Get(name)
	if !ok {
		return "", &ZoneError{name}
	}

	cal := c.calendar("")
	cal.Components = append(cal.Components, writeZone(name, loc, c.Now(), time.Time{}))

	return cal.String(), nil
}

// A shift is a change of the clock as a VTIMEZONE describes it.
type shift struct {
	at            caltime.Local // on the clock before the change
	utc           time.Time
	before, after int
	name          string
	summer        bool
}

func (s shift) kind() shift {
	return shift{before: s.before, after: s.after, name: s.name, summer: s.summer}
}

// writeZone describes the rules of a zone from one time to another. A zero end
// means to the end of all times.
func writeZone(name string, loc *time.Location, from, to time.Time) *contentline.Component {
	open := to.IsZero()
	if open {
		to = caltime.Max.In(time.UTC)
	}

	c := &contentline.Component{Name: "VTIMEZONE"}
	c.Add("TZID", contentline.Escape(name))

	at := from.In(loc)
	start := periodStart(at)
	label, offset := at.Zone()

	// The period that from lies in needs an onset as well.
	first := shift{at: caltime.Date(1970, 1, 1, 0, 0, 0), before: offset, after: offset, name: label, summer: at.IsDST()}
	if !start.IsZero() && start.Year() >= 1900 {
		first = shiftAt(start, loc)
	}

	all := []shift{first}

	for {
		_, end := at.ZoneBounds()
		if end.IsZero() || end.After(to) {
			break
		}

		at = end.In(loc)

		// ZoneBounds also ends a period at the turn of some years.
		if s := shiftAt(end, loc); s.before != s.after || s.name != all[len(all)-1].name {
			all = append(all, s)
		}
	}

	for len(all) > 0 {
		var part *contentline.Component

		part, all = observance(all, open)
		c.Components = append(c.Components, part)
	}

	return c
}

// periodStart is the time since when the clock is as it is at t, zero if it
// always was.
func periodStart(t time.Time) time.Time {
	name, offset := t.Zone()

	for {
		start, _ := t.ZoneBounds()
		if start.IsZero() {
			return start
		}

		t = start.Add(-time.Second)
		if n, o := t.Zone(); n != name || o != offset {
			return start
		}
	}
}

func shiftAt(t time.Time, loc *time.Location) shift {
	name, after := t.In(loc).Zone()
	_, before := t.Add(-time.Second).In(loc).Zone()

	return shift{
		at:  caltime.Of(t.Add(time.Duration(before)*time.Second), time.UTC),
		utc: t, before: before, after: after, name: name, summer: t.In(loc).IsDST(),
	}
}

// A pattern is a day of the year that a rule can name.
type pattern struct{ month, weekday, nth, day int }

func patterns(l caltime.Local) []pattern {
	f := l.Fields()
	m, d, wd := int(f.Month()), f.Day(), (int(f.Weekday())+6)%7
	last := time.Date(f.Year(), f.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()

	return []pattern{{m, wd, -((last-d)/7 + 1), 0}, {m, wd, (d-1)/7 + 1, 0}, {m, 0, 0, d}}
}

// yearly finds the shifts, one a year from the first one on, that one rule can
// name, and that rule.
func yearly(all []shift) (run []int, rule pattern) {
	first := all[0]
	fits := patterns(first.at)
	run = []int{0}

	for i, s := range all[1:] {
		year := first.at.Fields().Year() + len(run)
		if s.kind() != first.kind() || s.at.Clock() != first.at.Clock() || s.at.Fields().Year() != year {
			continue
		}

		own := patterns(s.at)

		both := slices.DeleteFunc(slices.Clone(fits), func(p pattern) bool { return !slices.Contains(own, p) })
		if len(both) == 0 {
			break
		}

		fits, run = both, append(run, i+1)
	}

	return run, fits[0]
}

// observance takes the shifts out of all that one STANDARD or DAYLIGHT part
// can describe: a yearly rule from the first one on, or single dates.
func observance(all []shift, open bool) (*contentline.Component, []shift) {
	first := all[0]

	part := &contentline.Component{Name: "STANDARD"}
	if first.summer {
		part.Name = "DAYLIGHT"
	}

	part.Add("DTSTART", jcal.Basic(first.at))
	part.Add("TZOFFSETFROM", formatOffset(first.before))
	part.Add("TZOFFSETTO", formatOffset(first.after))
	part.Add("TZNAME", contentline.Escape(first.name))

	run, p := yearly(all)
	if len(run) > 2 {
		end := all[run[len(run)-1]]

		rule := "FREQ=YEARLY;BYMONTH=" + strconv.Itoa(p.month)
		if p.day != 0 {
			rule += ";BYMONTHDAY=" + strconv.Itoa(p.day)
		} else {
			rule += ";BYDAY=" + strconv.Itoa(p.nth) + weekdays[p.weekday]
		}

		// A rule that holds until the last year holds for ever.
		if !open || end.at.Fields().Year() < caltime.Max.Fields().Year() {
			rule += ";UNTIL=" + jcal.BasicUTC(end.utc)
		}

		part.Add("RRULE", rule)
	} else {
		run = run[:1]

		// Single dates of the same kind share one part.
		for i, s := range all[1:] {
			if s.kind() == first.kind() && !startsRule(all[i+1:]) {
				part.Add("RDATE", jcal.Basic(s.at))

				run = append(run, i+1)
			}
		}
	}

	var rest []shift

	for i, s := range all {
		if !slices.Contains(run, i) {
			rest = append(rest, s)
		}
	}

	return part, rest
}

// startsRule reports whether the first shift begins a series of at least three
// years, which is better described by a rule.
func startsRule(all []shift) bool {
	fits, year := patterns(all[0].at), all[0].at.Fields().Year()
	n := 1

	for _, s := range all[1:min(len(all), 12)] {
		if s.kind() == all[0].kind() && s.at.Clock() == all[0].at.Clock() && s.at.Fields().Year() == year+n &&
			slices.ContainsFunc(patterns(s.at), func(p pattern) bool { return slices.Contains(fits, p) }) {
			n++
		}
	}

	return n > 2
}

func formatOffset(n int) string {
	sign := '+'
	if n < 0 {
		sign, n = '-', -n
	}

	s := fmt.Sprintf("%c%02d%02d", sign, n/3600, n/60%60)
	if n%60 != 0 {
		s += fmt.Sprintf("%02d", n%60)
	}

	return s
}

// zoneSet collects the zones that an object uses, each with the time it needs.
type zoneSet map[string]struct{ from, to time.Time }

func (z zoneSet) add(name any, from, to time.Time) {
	s, ok := name.(string)
	if !ok || s == caltime.UTC {
		return
	}

	old, seen := z[s]
	if seen {
		if old.from.Before(from) {
			from = old.from
		}

		if old.to.IsZero() || !to.IsZero() && old.to.After(to) {
			to = old.to
		}
	}

	z[s] = struct{ from, to time.Time }{from, to}
}

func (c *Converter) writeZones(z zoneSet) []*contentline.Component {
	names := make([]string, 0, len(z))
	for name := range z {
		names = append(names, name)
	}

	slices.SortFunc(names, cmp.Compare)

	var all []*contentline.Component

	for _, name := range names {
		if loc, ok := c.Zones.Get(name); ok {
			all = append(all, writeZone(name, loc, z[name].from, z[name].to))
		}
	}

	return all
}
