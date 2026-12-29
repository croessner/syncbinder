// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/collate"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

type jsonFilter = jsontext.Value

// filter is a FilterOperator or a FilterCondition. nil accepts everything.
type filter struct {
	operator string
	inner    []*filter

	in, uid  *string
	from, to time.Time
	tests    []func(o groupware.Object) bool // of events and contacts
}

const maxFilterDepth = 16

func readFilter(raw jsonFilter, k store.Kind, loc *time.Location, depth int) (*filter, error) {
	if len(raw) == 0 || raw.Kind() == 'n' {
		return nil, nil
	}

	fields, operator, conditions, merr := readOperator(raw, depth)
	if merr != nil {
		return nil, merr
	}

	if operator == "" {
		return readCondition(fields, k, loc)
	}

	f := &filter{operator: operator}

	for _, c := range conditions {
		one, err := readFilter(c, k, loc, depth+1)
		if err != nil {
			return nil, err
		}

		if one == nil {
			return nil, invalidArguments("a condition is null")
		}

		f.inner = append(f.inner, one)
	}

	return f, nil
}

// readOperator reads one level of a filter. Without an operator it is a
// condition with these fields.
func readOperator(raw jsonFilter, depth int) (fields object, operator string, conditions []jsonFilter, _ *methodError) {
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, "", nil, invalidArguments("a filter is no object")
	}

	if depth > maxFilterDepth {
		return nil, "", nil, &methodError{Type: errUnsupportedFilter, Description: "the filter is too deep"}
	}

	if fields["operator"] == nil {
		return fields, "", nil, nil
	}

	if err := fields.take(map[string]any{"operator": &operator, "conditions": &conditions}); err != nil {
		return nil, "", nil, err
	}

	if conditions == nil {
		return nil, "", nil, invalidArguments("a filter with an operator needs conditions")
	}

	if !slices.Contains([]string{"AND", "OR", "NOT"}, operator) {
		return nil, "", nil, invalidArguments("the operator of a filter is AND, OR or NOT")
	}

	return fields, operator, conditions, nil
}

// takeKnown reads the fields of a condition, and refuses those it does not know.
func takeKnown(fields object, want map[string]any) *methodError {
	for name := range fields {
		if want[name] == nil {
			return &methodError{Type: errUnsupportedFilter, Description: "cannot filter by " + clip(name)}
		}
	}

	return fields.take(want)
}

func readCondition(fields object, k store.Kind, loc *time.Location) (*filter, error) {
	f := &filter{}

	for name, raw := range fields {
		var v string
		if raw.Kind() != '"' || json.Unmarshal(raw, &v) != nil {
			return nil, invalidArguments("%s is not a string", clip(name))
		}

		if err := f.add(name, v, k, loc); err != nil {
			return nil, err
		}
	}

	return f, nil
}

func (f *filter) add(name, v string, k store.Kind, loc *time.Location) error {
	isEvent := k == store.Event

	switch {
	case name == "uid":
		f.uid = &v
	case name == "inCalendar" && isEvent, name == "inAddressBook" && !isEvent:
		if f.in = &v; !groupware.ValidID(v) {
			return invalidArguments("%s is no ID", name)
		}
	case (name == "after" || name == "before") && isEvent:
		l, err := caltime.ParseLocal(v)
		if err != nil {
			return invalidArguments("%s is not a local date and time", name)
		}

		if name == "after" {
			f.from = l.In(loc)
		} else {
			f.to = l.In(loc)
		}
	default:
		test, err := contentTest(name, v, isEvent)
		if err != nil {
			return err
		}

		f.tests = append(f.tests, test)
	}

	return nil
}

// contentTest is the condition on what stands in an event or a contact.
func contentTest(name, v string, isEvent bool) (func(groupware.Object) bool, error) {
	fields := cardTexts
	if isEvent {
		fields = eventTexts
	}

	if get := fields[name]; get != nil {
		words := wordsOf(v)

		return func(o groupware.Object) bool { return contains(get(o), words) }, nil
	}

	unsupported := &methodError{Type: errUnsupportedFilter, Description: "cannot filter by " + clip(name)}
	if isEvent {
		return nil, unsupported
	}

	property, after := strings.CutSuffix(name, "After")
	if !after {
		property, _ = strings.CutSuffix(name, "Before")
	}

	switch {
	case name == "kind":
		return func(o groupware.Object) bool { return cardKind(o) == v }, nil
	case name == "hasMember":
		return func(o groupware.Object) bool { return jsobj.Get(o, "members", v) == true }, nil
	case name != property && (property == "created" || property == "updated"):
		at, err := caltime.ParseUTC(v)
		if err != nil {
			return nil, invalidArguments("%s is not a time in UTC", name)
		}

		return func(o groupware.Object) bool {
			t, err := time.Parse(time.RFC3339, jsobj.Text(o, property))

			return err == nil && t.Before(at) != after
		}, nil
	}

	return nil, unsupported
}

