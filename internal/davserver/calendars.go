// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/davxml"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/icalconv"
	"github.com/croessner/syncbinder/internal/itip"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

const calendarType = "text/calendar"

// calendars is the format of CalDAV.
type calendars struct{ prodID string }

func (f calendars) converter(r *groupware.Reader, c *store.Collection) *icalconv.Converter {
	return &icalconv.Converter{Zones: r.Rules, Prefer: r.Prefer(c), Now: func() time.Time { return r.Now }, ProdID: f.prodID}
}

// key tells the events of one resource apart: "" is the series itself.
func key(o groupware.Object) string { return jsobj.Text(o, "recurrenceId") }

func (f calendars) read(ctx context.Context, w *groupware.Writer, c *store.Collection, text string) (string, func(here, elsewhere []*store.Item) ([]groupware.Incoming, error), error) {
	conv := f.converter(&w.Reader, c)
	text = instructions(w, text)

	sent, err := conv.Read(text)
	if err != nil {
		return "", nil, err
	}

	if jscal.IsTask(sent[0]) != (c.Kind == store.TaskList) {
		return "", nil, fmt.Errorf("%w, and only where the collection is for them", icalconv.ErrComponent)
	}

	// shown are the events as the program can have seen them.
	shown := func(items []*store.Item) (map[string]groupware.Object, error) {
		if len(items) == 0 {
			return nil, nil //nolint:nilnil // there are none
		}

		events, err := embed(ctx, &w.Reader, items)
		if err != nil {
			return nil, err
		}

		before, err := conv.Write(events...)
		if err != nil {
			return nil, err
		}

		all, err := conv.Read(seen(before, text))
		if err != nil {
			return nil, err
		}

		found := map[string]groupware.Object{}
		for _, o := range all {
			found[key(o)] = o
		}

		return found, nil
	}

	return jsobj.Text(sent[0], "uid"), func(here, elsewhere []*store.Item) ([]groupware.Incoming, error) {
		before, err := shown(here)
		if err = errors.Join(err, organizedByOwner(&w.Reader, here, sent)); err != nil {
			return nil, err
		}

		others, err := shown(elsewhere)
		if err != nil {
			return nil, err
		}

		all := make([]groupware.Incoming, len(sent))

		for n, o := range sent {
			all[n].Data = o
			is := func(i *store.Item) bool { return key(i.Data) == key(o) }

			if i := slices.IndexFunc(here, is); i >= 0 {
				all[n].Item = here[i]
				if all[n].Data, err = merge(here[i].Data, before[key(o)], o); err != nil {
					return nil, err
				}
			} else if i := slices.IndexFunc(elsewhere, is); i >= 0 {
				if !same(others[key(o)], o) {
					return nil, groupware.ErrOtherContents
				}

				all[n] = groupware.Incoming{Data: elsewhere[i].Data, Item: elsewhere[i]}
			}
		}

		return all, nil
	}, nil
}

// organizedByOwner refuses an event that somebody puts into the calendar of
// another person in the name of a third one (caldav-sharing, section 5.5.5).
func organizedByOwner(r *groupware.Reader, here []*store.Item, sent []groupware.Object) error {
	if r.IsOwner() {
		return nil
	}

	allowed := groupware.AddressesOf(r.Name)
	for _, i := range here {
		allowed = append(allowed, jsobj.Text(i.Data, "organizerCalendarAddress"))
	}

	for _, o := range sent {
		who := jsobj.Text(o, "organizerCalendarAddress")
		if who != "" && !slices.ContainsFunc(allowed, func(a string) bool { return itip.Same(a, who) }) {
			return condition(http.StatusForbidden, davxml.New(davxml.CalDAV, "valid-organizer"), "the organizer has to be the owner of the calendar")
		}
	}

	return nil
}

func embed(ctx context.Context, r *groupware.Reader, items []*store.Item) (all []groupware.Object, err error) {
	for _, i := range items {
		o, err := r.Embed(ctx, i.Data)
		if err != nil {
			return nil, err
		}

		all = append(all, o)
	}

	return all, nil
}

