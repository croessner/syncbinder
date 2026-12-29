// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jscal

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/jsschema"
	"github.com/croessner/syncbinder/internal/recur"
)

// ErrCalculate is a series whose occurrences cannot be calculated: it uses a
// calendar other than the Gregorian one, or takes too much work.
var ErrCalculate = errors.New("the occurrences cannot be calculated")

func excluded(patch Object) bool { return patch["excluded"] == true }

// occurrence is the event as it is at the recurrence id.
func occurrence(e Object, id string, patch Object) (Object, error) {
	one := make(Object, len(e)+2)

	for k, v := range e {
		if k != "recurrenceRule" && k != "recurrenceOverrides" {
			one[k] = v
		}
	}

	l, err := caltime.ParseLocal(id)
	if err != nil {
		return nil, jsschema.Wrong("recurrenceId", "not a local date and time")
	}

	Shift(one, l)

	one["recurrenceId"] = id
	if zone, ok := e["timeZone"]; ok {
		one["recurrenceIdTimeZone"] = zone
	}

	if len(patch) == 0 {
		return one, nil
	}

	return jsobj.Apply(one, patch)
}

// anchor is the time that an object recurs by: the start, or for a task without
// one the time it is due, "" if it has neither (section 3.3.3).
func anchor(o Object) string {
	if s, _ := o["start"].(string); s != "" || !IsTask(o) {
		return s
	}

	s, _ := o["due"].(string)

	return s
}

// Shift moves an object in time. A task is due as much later as it starts
// later.
func Shift(o Object, to caltime.Local) {
	if !IsTask(o) {
		o["start"] = to.String()

		return
	}

	from, err := caltime.ParseLocal(anchor(o))
	if err != nil {
		return
	}

	for _, name := range []string{"start", "due"} {
		s, _ := o[name].(string)
		if l, err := caltime.ParseLocal(s); err == nil {
			o[name] = (l + to - from).String()
		}
	}
}

// OccurrenceOf returns the event as it is at the recurrence id with this patch,
// whether or not the rule gives that id.
func OccurrenceOf(e Object, id string, patch Object) (Object, error) { return occurrence(e, id, patch) }

// Occurrence is one time that an event takes place, or that a task is to be
// done.
type Occurrence struct {
	ID         string    // the recurrence id, "" for an event that does not recur
	Start, End time.Time // zero for a task without a time
	Event      Object    // with the patch for this occurrence applied
}

// Series calculates the occurrences of an event.
type Series struct {
	event    Object
	zones    *caltime.Zones
	floating *time.Location
	rule     *recur.Rule
	start    caltime.Local
	timeless bool // it is a task without a time
	patches  map[caltime.Local]Object
	counted  map[caltime.Local]bool // all occurrences of a rule with a count
}

const (
	// checked is the period that Check calculates, in days.
	checked = 3 * 366
	// maxCounted bounds the occurrences of a rule with a count, which are kept.
	maxCounted = 100_000
)

// Check reports whether the series can be calculated without too much work: all
// of it if it has a count, otherwise its first years. It leaves room for later
// years, which may take a little more.
func (s *Series) Check() error {
	if s.rule == nil {
		return nil
	}

	i, err := recur.New(*s.rule, s.start)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCalculate, err)
	}

	for n := 0; ; n++ {
		id, ok := i.Next()

		switch {
		case i.Err() != nil || i.Effort() > recur.MaxEffort/2 || s.rule.Count != 0 && n > maxCounted:
			return fmt.Errorf("%w: too much work", ErrCalculate)
		case !ok || s.rule.Count == 0 && id > s.start.AddDays(checked):
			return nil
		}
	}
}

