// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package icalconv

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/jcal"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/jsschema"
	"github.com/croessner/syncbinder/internal/recur"
)

// The components of a calendar that are converted.
const (
	eventName = "VEVENT"
	taskName  = "VTODO"
)

type lookup func(tzid string) (place, error)

// Read converts a calendar object resource: all events of one UID, or all
// components of one task. It is one event, with its exceptions if it recurs, or several single occurrences of a
// series that is not there.
func (c *Converter) Read(text string) ([]Object, error) {
	all, err := contentline.Parse(text, contentline.DefaultLimits)

	switch {
	case err != nil:
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	case len(all) != 1 || all[0].Name != "VCALENDAR":
		return nil, invalid("VCALENDAR", "not exactly one")
	case all[0].Get("METHOD") != nil:
		return nil, fmt.Errorf("%w: METHOD is not allowed", ErrResource)
	}

	if err := keys(all[0]); err != nil {
		return nil, err
	}

	return c.read(all[0])
}

// keys refuses keys that are none, instead of choosing others in silence.
func keys(c *contentline.Component) error {
	for _, p := range c.Properties {
		id := p.Param("JSID")
		if p.Name == "JSID" {
			id = contentline.Unescape(p.Value)
		}

		if id != "" && !jsschema.IsID(id) {
			return invalid("JSID", "not a valid key")
		}
	}

	for _, inner := range c.Components {
		if err := keys(inner); err != nil {
			return err
		}
	}

	return nil
}

// Parse converts all events of an iCalendar file. They may have several UIDs
// and a method. Other components are left out. In an answer and a cancellation
// each component stays an object of its own, and one without DTSTART has no
// start.
func (c *Converter) Parse(text string) ([]Object, error) {
	cals, err := contentline.Parse(text, contentline.DefaultLimits)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	var found []Object

	for _, cal := range cals {
		if cal.Name != "VCALENDAR" {
			return nil, invalid("VCALENDAR", "not the only one")
		}

		method := strings.ToLower(contentline.Unescape(cal.Value("METHOD")))
		if method != "" {
			cal.Drop("SCHEDULE-")
		}

		var (
			zones  []*contentline.Component
			uids   []string
			events = map[string][]*contentline.Component{}
		)

		for _, in := range cal.Components {
			switch in.Name {
			case "VTIMEZONE":
				zones = append(zones, in)
			case eventName:
				uid := in.Value("UID")
				if events[uid] == nil {
					uids = append(uids, uid)
				}

				events[uid] = append(events[uid], in)
			}
		}

		for _, uid := range uids {
			all, err := c.readMessage(cal, method, zones, events[uid])
			if err != nil {
				return nil, err
			}

			for _, o := range all {
				jsobj.Put(o, "method", method)
			}

			found = append(found, all...)
		}
	}

	if len(found) == 0 {
		return nil, fmt.Errorf("%w: no event", ErrResource)
	}

	return found, nil
}

func (c *Converter) readMessage(cal *contentline.Component, method string, zones, events []*contentline.Component) (all []Object, err error) {
	one := *cal

	one.Components = append(slices.Clone(zones), events...)

	if method != "reply" && method != "cancel" {
		return c.read(&one)
	}

	for _, e := range events {
		timed := e.Get("DTSTART") != nil
		if !timed {
			e = withStart(e)
		}

		one.Components = append(slices.Clone(zones), e)

		found, err := c.read(&one)
		if err != nil {
			return nil, err
		}

		if !timed {
			for _, name := range []string{"start", "timeZone", "duration", "showWithoutTime"} {
				delete(found[0], name)
			}
		}

		all = append(all, found...)
	}

	return all, nil
}

// withStart gives an event some start, that of the occurrence if it names one.
// Answers and cancellations need none (RFC 5546, sections 3.2.3 and 3.2.5).
func withStart(e *contentline.Component) *contentline.Component {
	start := contentline.Property{Name: "DTSTART", Value: "19700101T000000Z"}
	if id := e.Get("RECURRENCE-ID"); id != nil {
		start.Value, start.Params = id.Value, id.Params
	}

	n := *e
	n.Properties = slices.DeleteFunc(slices.Clone(e.Properties), func(p contentline.Property) bool {
		return slices.Contains([]string{"DTEND", "DURATION", "RRULE", "RDATE", "EXDATE"}, p.Name)
	})
	n.Properties = append(n.Properties, start)

	return &n
}

