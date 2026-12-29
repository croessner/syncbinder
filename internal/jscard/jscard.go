// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package jscard checks JSContact cards (RFC 9553, with version 2.0 of
// RFC 9982 and the blobId of RFC 9610).
package jscard

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/jsschema"
)

// Object is a JSContact object.
type Object = jsobj.Object

// Version is the version of JSContact that cards follow.
const Version = "2.0"

type (
	schema   = jsschema.Schema
	property = jsschema.Property
	fields   = map[string]property
)

// The values that the standard names, for the conversion from vCard as well.
var (
	Kinds        = []string{"individual", "group", "org", "location", "device", "application"}
	Features     = []string{"mobile", "voice", "text", "video", "main-number", "textphone", "fax", "pager"}
	Relations    = []string{"acquaintance", "agent", "child", "co-resident", "co-worker", "colleague", "contact", "crush", "date", "emergency", "friend", "kin", "me", "met", "muse", "neighbor", "parent", "sibling", "spouse", "sweetheart"}
	Genders      = []string{"animate", "common", "feminine", "inanimate", "masculine", "neuter"}
	NameKinds    = []string{"title", "given", "given2", "surname", "surname2", "credential", "generation"}
	AddressKinds = []string{
		"room", "apartment", "floor", "building", "number", "name", "block", "subdistrict", "district", "locality", "region",
		"postcode", "country", "direction", "landmark", "postOfficeBox",
	}
)

var tagForm = regexp.MustCompile(`^[A-Za-z]{1,8}(-[A-Za-z0-9]{1,8})*$`)

// IsLanguage reports whether s has the form of a language tag.
func IsLanguage(s string) bool { return tagForm.MatchString(s) }

func matching(form *regexp.Regexp, what string) jsschema.Check {
	return func(v any, at string, _ *caltime.Zones) error {
		if s, ok := v.(string); !ok || !form.MatchString(s) {
			return jsschema.Wrong(at, "not "+what)
		}

		return nil
	}
}

func oneOf(values []string) jsschema.Check { return jsschema.OneOf(values...) }

func enum(values []string) jsschema.Check {
	known := oneOf(values)

	return jsschema.Set(func(v any, at string, z *caltime.Zones) error { return known(v, at, z) })
}

var (
	text     = property{Check: jsschema.Text}
	needed   = property{Check: jsschema.Text, Required: true}
	utc      = property{Check: jsschema.UTC}
	pref     = property{Check: jsschema.Number(1, 100)}
	position = property{Check: jsschema.Number(1, 1<<53-1)}
	contexts = property{Check: enum([]string{"private", "work"})}
	language = matching(tagForm, "a language tag")
	script   = property{Check: matching(regexp.MustCompile(`^[A-Za-z]{4}$`), "a script")}
	phonetic = property{Check: oneOf([]string{"ipa", "jyut", "piny"})}
	params   = property{Check: jsschema.MapOf(jsschema.AnyKey, func(any, string, *caltime.Zones) error { return nil })}
)

// object is a type with the properties that the conversion standard adds to
// every one (RFC 9555, section 2.15).
func object(name string, f fields) *schema {
	f["vCardParams"], f["vCardName"] = params, property{Check: jsschema.Filled}

	return &schema{Name: name, Properties: f}
}

func resource(name string, kinds []string, needsKind bool, more fields) *schema {
	f := fields{
		"uri": {Check: jsschema.URI, Required: true}, "mediaType": {Check: jsschema.Filled}, "contexts": contexts, "pref": pref, "label": text,
		"kind": {Check: oneOf(kinds), Required: needsKind},
	}
	for name, p := range more {
		f[name] = p
	}

	return object(name, f)
}

func component(name string, kinds []string) *schema {
	return object(name, fields{"value": needed, "kind": {Check: oneOf(append(slices.Clone(kinds), "separator")), Required: true}, "phonetic": text})
}

func anyOf(names ...string) func(Object, string) error {
	return func(o Object, at string) error {
		for _, name := range names {
			if o[name] != nil {
				return nil
			}
		}

		return jsschema.Wrong(jsschema.Under(at, names[0]), "missing, or another one of "+strings.Join(names, ", "))
	}
}

func with(s *schema, together func(Object, string) error) *schema {
	s.Together = together

	return s
}