// Open prepares the calculation. Times without a zone count in floating. The
// event must be valid.
func Open(e Object, z *caltime.Zones, floating *time.Location) (*Series, error) {
	s := &Series{event: e, zones: z, floating: floating}

	if start := anchor(e); start == "" && IsTask(e) {
		s.timeless = true

		return s, nil
	} else if l, err := caltime.ParseLocal(start); err == nil {
		s.start = l
	} else {
		return nil, jsschema.Wrong("start", "not a local date and time")
	}

	var err error

	if r, ok := e["recurrenceRule"].(Object); ok {
		if s.rule, err = ParseRule(r); err != nil {
			return nil, err
		}
	}

	if all, ok := e["recurrenceOverrides"].(Object); ok {
		s.patches = make(map[caltime.Local]Object, len(all))

		for id, v := range all {
			l, err := caltime.ParseLocal(id)
			if err != nil {
				return nil, jsschema.Wrong("recurrenceOverrides/"+id, "not a local date and time")
			}

			s.patches[l], _ = v.(Object)
		}
	}

	return s, nil
}

// Recurs reports whether the event may have more than one occurrence.
func (s *Series) Recurs() bool { return s.rule != nil || s.patches != nil }

// location is the zone that the times of e count in.
func (s *Series) location(e Object) *time.Location {
	if name, ok := e["timeZone"].(string); ok {
		if loc, ok := s.zones.Get(name); ok {
			return loc
		}
	}

	return s.floating
}

func (s *Series) at(e Object, id string) (Occurrence, error) {
	start := anchor(e)
	if start == "" && IsTask(e) {
		return Occurrence{ID: id, Event: e}, nil
	}

	l, err := caltime.ParseLocal(start)
	if err != nil {
		return Occurrence{}, jsschema.Wrong("start", "not a local date and time")
	}

	loc := s.location(e)
	o := Occurrence{ID: id, Start: l.In(loc), End: l.After(Length(e), loc), Event: e}

	// A task is due at a time of the clock, however long it is until then.
	if due, err := caltime.ParseLocal(jsobj.Text(e, "due")); err == nil && IsTask(e) {
		o.End = due.In(loc)
	}

	return o, nil
}

// Length is how long an event takes, or how much time there is for a task.
func Length(e Object) caltime.Duration {
	if IsTask(e) {
		from, _ := e["start"].(string)
		to, _ := e["due"].(string)
		start, err1 := caltime.ParseLocal(from)
		due, err2 := caltime.ParseLocal(to)

		if err1 != nil || err2 != nil || due < start {
			return caltime.Duration{}
		}

		days := int((due - start) / caltime.Local(24*60*60))

		return caltime.Duration{Days: days, Seconds: int64(due - start.AddDays(days))}
	}

	text, _ := e["duration"].(string)
	d, _ := caltime.ParseDuration(text, false)

	return d
}

// margin covers the distance between a local time and UTC, and changes of it.
const margin = 2 * 24 * time.Hour

// Each calls f with the occurrences: first with all that have a patch, in any
// order, and then with the regular ones that touch the period and some around
// it, in order, until f returns false. A zero time leaves the period open.
func (s *Series) Each(from, to time.Time, f func(Occurrence) bool) error {
	more := true

	visit := func(id caltime.Local, patch Object) error {
		event, name := s.event, ""

		if s.Recurs() {
			var err error

			name = id.String()
			if event, err = occurrence(s.event, name, patch); err != nil {
				return err
			}
		}

		o, err := s.at(event, name)
		if err == nil {
			more = f(o)
		}

		return err
	}

	for id, patch := range s.patches {
		if !excluded(patch) {
			if err := visit(id, patch); err != nil || !more {
				return err
			}
		}
	}

	err := s.regular(from, to, func(id caltime.Local) error {
		if err := visit(id, nil); err != nil || more {
			return err
		}

		return errEnough
	})
	if errors.Is(err, errEnough) {
		return nil
	}

	return err
}

var errEnough = errors.New("enough")

// Patched reports whether an occurrence has a patch.
func (s *Series) Patched(id string) bool {
	l, err := caltime.ParseLocal(id)
	_, ok := s.patches[l]

	return err == nil && ok
}

// Times are the start and the end of the event itself.
func (s *Series) Times() (start, end time.Time, err error) {
	o, err := s.at(s.event, "")

	return o.Start, o.End, err
}