// read converts the events of one UID.
func (c *Converter) read(cal *contentline.Component) ([]Object, error) {
	events, zones, err := sortComponents(cal)
	if err != nil {
		return nil, err
	}

	// The zone depends on the time that the events cover. For that, any zone
	// is near enough.
	rough, err := c.readAll(events, func(string) (place, error) { return c.place(caltime.UTC), nil })
	if err != nil {
		return nil, err
	}

	from, to, recurs := c.span(rough)
	found := map[string]place{}

	objects, err := c.readAll(events, func(tzid string) (place, error) {
		if p, ok := found[tzid]; ok {
			return p, nil
		}

		var own *foreign

		if z := zones[tzid]; z != nil {
			var err error
			if own, err = parseZone(z); err != nil {
				return place{}, err
			}
		}

		p, err := c.resolve(tzid, own, from, to, recurs)
		found[tzid] = p

		return p, err
	})
	if err != nil {
		return nil, err
	}

	for _, o := range objects {
		jsobj.Put(o, "prodId", contentline.Unescape(cal.Value("PRODID")))

		if err := c.validate(o); err != nil {
			return nil, err
		}
	}

	return objects, nil
}

func sortComponents(cal *contentline.Component) ([]*contentline.Component, map[string]*contentline.Component, error) {
	var events []*contentline.Component

	zones := map[string]*contentline.Component{}

	for _, c := range cal.Components {
		switch {
		case c.Name == "VTIMEZONE":
			zones[contentline.Unescape(c.Value("TZID"))] = c
		case c.Name == eventName || c.Name == taskName:
			events = append(events, c)
		case !strings.HasPrefix(c.Name, "X-"):
			return nil, nil, fmt.Errorf("%w: %s", ErrComponent, c.Name)
		}
	}

	if len(events) == 0 {
		return nil, nil, fmt.Errorf("%w: no event and no task", ErrResource)
	}

	for _, e := range events {
		if e.Name != events[0].Name {
			return nil, nil, fmt.Errorf("%w: events and tasks", ErrResource)
		}

		if uid := e.Value("UID"); uid == "" || uid != events[0].Value("UID") {
			return nil, nil, fmt.Errorf("%w: not one UID", ErrResource)
		}
	}

	return events, zones, nil
}

func (c *Converter) span(events []Object) (from, to time.Time, recurs bool) {
	open := false

	for i, e := range events {
		s, err := jscal.Open(e, c.Zones, time.UTC)
		if err != nil {
			continue // the validation tells more
		}

		a, b, err := s.Span()
		if err != nil {
			continue
		}

		recurs, open = recurs || s.Recurs(), open || b.IsZero()

		if i == 0 || a.Before(from) {
			from = a
		}

		if b.After(to) {
			to = b
		}
	}

	if open {
		to = caltime.Max.In(time.UTC)
	}

	return from, to, recurs
}

func (c *Converter) readAll(events []*contentline.Component, find lookup) ([]Object, error) {
	var (
		base   *event
		single []*event
	)

	for _, comp := range events {
		e, err := c.readEvent(comp, find)
		if err != nil {
			return nil, err
		}

		switch {
		case comp.Get("RECURRENCE-ID") != nil:
			single = append(single, e)
		case base != nil:
			return nil, fmt.Errorf("%w: two events without RECURRENCE-ID", ErrResource)
		default:
			base = e
		}
	}

	var all []Object

	seen := map[caltime.Local]bool{}

	for _, e := range single {
		id, err := e.recurrence(base)
		if err != nil {
			return nil, err
		}

		if seen[id] {
			return nil, fmt.Errorf("%w: two events with the same RECURRENCE-ID", ErrResource)
		}

		seen[id] = true

		if base != nil {
			base.override(id, e)
		} else {
			all = append(all, e.finish())
		}
	}

	if base != nil {
		all = []Object{base.finish()}
	}

	// All occurrences have the same privacy; the strictest one wins.
	strict := slices.MaxFunc(all, func(a, b Object) int { return strictness(a) - strictness(b) })
	for _, o := range all {
		jsobj.Put(o, "privacy", jsobj.Text(strict, "privacy"))
	}

	return all, nil
}

func strictness(o Object) int {
	return slices.Index([]string{"", "public", "private", "secret"}, jsobj.Text(o, "privacy"))
}

