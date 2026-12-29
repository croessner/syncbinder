// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package jsschema checks JSON objects as JSCalendar and JSContact define them:
// known properties by their type, unknown ones only by their name.
package jsschema

import (
	"errors"
	"math"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/jsobj"
)

// Object is a JSON object.
type Object = jsobj.Object

// PropertyError names the property that is wrong.
type PropertyError struct {
	Property string // a JSON pointer without the leading slash
	Reason   string
}

func (e *PropertyError) Error() string { return e.Property + ": " + e.Reason }

// Wrong is a PropertyError.
func Wrong(Property, reason string) error { return &PropertyError{Property, reason} }

// Check checks a value and names the place where it stands.
type Check func(v any, at string, z *caltime.Zones) error

// Property is a known property.
type Property struct {
	Check    Check
	Required bool
	Standard any     // the default value, nil if none
	Needs    string  // another property that must be set as well
	Inner    *Schema // the type of the value, for Simplify
	Each     *Schema // the type of the values in the object or list, for Simplify
}

// Schema is a known type of object.
type Schema struct {
	Name       string // the value of @type
	NeedsType  bool
	Properties map[string]Property
	Reserved   map[string]string               // names that must not occur, and why
	Together   func(o Object, at string) error // checks what depends on several properties
}

// Text is a string.
func Text(v any, at string, _ *caltime.Zones) error {
	if _, ok := v.(string); !ok {
		return Wrong(at, "not a string")
	}

	return nil
}

// Filled is a string that is not empty.
func Filled(v any, at string, _ *caltime.Zones) error {
	if s, ok := v.(string); !ok || s == "" {
		return Wrong(at, "not a string, or empty")
	}

	return nil
}

// Boolean is true or false.
func Boolean(v any, at string, _ *caltime.Zones) error {
	if _, ok := v.(bool); !ok {
		return Wrong(at, "not a boolean")
	}

	return nil
}

// Number is a whole number from low to high.
func Number(low, high float64) Check {
	return func(v any, at string, _ *caltime.Zones) error {
		if n, ok := v.(float64); !ok || n != math.Trunc(n) || n < low || n > high {
			return Wrong(at, "not a whole number in the allowed range")
		}

		return nil
	}
}

// Unsigned is a whole number that is not negative.
var Unsigned = Number(0, 1<<53-1)

// Numbers is a list of whole numbers from low to high, or of their negatives.
func Numbers(low, high float64, negative bool) Check {
	return func(v any, at string, _ *caltime.Zones) error {
		return List(v, at, func(v any, at string) error {
			n, ok := v.(float64)
			if negative {
				n = math.Abs(n)
			}

			if !ok || n != math.Trunc(n) || n < low || n > high {
				return Wrong(at, "not a whole number in the allowed range")
			}

			return nil
		})
	}
}

// List checks each element of a list that is not empty.
func List(v any, at string, each func(v any, at string) error) error {
	l, ok := v.([]any)
	if !ok || len(l) == 0 {
		return Wrong(at, "not a list, or empty")
	}

	for i, e := range l {
		if err := each(e, at+"/"+strconv.Itoa(i)); err != nil {
			return err
		}
	}

	return nil
}

// URI is a URI with a scheme.
func URI(v any, at string, _ *caltime.Zones) error {
	if s, ok := v.(string); !ok || !IsURI(s) {
		return Wrong(at, "not a URI")
	}

	return nil
}

// IsURI reports whether s is a URI with a scheme.
func IsURI(s string) bool {
	u, err := url.Parse(s)

	return err == nil && u.Scheme != "" && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f })
}

// Email is an address without a name.
func Email(v any, at string, _ *caltime.Zones) error {
	if s, ok := v.(string); !ok || !IsEmail(s) {
		return Wrong(at, "not an email address")
	}

	return nil
}

// IsEmail reports whether s is an address without a name or comments.
func IsEmail(s string) bool {
	a, err := mail.ParseAddress(s)

	return err == nil && a.Name == "" && !strings.ContainsAny(s, "<>()\r\n\t")
}

// Local is a LocalDateTime.
func Local(v any, at string, _ *caltime.Zones) error {
	s, _ := v.(string)
	if _, err := caltime.ParseLocal(s); err != nil {
		return Wrong(at, "not a local date and time")
	}

	return nil
}

// UTC is a UTCDateTime of JSContact, which may have a fraction of a second.
func UTC(v any, at string, _ *caltime.Zones) error {
	s, _ := v.(string)
	if _, err := caltime.ParseUTC(s); err != nil {
		return Wrong(at, "not a date and time in UTC")
	}

	return nil
}

