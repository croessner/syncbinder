// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package recur calculates the occurrences of a recurrence rule in local time,
// as JSCalendar defines it (draft-ietf-calext-jscalendarbis, section 3.3.3).
// It knows no time zones: the caller converts each occurrence.
package recur

import (
	"errors"
	"slices"

	"github.com/croessner/syncbinder/internal/caltime"
)

// Frequency is the length of the period a rule repeats in.
type Frequency int

// The frequencies, from the longest period to the shortest.
const (
	Yearly Frequency = iota
	Monthly
	Weekly
	Daily
	Hourly
	Minutely
	Secondly
)

// Skip says what happens to a day that a month does not have.
type Skip int

// The values of Skip.
const (
	Omit Skip = iota
	Backward
	Forward
)

// NDay is a day of the week, Monday is 0. N, if not 0, selects the nth such day
// of the period, counted from its end if negative.
type NDay struct{ Day, N int }

// Rule is a recurrence rule in the Gregorian calendar. Zero values mean the
// defaults: an Interval of 1, weeks that start on Monday, no end.
type Rule struct {
	Frequency      Frequency
	Interval       int
	Skip           Skip
	FirstDayOfWeek int // Monday is 0
	ByDay          []NDay
	ByMonthDay     []int
	ByMonth        []int
	ByYearDay      []int
	ByWeekNo       []int
	ByHour         []int
	ByMinute       []int
	BySecond       []int
	BySetPosition  []int
	Count          int            // 0 is no limit
	Until          *caltime.Local // the last occurrence is not after it
}

// ErrRule is a rule with a value outside its range.
var ErrRule = errors.New("invalid recurrence rule")

// ErrEffort ends a calculation that takes too much work, such as a rule that
// matches nothing for a long time.
var ErrEffort = errors.New("the recurrence takes too much work to calculate")

// Validate checks every value against its range.
func (r Rule) Validate() error {
	var days, nth []int
	for _, d := range r.ByDay {
		days, nth = append(days, d.Day), append(nth, d.N)
	}

	for _, l := range []struct {
		values    []int
		low, high int
		negative  bool // counted from the end
	}{
		{[]int{int(r.Frequency)}, int(Yearly), int(Secondly), false},
		{[]int{int(r.Skip)}, int(Omit), int(Forward), false},
		{[]int{r.Interval}, 0, 1_000_000, false},
		{[]int{r.FirstDayOfWeek}, 0, 6, false},
		{days, 0, 6, false},
		{nth, 0, 366, true},
		{r.ByMonth, 1, 12, false},
		{r.ByMonthDay, 1, 31, true},
		{r.ByYearDay, 1, 366, true},
		{r.ByWeekNo, 1, 53, true},
		{r.ByHour, 0, 23, false},
		{r.ByMinute, 0, 59, false},
		{r.BySecond, 0, 60, false},
		{r.BySetPosition, 1, 366 * day, true},
	} {
		if len(l.values) > maxList {
			return ErrRule
		}

		for _, n := range l.values {
			if l.negative {
				n = max(n, -n)
			}

			if n < l.low || n > l.high {
				return ErrRule
			}
		}
	}

	if r.Count < 0 || r.Count != 0 && r.Until != nil {
		return ErrRule
	}

	return nil
}

// maxList bounds the values of one part of a rule. There are 732 days of a year,
// counted from both ends.
const maxList = 1000

const (
	minute = 60
	hour   = 60 * minute
	day    = 24 * hour
)

// complete adds the parts of the rule that the start implies.
func (r Rule) complete(start caltime.Local) Rule {
	if r.Interval == 0 {
		r.Interval = 1
	}

	f := start.Fields()

	if r.Frequency != Secondly && len(r.BySecond) == 0 {
		r.BySecond = []int{f.Second()}
	}

	if r.Frequency < Minutely && len(r.ByMinute) == 0 {
		r.ByMinute = []int{f.Minute()}
	}

	if r.Frequency < Hourly && len(r.ByHour) == 0 {
		r.ByHour = []int{f.Hour()}
	}

	switch {
	case r.Frequency == Weekly && len(r.ByDay) == 0:
		r.ByDay = []NDay{{Day: weekday(start)}}
	case r.Frequency == Monthly && len(r.ByDay) == 0 && len(r.ByMonthDay) == 0:
		r.ByMonthDay = []int{f.Day()}
	case r.Frequency == Yearly && len(r.ByYearDay) == 0:
		r = r.completeYearly(start)
	}

	// Sorted copies keep the results in order and the rule of the caller as it is.
	r.ByHour, r.ByMinute, r.BySecond = sorted(r.ByHour), sorted(r.ByMinute), sorted(r.BySecond)

	return r
}

