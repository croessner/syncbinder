// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package icalconv

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/jcal"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
)

func (c *Converter) calendar(product string) *contentline.Component {
	cal := &contentline.Component{Name: "VCALENDAR"}
	cal.Add("VERSION", "2.0")
	cal.Add("PRODID", contentline.Escape(cmp.Or(product, c.ProdID)))

	return cal
}

// Write converts the events of one UID, or occurrences of them, to an iCalendar
// object.
func (c *Converter) Write(events ...Object) (string, error) {
	return c.WriteMessage("", events...)
}

// WriteMessage converts events of one UID to an iCalendar object with a method
// of iTIP, none if it is empty.
func (c *Converter) WriteMessage(method string, events ...Object) (string, error) {
	product := ""
	if len(events) > 0 {
		product = jsobj.Text(events[0], "prodId")
	}

	var (
		cal   = c.calendar(product)
		zones = zoneSet{}
		comps []*contentline.Component
	)

	if method != "" {
		cal.Add("METHOD", strings.ToUpper(method))
	}

	for _, e := range events {
		all, err := c.writeSeries(e, zones)
		if err != nil {
			return "", err
		}

		comps = append(comps, all...)
	}

	// It may be empty, but not missing (RFC 5546, section 3.2.2).
	for _, comp := range comps {
		if strings.EqualFold(method, "REQUEST") && comp.Get("SUMMARY") == nil {
			comp.Add("SUMMARY", "")
		}
	}

	cal.Components = append(c.writeZones(zones), comps...)

	if method != "" {
		cal.Drop("SCHEDULE-") // RFC 6638, section 7
	}

	return cal.String(), nil
}

// A form is the value type of all local times of an event (section 3.2).
type form int

const (
	inZone form = iota
	floating
	inUTC
	dates
)

func midnight(v any) bool { s, _ := v.(string); return strings.HasSuffix(s, "T00:00:00") }

func (c *Converter) formOf(e Object) form {
	name, zoned := e["timeZone"].(string)

	switch {
	case !zoned && e["showWithoutTime"] == true && onlyDates(e):
		return dates
	case !zoned:
		return floating
	case name == caltime.UTC && !otherZones(e):
		return inUTC
	}

	return inZone
}

// formLike is the form of an occurrence of an event with the form f. A patch
// can remove the zone or name another one for this occurrence only.
func (c *Converter) formLike(one Object, f form) form {
	if f == inZone || f == floating {
		if own := c.formOf(one); own == inZone || own == floating {
			return own
		}
	}

	return f
}

// wholeDays reports whether an event or a patch has no time of day.
func wholeDays(o Object) bool {
	for _, name := range []string{"start", "due"} {
		if v, ok := o[name]; ok && v != nil && !midnight(v) {
			return false
		}
	}

	d, _ := caltime.ParseDuration(jsobj.Text(o, "duration"), false)

	return d.Seconds == 0 && o["timeZone"] == nil && o["showWithoutTime"] != false
}

func onlyDates(e Object) bool {
	if !wholeDays(e) || e["recurrenceId"] != nil && (!midnight(e["recurrenceId"]) || e["recurrenceIdTimeZone"] != nil) {
		return false
	}

	// A rule for days has no times (RFC 5545, section 3.3.10).
	r := jsobj.Inner(e, "recurrenceRule")
	if v, ok := r["until"]; ok && !midnight(v) || r["byHour"] != nil || r["byMinute"] != nil || r["bySecond"] != nil {
		return false
	}

	for _, id := range jsobj.Keys(e["recurrenceOverrides"]) {
		if !midnight(id) || !wholeDays(jsobj.Inner(e["recurrenceOverrides"], id)) {
			return false
		}
	}

	return true
}

func otherZones(e Object) bool {
	if e["endTimeZone"] != nil || e["recurrenceId"] != nil && e["recurrenceIdTimeZone"] != e["timeZone"] {
		return true
	}

	for _, id := range jsobj.Keys(e["recurrenceOverrides"]) {
		o := jsobj.Inner(e["recurrenceOverrides"], id)
		if o["timeZone"] != nil || o["endTimeZone"] != nil {
			return true
		}

		if _, removed := o["timeZone"]; removed {
			return true
		}
	}

	return false
}