// event reads a VEVENT or a VTODO.
type event struct {
	*part
	task  bool
	conv  *Converter
	comp  *contentline.Component
	find  lookup
	start jcal.Time // of a task without one, when it is due
	zone  place     // no name means none

	overrides Object
}

// A moment is a time of the event with the zone that it is given in.
type moment struct {
	jcal.Time
	zone place
}

func (e *event) moment(p *contentline.Property, v string) (moment, error) {
	t, err := parseTime(v)
	if err != nil {
		return moment{}, err
	}

	m := moment{Time: t}

	switch tzid := p.Param("TZID"); {
	case t.Date:
	case t.UTC:
		m.zone = e.conv.place(caltime.UTC)
	case tzid != "":
		m.zone, err = e.find(tzid)
	}

	return m, err
}

func (m moment) at() time.Time {
	switch {
	case m.zone.own != nil:
		return m.zone.own.in(m.Local)
	case m.zone.loc != nil:
		return m.Local.In(m.zone.loc)
	default:
		return m.Local.In(time.UTC)
	}
}

// here is the local time of the event at m. It is false if that local time
// means another moment, because the clock shows it twice.
func (e *event) here(m moment) (caltime.Local, bool) {
	switch {
	case m.Date && !e.start.Date:
		return m.Local + e.start.Local.Clock(), true
	case m.zone.name == "" || e.zone.name == "" || m.zone.name == e.zone.name && m.zone.own == nil:
		return m.Local, true
	}

	l := caltime.Of(m.at(), e.zone.loc)

	return l, l.In(e.zone.loc).Equal(m.at())
}

func (c *Converter) readEvent(comp *contentline.Component, find lookup) (*event, error) {
	e := &event{part: newPart(comp), task: comp.Name == taskName, conv: c, comp: comp, find: find}
	e.o["@type"], e.o["uid"], e.o["version"] = map[bool]string{true: jscal.Task, false: "Event"}[e.task], contentline.Unescape(comp.Value("UID")), jscal.Version

	if err := errors.Join(e.times(), e.stamps()); err != nil {
		return nil, err
	}

	e.describe(comp)
	e.places()

	if err := e.people(); err != nil {
		return nil, err
	}

	for _, p := range comp.Properties {
		e.property(p)
	}

	e.alarms()

	for _, inner := range comp.Components {
		if inner.Name != "VALARM" && inner.Name != "VLOCATION" && inner.Name != "PARTICIPANT" {
			e.component = append(e.component, jcal.Component(inner))
		}
	}

	if err := e.series(); err != nil {
		return nil, err
	}

	jcal.ReadExtensions(e.o, comp.Properties, "iCalendar")

	return e, nil
}

func (e *event) property(p contentline.Property) {
	if f, ok := tasks[p.Name]; ok && e.task {
		f(e, p)
	} else if f, ok := simple[p.Name]; ok {
		f(e, p)
	} else if (!slices.Contains(elsewhere, p.Name) || p.Name == "DUE" && !e.task) && !e.link(p) {
		e.keep(p)
	}
}

// elsewhere are the properties of an event that are not read one by one.
var elsewhere = []string{
	"UID", "DTSTART", "DTEND", "DUE", "DURATION", "DTSTAMP", "CREATED", "LAST-MODIFIED", "DESCRIPTION", "STYLED-DESCRIPTION",
	"LOCATION", "GEO", "ATTENDEE", "ORGANIZER", "RRULE", "RDATE", "EXDATE", "RECURRENCE-ID", "JSPROP", "SHOW-WITHOUT-TIME",
}