func (r Rule) completeYearly(start caltime.Local) Rule {
	f := start.Fields()
	day, monthDay, week := len(r.ByDay) != 0, len(r.ByMonthDay) != 0, len(r.ByWeekNo) != 0

	if len(r.ByMonth) == 0 && !week && (monthDay || !day) {
		r.ByMonth = []int{int(f.Month())}
	}

	if !monthDay && !day {
		if week {
			r.ByDay = []NDay{{Day: weekday(start)}}
		} else {
			r.ByMonthDay = []int{f.Day()}
		}
	}

	return r
}

func sorted(v []int) []int { return slices.Compact(slices.Sorted(slices.Values(v))) }

// weekday counts from Monday.
func weekday(l caltime.Local) int { return (int(l.Fields().Weekday()) + 6) % 7 }

// MaxEffort bounds what one Iterator looks at in all: periods and times. 300
// years have about 110,000 days.
const MaxEffort = 2_000_000

// maxSet bounds the occurrences of one period, one for each second of a day.
const maxSet = day

// Iterator yields the occurrences of a rule in ascending order.
type Iterator struct {
	rule   Rule
	start  caltime.Local
	period int64           // the next period, counted from that of the start
	ready  []caltime.Local // occurrences of the last period not yet returned
	last   caltime.Local
	begun  bool
	count  int
	effort int
	err    error
}

// New returns the occurrences of r from start on. The start is always the
// first one, even if the rule does not match it.
func New(r Rule, start caltime.Local) (*Iterator, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}

	return &Iterator{rule: r.complete(start), start: start}, nil
}

// Seek skips occurrences before t if the rule allows it without counting
// them. Next may still return earlier ones.
func (i *Iterator) Seek(t caltime.Local) {
	if i.begun || i.rule.Count != 0 || t <= i.start {
		return
	}

	// One period less, for a day that Skip moved into the next month.
	if n := i.periodOf(t)/int64(i.rule.Interval) - 1; n > 0 {
		i.period = n
		i.begun = true
		i.last = i.start
	}
}

// Next returns the next occurrence, or false at the end or after an error.
func (i *Iterator) Next() (caltime.Local, bool) {
	if i.err != nil || i.rule.Count != 0 && i.count >= i.rule.Count {
		return 0, false
	}

	if !i.begun {
		i.begun, i.last = true, i.start
		i.count++

		return i.start, true
	}

	for {
		for len(i.ready) > 0 {
			l := i.ready[0]
			i.ready = i.ready[1:]

			// Before the start, the start itself, or moved here by Skip twice.
			if l <= i.last {
				continue
			}

			if l > caltime.Max || i.rule.Until != nil && l > *i.rule.Until {
				i.count = i.rule.Count
				i.err = errEnd

				return 0, false
			}

			i.last = l
			i.count++

			return l, true
		}

		if !i.fill() {
			return 0, false
		}
	}
}

// errEnd marks the regular end.
var errEnd = errors.New("end of the recurrence")

// Effort is what the iterator looked at until now.
func (i *Iterator) Effort() int { return i.effort }

// Err tells why the calculation stopped early, nil after a regular end.
func (i *Iterator) Err() error {
	if errors.Is(i.err, errEnd) {
		return nil
	}

	return i.err
}

// base is the first second of the period of the start.
func (i *Iterator) base() caltime.Local {
	f, midnight := i.start.Fields(), i.start.Midnight()

	switch i.rule.Frequency {
	case Yearly:
		return caltime.Date(f.Year(), 1, 1, 0, 0, 0)
	case Monthly:
		return caltime.Date(f.Year(), int(f.Month()), 1, 0, 0, 0)
	case Weekly:
		return midnight.AddDays(-((weekday(i.start) - i.rule.FirstDayOfWeek + 7) % 7))
	case Daily:
		return midnight
	case Hourly:
		return midnight + i.start.Clock()/hour*hour
	case Minutely:
		return midnight + i.start.Clock()/minute*minute
	default:
		return i.start
	}
}

