// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"cmp"
	"context"
	"crypto/rand"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/davxml"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

func (f calendars) report(ctx context.Context, q *request, name string) error {
	switch name {
	case "calendar-multiget":
		return q.multiget()
	case "free-busy-query":
		return f.freeBusy(ctx, q)
	}

	filter := q.body.Get(davxml.CalDAV, "filter")

	if top := filter.All(davxml.CalDAV, "comp-filter"); len(top) != 1 || len(filter.Children) != 1 {
		return invalidFilter(davxml.CalDAV, "one filter for VCALENDAR is needed")
	} else if n, _ := top[0].Attr("name"); n != "VCALENDAR" {
		return invalidFilter(davxml.CalDAV, "the filter has to begin with VCALENDAR")
	}

	if err := errorsFirst(checkFilter(filter), supportedCalendarData(q.body.Get(davxml.DAV, "prop").Get(davxml.CalDAV, "calendar-data"))); err != nil {
		return err
	}

	var out *node

	if err := q.read(func(r *groupware.Reader) (err error) {
		out, err = f.query(ctx, q, r, filter)

		return err
	}); err != nil {
		return err
	}

	q.xml(http.StatusMultiStatus, out)

	return nil
}

func (f calendars) query(ctx context.Context, q *request, r *groupware.Reader, filter *node) (*node, error) {
	in, all, err := q.candidates(r)
	if err != nil {
		return nil, err
	}

	loc, err := f.floating(q, r, in.c)
	if err != nil {
		return nil, err
	}

	// Without a simple filter the period is empty: the filter has to see all
	// that a resource holds.
	times, simple := quick(filter)

	items, err := r.ItemsIn(ctx, store.Event, store.Range{From: times.from, To: times.to, Collections: []string{in.c.ID}})
	if err != nil {
		return nil, err
	}

	return q.answerQuery(attach(all, items), math.MaxInt, func(s *resource) (bool, error) {
		m, err := newMatcher(r, s.items, loc)
		if err != nil {
			return false, err
		}

		if simple {
			// Other occurrences of an incomplete series may lie elsewhere.
			if len(s.items) > 1 || key(s.items[0].Data) != "" {
				s.items = nil
			}

			if times == (period{}) {
				return true, nil
			}

			found, err := m.hits(times)

			return len(found) > 0, err
		}

		text, err := f.converter(r, in.c).Write(m.events...)
		if err != nil {
			return false, err
		}

		cals, err := contentline.Parse(text, contentline.DefaultLimits)
		if err != nil {
			return false, err
		}

		hit := m.component(filter.Children[0], cals, nil)

		return hit, m.err
	})
}

func errorsFirst(all ...error) error {
	for _, err := range all {
		if err != nil {
			return err
		}
	}

	return nil
}

// floating is the zone for times without one: that of the request comes first.
func (f calendars) floating(q *request, r *groupware.Reader, c *store.Collection) (*time.Location, error) {
	zone := q.body.Get(davxml.CalDAV, "timezone-id").Value()

	if n := q.body.Get(davxml.CalDAV, "timezone"); n != nil {
		var err error
		if zone, err = f.converter(r, c).Zone(n.Value()); err != nil {
			return nil, err
		}
	}

	if zone == "" {
		return r.Location([]*store.Collection{c}), nil
	}

	loc, ok := r.Rules.Get(zone)
	if !ok {
		return nil, condition(http.StatusForbidden, davxml.New(davxml.CalDAV, "valid-timezone"), "the time zone is not known")
	}

	return loc, nil
}

// quick finds the most common filters, which need no text of the events: all of
// them, or those in a period.
func quick(filter *node) (p period, ok bool) {
	in := filter.Children[0].Children

	if len(in) == 0 {
		return p, true
	}

	n, _ := in[0].Attr("name")
	if len(in) != 1 || !in[0].Is(davxml.CalDAV, "comp-filter") || !strings.EqualFold(n, "VEVENT") || len(in[0].Children) > 1 {
		return p, false
	}

	if len(in[0].Children) == 0 {
		return p, true
	}

	if t := in[0].Children[0]; t.Is(davxml.CalDAV, "time-range") {
		p, _ = parseRange(t)

		return p, true
	}

	return p, false
}

// matcher checks the events of one resource against a filter.
type matcher struct {
	zones  *caltime.Zones
	loc    *time.Location
	events []groupware.Object
	series []*jscal.Series
	own    map[string]bool // the occurrences that have a component of their own
	limit  int
	err    error
}