var (
	name = with(object("Name", fields{
		"components": component("NameComponent", NameKinds).List(), "isOrdered": {Check: jsschema.Boolean, Standard: false},
		"defaultSeparator": {Check: jsschema.Text, Needs: "components"}, "full": text,
		"sortAs": {Check: jsschema.MapOf(jsschema.AnyKey, jsschema.Text), Needs: "components"}, "phoneticScript": script, "phoneticSystem": phonetic,
	}), func(o Object, at string) error {
		if err := anyOf("full", "components")(o, at); err != nil {
			return err
		}

		if err := components(o, at); err != nil {
			return err
		}

		for _, kind := range jsobj.Keys(o["sortAs"]) {
			if !slices.ContainsFunc(list(o["components"]), func(c Object) bool { return c["kind"] == kind }) {
				return jsschema.Wrong(jsschema.Under(at, "sortAs/"+jsobj.Pointer(kind)), "names no component")
			}
		}

		return nil
	})

	address = with(object("Address", fields{
		"components": component("AddressComponent", AddressKinds).List(), "isOrdered": {Check: jsschema.Boolean, Standard: false},
		"countryCode": {Check: matching(regexp.MustCompile(`^[A-Za-z]{2}$`), "a country code")},
		"coordinates": {Check: matching(regexp.MustCompile(`^geo:\S+$`), "a geo: URI")}, "timeZone": {Check: jsschema.Zone},
		"contexts": {Check: enum([]string{"private", "work", "billing", "delivery"})}, "full": text,
		"defaultSeparator": {Check: jsschema.Text, Needs: "components"}, "pref": pref, "phoneticScript": script, "phoneticSystem": phonetic,
	}), func(o Object, at string) error {
		if err := anyOf("components", "coordinates", "countryCode", "full", "timeZone")(o, at); err != nil {
			return err
		}

		return components(o, at)
	})

	unit = object("OrgUnit", fields{"name": needed, "sortAs": text})

	partial = with(object("PartialDate", fields{
		"year": {Check: jsschema.Number(0, 9999)}, "month": {Check: jsschema.Number(1, 12)},
		"day": {Check: jsschema.Number(1, 31), Needs: "month"}, "calendarScale": {Check: jsschema.Filled},
	}), partialDate)

	timestamp = &schema{Name: "Timestamp", NeedsType: true, Properties: fields{"utc": {Check: jsschema.UTC, Required: true}}}

	anniversary = object("Anniversary", fields{
		"kind": {Check: oneOf([]string{"birth", "death", "wedding"}), Required: true}, "date": {Check: date, Required: true, Inner: partial},
		"place": address.Of(),
	})

	pronouns = object("Pronouns", fields{"pronouns": needed, "contexts": contexts, "pref": pref})

	card = &schema{
		Name: "Card", NeedsType: true, Reserved: map[string]string{"extra": "reserved by the standard"}, Together: whole,
		Properties: fields{
			"version": {Check: jsschema.Only("1.0", Version), Required: true},
			"created": utc, "updated": utc, "kind": {Check: oneOf(Kinds), Standard: "individual"}, "language": {Check: language},
			"members": {Check: jsschema.Set(jsschema.Filled)}, "prodId": {Check: jsschema.Filled}, "uid": {Check: jsschema.Filled},
			"relatedTo": {
				Check: jsschema.MapOf(jsschema.AnyKey, relation.Check), Each: relation,
			},
			"name":      name.Of(),
			"nicknames": object("Nickname", fields{"name": needed, "contexts": contexts, "pref": pref}).Map(),
			"organizations": with(object("Organization", fields{"name": text, "units": unit.List(), "sortAs": text, "contexts": contexts}),
				anyOf("name", "units")).Map(),
			"speakToAs": with(object("SpeakToAs", fields{"grammaticalGender": {Check: oneOf(Genders)}, "pronouns": pronouns.Map()}),
				anyOf("grammaticalGender", "pronouns")).Of(),
			"titles": object("Title", fields{
				"name": needed, "kind": {Check: oneOf([]string{"title", "role"}), Standard: "title"}, "organizationId": {Check: id},
			}).Map(),
			"emails": object("EmailAddress", fields{
				"address": {Check: jsschema.Email, Required: true}, "contexts": contexts, "pref": pref, "label": text,
			}).Map(),
			"onlineServices": with(object("OnlineService", fields{
				"service": text, "uri": {Check: jsschema.URI}, "user": text, "contexts": contexts, "pref": pref, "label": text,
			}), anyOf("uri", "user")).Map(),
			"phones": object("Phone", fields{
				"number": needed, "features": {Check: enum(Features)}, "contexts": contexts, "pref": pref, "label": text,
			}).Map(),
			"preferredLanguages": object("LanguagePref", fields{
				"language": {Check: language, Required: true}, "contexts": contexts, "pref": pref,
			}).Map(),
			"calendars": resource("Calendar", []string{"calendar", "freeBusy"}, true, nil).Map(),
			"schedulingAddresses": object("SchedulingAddress", fields{
				"uri": {Check: jsschema.URI, Required: true}, "contexts": contexts, "pref": pref, "label": text,
			}).Map(),
			"addresses":   address.Map(),
			"cryptoKeys":  resource("CryptoKey", nil, false, nil).Map(),
			"directories": resource("Directory", []string{"directory", "entry"}, true, fields{"listAs": position}).Map(),
			"links":       resource("Link", []string{"contact"}, false, nil).Map(),
			"media": with(resource("Media", []string{"photo", "sound", "logo"}, true, fields{"uri": {Check: jsschema.URI}, "blobId": {Check: id}}),
				anyOf("uri", "blobId")).Map(),
			"localizations": {Check: jsschema.MapOf(IsLanguage, patch)},
			"anniversaries": anniversary.Map(),
			"keywords":      {Check: jsschema.Set(jsschema.Filled)},
			"notes": object("Note", fields{
				"note": needed, "created": utc,
				"author": with(object("Author", fields{"name": text, "uri": {Check: jsschema.URI}}), anyOf("name", "uri")).Of(),
			}).Map(),
			"personalInfo": object("PersonalInfo", fields{
				"kind": {Check: oneOf([]string{"expertise", "hobby", "interest"}), Required: true}, "value": needed,
				"level": {Check: oneOf([]string{"high", "medium", "low"})}, "listAs": position, "label": text,
			}).Map(),
			"vCardProps": {Check: func(v any, at string, _ *caltime.Zones) error {
				if _, ok := v.([]any); !ok {
					return jsschema.Wrong(at, "not a list")
				}

				return nil
			}},
		},
	}

	relation = object("Relation", fields{"relation": {Check: enum(Relations)}})
)