// length is the length of a period that always has the same one.
func (i *Iterator) length() int64 {
	return [...]int64{Weekly: 7 * day, Daily: day, Hourly: hour, Minutely: minute, Secondly: 1}[i.rule.Frequency]
}

// periodOf counts the periods from that of the start to that of t.
func (i *Iterator) periodOf(t caltime.Local) int64 {
	a, b := i.start.Fields(), t.Fields()

	switch i.rule.Frequency {
	case Yearly:
		return int64(b.Year() - a.Year())
	case Monthly:
		return int64((b.Year()-a.Year())*12 + int(b.Month()) - int(a.Month()))
	default:
		return int64(t-i.base()) / i.length()
	}
}

// begin is the first second of period n.
func (i *Iterator) begin(n int64) caltime.Local {
	f := i.start.Fields()

	switch i.rule.Frequency {
	case Yearly:
		return caltime.Date(f.Year()+int(n), 1, 1, 0, 0, 0)
	case Monthly:
		return caltime.Date(f.Year(), int(f.Month())+int(n), 1, 0, 0, 0)
	default:
		return i.base() + caltime.Local(n*i.length())
	}
}

// fill calculates the next period. It returns false at the end.
func (i *Iterator) fill() bool {
	begin := i.begin(i.period * int64(i.rule.Interval))

	// Skip may move a day back by one month at most.
	if begin > caltime.Max.AddDays(31) || i.rule.Until != nil && begin > i.rule.Until.AddDays(31) {
		i.err = errEnd

		return false
	}

	i.period++

	var days []caltime.Local

	switch i.rule.Frequency {
	case Yearly:
		for m := range 12 {
			days = append(days, i.month(caltime.Date(begin.Fields().Year(), m+1, 1, 0, 0, 0))...)
		}
	case Monthly:
		days = i.month(begin)
	case Weekly:
		for n := range 7 {
			days = i.append(days, begin.AddDays(n))
		}
	default:
		days = i.append(nil, begin.Midnight())
	}

	if i.effort++; i.effort > MaxEffort {
		i.err = ErrEffort

		return false
	}

	if len(days) == 0 {
		i.nextDay(begin)

		return true
	}

	slices.Sort(days)
	i.ready = i.positions(i.times(slices.Compact(days), begin))

	return i.err == nil
}

// nextDay goes on with the next day after a period shorter than a day whose
// day does not match.
func (i *Iterator) nextDay(begin caltime.Local) {
	if i.rule.Frequency < Hourly {
		return
	}

	step := int64(i.rule.Interval) * i.length()
	if rest := int64(begin.Midnight().AddDays(1) - begin); rest > step {
		i.period += (rest+step-1)/step - 1
	}
}

// month returns the matching days of a month, with those Skip moves.
func (i *Iterator) month(first caltime.Local) []caltime.Local {
	var days []caltime.Local

	f := first.Fields()
	if !matches(i.rule.ByMonth, int(f.Month()), 0) {
		return nil
	}

	size := daysIn(first)
	for n := range size {
		days = i.append(days, first.AddDays(n))
	}

	// Days outside the month match no day or week of the year.
	if i.rule.Skip == Omit || len(i.rule.ByYearDay) != 0 || len(i.rule.ByWeekNo) != 0 {
		return days
	}

	for _, n := range i.rule.ByMonthDay {
		var moved caltime.Local

		switch {
		case n > size && i.rule.Skip == Forward:
			moved = first.AddDays(size)
		case n > size:
			moved = first.AddDays(size - 1)
		case n < -size && i.rule.Skip == Forward:
			moved = first
		case n < -size:
			moved = first.AddDays(-1)
		default:
			continue
		}

		if i.byDay(moved) {
			days = append(days, moved)
		}
	}

	return days
}

