// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package caltime calculates with local calendar times: it converts them to
// points in time by the rules of a time zone, adds durations, and finds the
// IANA zone for the zone names and rules of other programs (ARCHITECTURE.md,
// section 3.4).
package caltime

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"
)

// Local is a date and time without a zone, in seconds since 1970-01-01T00:00:00
// of the same clock. Values compare and subtract like the clock on the wall.
type Local int64

// The first and the last local time an object may have.
var (
	Min = Date(1900, 1, 1, 0, 0, 0)
	Max = Date(2199, 12, 31, 23, 59, 59)
)

const (
	localLayout = "2006-01-02T15:04:05"
	day         = 24 * 60 * 60
)

// ErrLocal is a malformed or impossible local date and time.
var ErrLocal = errors.New("not a local date and time")

// ErrUTC is a malformed or impossible date and time in UTC.
var ErrUTC = errors.New("not a date and time in UTC")

// Date is the local time of the given fields, which may lie outside their
// usual ranges, as for time.Date.
func Date(year, month, dom, hour, minute, second int) Local {
	return Local(time.Date(year, time.Month(month), dom, hour, minute, second, 0, time.UTC).Unix())
}

// ParseLocal reads a JSCalendar LocalDateTime.
func ParseLocal(s string) (Local, error) {
	if len(s) != len(localLayout) {
		return 0, ErrLocal
	}

	t, err := time.Parse(localLayout, s)
	if err != nil {
		return 0, ErrLocal
	}

	return Local(t.Unix()), nil
}

