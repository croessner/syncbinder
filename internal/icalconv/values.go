// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package icalconv converts events and tasks between iCalendar (RFC 5545) and JSCalendar,
// as draft-ietf-calext-jscalendar-icalendar describes it. What JSCalendar
// cannot express is kept in the property "iCalendar", and what iCalendar
// cannot express in the property JSPROP.
package icalconv

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/jcal"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
)

// Object is a JSCalendar object.
type Object = jsobj.Object

// ErrInvalid is text that is not valid iCalendar.
var ErrInvalid = errors.New("invalid iCalendar")

// ErrResource is valid iCalendar that cannot be one calendar resource
// (RFC 4791, section 4.1).
var ErrResource = errors.New("not a calendar object resource")

// ErrComponent is a kind of component that is not supported.
var ErrComponent = errors.New("not supported, only events and tasks are")

// ErrScale is a series in a calendar other than the Gregorian one.
var ErrScale = errors.New("only the Gregorian calendar is supported")

// ZoneError is a time zone that cannot be mapped to one of the IANA database.
type ZoneError struct{ Zone string }

func (e *ZoneError) Error() string { return fmt.Sprintf("unknown time zone %q", e.Zone) }

func invalid(where, what string) error { return fmt.Errorf("%w: %s: %s", ErrInvalid, where, what) }

// Converter converts events and tasks.
type Converter struct {
	Zones  *caltime.Zones
	Prefer []string // the zones to prefer for unknown ones, in order
	Now    func() time.Time
	ProdID string
}