func cardKind(card groupware.Object) string {
	if k := jsobj.Text(card, "kind"); k != "" {
		return k
	}

	return "individual"
}

// needed are the conditions that every result meets.
func (f *filter) needed() []*filter {
	switch {
	case f == nil:
		return nil
	case f.operator == "":
		return []*filter{f}
	case f.operator != "AND":
		return nil
	}

	var all []*filter
	for _, c := range f.inner {
		all = append(all, c.needed()...)
	}

	return all
}

// candidate is an item that a filter looks at.
type candidate struct {
	*store.Item

	series *jscal.Series
	forms  []groupware.Object
}

// variants are the event itself and all occurrences that differ from it.
func (c *candidate) variants() ([]groupware.Object, error) {
	if c.forms != nil {
		return c.forms, nil
	}

	c.forms = []groupware.Object{c.Data}
	if c.series == nil { // a contact
		return c.forms, nil
	}

	for _, id := range jsobj.Keys(c.Data["recurrenceOverrides"]) {
		o, ok, err := c.series.Occurrence(id)
		if err != nil {
			return nil, err
		}

		if ok {
			c.forms = append(c.forms, o)
		}
	}

	return c.forms, nil
}

func (f *filter) accepts(c *candidate) (bool, error) {
	if f == nil {
		return true, nil
	}

	if f.operator == "" {
		if !f.from.IsZero() || !f.to.IsZero() {
			if ok, err := f.meets(c); err != nil || !ok {
				return false, err
			}
		}

		if len(f.tests) == 0 {
			return f.fits(c, nil), nil
		}

		forms, err := c.variants()

		return err == nil && f.fits(c, forms), err
	}

	for _, one := range f.inner {
		ok, err := one.accepts(c)
		if err != nil {
			return false, err
		}

		if ok != (f.operator == "AND") {
			return f.operator == "OR", nil
		}
	}

	return f.operator != "OR", nil
}

// touches reports whether an occurrence lies in the period.
func (f *filter) touches(o jscal.Occurrence) bool {
	return (f.from.IsZero() || o.End.After(f.from)) && (f.to.IsZero() || o.Start.Before(f.to))
}

func (f *filter) meets(c *candidate) (hit bool, _ error) {
	err := c.series.Each(f.from, f.to, func(o jscal.Occurrence) bool {
		hit = f.touches(o)

		return !hit
	})

	return hit, err
}

// fits looks at all but the time. Each test may fit another form.
func (f *filter) fits(c *candidate, forms []groupware.Object) bool {
	if f.uid != nil && *f.uid != c.UID || f.in != nil && !slices.Contains(c.In, *f.in) {
		return false
	}

	for _, test := range f.tests {
		if !slices.ContainsFunc(forms, test) {
			return false
		}
	}

	return true
}