func when(name string, l caltime.Local, f form, zone any) contentline.Property {
	p := contentline.Property{Name: name, Value: jcal.Basic(l)}

	switch z, _ := zone.(string); {
	case f == dates:
		p.Value = jcal.BasicDate(l)

		return p.With("VALUE", "DATE")
	case f == inUTC || z == caltime.UTC:
		p.Value += "Z"
	case z != "":
		return p.With("TZID", z)
	}

	return p
}

// writeSeries writes an event and one more for each occurrence that differs.
func (c *Converter) writeSeries(e Object, zones zoneSet) ([]*contentline.Component, error) {
	s, err := jscal.Open(e, c.Zones, time.UTC)
	if err != nil {
		return nil, fmt.Errorf("event: %w", err)
	}

	from, to, err := s.Span()
	if err != nil {
		return nil, fmt.Errorf("event: %w", err)
	}

	f := c.formOf(e)

	main, err := c.writeEvent(e, f)
	if err != nil {
		return nil, err
	}

	zones.add(e["timeZone"], from, to)
	zones.add(e["endTimeZone"], from, to)
	zones.add(e["recurrenceIdTimeZone"], from, to)

	if r, ok := e["recurrenceRule"].(Object); ok {
		main.Add("RRULE", formatRule(monthOf(r, cmp.Or(jsobj.Text(e, "start"), jsobj.Text(e, "due"))), c.until(e, r, f)))
	}

	all := []*contentline.Component{main}

	for _, id := range jsobj.Keys(e["recurrenceOverrides"]) {
		l, err := caltime.ParseLocal(id)
		if err != nil {
			return nil, fmt.Errorf("event: recurrence id: %w", err)
		}

		patch := jsobj.Inner(e["recurrenceOverrides"], id)
		if patch["excluded"] == true {
			main.Append(when("EXDATE", l, f, e["timeZone"]))

			continue
		}

		regular, err := s.IsRegular(l)
		if err != nil {
			return nil, fmt.Errorf("event: %w", err)
		}

		if !regular {
			main.Append(when("RDATE", l, f, e["timeZone"]))
		}

		if len(patch) == 0 {
			continue
		}

		one, _, err := s.Occurrence(id)
		if err != nil {
			return nil, fmt.Errorf("event: %w", err)
		}

		comp, err := c.writeEvent(one, c.formLike(one, f))
		if err != nil {
			return nil, err
		}

		zones.add(one["timeZone"], from, to)
		zones.add(one["endTimeZone"], from, to)

		all = append(all, comp)
	}

	return all, nil
}

func (c *Converter) until(e, r Object, f form) string {
	l, err := caltime.ParseLocal(jsobj.Text(r, "until"))
	if err != nil {
		return ""
	}

	switch f {
	case dates:
		return jcal.BasicDate(l)
	case floating:
		return jcal.Basic(l)
	default:
		loc, _ := c.Zones.Get(jsobj.Text(e, "timeZone"))

		return jcal.BasicUTC(l.In(loc))
	}
}

// decided are the properties of an event that are never taken from what is
// preserved.
var decided = []string{
	"UID", "DTSTAMP", "DTSTART", "DTEND", "DUE", "DURATION", "RECURRENCE-ID", "RRULE", "RDATE", "EXDATE", "SEQUENCE", "SUMMARY",
	"CREATED", "LAST-MODIFIED", "METHOD",
}

func (c *Converter) writeEvent(e Object, f form) (*contentline.Component, error) {
	name := eventName
	if jscal.IsTask(e) {
		name = taskName
	}

	w := newOut(name, e, decided...)
	w.within = jsobj.Text(e, "uid")
	w.c.Add("UID", contentline.Escape(w.within))

	if s, ok := jcal.FormatStamp(e["updated"]); ok {
		w.c.Add("DTSTAMP", s)
		w.c.Add("LAST-MODIFIED", s)
	} else {
		w.c.Add("DTSTAMP", jcal.BasicUTC(c.Now()))
	}

	if s, ok := jcal.FormatStamp(e["created"]); ok {
		w.c.Add("CREATED", s)
	}

	if err := c.writeTimes(w, e, f); err != nil {
		return nil, err
	}

	if title := jsobj.Text(e, "title"); title != "" {
		p := contentline.Property{Name: "SUMMARY", Value: contentline.Escape(title)}
		param(&p, "LANGUAGE", jsobj.Text(e, "locale"))
		w.property("title", p)
	}

	w.describe(e)
	w.words(e)
	w.progress(e)
	w.places(e)
	w.people(e)
	w.links(e)
	w.alarms(e)

	comp := w.finish()
	c.extend(comp, e)

	return comp, nil
}

