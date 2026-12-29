// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package jscal checks JSCalendar events and tasks and calculates their occurrences
// (draft-ietf-calext-jscalendarbis and ARCHITECTURE.md, section 3.4).
package jscal

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/jsschema"
)

// Object is a JSCalendar object.
type Object = jsobj.Object

// Version is the version of JSCalendar that events follow.
const Version = "2.0"

func duration(signed bool) jsschema.Check {
	return func(v any, at string, _ *caltime.Zones) error {
		s, _ := v.(string)
		if _, err := caltime.ParseDuration(s, signed); err != nil {
			return jsschema.Wrong(at, "not a duration")
		}

		return nil
	}
}

func contentType(v any, at string, _ *caltime.Zones) error {
	if s, ok := v.(string); !ok || !strings.HasPrefix(strings.ToLower(s), "text/") {
		return jsschema.Wrong(at, "not a media type for text")
	}

	return nil
}

var months = regexp.MustCompile(`^([1-9]|1[0-2])$`)

func month(v any, at string, _ *caltime.Zones) error {
	return jsschema.List(v, at, func(v any, at string) error {
		if s, ok := v.(string); !ok || !months.MatchString(s) {
			return jsschema.Wrong(at, "not a month")
		}

		return nil
	})
}

var (
	weekday = jsschema.Only("mo", "tu", "we", "th", "fr", "sa", "su")

	nday = &jsschema.Schema{Name: "NDay", Properties: map[string]jsschema.Property{
		"day": {Check: weekday, Required: true},
		"nthOfPeriod": {Check: func(v any, at string, _ *caltime.Zones) error {
			if n, ok := v.(float64); !ok || n != math.Trunc(n) || n == 0 || math.Abs(n) > 366 {
				return jsschema.Wrong(at, "not a whole number in the allowed range")
			}

			return nil
		}},
	}}

	rule = &jsschema.Schema{Name: "RecurrenceRule", Properties: map[string]jsschema.Property{
		"frequency":      {Check: jsschema.Only("yearly", "monthly", "weekly", "daily", "hourly", "minutely", "secondly"), Required: true},
		"interval":       {Check: jsschema.Number(1, 1_000_000), Standard: 1.0},
		"rscale":         {Check: jsschema.Only("gregorian"), Standard: "gregorian"},
		"skip":           {Check: jsschema.Only("omit", "backward", "forward"), Standard: "omit"},
		"firstDayOfWeek": {Check: weekday, Standard: "mo"},
		"byDay": {Check: func(v any, at string, z *caltime.Zones) error {
			return jsschema.List(v, at, func(v any, at string) error { return nday.Check(v, at, z) })
		}},
		"byMonth":       {Check: month},
		"byMonthDay":    {Check: jsschema.Numbers(1, 31, true)},
		"byYearDay":     {Check: jsschema.Numbers(1, 366, true)},
		"byWeekNo":      {Check: jsschema.Numbers(1, 53, true)},
		"byHour":        {Check: jsschema.Numbers(0, 23, false)},
		"byMinute":      {Check: jsschema.Numbers(0, 59, false)},
		"bySecond":      {Check: jsschema.Numbers(0, 60, false)},
		"bySetPosition": {Check: jsschema.Numbers(1, 366*86400, true)},
		"count":         {Check: jsschema.Number(1, 1<<31)},
		"until":         {Check: jsschema.Local},
	}}

	relation = &jsschema.Schema{Name: "Relation", Properties: map[string]jsschema.Property{
		"relation": {Check: jsschema.Set(jsschema.Filled)},
	}}

	link = &jsschema.Schema{Name: "Link", Properties: map[string]jsschema.Property{
		"href":        {Check: jsschema.URI},
		"blobId":      {Check: jsschema.Filled}, // JMAP for Calendars, section 5.3
		"contentType": {Check: jsschema.Filled},
		"size":        {Check: jsschema.Unsigned},
		"rel":         {Check: jsschema.Filled, Standard: "enclosure"},
		"display":     {Check: jsschema.Set(jsschema.Filled), Needs: "rel"},
		"title":       {Check: jsschema.Text},
	}, Together: func(o Object, at string) error {
		if o["href"] == nil && o["blobId"] == nil {
			return jsschema.Wrong(jsschema.Under(at, "href"), "missing")
		}

		return nil
	}}

	links = jsschema.Property{Check: jsschema.MapOf(jsschema.IsID, link.Check)}

	place = &jsschema.Schema{Name: "Location", Properties: map[string]jsschema.Property{
		"name":          {Check: jsschema.Text, Standard: ""},
		"locationTypes": {Check: jsschema.Set(jsschema.Filled)},
		"coordinates": {Check: func(v any, at string, _ *caltime.Zones) error {
			if s, ok := v.(string); !ok || !strings.HasPrefix(s, "geo:") {
				return jsschema.Wrong(at, "not a geo: URI")
			}

			return nil
		}},
		"links": links,
	}}

	virtual = &jsschema.Schema{Name: "VirtualLocation", Properties: map[string]jsschema.Property{
		"name":     {Check: jsschema.Text, Standard: ""},
		"uri":      {Check: jsschema.URI, Required: true},
		"features": {Check: jsschema.Set(jsschema.Filled)},
	}}

	participant = &jsschema.Schema{Name: "Participant", Properties: map[string]jsschema.Property{
		"name":                   {Check: jsschema.Text},
		"email":                  {Check: jsschema.Email, Needs: "calendarAddress"},
		"description":            {Check: jsschema.Text},
		"descriptionContentType": {Check: contentType, Needs: "description"},
		"calendarAddress":        {Check: jsschema.URI},
		"kind":                   {Check: jsschema.OneOf("individual", "group", "location", "resource"), Needs: "calendarAddress"},
		"role":                   {Check: jsschema.OneOf("chair", "required", "optional", "informational"), Needs: "calendarAddress", Standard: "required"},
		"isOwner":                {Check: jsschema.Boolean, Needs: "calendarAddress", Standard: false},
		"participationStatus": {Check: jsschema.OneOf("needs-action", "accepted", "declined", "tentative", "delegated"),
			Needs: "calendarAddress", Standard: "needs-action"},
		"expectReply":   {Check: jsschema.Boolean, Needs: "calendarAddress", Standard: false},
		"sentBy":        {Check: jsschema.Email, Needs: "calendarAddress"},
		"delegatedTo":   {Check: jsschema.Set(jsschema.URI), Needs: "calendarAddress"},
		"delegatedFrom": {Check: jsschema.Set(jsschema.URI), Needs: "calendarAddress"},
		"memberOf":      {Check: jsschema.Set(jsschema.URI), Needs: "calendarAddress"},
		"links":         links,
	}}

	offsetTrigger = &jsschema.Schema{Name: "OffsetTrigger", Properties: map[string]jsschema.Property{
		"offset":     {Check: duration(true), Required: true},
		"relativeTo": {Check: jsschema.Only("start", "end"), Standard: "start"},
	}}

	absoluteTrigger = &jsschema.Schema{Name: "AbsoluteTrigger", NeedsType: true, Properties: map[string]jsschema.Property{
		"when": {Check: jsschema.UTCSeconds, Required: true},
	}}

	alert = &jsschema.Schema{Name: "Alert", Properties: map[string]jsschema.Property{
		"trigger":      {Check: trigger, Required: true},
		"acknowledged": {Check: jsschema.UTCSeconds},
		"relatedTo":    {Check: jsschema.MapOf(jsschema.IsID, relation.Check)},
		"action":       {Check: jsschema.OneOf("display", "email"), Standard: "display"},
	}}

	// worker is a participant of a task.
	worker = &jsschema.Schema{Name: participant.Name, Properties: with(participant.Properties, map[string]jsschema.Property{
		"progress":        {Check: jsschema.OneOf("in-process", "completed", "failed"), Needs: "calendarAddress"},
		"percentComplete": {Check: jsschema.Number(0, 100)},
	}), Together: func(o Object, at string) error {
		if o["progress"] != nil && o["participationStatus"] != "accepted" {
			return jsschema.Wrong(jsschema.Under(at, "progress"), "only allowed for who accepted")
		}

		return nil
	}}

	// common are the properties of events and tasks.
	common = map[string]jsschema.Property{
		"uid":                      {Check: jsschema.Filled, Required: true},
		"version":                  {Check: jsschema.Only(Version)},
		"relatedTo":                {Check: jsschema.MapOf(jsschema.AnyKey, relation.Check)},
		"prodId":                   {Check: jsschema.Text},
		"created":                  {Check: jsschema.UTCSeconds},
		"updated":                  {Check: jsschema.UTCSeconds, Required: true},
		"sequence":                 {Check: jsschema.Unsigned, Standard: 0.0},
		"method":                   {Check: jsschema.Filled},
		"title":                    {Check: jsschema.Text, Standard: ""},
		"description":              {Check: jsschema.Text, Standard: ""},
		"descriptionContentType":   {Check: contentType, Standard: "text/plain"},
		"showWithoutTime":          {Check: jsschema.Boolean, Standard: false},
		"locations":                {Check: jsschema.MapOf(jsschema.IsID, place.Check)},
		"mainLocationId":           {Check: jsschema.Filled, Needs: "locations"},
		"virtualLocations":         {Check: jsschema.MapOf(jsschema.IsID, virtual.Check)},
		"links":                    links,
		"locale":                   {Check: jsschema.Filled},
		"keywords":                 {Check: jsschema.Set(jsschema.Filled)},
		"categories":               {Check: jsschema.Set(jsschema.URI)},
		"color":                    {Check: jsschema.LongColor},
		"recurrenceId":             {Check: jsschema.Local},
		"recurrenceIdTimeZone":     {Check: jsschema.Zone, Needs: "recurrenceId"},
		"recurrenceRule":           {Check: rule.Check},
		"recurrenceOverrides":      {Check: overrides},
		"priority":                 {Check: jsschema.Number(0, 9), Standard: 0.0},
		"freeBusyStatus":           {Check: jsschema.OneOf("free", "busy"), Standard: "busy"},
		"privacy":                  {Check: jsschema.OneOf("public", "private", "secret"), Standard: "public"},
		"organizerCalendarAddress": {Check: jsschema.URI},
		"sentBy":                   {Check: jsschema.Email, Needs: "organizerCalendarAddress"},
		"alerts":                   {Check: jsschema.MapOf(jsschema.IsID, alert.Check)},
		"timeZone":                 {Check: jsschema.Zone},
	}

	event = &jsschema.Schema{Name: "Event", NeedsType: true, Reserved: excludedOnly, Properties: with(common, map[string]jsschema.Property{
		"participants": {Check: jsschema.MapOf(jsschema.IsID, participant.Check)},
		"start":        {Check: jsschema.Local, Required: true},
		"duration":     {Check: duration(false), Standard: "PT0S"},
		"endTimeZone":  {Check: jsschema.Zone, Needs: "timeZone"},
		"status":       {Check: jsschema.OneOf("confirmed", "cancelled", "tentative"), Standard: "confirmed"},
	})}

	task = &jsschema.Schema{Name: Task, NeedsType: true, Reserved: eventsOnly, Properties: with(common, map[string]jsschema.Property{
		"participants":      {Check: jsschema.MapOf(jsschema.IsID, worker.Check)},
		"start":             {Check: jsschema.Local},
		"due":               {Check: jsschema.Local},
		"estimatedDuration": {Check: duration(false)},
		"percentComplete":   {Check: jsschema.Number(0, 100)},
		"progress":          {Check: jsschema.OneOf("needs-action", "in-process", "completed", "failed", "cancelled")},
	})}
)

