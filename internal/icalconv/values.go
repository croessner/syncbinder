// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package icalconv converts events between iCalendar (RFC 5545) and JSCalendar,
// as draft-ietf-calext-jscalendar-icalendar describes it. What JSCalendar
// cannot express is kept in the property "iCalendar", and what iCalendar
// cannot express in the property JSPROP.
package icalconv

import (
	"crypto/sha1" //nolint:gosec // UUID version 5 is defined with it
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/contentline"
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
var ErrComponent = errors.New("not supported, only events are")

// ErrScale is a series in a calendar other than the Gregorian one.
var ErrScale = errors.New("only the Gregorian calendar is supported")

// ZoneError is a time zone that cannot be mapped to one of the IANA database.
type ZoneError struct{ Zone string }

func (e *ZoneError) Error() string { return fmt.Sprintf("unknown time zone %q", e.Zone) }

func invalid(where, what string) error { return fmt.Errorf("%w: %s: %s", ErrInvalid, where, what) }

// Converter converts events.
type Converter struct {
	Zones  *caltime.Zones
	Prefer []string // the zones to prefer for unknown ones, in order
	Now    func() time.Time
	ProdID string
}

// value is a DATE or DATE-TIME.
type value struct {
	local     caltime.Local
	date, utc bool
}

// digits reads a number without a sign, -1 if there is anything else.
func digits(s string) int {
	n := 0

	for _, c := range []byte(s) {
		if c < '0' || c > '9' {
			return -1
		}

		n = n*10 + int(c-'0')
	}

	return n
}

func parseTime(s string) (value, error) {
	s = strings.TrimSpace(s)
	bad := invalid(s, "not a date or time")

	v := value{date: len(s) == 8, utc: len(s) == 16 && s[15] == 'Z'}
	if !v.date && (len(s) != 15 && !v.utc || s[8] != 'T') {
		return v, bad
	}

	f := [6]int{digits(s[:4]), digits(s[4:6]), digits(s[6:8])}
	if !v.date {
		f[3], f[4], f[5] = digits(s[9:11]), digits(s[11:13]), digits(s[13:15])
	}

	// A leap second counts as the last second of the minute.
	if f[5] == 60 {
		f[5] = 59
	}

	v.local = caltime.Date(f[0], f[1], f[2], f[3], f[4], f[5])

	// A value out of its range, or a letter, does not come back the same.
	got := v.local.Fields()
	if slices.Min(f[:]) < 0 || f != [6]int{got.Year(), int(got.Month()), got.Day(), got.Hour(), got.Minute(), got.Second()} {
		return v, bad
	}

	return v, nil
}

func basic(l caltime.Local) string        { return l.Fields().Format("20060102T150405") }
func basicDate(l caltime.Local) string    { return l.Fields().Format("20060102") }
func basicUTC(t time.Time) string         { return t.UTC().Format("20060102T150405Z") }
func stamp(l caltime.Local) string        { return l.String() + "Z" }
func parseStamp(s string) (string, error) { v, err := parseTime(s); return stamp(v.local), err }

// formatStamp writes a UTCDateTime.
func formatStamp(v any) (string, bool) {
	s, _ := v.(string)
	t, err := time.Parse(time.RFC3339, s)

	return basicUTC(t), err == nil
}

// namespace is the one that the conversion draft proposes for keys.
var namespace = [16]byte{0x7f, 0x1e, 0x19, 0x65, 0xae, 0x73, 0x44, 0x54, 0xb0, 0x88, 0x23, 0x2c, 0x90, 0x73, 0x0c, 0xe2}

// uuid5 is the key for a value (section 2.1.4).
func uuid5(name string) string {
	h := sha1.New() //nolint:gosec // see above
	h.Write(namespace[:])
	h.Write([]byte(name))

	u := h.Sum(nil)[:16]
	u[6], u[8] = u[6]&0x0f|0x50, u[8]&0x3f|0x80

	return fmt.Sprintf("%x-%x-%x-%x-%x", u[:4], u[4:6], u[6:8], u[8:10], u[10:])
}

var weekdays = []string{"MO", "TU", "WE", "TH", "FR", "SA", "SU"}

// ruleParts are the parts of a RECUR value that hold lists of numbers.
var ruleParts = []struct{ part, property string }{
	{"BYSECOND", "bySecond"}, {"BYMINUTE", "byMinute"}, {"BYHOUR", "byHour"}, {"BYMONTHDAY", "byMonthDay"},
	{"BYYEARDAY", "byYearDay"}, {"BYWEEKNO", "byWeekNo"}, {"BYSETPOS", "bySetPosition"},
}

// parseRule reads a RECUR value. The end is returned apart, because it depends
// on the time zone.
func parseRule(s string) (Object, *value, error) {
	var until *value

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

	return o, until, nil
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

func number(v any) string {
	n, _ := v.(float64)

	return strconv.FormatInt(int64(n), 10)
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
		b.WriteString("RSCALE=" + cmpOr(word(o["rscale"]), "GREGORIAN") + ";")
	}

	b.WriteString("FREQ=" + word(o["frequency"]))

	if n, ok := o["interval"].(float64); ok && n != 1 {
		add("INTERVAL", number(n))
	}

	for _, p := range ruleParts {
		add(p.part, each(o[p.property], number))
	}

	add("BYMONTH", each(o["byMonth"], word))
	add("BYDAY", each(o["byDay"], func(v any) string {
		n := jsobj.Get(Object{"d": v}, "d", "nthOfPeriod")
		day := word(jsobj.Get(Object{"d": v}, "d", "day"))

		if n != nil {
			return number(n) + day
		}

		return day
	}))
	add("WKST", word(o["firstDayOfWeek"]))

	if skip := word(o["skip"]); skip != "OMIT" {
		add("SKIP", skip)
	}

	if n, ok := o["count"].(float64); ok {
		add("COUNT", number(n))
	}

	add("UNTIL", until)

	return b.String()
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}

	return b
}

