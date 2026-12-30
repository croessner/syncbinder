// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package texts finds the texts of events and contacts that people search in.
package texts

import (
	"strings"

	"github.com/croessner/syncbinder/internal/collate"
	"github.com/croessner/syncbinder/internal/jsobj"
)

// Object is a JSON object.
type Object = jsobj.Object

// maxIndex bounds what the database keeps for one object, in bytes.
const maxIndex = 32 << 10

// Index is what the database keeps of an object to rule it out for a search: if
// a folded word stands in any of its texts, also in those of a changed
// occurrence, it stands in here. Empty means that the object has to be looked
// at. What is stored has to be written anew by a step of the schema when this
// function finds more than before.
func Index(o Object, contact bool) string {
	var all []string

	if contact {
		all = Card["text"](o)
	} else {
		all = stringsIn(o["recurrenceOverrides"], Event["text"](o))
	}

	var b strings.Builder

	known := map[string]bool{}

	for _, s := range all {
		if s = collate.Fold(s); known[s] {
			continue
		}

		known[s] = true

		b.WriteString(s)
		b.WriteByte('\n')

		if b.Len() > maxIndex {
			return ""
		}
	}

	return b.String()
}

// stringsIn appends all texts in a value.
func stringsIn(v any, all []string) []string {
	switch v := v.(type) {
	case string:
		all = append(all, v)
	case []any:
		for _, one := range v {
			all = stringsIn(one, all)
		}
	case Object:
		for _, one := range v {
			all = stringsIn(one, all)
		}
	}

	return all
}

// Fields are the texts of an object that the conditions of a search look at, by
// the names that JMAP gives the conditions.
type Fields map[string]func(o Object) []string

// of collects texts of the objects in a map.
func of(o Object, name string, properties ...string) (all []string) {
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

func text(names ...string) func(Object) []string {
	return func(o Object) (all []string) {
		for _, name := range names {
			if s := jsobj.Text(o, name); s != "" {
				all = append(all, s)
			}
		}

		return all
	}
}

func people(owners bool) func(Object) []string {
	return func(o Object) (all []string) {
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

func places(o Object) []string {
	return append(of(o, "locations", "name"), of(o, "virtualLocations", "name", "uri")...)
}

// joined is the condition "text": it looks everywhere.
func (t Fields) joined() Fields {
	fields := t

	all := Fields{"text": func(o Object) (found []string) {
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

// Event are those of an event.
var Event = Fields{
	"title": text("title"), "description": text("description"), "location": places, "owner": people(true), "participant": people(false),
}.joined()

// Task are those of a task.
var Task = Fields{"title": Event["title"], "description": Event["description"], "text": Event["text"]}

// Card are those of a contact.
var Card = Fields{
	"name":         func(o Object) []string { return NameParts(o, "") },
	"name/given":   func(o Object) []string { return NameParts(o, "given") },
	"name/surname": func(o Object) []string { return NameParts(o, "surname") },
	"name/surname2": func(o Object) []string {
		return NameParts(o, "surname2")
	},
	"nickname": func(o Object) []string { return of(o, "nicknames", "name") },
	"organization": func(o Object) []string {
		all := of(o, "organizations", "name")

		for _, id := range jsobj.Keys(o["organizations"]) {
			units, _ := jsobj.Get(o, "organizations", id, "units").([]any)
			all = append(all, valuesOf(units, "name", "")...)
		}

		return all
	},
	"email":         func(o Object) []string { return of(o, "emails", "address", "label") },
	"phone":         func(o Object) []string { return of(o, "phones", "number", "label") },
	"onlineService": func(o Object) []string { return of(o, "onlineServices", "service", "uri", "user", "label") },
	"address": func(o Object) []string {
		all := of(o, "addresses", "full")

		for _, id := range jsobj.Keys(o["addresses"]) {
			parts, _ := jsobj.Get(o, "addresses", id, "components").([]any)
			values := valuesOf(parts, "value", "")
			all = append(all, append(values, strings.Join(values, " "))...)
		}

		return all
	},
	"note": func(o Object) []string { return of(o, "notes", "note") },
}.joined()

// valuesOf collects a property of the objects in a list, those of one kind if
// it is given.
func valuesOf(list []any, property, kind string) (all []string) {
	for _, v := range list {
		o, _ := v.(Object)
		if s := jsobj.Text(o, property); s != "" && (kind == "" || jsobj.Text(o, "kind") == kind) {
			all = append(all, s)
		}
	}

	return all
}

// NameParts are the parts of a name of one kind, or all with the whole name.
func NameParts(card Object, kind string) []string {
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