// Task is the type of a task.
const Task = "Task"

// IsTask reports whether an object is a task.
func IsTask(o Object) bool { return o["@type"] == Task }

func schemaOf(o Object) *jsschema.Schema {
	if IsTask(o) {
		return task
	}

	return event
}

func with(some, more map[string]jsschema.Property) map[string]jsschema.Property {
	all := maps.Clone(some)
	maps.Copy(all, more)

	return all
}

var (
	excludedOnly = map[string]string{"excluded": "only allowed to exclude an occurrence"}
	eventsOnly   = map[string]string{
		"excluded": excludedOnly["excluded"], "duration": "only for events", "endTimeZone": "only for events", "status": "only for events",
	}
)

// trigger keeps triggers of a type that it does not know.
func trigger(v any, at string, z *caltime.Zones) error {
	switch t := jsobj.Get(Object{"t": v}, "t", "@type"); t {
	case nil, offsetTrigger.Name:
		return offsetTrigger.Check(v, at, z)
	case absoluteTrigger.Name:
		return absoluteTrigger.Check(v, at, z)
	default:
		return jsschema.Text(t, at+"/@type", z)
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
		return jsschema.Wrong(at, "not an object")
	}

	for id, v := range m {
		at := at + "/" + id

		if _, err := caltime.ParseLocal(id); err != nil {
			return jsschema.Wrong(at, "not a local date and time")
		}

		patch, ok := v.(Object)
		if !ok {
			return jsschema.Wrong(at, "not an object")
		}

		if x, ok := patch["excluded"]; ok && (x != true || len(patch) != 1) {
			return jsschema.Wrong(at, "more than an exclusion")
		}

		for p := range patch {
			if !Patchable(p) {
				return jsschema.Wrong(at+"/"+jsobj.Pointer(p), "the same for all occurrences")
			}
		}
	}

	return nil
}