// wordsOf splits a search text into words and quoted phrases.
func wordsOf(s string) (words []string) {
	var (
		b     strings.Builder
		quote rune
		open  bool // a word has begun
	)

	end := func() {
		if w := collate.Fold(b.String()); w != "" {
			words = append(words, w)
		}

		b.Reset()

		quote, open = 0, false
	}

	escaped := false

	for _, r := range s {
		switch {
		case escaped:
			escaped = false

			if !strings.ContainsRune(`"'\`, r) {
				b.WriteRune('\\')
			}

			b.WriteRune(r)
		case r == '\\':
			escaped, open = true, true
		case quote != 0 && r == quote:
			end()
		case quote == 0 && !open && (r == '"' || r == '\''):
			quote, open = r, true
		case quote == 0 && strings.ContainsRune(" \t\r\n", r):
			end()
		default:
			open = true

			b.WriteRune(r)
		}
	}

	if escaped {
		b.WriteRune('\\')
	}

	end()

	return words
}

// contains reports whether every word stands in one of the texts.
func contains(texts, words []string) bool {
	for i := range texts {
		texts[i] = collate.Fold(texts[i])
	}

	for _, w := range words {
		if !slices.ContainsFunc(texts, func(s string) bool { return strings.Contains(s, w) }) {
			return false
		}
	}

	return true
}

type texts map[string]func(o groupware.Object) []string

// of collects texts of the objects in a map.
func of(o groupware.Object, name string, properties ...string) (all []string) {
	for _, id := range jsobj.Keys(o[name]) {
		one := jsobj.Inner(o[name], id)

		for _, p := range properties {
			if s := jsobj.Text(one, p); s != "" {
				all = append(all, s)
			}
		}
	}

	return all
}

func text(names ...string) func(groupware.Object) []string {
	return func(o groupware.Object) (all []string) {
		for _, name := range names {
			if s := jsobj.Text(o, name); s != "" {
				all = append(all, s)
			}
		}

		return all
	}
}

func people(owners bool) func(groupware.Object) []string {
	return func(o groupware.Object) (all []string) {
		if owners {
			all = text("organizerCalendarAddress")(o)
		}

		for _, id := range jsobj.Keys(o["participants"]) {
			if p := jsobj.Inner(o["participants"], id); !owners || p["isOwner"] == true {
				all = append(all, text("name", "email", "calendarAddress")(p)...)
			}
		}

		return all
	}
}

func places(o groupware.Object) []string {
	return append(of(o, "locations", "name"), of(o, "virtualLocations", "name", "uri")...)
}

// joined is the condition "text": it looks everywhere.
func (t texts) joined() texts {
	fields := t

	all := texts{"text": func(o groupware.Object) (found []string) {
		for _, name := range jsobj.SortedKeys(fields) {
			found = append(found, fields[name](o)...)
		}

		return found
	}}

	for name, f := range fields {
		all[name] = f
	}

	return all
}

var eventTexts = texts{
	"title": text("title"), "description": text("description"), "location": places, "owner": people(true), "participant": people(false),
}.joined()

var cardTexts = texts{
	"name":         func(o groupware.Object) []string { return nameParts(o, "") },
	"name/given":   func(o groupware.Object) []string { return nameParts(o, "given") },
	"name/surname": func(o groupware.Object) []string { return nameParts(o, "surname") },
	"name/surname2": func(o groupware.Object) []string {
		return nameParts(o, "surname2")
	},
	"nickname": func(o groupware.Object) []string { return of(o, "nicknames", "name") },
	"organization": func(o groupware.Object) []string {
		all := of(o, "organizations", "name")

		for _, id := range jsobj.Keys(o["organizations"]) {
			units, _ := jsobj.Get(o, "organizations", id, "units").([]any)
			all = append(all, valuesOf(units, "name", "")...)
		}

		return all
	},
	"email":         func(o groupware.Object) []string { return of(o, "emails", "address", "label") },
	"phone":         func(o groupware.Object) []string { return of(o, "phones", "number", "label") },
	"onlineService": func(o groupware.Object) []string { return of(o, "onlineServices", "service", "uri", "user", "label") },
	"address": func(o groupware.Object) []string {
		all := of(o, "addresses", "full")

		for _, id := range jsobj.Keys(o["addresses"]) {
			parts, _ := jsobj.Get(o, "addresses", id, "components").([]any)
			values := valuesOf(parts, "value", "")
			all = append(all, append(values, strings.Join(values, " "))...)
		}

		return all
	},
	"note": func(o groupware.Object) []string { return of(o, "notes", "note") },
}.joined()

// valuesOf collects a property of the objects in a list, those of one kind if
// it is given.
func valuesOf(list []any, property, kind string) (all []string) {
	for _, v := range list {
		o, _ := v.(groupware.Object)
		if s := jsobj.Text(o, property); s != "" && (kind == "" || jsobj.Text(o, "kind") == kind) {
			all = append(all, s)
		}
	}

	return all
}

// nameParts are the parts of a name of one kind, or all with the whole name.
func nameParts(card groupware.Object, kind string) []string {
	parts, _ := jsobj.Get(card, "name", "components").([]any)

	all := valuesOf(parts, "value", kind)
	if kind != "" {
		return all
	}

	all = append(all, strings.Join(all, " "))
	if full, ok := jsobj.Get(card, "name", "full").(string); ok {
		all = append(all, full)
	}

	return all
}