// kinds are the value types that properties have without a VALUE parameter, as
// far as this package writes jCal (RFC 7265) for them.
var kinds = map[string]string{
	"DTSTAMP": "date-time", "DTSTART": "date-time", "DTEND": "date-time", "DUE": "date-time", "COMPLETED": "date-time",
	"CREATED": "date-time", "LAST-MODIFIED": "date-time", "RECURRENCE-ID": "date-time", "EXDATE": "date-time",
	"RDATE": "date-time", "ACKNOWLEDGED": "date-time", "DURATION": "duration", "TRIGGER": "duration", "ATTENDEE": "cal-address",
	"ORGANIZER": "cal-address", "ATTACH": "uri", "URL": "uri", "TZURL": "uri", "SEQUENCE": "integer", "PRIORITY": "integer",
	"PERCENT-COMPLETE": "integer", "REPEAT": "integer", "ACTION": "text", "CLASS": "text", "COMMENT": "text", "CONTACT": "text",
	"DESCRIPTION": "text", "LOCATION": "text", "NAME": "text", "RELATED-TO": "text", "REQUEST-STATUS": "text", "RESOURCES": "text",
	"STATUS": "text", "SUMMARY": "text", "TRANSP": "text", "TZID": "text", "TZNAME": "text", "UID": "text", "RESOURCE-TYPE": "text",
	"PARTICIPANT-TYPE": "text", "PROXIMITY": "text", "JSID": "text",
}

// toJCal writes a property as jCal. A type that is not known, or that needs
// more than its text, becomes "unknown", which means the text as it is.
func toJCal(p contentline.Property) []any {
	given := strings.ToLower(p.Param("VALUE"))
	kind := cmpOr(given, cmpOr(kinds[p.Name], "unknown"))

	params := parameters(p, "VALUE")
	if params == nil {
		params = Object{}
	}

	v := typed(kind, p.Value)
	if v == nil {
		if given != "" {
			params["value"] = given
		}

		kind, v = "unknown", p.Value
	}

	return []any{strings.ToLower(p.Name), params, kind, v}
}

// typed is a value as jCal writes it, nil if it has no form of its own.
func typed(kind, text string) any {
	switch kind {
	case "text":
		if len(contentline.Split(text, ',')) == 1 {
			return contentline.Unescape(text)
		}
	case "uri", "cal-address", "duration", "binary":
		return text
	case "integer":
		if n, err := strconv.ParseInt(text, 10, 32); err == nil && strconv.FormatInt(n, 10) == text {
			return float64(n)
		}
	case "boolean":
		if text == "TRUE" || text == "FALSE" {
			return text == "TRUE"
		}
	case "date", "date-time":
		return typedTime(text, kind == "date")
	}

	return nil
}