func id(v any, at string, _ *caltime.Zones) error {
	if s, ok := v.(string); !ok || !jsschema.IsID(s) {
		return jsschema.Wrong(at, "not an ID")
	}

	return nil
}

func list(v any) []Object {
	l, _ := v.([]any)

	var all []Object

	for _, e := range l {
		if o, ok := e.(Object); ok {
			all = append(all, o)
		}
	}

	return all
}

// components checks the parts of a name or an address (sections 2.2.1.1 and
// 2.5.1.1).
func components(o Object, at string) error {
	all := list(o["components"])
	real, separator, spoken := false, false, false

	for _, c := range all {
		if c["kind"] == "separator" && separator {
			return jsschema.Wrong(jsschema.Under(at, "components"), "two separators in a row")
		}

		separator = c["kind"] == "separator"
		real, spoken = real || !separator, spoken || c["phonetic"] != nil

		if separator && o["isOrdered"] != true {
			return jsschema.Wrong(jsschema.Under(at, "components"), "a separator needs an order")
		}
	}

	switch {
	case len(all) > 0 && !real:
		return jsschema.Wrong(jsschema.Under(at, "components"), "nothing but separators")
	case o["defaultSeparator"] != nil && o["isOrdered"] != true:
		return jsschema.Wrong(jsschema.Under(at, "defaultSeparator"), "needs an order")
	case spoken && o["phoneticSystem"] == nil && o["phoneticScript"] == nil:
		return jsschema.Wrong(jsschema.Under(at, "phoneticSystem"), "missing, or phoneticScript")
	}

	return nil
}

func partialDate(o Object, at string) error {
	year, hasYear := o["year"].(float64)
	month, hasMonth := o["month"].(float64)
	day, hasDay := o["day"].(float64)

	if !hasYear && !hasDay {
		return jsschema.Wrong(jsschema.Under(at, "year"), "missing, or month and day")
	}

	if !hasYear {
		year = 2000 // a leap year
	}

	if hasMonth && hasDay {
		if t := time.Date(int(year), time.Month(int(month)), int(day), 0, 0, 0, 0, time.UTC); t.Day() != int(day) {
			return jsschema.Wrong(jsschema.Under(at, "day"), "not a day of this month")
		}
	}

	return nil
}

// CheckDate checks the date of an anniversary.
func CheckDate(o Object) error { return date(o, "", nil) }

func date(v any, at string, z *caltime.Zones) error {
	if jsobj.Get(Object{"d": v}, "d", "@type") == timestamp.Name {
		return timestamp.Check(v, at, z)
	}

	return partial.Check(v, at, z)
}

func patch(v any, at string, _ *caltime.Zones) error {
	if _, ok := v.(Object); !ok {
		return jsschema.Wrong(at, "not an object")
	}

	return nil
}

func whole(o Object, at string) error {
	if o["members"] != nil && o["kind"] != "group" {
		return jsschema.Wrong(jsschema.Under(at, "members"), "only a group has members")
	}

	return nil
}

// Validate checks a card with everything in it, in all its languages.
func Validate(o Object, z *caltime.Zones) error {
	if err := jsschema.ValidText(o, ""); err != nil {
		return err
	}

	if err := card.Check(o, "", z); err != nil {
		return err
	}

	base := without(o, "localizations")

	all, _ := o["localizations"].(Object)
	for language, v := range all {
		at := "localizations/" + language

		p, _ := v.(Object)
		for pointer := range p {
			if jsobj.Path(pointer)[0] == "localizations" {
				return jsschema.Wrong(at+"/"+jsobj.Pointer(pointer), "not allowed in a localization")
			}
		}

		one, err := jsobj.Apply(base, p)
		if err != nil {
			return jsschema.Wrong(at, err.Error())
		}

		if err := card.Check(one, "", z); err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
	}

	return nil
}

func without(o Object, name string) Object {
	c := make(Object, len(o))

	for k, v := range o {
		if k != name {
			c[k] = v
		}
	}

	return c
}

// Simplify returns the card without the values that are the default anyway and
// without the type names that go without saying. Two cards that mean the same
// compare as equal then.
func Simplify(o Object) Object {
	o = jsobj.Clone(o)
	card.Simplify(o)

	return o
}