// simple converts the properties that stand for themselves. Values that
// JSCalendar does not know are preserved.
var simple = map[string]func(*event, contentline.Property){
	"SUMMARY": func(e *event, p contentline.Property) {
		if e.o["title"] == nil {
			e.o["title"] = contentline.Unescape(p.Value)

			if l := p.Param("LANGUAGE"); jsschema.IsLanguage(l) {
				e.o["locale"] = l
				e.rest("title", p, "LANGUAGE")
			} else {
				e.rest("title", p)
			}
		}
	},
	"CATEGORIES": func(e *event, p contentline.Property) {
		for _, v := range contentline.Split(p.Value, ',') {
			if v = contentline.Unescape(v); v != "" {
				e.collection("keywords")[v] = true
			}
		}
	},
	"CONCEPT": func(e *event, p contentline.Property) {
		if !jsschema.IsURI(p.Value) {
			e.keep(p)

			return
		}

		e.collection("categories")[p.Value] = true
	},
	"CLASS": func(e *event, p contentline.Property) {
		if privacy, ok := classes[strings.ToUpper(p.Value)]; ok {
			e.o["privacy"] = privacy
		} else {
			e.o["privacy"] = "private"
			e.keep(p)
		}
	},
	"COLOR": func(e *event, p contentline.Property) {
		if c := contentline.Unescape(p.Value); jsschema.LongColor(c, "", nil) == nil {
			e.o["color"] = c
		} else {
			e.keep(p)
		}
	},
	"SEQUENCE": func(e *event, p contentline.Property) { e.integer("sequence", p, math.MaxInt32) },
	"PRIORITY": func(e *event, p contentline.Property) { e.integer("priority", p, 9) },
	"STATUS": func(e *event, p contentline.Property) {
		if s := strings.ToLower(p.Value); s == "confirmed" || s == "cancelled" || s == "tentative" {
			e.o["status"] = s
		} else {
			e.keep(p)
		}
	},
	"TRANSP": func(e *event, p contentline.Property) {
		if s, ok := map[string]string{"OPAQUE": "busy", "TRANSPARENT": "free"}[strings.ToUpper(p.Value)]; ok {
			e.o["freeBusyStatus"] = s
		} else {
			e.keep(p)
		}
	},
	"RELATED-TO": func(e *event, p contentline.Property) {
		uid := contentline.Unescape(p.Value)
		if uid == "" {
			return
		}

		e.collection("relatedTo")[uid] = relationOf(p)
		e.rest(jsobj.Pointer("relatedTo", uid), p, "RELTYPE")
	},
	"CONFERENCE": func(e *event, p contentline.Property) {
		if !jsschema.IsURI(p.Value) {
			e.keep(p)

			return
		}

		o := Object{"uri": p.Value}
		jsobj.Put(o, "name", p.Param("LABEL"))

		if f := p.ParamValues("FEATURE"); f != nil {
			o["features"] = jsobj.Set(lower(f))
		}

		key := e.add("virtualLocations", p.Param("JSID"), p.Value, o)
		e.rest(jsobj.Pointer("virtualLocations", key), p, "LABEL", "FEATURE")
	},
}

// tasks converts the properties that a task has or that mean something else
// there.
var tasks = map[string]func(*event, contentline.Property){
	"STATUS": func(e *event, p contentline.Property) {
		if s := strings.ToLower(p.Value); slices.Contains([]string{"needs-action", "in-process", "completed", "failed", "cancelled"}, s) {
			e.o["progress"] = s
		} else {
			e.keep(p)
		}
	},
	"PERCENT-COMPLETE": func(e *event, p contentline.Property) { e.integer("percentComplete", p, 100) },
	"ESTIMATED-DURATION": func(e *event, p contentline.Property) {
		if d, err := caltime.ParseDuration(p.Value, false); err == nil {
			e.o["estimatedDuration"] = d.String()
		} else {
			e.keep(p)
		}
	},
}

var classes = map[string]string{"PUBLIC": "public", "PRIVATE": "private", "CONFIDENTIAL": "secret"}

func relationOf(p contentline.Property) Object {
	if types := p.ParamValues("RELTYPE"); types != nil {
		return Object{"relation": jsobj.Set(lower(types))}
	}

	return Object{}
}

func (e *event) integer(name string, p contentline.Property, most uint64) {
	if n, err := strconv.ParseUint(strings.TrimSpace(p.Value), 10, 53); err == nil && n <= most {
		e.o[name] = float64(n)
	}
}

func (e *event) stamps() error {
	stamps := map[string]string{"CREATED": "created", "LAST-MODIFIED": "updated", "DTSTAMP": "updated"}

	for _, name := range []string{"CREATED", "LAST-MODIFIED", "DTSTAMP"} {
		if v := e.comp.Value(name); v != "" {
			s, err := parseStamp(v)
			if err != nil {
				return err
			}

			e.o[stamps[name]] = s
		}
	}

	if e.o["updated"] == nil {
		e.o["updated"] = e.conv.Now().UTC().Format("2006-01-02T15:04:05Z")
	}

	return nil
}