// Between returns the occurrences for which keep is true, in order of their
// start. It looks at all that touch the period, and at some around it. A zero
// time leaves the period open. More than limit occurrences are ErrCalculate.
func (s *Series) Between(from, to time.Time, limit int, keep func(Occurrence) bool) ([]Occurrence, error) {
	var found []Occurrence

	if err := s.Each(from, to, func(o Occurrence) bool {
		if keep(o) {
			found = append(found, o)
		}

		return len(found) <= limit
	}); err != nil {
		return nil, err
	}

	if len(found) > limit {
		return nil, fmt.Errorf("%w: too many", ErrCalculate)
	}

	slices.SortStableFunc(found, func(a, b Occurrence) int {
		if c := a.Start.Compare(b.Start); c != 0 {
			return c
		}

		return strings.Compare(a.ID, b.ID)
	})

	return found, nil
}

// regular calls each with the occurrences that have no patch.
func (s *Series) regular(from, to time.Time, each func(caltime.Local) error) error {
	if s.timeless {
		return each(0)
	}

	if s.rule == nil {
		if _, patched := s.patches[s.start]; patched {
			return nil
		}

		return each(s.start)
	}

	i, err := recur.New(*s.rule, s.start)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCalculate, err)
	}

	if !from.IsZero() {
		d := Length(s.event)
		i.Seek(caltime.Of(from.Add(-margin-time.Duration(d.Seconds)*time.Second), time.UTC).AddDays(-d.Days))
	}

	last := caltime.Max
	if !to.IsZero() {
		last = min(last, caltime.Of(to.Add(margin), time.UTC))
	}

	for {
		id, ok := i.Next()
		if !ok || id > last {
			break
		}

		if _, patched := s.patches[id]; patched {
			continue
		}

		if err := each(id); err != nil {
			return err
		}
	}

	if err := i.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrCalculate, err)
	}

	return nil
}

// Occurrence returns the event as it is at the recurrence id, false if there is
// no such occurrence.
func (s *Series) Occurrence(id string) (Object, bool, error) {
	l, err := caltime.ParseLocal(id)
	if err != nil || !s.Recurs() {
		return nil, false, nil
	}

	patch, patched := s.patches[l]
	if patched && excluded(patch) {
		return nil, false, nil
	}

	if !patched {
		is, err := s.IsRegular(l)
		if err != nil || !is {
			return nil, false, err
		}
	}

	one, err := occurrence(s.event, l.String(), patch)

	return one, err == nil, err
}

// IsRegular reports whether the rule, or the start, gives the time l. It does
// not look at overrides.
func (s *Series) IsRegular(l caltime.Local) (bool, error) {
	if s.timeless {
		return false, nil
	}

	if s.rule == nil || l <= s.start {
		return l == s.start, nil
	}

	if s.rule.Count != 0 {
		return s.isCounted(l)
	}

	i, err := recur.New(*s.rule, s.start)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrCalculate, err)
	}

	i.Seek(l)

	for {
		id, ok := i.Next()
		if !ok || id >= l {
			if err := i.Err(); err != nil {
				return false, fmt.Errorf("%w: %w", ErrCalculate, err)
			}

			return ok && id == l, nil
		}
	}
}

// isCounted calculates all occurrences of a rule with a count once, because each
// question would begin at the start.
func (s *Series) isCounted(l caltime.Local) (bool, error) {
	if s.counted == nil {
		i, err := recur.New(*s.rule, s.start)
		if err != nil {
			return false, fmt.Errorf("%w: %w", ErrCalculate, err)
		}

		all := map[caltime.Local]bool{}
		for id, ok := i.Next(); ok; id, ok = i.Next() {
			all[id] = true
		}

		if err := i.Err(); err != nil {
			return false, fmt.Errorf("%w: %w", ErrCalculate, err)
		}

		s.counted = all
	}

	return s.counted[l], nil
}