func (f calendars) write(ctx context.Context, r *groupware.Reader, c *store.Collection, items []*store.Item, want *node) (string, string, error) {
	contentType := calendarType + "; charset=utf-8; component=" + componentOf(c.Kind)

	if len(items) == 0 {
		return "", "", store.ErrNotFound
	}

	if err := supportedCalendarData(want); err != nil {
		return "", "", err
	}

	events, err := embed(ctx, r, items)
	if err != nil {
		return "", "", err
	}

	expanded := want.Get(davxml.CalDAV, "expand")
	limited := want.Get(davxml.CalDAV, "limit-recurrence-set")

	if expanded != nil || limited != nil {
		if events, err = f.reduce(r, c, events, expanded, limited); err != nil {
			return "", "", err
		}
	}

	text, err := f.converter(r, c).Write(events...)
	if err == nil {
		text, err = delivered(ctx, r, items[0].UID, text)
	}

	if err != nil {
		return "", "", err
	}

	if comp := want.Get(davxml.CalDAV, "comp"); comp != nil {
		all, err := contentline.Parse(text, contentline.DefaultLimits)
		if err != nil {
			return "", "", err
		}

		pickComponent(all[0], comp)
		text = all[0].String()
	}

	return text, contentType, nil
}

func supportedCalendarData(want *node) error {
	if want == nil {
		return nil
	}

	t, typed := want.Attr("content-type")
	if v, ok := want.Attr("version"); typed && t != calendarType || ok && v != "2.0" {
		return condition(http.StatusForbidden, davxml.New(davxml.CalDAV, "supported-calendar-data"), "only iCalendar 2.0 is possible")
	}

	return nil
}

// pickComponent reduces a component to what a request names (RFC 4791, section
// 9.6.1).
func pickComponent(c *contentline.Component, want *node) {
	if want.Get(davxml.CalDAV, "allprop") == nil {
		pick(c, want.All(davxml.CalDAV, "prop"))
	}

	if want.Get(davxml.CalDAV, "allcomp") != nil {
		return
	}

	parts := want.All(davxml.CalDAV, "comp")

	c.Components = slices.DeleteFunc(c.Components, func(in *contentline.Component) bool {
		for _, p := range parts {
			if n, _ := p.Attr("name"); strings.EqualFold(n, in.Name) {
				pickComponent(in, p)

				return false
			}
		}

		return true
	})
}

// period is a time-range of a request. A zero side is open.
type period struct{ from, to time.Time }

func parseRange(n *node) (p period, err error) {
	for name, side := range map[string]*time.Time{"start": &p.from, "end": &p.to} {
		if v, ok := n.Attr(name); ok {
			if *side, err = utc(v); err != nil {
				return p, invalidFilter(davxml.CalDAV, "a time has to be in UTC")
			}

			if side.Before(caltime.Min.In(time.UTC)) {
				return p, condition(http.StatusForbidden, davxml.New(davxml.CalDAV, "min-date-time"), "the time is too early")
			} else if side.After(caltime.Max.In(time.UTC)) {
				return p, condition(http.StatusForbidden, davxml.New(davxml.CalDAV, "max-date-time"), "the time is too late")
			}
		}
	}

	if p.from.IsZero() && p.to.IsZero() || !p.to.IsZero() && !p.to.After(p.from) {
		return p, invalidFilter(davxml.CalDAV, "the time range is empty")
	}

	return p, nil
}

// utc reads a time in UTC. time.Parse alone would take fractions too.
func utc(v string) (time.Time, error) {
	t, err := time.Parse("20060102T150405Z", v)
	if err == nil && stamp(t) != v {
		err = caltime.ErrLocal
	}

	return t, err
}

// closed reads a period that needs both sides.
func closed(n *node) (period, error) {
	p, err := parseRange(n)
	if err == nil && (p.from.IsZero() || p.to.IsZero()) {
		err = refuse(http.StatusBadRequest, "start and end are needed")
	}

	return p, err
}

func (p period) contains(t time.Time) bool {
	return !t.Before(p.from) && (p.to.IsZero() || t.Before(p.to))
}

// touches reports whether something overlaps the period (RFC 4791, section
// 9.9).
func (p period) touches(start, end time.Time) bool {
	return p.contains(start) || end.After(p.from) && (p.to.IsZero() || start.Before(p.to))
}

func (p period) within(limit time.Duration) error {
	if p.to.Sub(p.from) > limit {
		return condition(http.StatusForbidden, dav("number-of-matches-within-limits"), "the period is too long")
	}

	return nil
}

// reduce expands series to their occurrences in a period, or leaves out the
// exceptions beyond it.
func (f calendars) reduce(r *groupware.Reader, c *store.Collection, events []groupware.Object, expanded, limited *node) (all []groupware.Object, err error) {
	which := expanded
	if which == nil {
		which = limited
	}

	p, err := closed(which)
	if err != nil {
		return nil, err
	}

	loc := r.Location([]*store.Collection{c})

	for _, e := range events {
		s, err := jscal.Open(e, r.Rules, loc)
		if err != nil {
			return nil, err
		}

		if expanded == nil {
			one, err := limitOverrides(r.Rules, s, e, loc, p)
			if err != nil {
				return nil, err
			}

			all = append(all, one)

			continue
		}

		if err := p.within(r.User.Tenant.Limits.SearchedDuration); err != nil {
			return nil, err
		}

		found, err := s.Between(p.from, p.to, r.User.Tenant.Limits.Occurrences, p.concerns)
		if err != nil {
			return nil, err
		}

		for _, o := range found {
			all = append(all, inUTC(r.Rules, o))
		}
	}

	return all, nil
}