func (e *event) times() error {
	name, p, due := "start", e.comp.Get("DTSTART"), e.comp.Get("DUE")

	switch {
	case p != nil:
	case !e.task:
		return invalid("DTSTART", "missing")
	case due == nil:
		return e.due(nil, true)
	default:
		name, p = "due", due
	}

	m, err := e.moment(p, p.Value)
	if err != nil {
		return err
	}

	// A day and a time are not of the same kind, but some programs mix them.
	if e.task && m.Date && due != nil {
		if other, err := e.moment(due, due.Value); err == nil && !other.Date {
			m.Date, m.zone = false, other.zone
		}
	}

	e.start, e.zone = m.Time, m.zone

	// A zone that only its own rules describe: the event is kept in UTC.
	if m.zone.own != nil {
		e.start.Local = caltime.Of(m.at(), time.UTC)
		e.zone = e.conv.place(caltime.UTC)
	}

	e.o[name] = e.start.Local.String()
	jsobj.Put(e.o, "timeZone", e.zone.name)
	e.rest(name, *p)

	switch {
	case e.start.Date:
		e.o["showWithoutTime"] = true
	case strings.EqualFold(e.comp.Value("SHOW-WITHOUT-TIME"), "TRUE"):
		e.o["showWithoutTime"] = true
	}

	if e.task {
		return e.due(due, name == "due")
	}

	return e.length()
}

// due reads until when a task has to be done, unless that is known.
func (e *event) due(p *contentline.Property, known bool) error {
	long := e.comp.Get("DURATION")

	// RFC 5545, section 3.6.2.
	switch {
	case long != nil && p != nil:
		return invalid("DURATION", "stands beside DUE")
	case long != nil && e.o["start"] == nil:
		return invalid("DURATION", "stands without DTSTART")
	case known:
		return nil
	}

	if p != nil {
		m, err := e.moment(p, p.Value)
		if err != nil {
			return err
		}

		l, same := e.here(m)
		if !same {
			l = e.inUTC(m.at())
		}

		// Later than the start, says the standard, but programs also write the
		// same time.
		if l < e.start.Local {
			return invalid("DUE", "lies before DTSTART")
		}

		e.o["due"] = l.String()
		e.rest("due", *p)

		return nil
	}

	if long != nil {
		d, err := caltime.ParseDuration(strings.TrimPrefix(long.Value, "+"), false)
		if err != nil {
			return invalid("DURATION", long.Value)
		}

		at := e.start.Local.After(d, e.zone.loc)

		l := caltime.Of(at, e.zone.loc)
		if !l.In(e.zone.loc).Equal(at) {
			l = e.inUTC(at)
		}

		e.o["due"] = l.String()
	}

	return nil
}

// inUTC returns a time that the clock of the task shows twice. If the task does
// not recur it is kept in UTC, so that the time stays the right one.
func (e *event) inUTC(at time.Time) caltime.Local {
	for _, name := range []string{"RRULE", "RDATE", "RECURRENCE-ID"} {
		if e.comp.Get(name) != nil {
			return caltime.Of(at, e.zone.loc)
		}
	}

	e.start.Local = caltime.Of(e.start.Local.In(e.zone.loc), time.UTC)
	e.zone = e.conv.place(caltime.UTC)
	e.o["start"], e.o["timeZone"] = e.start.Local.String(), e.zone.name

	return caltime.Of(at, time.UTC)
}

func (e *event) length() error {
	if p := e.comp.Get("DTEND"); p != nil {
		m, err := e.moment(p, p.Value)
		if err != nil {
			return err
		}

		return e.end(p, m)
	}

	if p := e.comp.Get("DURATION"); p != nil {
		d, err := caltime.ParseDuration(strings.TrimPrefix(p.Value, "+"), false)
		if err != nil {
			return invalid("DURATION", p.Value)
		}

		e.o["duration"] = d.String()

		return nil
	}

	if e.start.Date {
		e.o["duration"] = "P1D"
	}

	return nil
}