func typedTime(text string, date bool) any {
	t, err := parseTime(text)

	switch {
	case err != nil || t.date != date:
		return nil
	case date:
		return t.local.String()[:10]
	case t.utc:
		return stamp(t.local)
	default:
		return t.local.String()
	}
}

// parameters returns the parameters of p without the given ones, nil if there
// are none.
func parameters(p contentline.Property, without ...string) Object {
	var o Object

	for _, param := range p.Params {
		if slices.Contains(without, param.Name) || len(param.Values) == 0 {
			continue
		}

		if o == nil {
			o = Object{}
		}

		if len(param.Values) == 1 {
			o[strings.ToLower(param.Name)] = param.Values[0]

			continue
		}

		var all []any
		for _, v := range param.Values {
			all = append(all, v)
		}

		o[strings.ToLower(param.Name)] = all
	}

	return o
}

// withParameters adds parameters in the form of jCal to p, unless p has them.
func withParameters(p contentline.Property, v any) contentline.Property {
	o, _ := v.(Object)

	names := make([]string, 0, len(o))
	for name := range o {
		names = append(names, name)
	}

	slices.Sort(names)

	for _, name := range names {
		var values []string

		switch v := o[name].(type) {
		case string:
			values = []string{v}
		case []any:
			for _, e := range v {
				if s, ok := e.(string); ok {
					values = append(values, s)
				}
			}
		}

		upper := strings.ToUpper(name)
		if len(values) > 0 && contentline.IsName(name) && p.ParamValues(upper) == nil {
			p = p.With(upper, values...)
		}
	}

	return p
}

// fromJCal reads a property in jCal. Programs can store anything there, so
// what is not valid is left out.
func fromJCal(v any) (contentline.Property, bool) {
	l, _ := v.([]any)
	if len(l) < 4 {
		return contentline.Property{}, false
	}

	name, _ := l[0].(string)
	kind, _ := l[2].(string)

	if !contentline.IsName(name) || !contentline.IsName(kind) || strings.EqualFold(name, "BEGIN") || strings.EqualFold(name, "END") {
		return contentline.Property{}, false
	}

	p := contentline.Property{Name: strings.ToUpper(name)}
	if kind != "unknown" && kind != kinds[p.Name] {
		p = p.With("VALUE", strings.ToUpper(kind))
	}

	p = withParameters(p, l[1])

	var values []string

	for _, v := range l[3:] {
		s, ok := formatJCal(kind, v)
		if !ok {
			return p, false
		}

		values = append(values, s)
	}

	p.Value = strings.Join(values, ",")

	return p, true
}

func formatJCal(kind string, v any) (string, bool) {
	switch v := v.(type) {
	case string:
		switch kind {
		case "text":
			return contentline.Escape(v), true
		case "date", "date-time":
			return strings.NewReplacer("-", "", ":", "").Replace(v), true
		}

		return v, true
	case bool:
		return strings.ToUpper(strconv.FormatBool(v)), true
	case float64:
		if v == math.Trunc(v) && math.Abs(v) < 1<<53 {
			return number(v), true
		}

		return strconv.FormatFloat(v, 'f', -1, 64), true
	}

	return "", false
}

func componentToJCal(c *contentline.Component) []any {
	properties, components := []any{}, []any{}

	for _, p := range c.Properties {
		properties = append(properties, toJCal(p))
	}

	for _, inner := range c.Components {
		components = append(components, componentToJCal(inner))
	}

	return []any{strings.ToLower(c.Name), properties, components}
}

func componentFromJCal(v any, depth int) (*contentline.Component, bool) {
	l, _ := v.([]any)
	if len(l) != 3 || depth == 0 {
		return nil, false
	}

	name, _ := l[0].(string)
	if !contentline.IsName(name) {
		return nil, false
	}

	c := &contentline.Component{Name: strings.ToUpper(name)}

	properties, _ := l[1].([]any)
	for _, v := range properties {
		if p, ok := fromJCal(v); ok {
			c.Append(p)
		}
	}

	components, _ := l[2].([]any)
	for _, v := range components {
		if inner, ok := componentFromJCal(v, depth-1); ok {
			c.Components = append(c.Components, inner)
		}
	}

	return c, true
}

// Validate checks an event that was read. Its errors are those of ErrInvalid.
func (c *Converter) validate(e Object) error {
	if err := jscal.Validate(e, c.Zones); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return nil
}