func newMatcher(r *groupware.Reader, items []*store.Item, loc *time.Location) (*matcher, error) {
	m := &matcher{zones: r.Rules, loc: loc, own: map[string]bool{}, limit: r.User.Tenant.Limits.Occurrences}

	for _, i := range items {
		s, err := jscal.Open(i.Data, r.Rules, loc)
		if err != nil {
			return nil, err
		}

		m.events, m.series = append(m.events, i.Data), append(m.series, s)
	}

	return m, nil
}

// idOf names an occurrence as a component does.
func idOf(o jscal.Occurrence) string { return cmp.Or(o.ID, key(o.Event)) }

const year = 366 * 24 * time.Hour

// hits returns the occurrences in a period. If it has no end, one regular
// occurrence of each series is enough.
func (m *matcher) hits(p period) (map[string]bool, error) {
	found := map[string]bool{}

	for _, s := range m.series {
		for step := year; ; step *= 8 {
			var (
				regular bool
				to      = p.to
				last    = !p.to.IsZero() || step > 60*year
			)

			if !last {
				to = p.from.Add(step)
			}

			if _, err := s.Between(p.from, to, 0, func(o jscal.Occurrence) bool {
				if p.touches(o.Start, o.End) {
					found[idOf(o)], regular = true, true
				}

				return false
			}); err != nil {
				return nil, err
			}

			if last || regular || !s.Recurs() {
				break
			}
		}
	}

	return found, nil
}

// component reports whether one of the components matches a comp-filter.
func (m *matcher) component(f *node, all []*contentline.Component, parent *contentline.Component) bool {
	name, _ := f.Attr("name")
	found := slices.DeleteFunc(slices.Clone(all), func(c *contentline.Component) bool { return !strings.EqualFold(c.Name, name) })

	if f.Get(davxml.CalDAV, "is-not-defined") != nil {
		return len(found) == 0
	}

	if parent == nil && len(found) > 0 {
		for _, c := range found[0].Components {
			if id := recurrenceID(c); id != "" {
				m.own[id] = true
			}
		}
	}

	return slices.ContainsFunc(found, func(c *contentline.Component) bool {
		for _, n := range f.Children {
			var hit bool

			switch n.Name.Local {
			case "time-range":
				hit = m.overlaps(n, c, parent)
			case "prop-filter":
				hit = m.property(n, c)
			case "comp-filter":
				hit = m.component(n, c.Components, c)
			}

			if !hit {
				return false
			}
		}

		return true
	})
}

// recurrenceID is the recurrence id of a component as JSCalendar writes it.
func recurrenceID(c *contentline.Component) string {
	t, err := time.Parse("20060102T150405", strings.TrimSuffix((c.Value("RECURRENCE-ID") + "T000000")[:min(15, len(c.Value("RECURRENCE-ID"))+7)], "Z"))
	if err != nil {
		return ""
	}

	return caltime.Of(t, time.UTC).String()
}

// belongs reports whether an occurrence is one that a component describes.
func (m *matcher) belongs(id string, c *contentline.Component) bool {
	if own := recurrenceID(c); own != "" {
		return own == id
	}

	return !m.own[id]
}

func (m *matcher) overlaps(n *node, c, parent *contentline.Component) bool {
	p, _ := parseRange(n)

	switch c.Name {
	case "VEVENT":
		found, err := m.hits(p)
		if err != nil {
			m.err = err
		}

		for id := range found {
			if m.belongs(id, c) {
				return true
			}
		}
	case "VALARM":
		return m.alarm(p, c, parent)
	}

	return false
}

// maxRepeat bounds the repetitions of an alarm that count.
const maxRepeat = 1000

// alarm reports whether an alarm goes off in a period.
func (m *matcher) alarm(p period, c, event *contentline.Component) bool {
	trigger := c.Get("TRIGGER")
	if trigger == nil {
		return false
	}

	repeat, _ := strconv.Atoi(c.Value("REPEAT"))
	repeat = min(max(repeat, 0), maxRepeat)
	pause, _ := caltime.ParseDuration(c.Value("DURATION"), false)
	length := time.Duration(pause.Seconds)*time.Second + time.Duration(pause.Days)*24*time.Hour

	goesOff := func(t time.Time) bool {
		for i := range repeat + 1 {
			if p.contains(t.Add(time.Duration(i) * length)) {
				return true
			}
		}

		return false
	}

	if t, err := time.Parse("20060102T150405Z", trigger.Value); err == nil {
		return goesOff(t)
	}

	d, err := caltime.ParseDuration(trigger.Value, true)
	if err != nil {
		return false
	}

	offset := time.Duration(d.Seconds)*time.Second + time.Duration(d.Days)*24*time.Hour
	if d.Negative {
		offset = -offset
	}

	from, to := p.from, p.to
	if !from.IsZero() {
		from = from.Add(-offset - time.Duration(repeat)*length)
	}

	if !to.IsZero() {
		to = to.Add(-offset)
	}

	hit := false

	for _, s := range m.series {
		if _, err := s.Between(from, to, 0, func(o jscal.Occurrence) bool {
			t := o.Start
			if trigger.Param("RELATED") == "END" {
				t = o.End
			}

			hit = hit || m.belongs(idOf(o), event) && goesOff(t.Add(offset))

			return false
		}); err != nil {
			m.err = err
		}
	}

	return hit
}

