// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package jscal checks JSCalendar events and calculates their occurrences
// (draft-ietf-calext-jscalendarbis and ARCHITECTURE.md, section 3.4).
package jscal

import (
	"errors"
	"fmt"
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

// Object is a JSCalendar object.
type Object = jsobj.Object

// Version is the version of JSCalendar that events follow.
const Version = "2.0"

// PropertyError names the property that is wrong.
type PropertyError struct {
	Property string // a JSON pointer without the leading slash
	Reason   string
}

func (e *PropertyError) Error() string { return e.Property + ": " + e.Reason }

func wrong(property, reason string) error { return &PropertyError{property, reason} }

type check func(v any, at string, z *caltime.Zones) error

type property struct {
	check    check
	required bool
	standard any    // the default value, nil if none
	needs    string // another property that must be set as well
}

type schema struct {
	name       string // the value of @type
	needsType  bool
	properties map[string]property
}

func text(v any, at string, _ *caltime.Zones) error {
	if _, ok := v.(string); !ok {
		return wrong(at, "not a string")
	}

	return nil
}

func filled(v any, at string, _ *caltime.Zones) error {
	if s, ok := v.(string); !ok || s == "" {
		return wrong(at, "not a string, or empty")
	}

	return nil
}

func boolean(v any, at string, _ *caltime.Zones) error {
	if _, ok := v.(bool); !ok {
		return wrong(at, "not a boolean")
	}

	return nil
}

func number(low, high float64) check {
	return func(v any, at string, _ *caltime.Zones) error {
		if n, ok := v.(float64); !ok || n != math.Trunc(n) || n < low || n > high {
			return wrong(at, "not a whole number in the allowed range")
		}

		return nil
	}
}

var unsigned = number(0, 1<<53-1)

func numbers(low, high float64, negative bool) check {
	return func(v any, at string, _ *caltime.Zones) error {
		return list(v, at, func(v any, at string) error {
			n, ok := v.(float64)
			if negative {
				n = math.Abs(n)
			}

			if !ok || n != math.Trunc(n) || n < low || n > high {
				return wrong(at, "not a whole number in the allowed range")
			}

			return nil
		})
	}
}

func list(v any, at string, each func(v any, at string) error) error {
	l, ok := v.([]any)
	if !ok || len(l) == 0 {
		return wrong(at, "not a list, or empty")
	}

	for i, e := range l {
		if err := each(e, at+"/"+strconv.Itoa(i)); err != nil {
			return err
		}
	}

	return nil
}

func uri(v any, at string, _ *caltime.Zones) error {
	if s, ok := v.(string); !ok || !IsURI(s) {
		return wrong(at, "not a URI")
	}

	return nil
}

// IsURI reports whether s is a URI with a scheme.
func IsURI(s string) bool {
	u, err := url.Parse(s)

	return err == nil && u.Scheme != "" && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f })
}

func email(v any, at string, _ *caltime.Zones) error {
	if s, ok := v.(string); !ok || !IsEmail(s) {
		return wrong(at, "not an email address")
	}

	return nil
}

// IsEmail reports whether s is an address without a name or comments.
func IsEmail(s string) bool {
	a, err := mail.ParseAddress(s)

	return err == nil && a.Name == "" && !strings.ContainsAny(s, "<>()\r\n\t")
}

func local(v any, at string, _ *caltime.Zones) error {
	s, _ := v.(string)
	if _, err := caltime.ParseLocal(s); err != nil {
		return wrong(at, "not a local date and time")
	}

	return nil
}

