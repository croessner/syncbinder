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
	"time"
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
	Standard any    // the default value, nil if none
	Needs    string // another property that must be set as well
}

// Schema is a known type of object.
type Schema struct {
	Name       string // the value of @type
	NeedsType  bool
	Properties map[string]Property
	Reserved   map[string]string // names that must not occur, and why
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

var utcForm = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d*[1-9])?Z$`)

// UTC is a UTCDateTime.
func UTC(v any, at string, _ *caltime.Zones) error {
	s, _ := v.(string)
	if _, err := time.Parse(time.RFC3339, s); err != nil || !utcForm.MatchString(s) {
		return Wrong(at, "not a date and time in UTC")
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

	for name, v := range o {
		if err := s.one(o, name, v, at, z); err != nil {
			return err
		}
	}

	for name, p := range s.Properties {
		if _, ok := o[name]; p.Required && !ok {
			return Wrong(Under(at, name), "missing")
		}
	}

	return nil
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
	vendorName = regexp.MustCompile(`^[^\x00-\x20"/~:]+:[^\x00-\x08\x0a-\x1f\x7f"/~]+$`)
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

// ValidText refuses what PostgreSQL and iCalendar cannot hold.
func ValidText(v any, at string) error {
	switch v := v.(type) {
	case string:
		if strings.ContainsRune(v, 0) || !utf8.ValidString(v) {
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