func (m *matcher) property(f *node, c *contentline.Component) bool {
	name, _ := f.Attr("name")
	found := named(c.Properties, name)

	if f.Get(davxml.CalDAV, "is-not-defined") != nil {
		return len(found) == 0
	}

	return slices.ContainsFunc(found, func(p *contentline.Property) bool {
		for _, n := range f.Children {
			var hit bool

			switch n.Name.Local {
			case "time-range":
				r, _ := parseRange(n)
				t, ok := m.time(p)
				hit = ok && r.contains(t)
			case "text-match":
				hit = matchText(n, contentline.Unescape(p.Value))
			case "param-filter":
				hit = matchParam(n, p)
			}

			if !hit {
				return false
			}
		}

		return true
	})
}

// time is the time that a property means.
func (m *matcher) time(p *contentline.Property) (time.Time, bool) {
	loc := m.loc
	if zone, ok := m.zones.Get(contentline.Unescape(p.Param("TZID"))); ok {
		loc = zone
	}

	for _, layout := range []string{"20060102T150405Z", "20060102T150405", "20060102"} {
		if t, err := time.Parse(layout, p.Value); err == nil {
			if strings.HasSuffix(layout, "Z") {
				return t, true
			}

			return caltime.Of(t, time.UTC).In(loc), true
		}
	}

	return time.Time{}, false
}

// freeBusy answers free-busy-query (RFC 4791, section 7.10).
func (f calendars) freeBusy(ctx context.Context, q *request) error {
	n := q.body.Get(davxml.CalDAV, "time-range")
	if n == nil {
		return refuse(http.StatusBadRequest, "the time range is missing")
	}

	p, err := closed(n)
	if err == nil {
		err = p.within(q.user.Tenant.Limits.SearchedDuration)
	}

	if err != nil {
		return err
	}

	cal := &contentline.Component{Name: "VCALENDAR"}
	cal.Add("VERSION", "2.0")
	cal.Add("PRODID", contentline.Escape(f.prodID))

	busy := &contentline.Component{Name: "VFREEBUSY"}
	cal.Components = append(cal.Components, busy)

	if err := q.read(func(r *groupware.Reader) error {
		s, err := q.open(r, q.at)
		if err != nil {
			return err
		}

		busy.Add("UID", rand.Text())
		busy.Add("DTSTAMP", stamp(r.Now))
		busy.Add("DTSTART", stamp(p.from))
		busy.Add("DTEND", stamp(p.to))

		if jsobj.Text(s.c.Data, "includeInAvailability") == "none" {
			return nil
		}

		all, err := r.Busy(ctx, s.c, p.from, p.to)
		for _, kind := range []string{"BUSY", "BUSY-TENTATIVE"} {
			for _, b := range join(all, p, kind == "BUSY-TENTATIVE") {
				busy.Append(contentline.Property{Name: "FREEBUSY", Value: stamp(b.from) + "/" + stamp(b.to)}.With("FBTYPE", kind))
			}
		}

		return err
	}); err != nil {
		return err
	}

	q.w.Header().Set("Content-Type", calendarType+"; charset=utf-8; component=VFREEBUSY")
	q.w.WriteHeader(http.StatusOK)
	_, _ = q.w.Write([]byte(cal.String()))

	return nil
}

// join unites the periods of one kind that touch, and cuts them to p.
func join(all []groupware.Period, p period, tentative bool) (out []period) {
	for _, b := range all {
		if b.Tentative != tentative {
			continue
		}

		from, to := b.Start, b.End
		if from.Before(p.from) {
			from = p.from
		}

		if to.After(p.to) {
			to = p.to
		}

		if last := len(out) - 1; last >= 0 && !from.After(out[last].to) {
			if to.After(out[last].to) {
				out[last].to = to
			}
		} else {
			out = append(out, period{from, to})
		}
	}

	return out
}