// Span is the time that all occurrences lie in, wide enough for any zone and
// any version of its rules. A zero end means that there is none. A task without
// a time has neither.
func (s *Series) Span() (from, to time.Time, err error) {
	if s.timeless {
		return from, to, nil
	}

	from, to = s.reach(s.event)

	for id, patch := range s.patches {
		if excluded(patch) {
			continue
		}

		one, err := occurrence(s.event, id.String(), patch)
		if err != nil {
			return from, to, err
		}

		a, b := s.reach(one)
		if a.Before(from) {
			from = a
		}

		if b.After(to) {
			to = b
		}
	}

	if s.rule == nil {
		return from, to, nil
	}

	last := s.rule.Until
	if s.rule.Count > 0 {
		last = s.lastCounted()
	}

	if last == nil || *last >= caltime.Max {
		return from, time.Time{}, nil
	}

	end := maps.Clone(s.event)
	Shift(end, *last)

	if _, b := s.reach(end); b.After(to) {
		to = b
	}

	return from, to, nil
}

// lastCounted is the last occurrence of a rule with a count, nil if that takes
// too much work.
func (s *Series) lastCounted() *caltime.Local {
	i, err := recur.New(*s.rule, s.start)
	if err != nil {
		return nil
	}

	last := s.start

	for {
		id, ok := i.Next()
		if !ok {
			if i.Err() != nil {
				return nil
			}

			return &last
		}

		last = id
	}
}

func (s *Series) reach(e Object) (from, to time.Time) {
	l, err := caltime.ParseLocal(anchor(e))
	if err != nil { // an occurrence that lost its time
		l = s.start
	}

	return l.In(time.UTC).Add(-margin), l.Add(Length(e), nil).In(time.UTC).Add(margin)
}

var days = []string{"mo", "tu", "we", "th", "fr", "sa", "su"}

// ParseRule reads a RecurrenceRule.
func ParseRule(o Object) (*recur.Rule, error) {
	if s, ok := o["rscale"].(string); ok && s != "gregorian" {
		return nil, fmt.Errorf("%w: the calendar %q", ErrCalculate, s)
	}

	word := func(name string, words ...string) int {
		s, ok := o[name].(string)
		if !ok {
			return 0
		}

		return slices.Index(words, s)
	}
	count := func(name string) int { n, _ := o[name].(float64); return int(n) }
	counts := func(name string) []int {
		l, _ := o[name].([]any)

		var all []int

		for _, v := range l {
			n, _ := v.(float64)
			all = append(all, int(n))
		}

		return all
	}

	r := &recur.Rule{
		Frequency:      recur.Frequency(word("frequency", "yearly", "monthly", "weekly", "daily", "hourly", "minutely", "secondly")),
		Interval:       count("interval"),
		Skip:           recur.Skip(word("skip", "omit", "backward", "forward")),
		FirstDayOfWeek: word("firstDayOfWeek", days...),
		ByMonthDay:     counts("byMonthDay"),
		ByYearDay:      counts("byYearDay"),
		ByWeekNo:       counts("byWeekNo"),
		ByHour:         counts("byHour"),
		ByMinute:       counts("byMinute"),
		BySecond:       counts("bySecond"),
		BySetPosition:  counts("bySetPosition"),
		Count:          count("count"),
	}

	byDay, _ := o["byDay"].([]any)
	for _, v := range byDay {
		d, _ := v.(Object)
		name, _ := d["day"].(string)
		n, _ := d["nthOfPeriod"].(float64)
		r.ByDay = append(r.ByDay, recur.NDay{Day: slices.Index(days, name), N: int(n)})
	}

	byMonth, _ := o["byMonth"].([]any)
	for _, v := range byMonth {
		name, _ := v.(string)

		n, err := strconv.Atoi(name)
		if err != nil {
			return nil, jsschema.Wrong("recurrenceRule/byMonth", "not a month of this calendar")
		}

		r.ByMonth = append(r.ByMonth, n)
	}

	if s, ok := o["until"].(string); ok {
		l, err := caltime.ParseLocal(s)
		if err != nil {
			return nil, jsschema.Wrong("recurrenceRule/until", "not a local date and time")
		}

		r.Until = &l
	}

	if err := r.Validate(); err != nil {
		return nil, jsschema.Wrong("recurrenceRule", err.Error())
	}

	return r, nil
}