func parseTime(s string) (jcal.Time, error) {
	t, err := jcal.ParseTime(s)
	if err != nil {
		return t, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return t, nil
}

func parseStamp(s string) (string, error) {
	t, err := parseTime(s)

	return jcal.Stamp(t.Local), err
}

var weekdays = []string{"MO", "TU", "WE", "TH", "FR", "SA", "SU"}

// ruleParts are the parts of a RECUR value that hold lists of numbers.
var ruleParts = []struct{ part, property string }{
	{"BYSECOND", "bySecond"}, {"BYMINUTE", "byMinute"}, {"BYHOUR", "byHour"}, {"BYMONTHDAY", "byMonthDay"},
	{"BYYEARDAY", "byYearDay"}, {"BYWEEKNO", "byWeekNo"}, {"BYSETPOS", "bySetPosition"},
}

// parseRule reads a RECUR value. The end is returned apart, because it depends
// on the time zone.
func parseRule(s string) (Object, *jcal.Time, error) {
	var until *jcal.Time

	o := Object{}

	for part := range strings.SplitSeq(strings.ToUpper(strings.TrimSuffix(s, ";")), ";") {
		name, v, _ := strings.Cut(strings.TrimSpace(part), "=")

		if name == "UNTIL" {
			t, err := parseTime(v)
			if err != nil {
				return nil, nil, invalid("RRULE", s)
			}

			until = &t

			continue
		}

		if name == "RSCALE" && v != "GREGORIAN" {
			return nil, nil, ErrScale
		}

		if v == "" || !rulePart(o, name, v) {
			return nil, nil, invalid("RRULE", s)
		}
	}

	if o["frequency"] == nil {
		return nil, nil, invalid("RRULE", s)
	}

	// Days of the month count in all months of the year here, but only in that of
	// the start in JSCalendar (section 3.3.3.1).
	if oneMonth(o) {
		months := make([]any, 12)
		for i := range months {
			months[i] = strconv.Itoa(i + 1)
		}

		o["byMonth"] = months
	}

	return o, until, nil
}

// oneMonth reports whether a rule means only the month of the start, unlike the
// same one in iCalendar.
func oneMonth(rule Object) bool {
	return rule["frequency"] == "yearly" && rule["byMonthDay"] != nil && rule["byMonth"] == nil && rule["byWeekNo"] == nil && rule["byYearDay"] == nil
}

// monthOf says the month of the start in a rule that means it.
func monthOf(rule Object, start string) Object {
	l, err := caltime.ParseLocal(start)
	if err != nil || !oneMonth(rule) {
		return rule
	}

	rule = maps.Clone(rule)
	rule["byMonth"] = []any{strconv.Itoa(int(l.Fields().Month()))}

	return rule
}

func rulePart(o Object, name, v string) bool {
	switch name {
	case "RSCALE":
	case "FREQ":
		o["frequency"] = strings.ToLower(v)
	case "SKIP":
		o["skip"] = strings.ToLower(v)
	case "WKST":
		o["firstDayOfWeek"] = strings.ToLower(v)
	case "INTERVAL", "COUNT":
		n, err := strconv.ParseUint(v, 10, 31)
		o[strings.ToLower(name)] = float64(n)

		return err == nil && n > 0
	case "BYDAY":
		days, ok := parseDays(v)
		o["byDay"] = days

		return ok
	case "BYMONTH":
		var months []any
		for m := range strings.SplitSeq(v, ",") {
			months = append(months, strings.TrimLeft(m, "0"))
		}

		o["byMonth"] = months
	default:
		return numbers(o, name, v)
	}

	return true
}

func numbers(o Object, name, v string) bool {
	i := slices.IndexFunc(ruleParts, func(p struct{ part, property string }) bool { return p.part == name })
	if i < 0 {
		return false
	}

	var all []any

	for m := range strings.SplitSeq(v, ",") {
		n, err := strconv.ParseInt(m, 10, 32)
		if err != nil {
			return false
		}

		all = append(all, float64(n))
	}

	o[ruleParts[i].property] = all

	return true
}

func parseDays(s string) ([]any, bool) {
	var days []any

	for d := range strings.SplitSeq(s, ",") {
		if len(d) < 2 || !slices.Contains(weekdays, d[len(d)-2:]) {
			return nil, false
		}

		day := Object{"day": strings.ToLower(d[len(d)-2:])}

		if n := d[:len(d)-2]; n != "" {
			v, err := strconv.ParseInt(n, 10, 16)
			if err != nil || v == 0 {
				return nil, false
			}

			day["nthOfPeriod"] = float64(v)
		}

		days = append(days, day)
	}

	return days, true
}

func each(v any, f func(any) string) string {
	l, _ := v.([]any)

	all := make([]string, len(l))
	for i, e := range l {
		all[i] = f(e)
	}

	return strings.Join(all, ",")
}

// formatRule writes a RecurrenceRule with its end already formatted.
func formatRule(o Object, until string) string {
	word := func(v any) string { s, _ := v.(string); return strings.ToUpper(s) }

	var b strings.Builder

	add := func(name, v string) {
		if v != "" {
			b.WriteString(";" + name + "=" + v)
		}
	}

	if skip := word(o["skip"]); skip != "" && skip != "OMIT" || o["rscale"] != nil && o["rscale"] != "gregorian" {
		b.WriteString("RSCALE=" + cmp.Or(word(o["rscale"]), "GREGORIAN") + ";")
	}

	b.WriteString("FREQ=" + word(o["frequency"]))

	if n, ok := o["interval"].(float64); ok && n != 1 {
		add("INTERVAL", jcal.Number(n))
	}

	for _, p := range ruleParts {
		add(p.part, each(o[p.property], jcal.Number))
	}

	add("BYMONTH", each(o["byMonth"], word))
	add("BYDAY", each(o["byDay"], func(v any) string {
		n := jsobj.Get(Object{"d": v}, "d", "nthOfPeriod")
		day := word(jsobj.Get(Object{"d": v}, "d", "day"))

		if n != nil {
			return jcal.Number(n) + day
		}

		return day
	}))
	add("WKST", word(o["firstDayOfWeek"]))

	if skip := word(o["skip"]); skip != "OMIT" {
		add("SKIP", skip)
	}

	if n, ok := o["count"].(float64); ok {
		add("COUNT", jcal.Number(n))
	}

	add("UNTIL", until)

	return b.String()
}

// validate checks an event that was read. Its errors are those of ErrInvalid.
func (c *Converter) validate(e Object) error {
	if err := jscal.Validate(e, c.Zones); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return nil
}