// inUTC returns an occurrence with its times in UTC, unless they have no zone.
func inUTC(z *caltime.Zones, o jscal.Occurrence) groupware.Object {
	e := jsobj.Clone(o.Event)

	if zone, ok := z.Get(jsobj.Text(e, "recurrenceIdTimeZone")); ok {
		if id, err := caltime.ParseLocal(key(e)); err == nil {
			e["recurrenceId"], e["recurrenceIdTimeZone"] = caltime.Of(id.In(zone), time.UTC).String(), caltime.UTC
		}
	}

	if e["timeZone"] == nil {
		return e
	}

	if jscal.IsTask(e) {
		return taskInUTC(e, o)
	}

	delete(e, "endTimeZone")

	e["start"], e["timeZone"] = caltime.Of(o.Start, time.UTC).String(), caltime.UTC
	e["duration"] = caltime.Duration{Seconds: int64(o.End.Sub(o.Start) / time.Second)}.String()

	return e
}

// limitOverrides leaves out the exceptions that neither lie in the period nor
// would without the exception (RFC 4791, section 9.6.6).
func limitOverrides(z *caltime.Zones, s *jscal.Series, e groupware.Object, loc *time.Location, p period) (groupware.Object, error) {
	overrides, ok := e["recurrenceOverrides"].(groupware.Object)
	if !ok {
		return e, nil
	}

	in := map[string]bool{}

	if err := s.Each(p.from, p.to, func(o jscal.Occurrence) bool {
		in[o.ID] = p.concerns(o)

		return s.Patched(o.ID)
	}); err != nil {
		return nil, err
	}

	if zone, ok := z.Get(jsobj.Text(e, "timeZone")); ok {
		loc = zone
	}

	d := jscal.Length(e)
	kept := make(groupware.Object, len(overrides))

	for id, patch := range overrides {
		l, err := caltime.ParseLocal(id)
		if err != nil {
			return nil, err
		}

		changes, _ := patch.(groupware.Object)
		if kept[id] = patch; changes["excluded"] != true && !in[id] && !p.touches(l.In(loc), l.After(d, loc)) {
			kept[id] = groupware.Object{}
		}
	}

	e = jsobj.Clone(e)
	e["recurrenceOverrides"] = kept

	return e, nil
}

func (f calendars) properties() map[davxml.Name]property { return allCalendarProperties }