// progress writes what only tasks have.
func (w *out) progress(e Object) {
	if !jscal.IsTask(e) {
		return
	}

	progress := jsobj.Text(e, "progress")
	if slices.Contains([]string{"needs-action", "in-process", "completed", "failed", "cancelled"}, progress) {
		w.c.Add("STATUS", strings.ToUpper(progress))

		// When it was completed is preserved, but does not outlive that.
		w.kept = slices.DeleteFunc(w.kept, func(p contentline.Property) bool { return p.Name == "COMPLETED" && progress != "completed" })
	}

	if n, ok := e["percentComplete"].(float64); ok {
		w.c.Add("PERCENT-COMPLETE", jcal.Number(n))
	}

	if d, err := caltime.ParseDuration(jsobj.Text(e, "estimatedDuration"), false); err == nil {
		w.c.Add("ESTIMATED-DURATION", d.String())
	}
}

func (c *Converter) writeTimes(w *out, e Object, f form) error {
	start, err := caltime.ParseLocal(jsobj.Text(e, "start"))
	if err == nil {
		w.property("start", when("DTSTART", start, f, e["timeZone"]))
	} else if !jscal.IsTask(e) {
		return fmt.Errorf("event: start: %w", err)
	}

	if due, err := caltime.ParseLocal(jsobj.Text(e, "due")); err == nil && jscal.IsTask(e) {
		w.property("due", when("DUE", due, f, e["timeZone"]))
	}

	if id, err := caltime.ParseLocal(jsobj.Text(e, "recurrenceId")); err == nil {
		own := f
		if f == floating && e["recurrenceIdTimeZone"] != nil {
			own = inZone
		}

		w.c.Append(when("RECURRENCE-ID", id, own, e["recurrenceIdTimeZone"]))
	}

	if e["showWithoutTime"] == true && f != dates {
		w.c.Append(contentline.Property{Name: "SHOW-WITHOUT-TIME", Value: "TRUE"}.With("VALUE", "BOOLEAN"))
	}

	if jscal.IsTask(e) {
		return nil
	}

	return c.writeLength(w, e, start, f)
}

func (c *Converter) writeLength(w *out, e Object, start caltime.Local, f form) error {
	d, err := caltime.ParseDuration(cmp.Or(jsobj.Text(e, "duration"), "PT0S"), false)
	if err != nil {
		return fmt.Errorf("event: duration: %w", err)
	}

	loc, _ := c.Zones.Get(jsobj.Text(e, "timeZone"))
	other := jsobj.Text(e, "endTimeZone")

	switch {
	case f == dates:
		w.property("duration", when("DTEND", start.AddDays(max(1, d.Days)), f, nil))
	case other != "" && other != e["timeZone"]:
		to, ok := c.Zones.Get(other)
		if !ok {
			return &ZoneError{other}
		}

		w.property("duration", ending(start, d, loc, to, inZone, other))
	case d.Days != 0:
		// Whole days follow the calendar, which only DURATION says.
		w.property("duration", contentline.Property{Name: "DURATION", Value: d.String()})
	case d.Seconds != 0:
		w.property("duration", ending(start, d, loc, loc, f, e["timeZone"]))
	}

	return nil
}

// ending is the end of an event as a time in a zone, or its length if that time
// occurs twice there and the second one is meant.
func ending(start caltime.Local, d caltime.Duration, from, to *time.Location, f form, zone any) contentline.Property {
	if from == nil || to == nil {
		return when("DTEND", start.Add(d, from), f, zone)
	}

	at := start.After(d, from)
	if end := caltime.Of(at, to); end.In(to).Equal(at) {
		return when("DTEND", end, f, zone)
	}

	return contentline.Property{Name: "DURATION", Value: d.String()}
}