func (e *event) end(p *contentline.Property, m moment) error {
	if m.Date != e.start.Date {
		return invalid("DTEND", "not of the same kind as DTSTART")
	}

	if m.Date {
		// The same day twice is wrong, but common, and can only mean this day.
		d := caltime.DaysBetween(e.start.Local, m.Local)
		if d.Days == 0 {
			d.Days = 1
		}

		if d.Negative {
			return invalid("DTEND", "before DTSTART")
		}

		e.o["duration"] = d.String()

		return nil
	}

	var d caltime.Duration

	if e.zone.name == "" || m.zone.name == "" {
		d = caltime.Between(e.start.Local, nil, m.Local, nil)
	} else {
		d = caltime.Duration{Seconds: int64(m.at().Sub(e.start.Local.In(e.zone.loc)) / time.Second)}
		d.Negative = d.Seconds < 0
	}

	if d.Negative {
		return invalid("DTEND", "before DTSTART")
	}

	e.o["duration"] = d.String()

	if e.zone.name != "" && m.zone.name != "" && m.zone.own == nil && m.zone.name != e.zone.name {
		e.o["endTimeZone"] = m.zone.name
	}

	if e.converted == nil {
		e.converted = Object{}
	}

	end := Object{"name": "dtend"}
	if left := jcal.Parameters(*p, silent...); left != nil {
		end["parameters"] = left
	}

	e.converted["duration"] = end

	return nil
}

var geoForm = regexp.MustCompile(`^\+?(-?\d+(?:\.\d+)?);\+?(-?\d+(?:\.\d+)?)$`)

func geo(p *contentline.Property) string {
	if p == nil {
		return ""
	}

	m := geoForm.FindStringSubmatch(strings.TrimSpace(p.Value))
	if m == nil {
		return ""
	}

	if s := "geo:" + m[1] + "," + m[2]; jsschema.IsGeo(s) {
		return s
	}

	return ""
}

func (e *event) places() {
	rooms := map[string]string{} // name to key

	for _, c := range e.comp.Components {
		if c.Name == "VLOCATION" {
			if key, name := e.room(c); name != "" {
				rooms[name] = key
			}
		}
	}

	location, point := e.comp.Get("LOCATION"), e.comp.Get("GEO")

	apart := slices.ContainsFunc(e.comp.Components, func(c *contentline.Component) bool { return c.Name == "VLOCATION" })
	if apart {
		if derived(location) {
			// That the only place is the main one goes without saying.
			if len(jsobj.Keys(e.o["locations"])) > 1 {
				jsobj.Put(e.o, "mainLocationId", rooms[contentline.Unescape(location.Value)])
			}

			location = nil
		}

		if derived(point) {
			point = nil
		}
	}

	if point != nil && geo(point) == "" {
		e.keep(*point)

		point = nil
	}

	o := Object{}
	jsobj.Put(o, "coordinates", geo(point))

	p := point

	if location != nil && location.Value != "" {
		p = location
		o["name"] = contentline.Unescape(p.Value)
	}

	if len(o) == 0 {
		return
	}

	key := e.add("locations", p.Param("JSID"), p.Value, o)
	e.rest(jsobj.Pointer("locations", key), *p)

	if apart && o["name"] != nil {
		e.o["mainLocationId"] = key
	}
}

// identity is the key that a component in the event with a UID names itself, and
// whether its own UID is another one than it would get.
func identity(within any, c *contentline.Component) (key string, other bool) {
	event, _ := within.(string)
	uid := contentline.Unescape(c.Value("UID"))

	if id := contentline.Unescape(c.Value("JSID")); jsschema.IsID(id) {
		return id, uid != "" && uid != uidOf(event, id)
	}

	if jsschema.IsID(uid) {
		return uid, uid != uidOf(event, uid)
	}

	return "", uid != ""
}

func (e *event) room(c *contentline.Component) (key, name string) {
	t := newPart(c)
	id, other := identity(e.o["uid"], c)

	for _, p := range c.Properties {
		switch p.Name {
		case "NAME":
			t.o["name"] = contentline.Unescape(p.Value)
			t.rest("name", p)
		case "LOCATION-TYPE":
			for _, v := range contentline.Split(p.Value, ',') {
				if v = contentline.Unescape(v); v != "" {
					t.collection("locationTypes")[v] = true
				}
			}
		case "COORDINATES":
			if jsschema.IsGeo(p.Value) {
				t.o["coordinates"] = p.Value
			} else {
				t.keep(p)
			}
		case "GEO":
			if t.o["coordinates"] == nil {
				jsobj.Put(t.o, "coordinates", geo(&p))
			}
		case "JSID", "JSPROP":
		case "UID":
			if other {
				t.keep(p)
			}
		default:
			if !t.link(p) {
				t.keep(p)
			}
		}
	}

	e.inner(t, c)

	if len(t.finish()) == 0 {
		e.component = append(e.component, jcal.Component(c))

		return "", ""
	}

	return e.add("locations", id, c.String(), t.o), jsobj.Text(t.o, "name")
}