var utcForm = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d*[1-9])?Z$`)

// ParseUTC reads a UTCDate (RFC 8620, section 1.4). Every time has one form
// only.
func ParseUTC(s string) (time.Time, error) {
	if !utcForm.MatchString(s) {
		return time.Time{}, ErrUTC
	}

	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, ErrUTC
	}

	return t, nil
}

// ParseUTCSeconds reads a UTCDateTime of JSCalendar, which has no fraction.
func ParseUTCSeconds(s string) (time.Time, error) {
	if len(s) != len("2006-01-02T15:04:05Z") {
		return time.Time{}, ErrUTC
	}

	return ParseUTC(s)
}

// Fields shows l as a time.Time whose fields are those of l. Its zone, UTC,
// means nothing.
func (l Local) Fields() time.Time { return time.Unix(int64(l), 0).UTC() }

// String is the JSCalendar form.
func (l Local) String() string { return l.Fields().Format(localLayout) }

// Midnight is the start of the day of l.
func (l Local) Midnight() Local { return l - l.Clock() }

// Clock is the time of day of l in seconds.
func (l Local) Clock() Local { return ((l % day) + day) % day }

// AddDays moves the date and keeps the time of day.
func (l Local) AddDays(n int) Local { return l + Local(n)*day }

// InRange reports whether an object may have the time l.
func (l Local) InRange() bool { return l >= Min && l <= Max }

// Of is the local time at t in loc.
func Of(t time.Time, loc *time.Location) Local {
	_, offset := t.In(loc).Zone()

	return Local(t.Unix() + int64(offset))
}

// In is the point in time that l means in loc. A local time that occurs twice
// means the first one. One that a change of the clock skips counts with the
// offset before the change (RFC 5545, section 3.3.5). time.Date promises
// neither.
func (l Local) In(loc *time.Location) time.Time {
	// No zone is further from UTC than 26 hours, so this instant is before l.
	at := time.Unix(int64(l)-26*60*60, 0).In(loc)
	_, before := at.Zone()

	for {
		_, offset := at.Zone()
		start, end := at.ZoneBounds()

		if !start.IsZero() && int64(l) < start.Unix()+int64(offset) {
			return time.Unix(int64(l)-int64(before), 0).In(loc)
		}

		if end.IsZero() || int64(l) < end.Unix()+int64(offset) {
			return time.Unix(int64(l)-int64(offset), 0).In(loc)
		}

		before, at = offset, end.In(loc)
	}
}

// Valid is l itself, or the local time that l becomes in loc when a change of
// the clock skips it.
func (l Local) Valid(loc *time.Location) Local { return Of(l.In(loc), loc) }

// After is the point in time that lies d after l in loc: weeks and days count on
// the calendar, then hours, minutes and seconds on the clock (JSCalendar,
// section 1.5.6). A local time cannot always say it, because it may occur twice.
func (l Local) After(d Duration, loc *time.Location) time.Time {
	if d.Negative {
		return l.sub(d, loc).In(loc)
	}

	return l.AddDays(d.Days).In(loc).Add(time.Duration(d.Seconds) * time.Second)
}

// Add is After as a local time. A nil loc has no changes of the clock.
func (l Local) Add(d Duration, loc *time.Location) Local {
	if d.Negative {
		return l.sub(d, loc)
	}

	if loc == nil {
		return l.AddDays(d.Days) + Local(d.Seconds)
	}

	return Of(l.After(d, loc), loc)
}

func (l Local) sub(d Duration, loc *time.Location) Local {
	if loc == nil {
		return (l - Local(d.Seconds)).AddDays(-d.Days)
	}

	return Of(l.In(loc).Add(-time.Duration(d.Seconds)*time.Second), loc).AddDays(-d.Days).Valid(loc)
}

// Duration is a length of time: days, whose length depends on the calendar,
// and seconds, whose length does not.
type Duration struct {
	Negative bool
	Days     int
	Seconds  int64
}

// ErrDuration is a malformed or too long duration.
var ErrDuration = errors.New("not a duration")

// maxDurationDays bounds a duration, about 300 years.
const maxDurationDays = 110_000

var durationForm = regexp.MustCompile(`^([+-])?P(?:(\d{1,10})W)?(?:(\d{1,10})D)?(T(?:(\d{1,10})H)?(?:(\d{1,10})M)?(?:(\d{1,10})S)?)?$`)

// ParseDuration reads a duration as JSCalendar and iCalendar write it. signed
// allows a sign before it.
func ParseDuration(s string, signed bool) (Duration, error) {
	m := durationForm.FindStringSubmatch(s)
	if m == nil || m[1] != "" && !signed || s[len(s)-1] == 'P' || s[len(s)-1] == 'T' {
		return Duration{}, ErrDuration
	}

	// A part that is missing is "", which reads as 0.
	n := func(i int) int64 { v, _ := strconv.ParseInt(m[i], 10, 64); return v }

	d := Duration{Negative: m[1] == "-", Days: int(7*n(2) + n(3)), Seconds: 3600*n(5) + 60*n(6) + n(7)}
	if int64(d.Days)+d.Seconds/day > maxDurationDays {
		return Duration{}, ErrDuration
	}

	return d, nil
}

// String is the form that both JSCalendar and iCalendar know: weeks stand alone.
func (d Duration) String() string {
	s := "P"
	if d.Negative {
		s = "-P"
	}

	switch {
	case d.Days != 0 && d.Days%7 == 0 && d.Seconds == 0:
		s += fmt.Sprintf("%dW", d.Days/7)
	case d.Days != 0:
		s += fmt.Sprintf("%dD", d.Days)
	case d.Seconds == 0:
		return s + "T0S"
	}

	if d.Seconds == 0 {
		return s
	}

	s += "T"
	h, m, sec := d.Seconds/3600, d.Seconds/60%60, d.Seconds%60

	if h != 0 {
		s += fmt.Sprintf("%dH", h)
	}

	if m != 0 || h != 0 && sec != 0 {
		s += fmt.Sprintf("%dM", m)
	}

	if sec != 0 {
		s += fmt.Sprintf("%dS", sec)
	}

	return s
}

// Between is the exact time from start to end, as an iCalendar DTEND with a time
// means it (RFC 5545, section 3.8.5.3). Nil zones mean the same clock.
func Between(start Local, from *time.Location, end Local, to *time.Location) Duration {
	n := int64(end - start)
	if from != nil && to != nil {
		n = end.In(to).Unix() - start.In(from).Unix()
	}

	return Duration{Negative: n < 0, Seconds: abs(n)}
}

// DaysBetween is the number of days between two dates, as an iCalendar DTEND
// without a time means it.
func DaysBetween(start, end Local) Duration {
	n := int64(end.Midnight()-start.Midnight()) / day

	return Duration{Negative: n < 0, Days: int(abs(n))}
}

func abs(n int64) int64 { return max(n, -n) }