// CheckAlerts checks a map of alerts.
func CheckAlerts(v any, at string, z *caltime.Zones) error {
	return jsschema.MapOf(jsschema.IsID, alert.Check)(v, at, z)
}

// Validate checks an event or a task with everything in it, and each occurrence that
// differs.
func Validate(e Object, z *caltime.Zones) error {
	if err := jsschema.ValidText(e, ""); err != nil {
		return err
	}

	if err := schemaOf(e).Check(e, "", z); err != nil {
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
			return jsschema.Wrong(at, err.Error())
		}

		if err := errors.Join(schemaOf(one).Check(one, at, z), together(one)); err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
	}

	return nil
}

// together checks what depends on more than one property.
func together(e Object) error {
	if e["recurrenceId"] != nil && (e["recurrenceRule"] != nil || e["recurrenceOverrides"] != nil) {
		return jsschema.Wrong("recurrenceId", "not allowed together with a recurrence")
	}

	if r, ok := e["recurrenceRule"].(Object); ok {
		if r["count"] != nil && r["until"] != nil {
			return jsschema.Wrong("recurrenceRule/until", "not allowed together with count")
		}
	}

	if err := timely(e); err != nil {
		return err
	}

	addressed := false

	all, _ := e["participants"].(Object)
	for _, p := range all {
		addressed = addressed || jsobj.Get(Object{"p": p}, "p", "calendarAddress") != nil
	}

	if _, organized := e["organizerCalendarAddress"]; organized != addressed {
		return jsschema.Wrong("organizerCalendarAddress", "must be set if and only if a participant has a calendar address")
	}

	if id, ok := e["mainLocationId"].(string); ok && jsobj.Get(e, "locations", id) == nil {
		return jsschema.Wrong("mainLocationId", "names no location")
	}

	return nil
}