// inner preserves the components in a component and adds its extensions.
func (e *event) inner(t *part, c *contentline.Component) {
	for _, inner := range c.Components {
		t.component = append(t.component, jcal.Component(inner))
	}

	jcal.ReadExtensions(t.o, c.Properties, "iCalendar")
}

func (e *event) alarms() {
	uids := map[string]string{} // UID to key
	related := map[string][]contentline.Property{}

	for _, c := range e.comp.Components {
		if c.Name != "VALARM" {
			continue
		}

		key, relations := e.alarm(c)
		if key == "" {
			e.component = append(e.component, jcal.Component(c))

			continue
		}

		related[key] = relations

		if uid := contentline.Unescape(c.Value("UID")); uid != "" {
			uids[uid] = key
		}
	}

	for key, relations := range related {
		to := Object{}

		for _, p := range relations {
			if other, ok := uids[contentline.Unescape(p.Value)]; ok {
				to[other] = relationOf(p)
			}
		}

		if len(to) > 0 {
			jsobj.Inner(e.o["alerts"], key)["relatedTo"] = to
		}
	}
}

// alarm reads one alarm and returns its key, none if it does not convert.
func (e *event) alarm(c *contentline.Component) (key string, relations []contentline.Property) {
	t := newPart(c)

	trigger, ok := triggerOf(c.Get("TRIGGER"))
	if !ok {
		return "", nil
	}

	t.o["trigger"] = trigger
	t.rest("trigger", *c.Get("TRIGGER"), "RELATED")

	id, other := identity(e.o["uid"], c)

	for _, p := range c.Properties {
		action := strings.ToLower(p.Value)

		switch {
		case p.Name == "TRIGGER" || p.Name == "JSID" || p.Name == "JSPROP" || p.Name == "UID" && !other:
		case p.Name == "ACTION" && (action == "display" || action == "email"):
			t.o["action"] = action
		case p.Name == "RELATED-TO":
			relations = append(relations, p)
		case p.Name == "ACKNOWLEDGED":
			if s, err := parseStamp(p.Value); err == nil {
				t.o["acknowledged"] = s
			}
		default:
			t.keep(p)
		}
	}

	e.inner(t, c)

	return e.add("alerts", id, c.String(), t.finish()), relations
}

func triggerOf(p *contentline.Property) (Object, bool) {
	if p == nil {
		return nil, false
	}

	if t, err := parseTime(p.Value); err == nil {
		return Object{"@type": "AbsoluteTrigger", "when": jcal.Stamp(t.Local)}, !t.Date
	}

	d, err := caltime.ParseDuration(p.Value, true)
	if err != nil {
		return nil, false
	}

	o := Object{"@type": "OffsetTrigger", "offset": d.String()}
	if strings.EqualFold(p.Param("RELATED"), "END") {
		o["relativeTo"] = "end"
	}

	return o, true
}

// series reads the rule, the additional times and the exclusions.
func (e *event) series() error {
	if e.comp.Get("RECURRENCE-ID") != nil {
		return nil
	}

	if p := e.comp.Get("RRULE"); p != nil {
		if slices.ContainsFunc(e.comp.Properties, func(o contentline.Property) bool { return o.Name == "RRULE" && o.Value != p.Value }) {
			return invalid("RRULE", "more than one")
		}

		o, until, err := parseRule(p.Value)
		if err != nil {
			return err
		}

		if e.start.Date {
			for _, name := range []string{"byHour", "byMinute", "bySecond"} {
				delete(o, name) // RFC 5545, section 3.3.10
			}
		}

		if until != nil {
			if err := e.until(o, *until); err != nil {
				return err
			}
		}

		e.o["recurrenceRule"] = o
	}

	for i := range e.comp.Properties {
		p := &e.comp.Properties[i]
		if p.Name != "RDATE" && p.Name != "EXDATE" {
			continue
		}

		for v := range strings.SplitSeq(p.Value, ",") {
			if err := e.date(p, v); err != nil {
				return err
			}
		}
	}

	return nil
}