// append adds the day if every rule about days matches it.
func (i *Iterator) append(days []caltime.Local, d caltime.Local) []caltime.Local {
	f, r := d.Fields(), &i.rule

	if len(r.ByWeekNo) != 0 {
		if n, weeks := week(d, r.FirstDayOfWeek); !matches(r.ByWeekNo, n, weeks) {
			return days
		}
	}

	if !matches(r.ByMonth, int(f.Month()), 0) ||
		!matches(r.ByMonthDay, f.Day(), daysIn(d)) ||
		!matches(r.ByYearDay, f.YearDay(), daysInYear(f.Year())) ||
		!i.byDay(d) {
		return days
	}

	return append(days, d)
}

// matches reports whether list is empty or holds n, or n counted from the end
// of size.
func matches(list []int, n, size int) bool {
	return len(list) == 0 || slices.Contains(list, n) || size != 0 && slices.Contains(list, n-size-1)
}

// byDay checks the day of the week and which one of its year or month it is.
func (i *Iterator) byDay(d caltime.Local) bool {
	if len(i.rule.ByDay) == 0 {
		return true
	}

	f, own := d.Fields(), weekday(d)

	at, size := f.Day(), daysIn(d)
	if i.rule.Frequency == Yearly && len(i.rule.ByMonth) == 0 {
		at, size = f.YearDay(), daysInYear(f.Year())
	}

	for _, want := range i.rule.ByDay {
		if want.Day == own && (want.N == 0 || want.N == (at-1)/7+1 || want.N == -((size-at)/7+1)) {
			return true
		}
	}

	return false
}

// times combines the days with the times of day of the period that begins at
// begin.
func (i *Iterator) times(days []caltime.Local, begin caltime.Local) []caltime.Local {
	r, clock := &i.rule, begin.Clock()
	hours, minutes, seconds := r.ByHour, r.ByMinute, r.BySecond

	// A period shorter than a day has its own hour, minute and second.
	fixed := func(list []int, own caltime.Local) []int {
		if len(list) == 0 || slices.Contains(list, int(own)) {
			return []int{int(own)}
		}

		return nil
	}

	if r.Frequency >= Hourly {
		hours = fixed(hours, clock/hour)
	}

	if r.Frequency >= Minutely {
		minutes = fixed(minutes, clock/minute%minute)
	}

	if r.Frequency >= Secondly {
		seconds = fixed(seconds, clock%minute)
	}

	size := len(days) * len(hours) * len(minutes) * len(seconds)
	i.effort += size + size*len(r.BySetPosition)/8

	if size > maxSet {
		i.err = ErrEffort

		return nil
	}

	var all []caltime.Local

	for _, d := range days {
		for _, h := range hours {
			for _, m := range minutes {
				for _, s := range seconds {
					// No clock shows the second 60 outside a leap second.
					if s < 60 {
						all = append(all, d+caltime.Local(h*hour+m*minute+s))
					}
				}
			}
		}
	}

	return all
}

// positions applies BySetPosition.
func (i *Iterator) positions(all []caltime.Local) []caltime.Local {
	if len(i.rule.BySetPosition) == 0 {
		return all
	}

	var kept []caltime.Local

	for n, l := range all {
		if matches(i.rule.BySetPosition, n+1, len(all)) {
			kept = append(kept, l)
		}
	}

	return kept
}

func daysIn(l caltime.Local) int {
	f := l.Fields()

	return caltime.Date(f.Year(), int(f.Month())+1, 0, 0, 0, 0).Fields().Day()
}

func daysInYear(year int) int { return caltime.Date(year, 12, 31, 0, 0, 0).Fields().YearDay() }

// week returns the number of the week of d and how many weeks its year has.
// The first week is the first one with at least four days in the year.
func week(d caltime.Local, firstDay int) (number, weeks int) {
	// The year of a week is that of its fourth day.
	fourth := d.AddDays(3 - (weekday(d)-firstDay+7)%7)
	f := fourth.Fields()

	return (f.YearDay()-1)/7 + 1, weeksIn(f.Year(), firstDay)
}

func weeksIn(year, firstDay int) int {
	// 28 December is always in the last week.
	last := caltime.Date(year, 12, 28, 0, 0, 0)
	fourth := last.AddDays(3 - (weekday(last)-firstDay+7)%7)

	return (fourth.Fields().YearDay()-1)/7 + 1
}