// timely checks the times, and that nothing depends on one that is not there.
func timely(e Object) error {
	for _, name := range []string{"start", "due"} {
		if v, _ := e[name].(string); v != "" {
			if l, err := caltime.ParseLocal(v); err != nil || !l.InRange() {
				return jsschema.Wrong(name, "outside of the years this server supports")
			}
		}
	}

	if anchor(e) == "" {
		for _, name := range []string{"timeZone", "recurrenceId", "recurrenceRule", "recurrenceOverrides"} {
			if e[name] != nil {
				return jsschema.Wrong(name, "not allowed without a time")
			}
		}

		if e["showWithoutTime"] == true {
			return jsschema.Wrong("showWithoutTime", "not allowed without a time")
		}
	}

	return nil
}

// Simplify returns e without the values that are the default anyway and without
// the type names that go without saying. Two events that mean the same
// compare as equal then.
func Simplify(e Object) Object {
	e = jsobj.Clone(e)
	simplify(e, schemaOf(e))

	return e
}

// SimplifyParticipant is Simplify for a participant.
func SimplifyParticipant(o Object) Object {
	o = jsobj.Clone(o)
	simplify(o, participant)

	return o
}

var nested = map[string]*jsschema.Schema{
	"locations": place, "virtualLocations": virtual, "links": link, "participants": participant, "alerts": alert, "relatedTo": relation,
}

func simplify(o Object, s *jsschema.Schema) {
	if !s.NeedsType {
		delete(o, "@type")
	}

	for name, p := range s.Properties {
		if p.Standard != nil && o[name] == p.Standard {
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

	if t, ok := o["trigger"].(Object); ok && (t["@type"] == nil || t["@type"] == offsetTrigger.Name) {
		simplify(t, offsetTrigger)
	}
}