func (e *event) date(p *contentline.Property, v string) error {
	begin, end, period := strings.Cut(v, "/")

	m, err := e.moment(p, begin)
	if err != nil {
		return err
	}

	l, exact := e.here(m)

	if p.Name == "EXDATE" {
		// The second of two equal times is no occurrence.
		if exact {
			e.patch(l, Object{"excluded": true})
		}

		return nil
	}

	if !exact {
		return invalid("RDATE", "names a time that the clock shows twice, "+v)
	}

	patch := Object{}

	if period {
		d, err := caltime.ParseDuration(end, false)
		if err != nil {
			until, err := e.moment(p, end)
			if err != nil {
				return err
			}

			d = caltime.Duration{Seconds: max(0, int64(until.at().Sub(m.at())/time.Second))}
		}

		if e.task {
			patch["due"] = l.Add(d, e.zone.loc).String()
		} else {
			patch["duration"] = d.String()
		}
	}

	if old, ok := jsobj.Inner(e.overrides, l.String())["excluded"]; !ok || old != true {
		e.patch(l, patch)
	}

	return nil
}

func (e *event) patch(l caltime.Local, patch Object) {
	if e.overrides == nil {
		e.overrides = Object{}
	}

	e.overrides[l.String()] = patch
}

// until sets the end of the rule in the local time of the event.
func (e *event) until(o Object, end jcal.Time) error {
	switch {
	case end.Date && !e.start.Date:
		end.Local += caltime.Date(1970, 1, 1, 23, 59, 59)
	case end.UTC && e.zone.name != "" && !e.start.Date:
		l, err := e.last(o, end.Local.In(time.UTC))
		if err != nil {
			return err
		}

		end.Local = l
	case e.start.Date:
		end.Local = end.Local.Midnight()
	}

	o["until"] = end.Local.String()

	return nil
}

// last converts the end of a rule to local time, so that the same occurrences
// lie before it. Near a change of the clock local times and moments can have
// another order.
func (e *event) last(o Object, end time.Time) (caltime.Local, error) {
	l := caltime.Of(end, e.zone.loc)

	_, before := end.Add(-24 * time.Hour).In(e.zone.loc).Zone()
	if _, after := end.Add(24 * time.Hour).In(e.zone.loc).Zone(); before == after {
		return l, nil
	}

	r, err := jscal.ParseRule(o)
	if err != nil {
		return l, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	i, err := recur.New(*r, e.start.Local)
	if err != nil {
		return l, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	i.Seek(l.AddDays(-2))

	in, out := caltime.Min, caltime.Max

	for {
		id, ok := i.Next()
		if !ok || id > l.AddDays(2) {
			break
		}

		if id.In(e.zone.loc).After(end) {
			out = min(out, id)
		} else {
			in = max(in, id)
		}
	}

	if in > out {
		return l, invalid("RRULE", "UNTIL cannot be expressed in local time")
	}

	return max(in, min(l, out-1)), i.Err()
}

// recurrence reads the RECURRENCE-ID. The base is nil if the series is not
// there.
func (e *event) recurrence(base *event) (caltime.Local, error) {
	p := e.comp.Get("RECURRENCE-ID")
	if p.Param("RANGE") != "" {
		return 0, invalid("RECURRENCE-ID", "RANGE is not supported")
	}

	m, err := e.moment(p, p.Value)
	if err != nil {
		return 0, err
	}

	if base != nil {
		l, exact := base.here(m)
		if !exact {
			return 0, invalid("RECURRENCE-ID", "names a time that the clock shows twice")
		}

		return l, nil
	}

	if m.zone.own != nil {
		m.Local = caltime.Of(m.at(), time.UTC)
	}

	e.o["recurrenceId"] = m.Local.String()
	jsobj.Put(e.o, "recurrenceIdTimeZone", m.zone.name)

	return m.Local, nil
}

// override adds an occurrence that differs.
func (e *event) override(id caltime.Local, other *event) {
	// Whether DTEND or DURATION gave the length is no difference.
	for _, one := range []*event{e, other} {
		if d := jsobj.Inner(one.converted, "duration"); d != nil && d["parameters"] == nil {
			delete(one.converted, "duration")
		}
	}

	from := jsobj.Clone(e.part.finish())
	delete(from, "recurrenceRule")
	delete(from, "recurrenceOverrides")
	jscal.Shift(from, id)

	to := other.finish()
	if strictness(to) > strictness(e.o) {
		e.o["privacy"] = to["privacy"]
	}

	patch := jsobj.Diff(from, to)
	for p := range patch {
		if !jscal.Patchable(p) {
			delete(patch, p)
		}
	}

	e.patch(id, patch)
}

func (e *event) finish() Object {
	if e.overrides != nil {
		e.o["recurrenceOverrides"] = e.overrides
	}

	return e.part.finish()
}