// words writes the properties that stand for themselves.
func (w *out) words(e Object) {
	for _, v := range classWords {
		if e["privacy"] == v.js && w.keptValue("CLASS") == "" {
			w.c.Add("CLASS", v.ical)
		}
	}

	if e["privacy"] != "private" {
		w.kept = slices.DeleteFunc(w.kept, func(p contentline.Property) bool { return p.Name == "CLASS" })
	}

	w.text("color", "COLOR", jsobj.Text(e, "color"))

	for _, p := range []pair{{"SEQUENCE", "sequence"}, {"PRIORITY", "priority"}} {
		if n, ok := e[p.js].(float64); ok && n != 0 {
			w.c.Add(p.ical, jcal.Number(n))
		}
	}

	switch s := jsobj.Text(e, "status"); s {
	case "confirmed", "cancelled", "tentative":
		w.c.Add("STATUS", strings.ToUpper(s))
	}

	switch jsobj.Text(e, "freeBusyStatus") {
	case "busy":
		w.c.Add("TRANSP", "OPAQUE")
	case "free":
		w.c.Add("TRANSP", "TRANSPARENT")
	}

	w.list("CATEGORIES", e["keywords"])

	for _, uri := range jsobj.Keys(e["categories"]) {
		w.c.Add("CONCEPT", uri)
	}

	for _, uid := range jsobj.Keys(e["relatedTo"]) {
		p := contentline.Property{Name: "RELATED-TO", Value: contentline.Escape(uid)}
		w.property(jsobj.Pointer("relatedTo", uid), related(p, jsobj.Inner(e["relatedTo"], uid)))
	}

	for _, key := range jsobj.Keys(e["virtualLocations"]) {
		o := jsobj.Inner(e["virtualLocations"], key)
		p := named(contentline.Property{Name: "CONFERENCE", Value: jsobj.Text(o, "uri")}, key).With("VALUE", "URI")
		param(&p, "LABEL", jsobj.Text(o, "name"))

		if f := upper(jsobj.Keys(o["features"])); len(f) > 0 {
			p = p.With("FEATURE", f...)
		}

		w.property(jsobj.Pointer("virtualLocations", key), p)
	}
}

// list writes the keys of a set as one property.
func (w *out) list(name string, set any) {
	all := jsobj.Keys(set)
	for i := range all {
		all[i] = contentline.Escape(all[i])
	}

	if len(all) > 0 {
		w.c.Add(name, strings.Join(all, ","))
	}
}

var classWords = []pair{{"PUBLIC", "public"}, {"PRIVATE", "private"}, {"CONFIDENTIAL", "secret"}}

func related(p contentline.Property, o Object) contentline.Property {
	if r := upper(jsobj.Keys(o["relation"])); len(r) > 0 {
		p = p.With("RELTYPE", r...)
	}

	return p
}

var plainGeo = regexp.MustCompile(`^geo:(-?\d+(?:\.\d+)?),(-?\d+(?:\.\d+)?)$`)

// plain reports whether LOCATION says everything about a place. Coordinates
// belong into a VLOCATION.
func plain(o Object) bool {
	for name, v := range o {
		switch name {
		case "@type":
		case "name":
			if v == "" {
				return false
			}
		default:
			return false
		}
	}

	return true
}

func (w *out) places(e Object) {
	all := e["locations"]
	main := jsobj.Text(e, "mainLocationId")

	for _, key := range jsobj.Keys(all) {
		if main == "" && jsobj.Text(jsobj.Inner(all, key), "name") != "" {
			main = key
		}
	}

	if keys := jsobj.Keys(all); main == "" && len(keys) == 1 {
		main = keys[0]
	}

	for _, key := range jsobj.Keys(all) {
		o := jsobj.Inner(all, key)
		if key == main && plain(o) {
			w.main(key, o, false)

			continue
		}

		t := newOut("VLOCATION", o)
		t.text("name", "NAME", jsobj.Text(o, "name"))
		t.identify(w.within, key)

		if s := jsobj.Text(o, "coordinates"); s != "" {
			t.c.Append(contentline.Property{Name: "COORDINATES", Value: s}.With("VALUE", "URI"))
		}

		t.list("LOCATION-TYPE", o["locationTypes"])
		t.links(o)
		w.c.Components = append(w.c.Components, t.finish())

		if key == main {
			w.main(key, o, true)
		}
	}
}

func (w *out) main(key string, o Object, derived bool) {
	name, m := jsobj.Text(o, "name"), plainGeo.FindStringSubmatch(jsobj.Text(o, "coordinates"))
	mark := func(p contentline.Property) contentline.Property {
		if derived {
			return p.With("DERIVED", "TRUE")
		}

		return named(p, key)
	}

	if name != "" {
		w.property(jsobj.Pointer("locations", key), mark(contentline.Property{Name: "LOCATION", Value: contentline.Escape(name)}))
	}

	if m != nil && w.keptValue("GEO") == "" {
		w.c.Append(mark(contentline.Property{Name: "GEO", Value: m[1] + ";" + m[2]}))
	}
}