var utcForm = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d*[1-9])?Z$`)

func utc(v any, at string, _ *caltime.Zones) error {
	s, _ := v.(string)
	if _, err := time.Parse(time.RFC3339, s); err != nil || !utcForm.MatchString(s) {
		return wrong(at, "not a date and time in UTC")
	}

	return nil
}

func duration(signed bool) check {
	return func(v any, at string, _ *caltime.Zones) error {
		s, _ := v.(string)
		if _, err := caltime.ParseDuration(s, signed); err != nil {
			return wrong(at, "not a duration")
		}

		return nil
	}
}

func zone(v any, at string, z *caltime.Zones) error {
	s, _ := v.(string)
	if _, ok := z.Get(s); !ok {
		return wrong(at, "not a time zone of the IANA database")
	}

	return nil
}

// oneOf allows the given values and those of vendors. Values that differ from
// a known one in case only are wrong, others are kept (section 1.7).
func oneOf(values ...string) check {
	return func(v any, at string, _ *caltime.Zones) error {
		s, ok := v.(string)
		if !ok {
			return wrong(at, "not a string")
		}

		if slices.Contains(values, s) || strings.Contains(s, ":") {
			return nil
		}

		return wrong(at, "not a known value")
	}
}

// only is oneOf without values of vendors.
func only(values ...string) check {
	return func(v any, at string, _ *caltime.Zones) error {
		if s, ok := v.(string); !ok || !slices.Contains(values, s) {
			return wrong(at, "not a known value")
		}

		return nil
	}
}

func set(key check) check {
	return func(v any, at string, z *caltime.Zones) error {
		m, ok := v.(Object)
		if !ok {
			return wrong(at, "not a set")
		}

		for k, e := range m {
			at := at + "/" + jsobj.Pointer(k)
			if e != true {
				return wrong(at, "not true")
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

func mapOf(key func(string) bool, value check) check {
	return func(v any, at string, z *caltime.Zones) error {
		m, ok := v.(Object)
		if !ok {
			return wrong(at, "not an object")
		}

		for k, e := range m {
			at := at + "/" + jsobj.Pointer(k)
			if !key(k) {
				return wrong(at, "not a valid key")
			}

			if err := value(e, at, z); err != nil {
				return err
			}
		}

		return nil
	}
}

func anyKey(s string) bool { return s != "" }

func (s *schema) check(v any, at string, z *caltime.Zones) error {
	o, ok := v.(Object)
	if !ok {
		return wrong(at, "not an object")
	}

	if t, ok := o["@type"]; ok && t != s.name || !ok && s.needsType {
		return wrong(under(at, "@type"), "not "+s.name)
	}

	for name, v := range o {
		if err := s.one(o, name, v, at, z); err != nil {
			return err
		}
	}

	for name, p := range s.properties {
		if _, ok := o[name]; p.required && !ok {
			return wrong(under(at, name), "missing")
		}
	}

	return nil
}

func (s *schema) one(o Object, name string, v any, at string, z *caltime.Zones) error {
	here := under(at, jsobj.Pointer(name))

	p, known := s.properties[name]
	if !known {
		if name == "@type" {
			return nil
		}

		return s.unknown(name, here)
	}

	if err := p.check(v, here, z); err != nil {
		return err
	}

	if _, ok := o[p.needs]; p.needs != "" && !ok {
		return wrong(under(at, p.needs), "missing, "+name+" needs it")
	}

	return nil
}

var (
	plainName  = regexp.MustCompile(`^[A-Za-z0-9@]+$`)
	vendorName = regexp.MustCompile(`^[^\x00-\x20"/~:]+:[^\x00-\x08\x0a-\x1f\x7f"/~]+$`)
)

// unknown checks the name of a property that this schema does not have. The
// property is kept (sections 1.7.4 and 1.8.1).
func (s *schema) unknown(name, at string) error {
	switch {
	case vendorName.MatchString(name):
		return nil
	case !plainName.MatchString(name):
		return wrong(at, "not a valid name of a property")
	case name == "excluded":
		return wrong(at, "only allowed to exclude an occurrence")
	}

	for known := range s.properties {
		if strings.EqualFold(known, name) {
			return wrong(at, "differs from "+known+" in case only")
		}
	}

	return nil
}

func under(at, name string) string {
	if at == "" {
		return name
	}

	return at + "/" + name
}

func contentType(v any, at string, _ *caltime.Zones) error {
	if s, ok := v.(string); !ok || !strings.HasPrefix(strings.ToLower(s), "text/") {
		return wrong(at, "not a media type for text")
	}

	return nil
}

var months = regexp.MustCompile(`^([1-9]|1[0-2])$`)

func month(v any, at string, _ *caltime.Zones) error {
	return list(v, at, func(v any, at string) error {
		if s, ok := v.(string); !ok || !months.MatchString(s) {
			return wrong(at, "not a month")
		}

		return nil
	})
}

var (
	weekday = only("mo", "tu", "we", "th", "fr", "sa", "su")

	nday = &schema{name: "NDay", properties: map[string]property{
		"day": {check: weekday, required: true},
		"nthOfPeriod": {check: func(v any, at string, _ *caltime.Zones) error {
			if n, ok := v.(float64); !ok || n != math.Trunc(n) || n == 0 || math.Abs(n) > 366 {
				return wrong(at, "not a whole number in the allowed range")
			}

			return nil
		}},
	}}

	rule = &schema{name: "RecurrenceRule", properties: map[string]property{
		"frequency":      {check: only("yearly", "monthly", "weekly", "daily", "hourly", "minutely", "secondly"), required: true},
		"interval":       {check: number(1, 1_000_000), standard: 1.0},
		"rscale":         {check: only("gregorian"), standard: "gregorian"},
		"skip":           {check: only("omit", "backward", "forward"), standard: "omit"},
		"firstDayOfWeek": {check: weekday, standard: "mo"},
		"byDay": {check: func(v any, at string, z *caltime.Zones) error {
			return list(v, at, func(v any, at string) error { return nday.check(v, at, z) })
		}},
		"byMonth":       {check: month},
		"byMonthDay":    {check: numbers(1, 31, true)},
		"byYearDay":     {check: numbers(1, 366, true)},
		"byWeekNo":      {check: numbers(1, 53, true)},
		"byHour":        {check: numbers(0, 23, false)},
		"byMinute":      {check: numbers(0, 59, false)},
		"bySecond":      {check: numbers(0, 60, false)},
		"bySetPosition": {check: numbers(1, 366*86400, true)},
		"count":         {check: number(1, 1<<31)},
		"until":         {check: local},
	}}

	relation = &schema{name: "Relation", properties: map[string]property{
		"relation": {check: set(filled)},
	}}

	link = &schema{name: "Link", properties: map[string]property{
		"href":        {check: uri, required: true},
		"contentType": {check: filled},
		"size":        {check: unsigned},
		"rel":         {check: filled, standard: "enclosure"},
		"display":     {check: set(filled), needs: "rel"},
		"title":       {check: text},
	}}

	links = property{check: mapOf(IsID, link.check)}

	place = &schema{name: "Location", properties: map[string]property{
		"name":          {check: text, standard: ""},
		"locationTypes": {check: set(filled)},
		"coordinates": {check: func(v any, at string, _ *caltime.Zones) error {
			if s, ok := v.(string); !ok || !strings.HasPrefix(s, "geo:") {
				return wrong(at, "not a geo: URI")
			}

			return nil
		}},
		"links": links,
	}}

	virtual = &schema{name: "VirtualLocation", properties: map[string]property{
		"name":     {check: text, standard: ""},
		"uri":      {check: uri, required: true},
		"features": {check: set(filled)},
	}}

	participant = &schema{name: "Participant", properties: map[string]property{
		"name":                   {check: text},
		"email":                  {check: email, needs: "calendarAddress"},
		"description":            {check: text},
		"descriptionContentType": {check: contentType, needs: "description"},
		"calendarAddress":        {check: uri},
		"kind":                   {check: oneOf("individual", "group", "location", "resource"), needs: "calendarAddress"},
		"role":                   {check: oneOf("chair", "required", "optional", "informational"), needs: "calendarAddress", standard: "required"},
		"isOwner":                {check: boolean, needs: "calendarAddress", standard: false},
		"participationStatus": {check: oneOf("needs-action", "accepted", "declined", "tentative", "delegated"),
			needs: "calendarAddress", standard: "needs-action"},
		"expectReply":   {check: boolean, needs: "calendarAddress", standard: false},
		"sentBy":        {check: email, needs: "calendarAddress"},
		"delegatedTo":   {check: set(uri), needs: "calendarAddress"},
		"delegatedFrom": {check: set(uri), needs: "calendarAddress"},
		"memberOf":      {check: set(uri), needs: "calendarAddress"},
		"links":         links,
	}}

	offsetTrigger = &schema{name: "OffsetTrigger", properties: map[string]property{
		"offset":     {check: duration(true), required: true},
		"relativeTo": {check: only("start", "end"), standard: "start"},
	}}

	absoluteTrigger = &schema{name: "AbsoluteTrigger", needsType: true, properties: map[string]property{
		"when": {check: utc, required: true},
	}}

	alert = &schema{name: "Alert", properties: map[string]property{
		"trigger":      {check: trigger, required: true},
		"acknowledged": {check: utc},
		"relatedTo":    {check: mapOf(IsID, relation.check)},
		"action":       {check: oneOf("display", "email"), standard: "display"},
	}}

	event = &schema{name: "Event", needsType: true, properties: map[string]property{
		"uid":                      {check: filled, required: true},
		"version":                  {check: only(Version)},
		"relatedTo":                {check: mapOf(anyKey, relation.check)},
		"prodId":                   {check: text},
		"created":                  {check: utc},
		"updated":                  {check: utc, required: true},
		"sequence":                 {check: unsigned, standard: 0.0},
		"method":                   {check: filled},
		"title":                    {check: text, standard: ""},
		"description":              {check: text, standard: ""},
		"descriptionContentType":   {check: contentType, standard: "text/plain"},
		"showWithoutTime":          {check: boolean, standard: false},
		"locations":                {check: mapOf(IsID, place.check)},
		"mainLocationId":           {check: filled, needs: "locations"},
		"virtualLocations":         {check: mapOf(IsID, virtual.check)},
		"links":                    links,
		"locale":                   {check: filled},
		"keywords":                 {check: set(filled)},
		"categories":               {check: set(uri)},
		"color":                    {check: filled},
		"recurrenceId":             {check: local},
		"recurrenceIdTimeZone":     {check: zone, needs: "recurrenceId"},
		"recurrenceRule":           {check: rule.check},
		"recurrenceOverrides":      {check: overrides},
		"priority":                 {check: number(0, 9), standard: 0.0},
		"freeBusyStatus":           {check: oneOf("free", "busy"), standard: "busy"},
		"privacy":                  {check: oneOf("public", "private", "secret"), standard: "public"},
		"organizerCalendarAddress": {check: uri},
		"sentBy":                   {check: email, needs: "organizerCalendarAddress"},
		"participants":             {check: mapOf(IsID, participant.check)},
		"alerts":                   {check: mapOf(IsID, alert.check)},
		"start":                    {check: local, required: true},
		"timeZone":                 {check: zone},
		"duration":                 {check: duration(false), standard: "PT0S"},
		"endTimeZone":              {check: zone, needs: "timeZone"},
		"status":                   {check: oneOf("confirmed", "cancelled", "tentative"), standard: "confirmed"},
	}}
)

// trigger keeps triggers of a type that it does not know.
func trigger(v any, at string, z *caltime.Zones) error {
	switch t := jsobj.Get(Object{"t": v}, "t", "@type"); t {
	case nil, offsetTrigger.name:
		return offsetTrigger.check(v, at, z)
	case absoluteTrigger.name:
		return absoluteTrigger.check(v, at, z)
	default:
		return text(t, at+"/@type", z)
	}
}

// fixed are the properties that all occurrences share. No patch may name them.
var fixed = []string{
	"@type", "method", "organizerCalendarAddress", "privacy", "prodId", "recurrenceId", "recurrenceIdTimeZone",
	"sentBy", "uid", "version",
}

// Patchable reports whether an occurrence may differ in what pointer names
// (section 3.3.4).
func Patchable(pointer string) bool {
	path := jsobj.Path(pointer)

	return !slices.Contains(fixed, pointer) && path[0] != "recurrenceOverrides" && path[0] != "recurrenceRule" &&
		(len(path) != 3 || path[0] != "participants" || path[2] != "calendarAddress")
}

func overrides(v any, at string, _ *caltime.Zones) error {
	m, ok := v.(Object)
	if !ok {
		return wrong(at, "not an object")
	}

	for id, v := range m {
		at := at + "/" + id

		if _, err := caltime.ParseLocal(id); err != nil {
			return wrong(at, "not a local date and time")
		}

		patch, ok := v.(Object)
		if !ok {
			return wrong(at, "not an object")
		}

		if x, ok := patch["excluded"]; ok && (x != true || len(patch) != 1) {
			return wrong(at, "more than an exclusion")
		}

		for p := range patch {
			if !Patchable(p) {
				return wrong(at+"/"+jsobj.Pointer(p), "the same for all occurrences")
			}
		}
	}

	return nil
}

// Validate checks an event with everything in it, and each occurrence that
// differs.
func Validate(e Object, z *caltime.Zones) error {
	if err := validText(e, ""); err != nil {
		return err
	}

	if err := event.check(e, "", z); err != nil {
		return err
	}

	if err := together(e); err != nil {
		return err
	}

	all, _ := e["recurrenceOverrides"].(Object)
	for id, v := range all {
		patch, _ := v.(Object)
		if len(patch) == 0 || excluded(patch) {
			continue
		}

		at := "recurrenceOverrides/" + id

		one, err := occurrence(e, id, patch)
		if err != nil {
			return wrong(at, err.Error())
		}

		if err := errors.Join(event.check(one, at, z), together(one)); err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
	}

	return nil
}

// together checks what depends on more than one property.
func together(e Object) error {
	if e["recurrenceId"] != nil && (e["recurrenceRule"] != nil || e["recurrenceOverrides"] != nil) {
		return wrong("recurrenceId", "not allowed together with a recurrence")
	}

	if r, ok := e["recurrenceRule"].(Object); ok {
		if r["count"] != nil && r["until"] != nil {
			return wrong("recurrenceRule/until", "not allowed together with count")
		}
	}

	if start, _ := e["start"].(string); start != "" {
		if l, err := caltime.ParseLocal(start); err != nil || !l.InRange() {
			return wrong("start", "outside of the years this server supports")
		}
	}

	addressed := false

	all, _ := e["participants"].(Object)
	for _, p := range all {
		addressed = addressed || jsobj.Get(Object{"p": p}, "p", "calendarAddress") != nil
	}

	if _, organized := e["organizerCalendarAddress"]; organized != addressed {
		return wrong("organizerCalendarAddress", "must be set if and only if a participant has a calendar address")
	}

	if id, ok := e["mainLocationId"].(string); ok && jsobj.Get(e, "locations", id) == nil {
		return wrong("mainLocationId", "names no location")
	}

	return nil
}

// validText refuses what PostgreSQL and iCalendar cannot hold.
func validText(v any, at string) error {
	switch v := v.(type) {
	case string:
		if strings.ContainsRune(v, 0) || !utf8.ValidString(v) {
			return wrong(at, "contains a character that is not allowed")
		}
	case []any:
		for i, e := range v {
			if err := validText(e, under(at, strconv.Itoa(i))); err != nil {
				return err
			}
		}
	case Object:
		for k, e := range v {
			here := under(at, jsobj.Pointer(k))
			if err := errors.Join(validText(k, here), validText(e, here)); err != nil {
				return err
			}
		}
	}

	return nil
}

// Simplify returns e without the values that are the default anyway and without
// the type names that go without saying. Two events that mean the same
// compare as equal then.
func Simplify(e Object) Object {
	e = jsobj.Clone(e)
	simplify(e, event)

	return e
}

// SimplifyParticipant is Simplify for a participant.
func SimplifyParticipant(o Object) Object {
	o = jsobj.Clone(o)
	simplify(o, participant)

	return o
}

var nested = map[string]*schema{
	"locations": place, "virtualLocations": virtual, "links": link, "participants": participant, "alerts": alert, "relatedTo": relation,
}

func simplify(o Object, s *schema) {
	if !s.needsType {
		delete(o, "@type")
	}

	for name, p := range s.properties {
		if p.standard != nil && o[name] == p.standard {
			delete(o, name)
		}
	}

	for name, s := range nested {
		all, _ := o[name].(Object)
		for _, v := range all {
			if inner, ok := v.(Object); ok {
				simplify(inner, s)
			}
		}
	}

	if r, ok := o["recurrenceRule"].(Object); ok {
		simplify(r, rule)

		days, _ := r["byDay"].([]any)
		for _, d := range days {
			if d, ok := d.(Object); ok {
				delete(d, "@type")
			}
		}
	}

	if t, ok := o["trigger"].(Object); ok && (t["@type"] == nil || t["@type"] == offsetTrigger.name) {
		simplify(t, offsetTrigger)
	}
}