var calendarProperties = map[davxml.Name]property{
	name(davxml.CalDAV, "calendar-home-set"): homeSet(davxml.CalDAV, "calendar-home-set"),
	name(davxml.CalDAV, "calendar-user-address-set"): only(at(atPrincipal), fixed(func(q *request, s *resource) *node {
		n := davxml.New(davxml.CalDAV, "calendar-user-address-set")

		addresses := q.person.Addresses()
		if h := q.host(s.at.account); h != nil {
			addresses = groupware.AddressesOf(h.Name)
		}

		for _, a := range addresses {
			n.Add(davxml.Href(a))
		}

		return n.Add(davxml.Href(q.href(s.at)))
	})),
	name(davxml.CalDAV, "calendar-user-type"): only(at(atPrincipal), text(davxml.CalDAV, "calendar-user-type", func(q *request, s *resource) string {
		if h := q.host(s.at.account); h != nil {
			switch h.Kind {
			case store.Room:
				return "ROOM"
			case store.Equipment:
				return "RESOURCE"
			}
		}

		return "INDIVIDUAL"
	})),
	name(davxml.CalDAV, "calendar-description"): only(at(atCollection), worded(name(davxml.CalDAV, "calendar-description"), "description")),
	name(davxml.CalDAV, "calendar-timezone"): only(at(atCollection), func(q *request, s *resource) (*node, error) {
		zone := jsobj.Text(s.c.Data, "timeZone")
		if zone == "" {
			return nil, nil //nolint:nilnil // the calendar has none
		}

		text, err := calendars{q.prodID}.converter(s.r, s.c).ZoneText(zone)

		return davxml.Text(davxml.CalDAV, "calendar-timezone", text), err
	}),
	name(davxml.CalDAV, "supported-calendar-component-set"): only(at(atInbox, atOutbox, atCollection), fixed(func(_ *request, s *resource) *node {
		if s.c != nil {
			return componentSet(s.c.Kind)
		}

		return componentSet(store.Calendar)
	})),
	// Which sets a new calendar can have, by CalendarServer.
	name(davxml.CalDAV, "supported-calendar-component-sets"): only(at(atHome), fixed(func(*request, *resource) *node {
		return davxml.New(davxml.CalDAV, "supported-calendar-component-sets", componentSet(store.Calendar), componentSet(store.TaskList))
	})),
	name(davxml.CalDAV, "supported-calendar-data"): only(at(atCollection), fixed(func(*request, *resource) *node {
		return davxml.New(davxml.CalDAV, "supported-calendar-data", davxml.New(davxml.CalDAV, "calendar-data").With("content-type", calendarType).With("version", "2.0"))
	})),
	name(davxml.CalDAV, "supported-rscale-set"): only(at(atCollection), fixed(func(*request, *resource) *node {
		return davxml.New(davxml.CalDAV, "supported-rscale-set", davxml.Text(davxml.CalDAV, "supported-rscale", "GREGORIAN"))
	})),
	name(davxml.CalDAV, "supported-collation-set"): only(at(atCollection, atObject), fixed(func(*request, *resource) *node { return collationSet(davxml.CalDAV) })),
	name(davxml.CalDAV, "max-resource-size"):       only(at(atCollection), text(davxml.CalDAV, "max-resource-size", maxResource)),
	name(davxml.CalDAV, "max-attendees-per-instance"): only(at(atCollection), text(davxml.CalDAV, "max-attendees-per-instance", func(q *request, _ *resource) string {
		return strconv.Itoa(q.user.Tenant.Limits.Participants)
	})),
	name(davxml.CalDAV, "min-date-time"): only(at(atCollection), text(davxml.CalDAV, "min-date-time", func(*request, *resource) string { return stamp(caltime.Min.In(time.UTC)) })),
	name(davxml.CalDAV, "max-date-time"): only(at(atCollection), text(davxml.CalDAV, "max-date-time", func(*request, *resource) string { return stamp(caltime.Max.In(time.UTC)) })),
	transparency: only(func(s *resource) bool { return s.at.level == atCollection && s.c.Kind == store.Calendar }, fixed(func(_ *request, s *resource) *node {
		return davxml.New(davxml.CalDAV, "schedule-calendar-transp", davxml.New(davxml.CalDAV, map[bool]string{true: "transparent", false: "opaque"}[s.c.Data["includeInAvailability"] == "none"]))
	})),
	name(davxml.Apple, "calendar-color"): only(at(atCollection), text(davxml.Apple, "calendar-color", func(_ *request, s *resource) string {
		c := jsobj.Text(s.c.Data, "color")
		if len(c) == 4 && c[0] == '#' {
			return "#" + strings.Repeat(c[1:2], 2) + strings.Repeat(c[2:3], 2) + strings.Repeat(c[3:4], 2)
		} else if strings.HasPrefix(c, "#") {
			return c
		}

		return "" // the programs know no names of colors
	})),
	name(davxml.Apple, "calendar-order"): only(at(atCollection), text(davxml.Apple, "calendar-order", func(_ *request, s *resource) string {
		n, _ := s.c.Data["sortOrder"].(float64)

		return strconv.Itoa(int(n))
	})),
}

var transparency = name(davxml.CalDAV, "schedule-calendar-transp")

func stamp(t time.Time) string { return t.UTC().Format("20060102T150405Z") }

var appleColor = regexp.MustCompile(`^#[0-9A-Fa-f]{6}([0-9A-Fa-f]{2})?$`)

func setColor(_ *request, _ *groupware.Reader, data groupware.Object, n *node) error {
	if data["color"] = nil; n == nil {
		return nil
	}

	c := n.Value()
	if !appleColor.MatchString(c) {
		return refuse(http.StatusConflict, "the color has to be #RRGGBB")
	}

	data["color"] = c[:7] // without the opacity

	return nil
}

func setTransparency(_ *request, _ *groupware.Reader, data groupware.Object, n *node) error {
	switch hidden := n.Get(davxml.CalDAV, "transparent") != nil; {
	case hidden:
		data["includeInAvailability"] = "none"
	case data["includeInAvailability"] == "none":
		data["includeInAvailability"] = nil
	}

	return nil
}

func setZone(q *request, r *groupware.Reader, data groupware.Object, n *node) error {
	if data["timeZone"] = nil; n == nil {
		return nil
	}

	zone, err := calendars{q.prodID}.converter(r, &store.Collection{Kind: store.Calendar, Data: data}).Zone(n.Value())
	data["timeZone"] = zone

	return err
}