// UTCSeconds is a UTCDateTime of JSCalendar, which has none.
func UTCSeconds(v any, at string, _ *caltime.Zones) error {
	s, _ := v.(string)
	if _, err := caltime.ParseUTCSeconds(s); err != nil {
		return Wrong(at, "not a date and time in UTC without a fraction")
	}

	return nil
}

// Zone is the name of a time zone.
func Zone(v any, at string, z *caltime.Zones) error {
	s, _ := v.(string)
	if _, ok := z.Get(s); !ok {
		return Wrong(at, "not a time zone of the IANA database")
	}

	return nil
}

// OneOf allows the given values and those of vendors.
func OneOf(values ...string) Check {
	return func(v any, at string, _ *caltime.Zones) error {
		s, ok := v.(string)
		if !ok {
			return Wrong(at, "not a string")
		}

		if slices.Contains(values, s) || strings.Contains(s, ":") {
			return nil
		}

		return Wrong(at, "not a known value")
	}
}

// Only is OneOf without values of vendors.
func Only(values ...string) Check {
	return func(v any, at string, _ *caltime.Zones) error {
		if s, ok := v.(string); !ok || !slices.Contains(values, s) {
			return Wrong(at, "not a known value")
		}

		return nil
	}
}

// Set is an object whose keys pass the check and whose values are true.
func Set(key Check) Check {
	return func(v any, at string, z *caltime.Zones) error {
		m, ok := v.(Object)
		if !ok {
			return Wrong(at, "not a set")
		}

		for k, e := range m {
			at := at + "/" + jsobj.Pointer(k)
			if e != true {
				return Wrong(at, "not true")
			}

			if err := key(k, at, z); err != nil {
				return err
			}
		}

		return nil
	}
}

var languageForm = regexp.MustCompile(`(?i)^(([a-z]{2,3}(-[a-z]{3}){0,3}|[a-z]{4}|[a-z]{5,8})(-[a-z]{4})?(-([a-z]{2}|\d{3}))?(-([a-z0-9]{5,8}|\d[a-z0-9]{3}))*` +
	`(-[0-9a-wy-z](-[a-z0-9]{2,8})+)*(-x(-[a-z0-9]{1,8})+)?|x(-[a-z0-9]{1,8})+|` +
	`en-GB-oed|i-(ami|bnn|default|enochian|hak|klingon|lux|mingo|navajo|pwn|tao|tay|tsu)|sgn-(BE-FR|BE-NL|CH-DE))$`)

// IsLanguage reports whether s has the form of a language tag (RFC 5646,
// section 2.1).
func IsLanguage(s string) bool { return languageForm.MatchString(s) }

// Language is a language tag.
func Language(v any, at string, _ *caltime.Zones) error {
	if s, ok := v.(string); !ok || !IsLanguage(s) {
		return Wrong(at, "not a language tag")
	}

	return nil
}

var geoForm = regexp.MustCompile(`(?i)^geo:(-?\d+(?:\.\d+)?),(-?\d+(?:\.\d+)?)(?:,-?\d+(?:\.\d+)?)?(?:;crs=([a-z0-9-]+))?(?:;u=\d+(?:\.\d+)?)?` +
	`(?:;[a-z0-9-]+(?:=(?:[a-z0-9\[\]:&+$_.!~*'()-]|%[0-9a-f]{2})+)?)*$`)

// IsGeo reports whether s is a geo: URI (RFC 5870, section 3.3).
func IsGeo(s string) bool {
	m := geoForm.FindStringSubmatch(s)
	if m == nil {
		return false
	}

	latitude, _ := strconv.ParseFloat(m[1], 64)
	longitude, _ := strconv.ParseFloat(m[2], 64)

	return m[3] != "" && !strings.EqualFold(m[3], "wgs84") || math.Abs(latitude) <= 90 && math.Abs(longitude) <= 180
}

// Geo is a geo: URI.
func Geo(v any, at string, _ *caltime.Zones) error {
	if s, ok := v.(string); !ok || !IsGeo(s) {
		return Wrong(at, "not a geo: URI")
	}

	return nil
}

