// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package jcal writes content lines as jCal (RFC 7265) and jCard (RFC 7095),
// and back. JSCalendar and JSContact preserve what they cannot express in this
// form.
package jcal

import (
	"cmp"
	"crypto/sha1" //nolint:gosec // UUID version 5 is defined with it
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/jsobj"
)

// Object is a JSON object.
type Object = jsobj.Object

var errTime = errors.New("not a date or time")

// Time is a DATE or DATE-TIME.
type Time struct {
	Local     caltime.Local
	Date, UTC bool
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

// ParseTime reads a DATE or DATE-TIME in the basic format.
func ParseTime(s string) (Time, error) {
	s = strings.TrimSpace(s)
	bad := fmt.Errorf("%w: %s", errTime, s)

	v := Time{Date: len(s) == 8, UTC: len(s) == 16 && s[15] == 'Z'}
	if !v.Date && (len(s) != 15 && !v.UTC || s[8] != 'T') {
		return v, bad
	}

	f := [6]int{digits(s[:4]), digits(s[4:6]), digits(s[6:8])}
	if !v.Date {
		f[3], f[4], f[5] = digits(s[9:11]), digits(s[11:13]), digits(s[13:15])
	}

	// A leap second counts as the last second of the minute.
	if f[5] == 60 {
		f[5] = 59
	}

	v.Local = caltime.Date(f[0], f[1], f[2], f[3], f[4], f[5])

	// A value out of its range, or a letter, does not come back the same.
	got := v.Local.Fields()
	if slices.Min(f[:]) < 0 || f != [6]int{got.Year(), int(got.Month()), got.Day(), got.Hour(), got.Minute(), got.Second()} {
		return v, bad
	}

	return v, nil
}

// Basic writes a DATE-TIME without a zone.
func Basic(l caltime.Local) string { return l.Fields().Format("20060102T150405") }

// BasicDate writes a DATE.
func BasicDate(l caltime.Local) string { return l.Fields().Format("20060102") }

// BasicUTC writes a DATE-TIME in UTC.
func BasicUTC(t time.Time) string { return t.UTC().Format("20060102T150405Z") }

// Stamp writes a local time that is in UTC as a UTCDateTime.
func Stamp(l caltime.Local) string { return l.String() + "Z" }

// FormatStamp writes a UTCDateTime.
func FormatStamp(v any) (string, bool) {
	s, _ := v.(string)
	t, err := time.Parse(time.RFC3339, s)

	return BasicUTC(t), err == nil
}

// namespace is the one that the conversion draft proposes for keys.
var namespace = [16]byte{0x7f, 0x1e, 0x19, 0x65, 0xae, 0x73, 0x44, 0x54, 0xb0, 0x88, 0x23, 0x2c, 0x90, 0x73, 0x0c, 0xe2}

// Key is the key for a value (section 2.1.4).
func Key(name string) string {
	h := sha1.New() //nolint:gosec // see above
	h.Write(namespace[:])
	h.Write([]byte(name))

	u := h.Sum(nil)[:16]
	u[6], u[8] = u[6]&0x0f|0x50, u[8]&0x3f|0x80

	return fmt.Sprintf("%x-%x-%x-%x-%x", u[:4], u[4:6], u[6:8], u[8:10], u[10:])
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
	// vCard
	"FN": "text", "NICKNAME": "text", "NOTE": "text", "ROLE": "text", "TITLE": "text", "EMAIL": "text", "TEL": "text", "PRODID": "text",
	"IMPP": "uri", "SOURCE": "uri", "PHOTO": "uri", "LOGO": "uri", "SOUND": "uri", "KEY": "uri", "MEMBER": "uri", "RELATED": "uri",
	"CALURI": "uri", "CALADRURI": "uri", "FBURL": "uri", "HOBBY": "text", "INTEREST": "text", "EXPERTISE": "text",
}

// Property writes a property as jCal. A type that is not known, or that needs
// more than its text, becomes "unknown", which means the text as it is.
func Property(p contentline.Property) []any {
	given := strings.ToLower(p.Param("VALUE"))
	kind := cmp.Or(given, kinds[p.Name], "unknown")

	params := Parameters(p, "VALUE")
	if params == nil {
		params = Object{}
	}

	if p.Group != "" {
		params["group"] = strings.ToLower(p.Group)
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
	t, err := ParseTime(text)

	switch {
	case err != nil || t.Date != date:
		return nil
	case date:
		return t.Local.String()[:10]
	case t.UTC:
		return Stamp(t.Local)
	default:
		return t.Local.String()
	}
}

// Parameters returns the parameters of p without the given ones, nil if there
// are none.
func Parameters(p contentline.Property, without ...string) Object {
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

// WithParameters adds parameters in the form of jCal to p, unless p has them.
func WithParameters(p contentline.Property, v any) contentline.Property {
	o, _ := v.(Object)

	names := make([]string, 0, len(o))
	for name := range o {
		names = append(names, name)
	}

	slices.Sort(names)

	for _, name := range names {
		if name == "group" {
			continue // jCard only (RFC 7095, section 7.1)
		}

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

// ParseProperty reads a property in jCal. Programs can store anything there, so
// what is not valid is left out.
func ParseProperty(v any) (contentline.Property, bool) {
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

	o, _ := l[1].(Object)
	if group := jsobj.Text(o, "group"); contentline.IsName(group) {
		p.Group = group
	}

	p = WithParameters(p, l[1])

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
			return Number(v), true
		}

		return strconv.FormatFloat(v, 'f', -1, 64), true
	}

	return "", false
}

// Component writes a component as jCal.
func Component(c *contentline.Component) []any {
	properties, components := []any{}, []any{}

	for _, p := range c.Properties {
		properties = append(properties, Property(p))
	}

	for _, inner := range c.Components {
		components = append(components, Component(inner))
	}

	return []any{strings.ToLower(c.Name), properties, components}
}

// ParseComponent reads a component in jCal that nests at most depth levels.
func ParseComponent(v any, depth int) (*contentline.Component, bool) {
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
		if p, ok := ParseProperty(v); ok {
			c.Append(p)
		}
	}

	components, _ := l[2].([]any)
	for _, v := range components {
		if inner, ok := ParseComponent(v, depth-1); ok {
			c.Components = append(c.Components, inner)
		}
	}

	return c, true
}

// Number writes a whole number.
func Number(v any) string {
	n, _ := v.(float64)

	return strconv.FormatInt(int64(n), 10)
}

// ReadExtensions adds what JSPROP properties hold to o. They only add what is
// not there. Pointers that begin with own are left out.
func ReadExtensions(o Object, all []contentline.Property, own string) {
	for _, p := range all {
		pointer := p.Param("JSPTR")
		if p.Name != "JSPROP" || pointer == "" || strings.HasPrefix(pointer, own) {
			continue
		}

		var v any
		if err := json.Unmarshal([]byte(contentline.Unescape(p.Value)), &v); err != nil || v == nil {
			continue
		}

		if jsobj.Get(o, jsobj.Path(pointer)...) != nil {
			continue
		}

		if patched, err := jsobj.Apply(o, Object{pointer: v}); err == nil {
			maps.Copy(o, patched)
		}
	}
}

// WriteExtensions adds what want has and got lacks as JSPROP properties.
// Pointers with a part that begins with own are left out.
func WriteExtensions(c *contentline.Component, want, got Object, own string) {
	missing := jsobj.Diff(got, want)

	for _, pointer := range jsobj.Keys(missing) {
		v, path := missing[pointer], jsobj.Path(pointer)
		if v == nil || jsobj.Get(got, path...) != nil || slices.ContainsFunc(path, func(s string) bool { return strings.HasPrefix(s, own) }) {
			continue
		}

		if raw, err := json.Marshal(v); err == nil {
			c.Append(contentline.Property{Name: "JSPROP", Value: contentline.Escape(string(raw))}.With("JSPTR", pointer))
		}
	}
}