func (w *out) alarms(e Object) {
	all := e["alerts"]
	uids := map[string]string{}

	for _, key := range jsobj.Keys(all) {
		uids[key] = uidOf(w.within, key)

		if t := newOut("VALARM", jsobj.Inner(all, key)); t.keptValue("UID") != "" {
			uids[key] = t.keptValue("UID")
		}
	}

	for _, key := range jsobj.Keys(all) {
		o := jsobj.Inner(all, key)
		t := newOut("VALARM", o, "TRIGGER", "ACKNOWLEDGED")

		trigger, ok := writeTrigger(jsobj.Inner(o, "trigger"))
		if !ok {
			continue // JSPROP carries it
		}

		t.property("trigger", trigger)
		t.identify(w.within, key)

		action := strings.ToUpper(jsobj.Text(o, "action"))
		if action != "" || t.keptValue("ACTION") == "" {
			t.kept = slices.DeleteFunc(t.kept, func(p contentline.Property) bool { return p.Name == "ACTION" })
			action = cmp.Or(action, "DISPLAY")
			t.c.Add("ACTION", contentline.Escape(action))
		}

		if s, ok := jcal.FormatStamp(o["acknowledged"]); ok {
			t.c.Add("ACKNOWLEDGED", s)
		}

		for _, other := range jsobj.Keys(o["relatedTo"]) {
			if uid, ok := uids[other]; ok {
				p := contentline.Property{Name: "RELATED-TO", Value: contentline.Escape(uid)}
				t.c.Append(related(p, jsobj.Inner(o["relatedTo"], other)))
			}
		}

		t.require(action, cmp.Or(jsobj.Text(e, "title"), "Alert"), e)
		w.c.Components = append(w.c.Components, t.finish())
	}
}

// require adds what iCalendar demands for an action and the alert lacks.
func (w *out) require(action, title string, e Object) {
	if (action == "DISPLAY" || action == "EMAIL") && w.keptValue("DESCRIPTION") == "" {
		w.c.Add("DESCRIPTION", contentline.Escape(title))
	}

	if action == "EMAIL" {
		if w.keptValue("SUMMARY") == "" {
			w.c.Add("SUMMARY", contentline.Escape(title))
		}

		if w.keptValue("ATTENDEE") == "" {
			w.c.Add("ATTENDEE", cmp.Or(jsobj.Text(e, "organizerCalendarAddress"), "invalid:nomail"))
		}
	}
}

func writeTrigger(o Object) (contentline.Property, bool) {
	p := contentline.Property{Name: "TRIGGER"}

	switch jsobj.Text(o, "@type") {
	case "", "OffsetTrigger":
		// The days of iCalendar stand apart from its weeks.
		d, err := caltime.ParseDuration(jsobj.Text(o, "offset"), true)
		if p.Value = d.String(); err != nil {
			return p, false
		}

		if o["relativeTo"] == "end" {
			p = p.With("RELATED", "END")
		}
	case "AbsoluteTrigger":
		s, ok := jcal.FormatStamp(o["when"])
		p.Value = s

		return p.With("VALUE", "DATE-TIME"), ok
	default:
		return p, false
	}

	return p, true
}

// ignored are the properties that the text says in another way, or on purpose
// not at all.
var ignored = []string{
	"iCalendar", "recurrenceRule", "recurrenceOverrides", "recurrenceId", "recurrenceIdTimeZone", "prodId", "method", "version",
	"start", "due", "timeZone", "endTimeZone", "duration", "updated", "created", "mainLocationId",
}

// extend adds what the text does not say yet. It reads the component again and
// compares: what is missing goes into JSPROP properties.
func (c *Converter) extend(comp *contentline.Component, e Object) {
	back, err := c.readEvent(comp, func(tzid string) (place, error) { return c.place(tzid), nil })
	if err != nil {
		return
	}

	want, got := jscal.Simplify(e), jscal.Simplify(back.finish())
	for _, name := range ignored {
		delete(want, name)
		delete(got, name)
	}

	jcal.WriteExtensions(comp, want, got, "iCalendar")
}