var uuidForm = regexp.MustCompile(`(?i)^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// IsUUID reports whether s has the form of a UUID.
func IsUUID(s string) bool { return uuidForm.MatchString(s) }

var idForm = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)

// IsID reports whether s has the form of an Id (section 1.5.1).
func IsID(s string) bool { return idForm.MatchString(s) }

// MapOf is an object with the given kind of keys and values.
func MapOf(key func(string) bool, value Check) Check {
	return func(v any, at string, z *caltime.Zones) error {
		m, ok := v.(Object)
		if !ok {
			return Wrong(at, "not an object")
		}

		for k, e := range m {
			at := at + "/" + jsobj.Pointer(k)
			if !key(k) {
				return Wrong(at, "not a valid key")
			}

			if err := value(e, at, z); err != nil {
				return err
			}
		}

		return nil
	}
}

// AnyKey allows all keys but the empty one.
func AnyKey(s string) bool { return s != "" }

// Check checks an object of this type.
func (s *Schema) Check(v any, at string, z *caltime.Zones) error {
	o, ok := v.(Object)
	if !ok {
		return Wrong(at, "not an object")
	}

	if t, ok := o["@type"]; ok && t != s.Name || !ok && s.NeedsType {
		return Wrong(Under(at, "@type"), "not "+s.Name)
	}

	for _, name := range jsobj.Keys(o) {
		if err := s.one(o, name, o[name], at, z); err != nil {
			return err
		}
	}

	for name, p := range s.Properties {
		if _, ok := o[name]; p.Required && !ok {
			return Wrong(Under(at, name), "missing")
		}
	}

	if s.Together != nil {
		return s.Together(o, at)
	}

	return nil
}

// Simplify removes the values that are the default anyway and the type names
// that go without saying.
func (s *Schema) Simplify(o Object) {
	if !s.NeedsType && o["@type"] == s.Name {
		delete(o, "@type")
	}

	for name, p := range s.Properties {
		if p.Standard != nil && o[name] == p.Standard {
			delete(o, name)
		}

		if inner, ok := o[name].(Object); ok && p.Inner != nil {
			p.Inner.Simplify(inner)
		}

		if p.Each != nil {
			for _, v := range values(o[name]) {
				if inner, ok := v.(Object); ok {
					p.Each.Simplify(inner)
				}
			}
		}
	}
}

func values(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}

	o, _ := v.(Object)
	all := make([]any, 0, len(o))

	for _, v := range o {
		all = append(all, v)
	}

	return all
}

// Of is a property that holds an object of this type.
func (s *Schema) Of() Property { return Property{Check: s.Check, Inner: s} }

// Map is a property that holds objects of this type under IDs.
func (s *Schema) Map() Property { return Property{Check: MapOf(IsID, s.Check), Each: s} }

// List is a property that holds a list of objects of this type.
func (s *Schema) List() Property {
	return Property{Each: s, Check: func(v any, at string, z *caltime.Zones) error {
		return List(v, at, func(v any, at string) error { return s.Check(v, at, z) })
	}}
}

func (s *Schema) one(o Object, name string, v any, at string, z *caltime.Zones) error {
	here := Under(at, jsobj.Pointer(name))

	p, known := s.Properties[name]
	if !known {
		if name == "@type" {
			return nil
		}

		return s.unknown(name, here)
	}

	if err := p.Check(v, here, z); err != nil {
		return err
	}

	if _, ok := o[p.Needs]; p.Needs != "" && !ok {
		return Wrong(Under(at, p.Needs), "missing, "+name+" needs it")
	}

	return nil
}

var (
	plainName  = regexp.MustCompile(`^[A-Za-z0-9@]+$`)
	vendorName = regexp.MustCompile(`^[A-Za-z0-9.\-\x{80}-\x{10ffff}]+:[^\x00-\x08\x0a-\x1f\x7f"/~]+$`)
)

// unknown checks the name of a property that this schema does not have. The
// property is kept (sections 1.7.4 and 1.8.1).
func (s *Schema) unknown(name, at string) error {
	switch {
	case vendorName.MatchString(name):
		return nil
	case !plainName.MatchString(name):
		return Wrong(at, "not a valid name of a property")
	case s.Reserved[name] != "":
		return Wrong(at, s.Reserved[name])
	}

	for known := range s.Properties {
		if strings.EqualFold(known, name) {
			return Wrong(at, "differs from "+known+" in case only")
		}
	}

	return nil
}

// Under is the pointer to name in the object at the pointer at.
func Under(at, name string) string {
	if at == "" {
		return name
	}

	return at + "/" + name
}

// NoCharacter reports whether Unicode reserves a code point for ever, so that
// I-JSON forbids it (RFC 7493, section 2.1).
func NoCharacter(r rune) bool { return r&0xFFFE == 0xFFFE || r >= 0xFDD0 && r <= 0xFDEF }

// ValidText refuses what PostgreSQL and iCalendar cannot hold.
func ValidText(v any, at string) error {
	switch v := v.(type) {
	case string:
		if strings.ContainsRune(v, 0) || !utf8.ValidString(v) || strings.ContainsFunc(v, NoCharacter) {
			return Wrong(at, "contains a character that is not allowed")
		}
	case []any:
		for i, e := range v {
			if err := ValidText(e, Under(at, strconv.Itoa(i))); err != nil {
				return err
			}
		}
	case Object:
		for k, e := range v {
			here := Under(at, jsobj.Pointer(k))
			if err := errors.Join(ValidText(k, here), ValidText(e, here)); err != nil {
				return err
			}
		}
	}

	return nil
}
