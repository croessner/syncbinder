// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"crypto/rand"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// newUID is a random UUID.
func newUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80

	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// hasPeople looks for a participant, also among those of single occurrences.
func hasPeople(o groupware.Object, match func(groupware.Object) bool) bool {
	in := func(v any) bool {
		return slices.ContainsFunc(jsobj.Keys(v), func(id string) bool {
			p := jsobj.Inner(v, id)

			return p != nil && match(p)
		})
	}

	if in(o["participants"]) {
		return true
	}

	for _, id := range jsobj.Keys(o["recurrenceOverrides"]) {
		for pointer, v := range jsobj.Inner(o["recurrenceOverrides"], id) {
			path := jsobj.Path(pointer)

			if path[0] != "participants" {
				continue
			}

			if p, ok := v.(groupware.Object); ok && (len(path) == 1 && in(p) || len(path) == 2 && match(p)) {
				return true
			}
		}
	}

	return false
}

// Properties of an event that JMAP defines. The first ones cannot differ for
// one occurrence.
var (
	wholeSeries = []string{
		"id", "baseEventId", "calendarIds", "isOrigin", "isDraft", "utcStart", "utcEnd", "mayInviteSelf", "mayInviteOthers", "hideAttendees",
		"baseTaskId", "taskListIds",
	}
	flags = []string{"isDraft", "useDefaultAlerts", "mayInviteSelf", "mayInviteOthers", "hideAttendees"}
)

// unnoticed are the properties whose change is of no interest to others.
var unnoticed = []string{"updated", "created", "sequence", "isDraft", "keywords", "color", "freeBusyStatus", "useDefaultAlerts", "alerts"}

func checkEvent(o, old groupware.Object) error {
	for _, name := range flags {
		switch v := o[name].(type) {
		case nil:
		case bool:
			if !v {
				delete(o, name)
			}
		default:
			return wrongProperty(name, "not true or false")
		}
	}

	if old != nil && old["isDraft"] != true && o["isDraft"] == true {
		return wrongProperty("isDraft", "an event cannot become a draft again")
	}

	for _, id := range jsobj.Keys(o["recurrenceOverrides"]) {
		for pointer := range jsobj.Inner(o["recurrenceOverrides"], id) {
			if name := jsobj.Path(pointer)[0]; slices.Contains(wholeSeries, name) {
				return wrongProperty("recurrenceOverrides", name+" cannot differ for one occurrence")
			}
		}
	}

	return nil
}

// finishEvent sets what the server has to set.
func (s *itemRun) finishEvent(k *work, n *store.Item) error {
	var old groupware.Object
	if k.old != nil {
		old = k.old.Data
	}

	if err := checkEvent(n.Data, old); err != nil {
		return err
	}

	now := utc(s.w.Now)

	setDefaults(n.Data, groupware.Object{"@type": map[store.Kind]string{store.Event: "Event", store.Task: jscal.Task}[s.kind], "version": jscal.Version})

	if err := s.checkTask(n.Data, old); err != nil {
		return err
	}

	if old == nil {
		setDefaults(n.Data, groupware.Object{"uid": newUID(), "created": now})
	}

	person := func(p groupware.Object) bool { return p["calendarAddress"] != nil }
	if all := s.w.OwnerAddresses(); n.Data["organizerCalendarAddress"] == nil && len(all) > 0 && hasPeople(n.Data, person) && !hasPeople(old, person) {
		n.Data["organizerCalendarAddress"] = all[0]
	}

	// An event of somebody else keeps their time, or messages about it could not
	// be compared any more.
	switch origin := s.kind == store.Task || s.isOrigin(n.Data); {
	case origin && !jsobj.Equal(n.Data, old):
		s.count(n.Data, old, now)
	case !origin && n.Data["updated"] == nil:
		return wrongProperty("updated", "is needed for an event with another organizer")
	}

	n.UID = jsobj.Text(n.Data, "uid")
	keep(n, k.old)

	return nil
}

// count notes the time and the number of a change of an event that this
// account is the origin of.
func (s *itemRun) count(o, old groupware.Object, now string) {
	if o["updated"] = now; jsobj.Text(o, "created") > now {
		o["created"] = now
	}

	if old == nil {
		return
	}

	before, _ := old["sequence"].(float64)

	after, isNumber := o["sequence"].(float64)
	if o["sequence"] != nil && !isNumber || after > before {
		return
	}

	for name := range news(old, o) {
		if !slices.Contains(unnoticed, name) {
			o["sequence"] = min(before+1, math.MaxInt32)

			return
		}
	}

	if before > 0 {
		o["sequence"] = before
	}
}

// series opens an event as the changes so far leave it.
func (s *itemRun) series(k *work) (*jscal.Series, error) {
	o := jsobj.Clone(k.view)
	for _, name := range []string{"id", placesOf(s.kind), "isOrigin"} {
		delete(o, name)
	}

	if err := jscal.Validate(o, s.w.Rules); err != nil {
		return nil, wrongProperty("recurrenceOverrides", err.Error())
	}

	all, err := jscal.Open(o, s.w.Rules, time.UTC)
	if err != nil {
		return nil, wrongProperty("recurrenceRule", err.Error())
	}

	return all, nil
}

// instance is one occurrence as the changes so far leave it.
func (s *itemRun) instance(k *work, recurrence string) (groupware.Object, error) {
	all, err := s.series(k)
	if err != nil {
		return nil, err
	}

	o, ok, err := all.Occurrence(recurrence)
	if err != nil {
		return nil, wrongProperty("recurrenceRule", err.Error())
	}

	if !ok || !all.Recurs() {
		return nil, groupware.ErrNotFound
	}

	return s.instanceView(o, k.old, recurrence), nil
}

func (s *itemRun) override(k *work, recurrence string, patch groupware.Object) {
	all, ok := k.view["recurrenceOverrides"].(groupware.Object)
	if !ok {
		all = groupware.Object{}
		k.view["recurrenceOverrides"] = all
	}

	all[recurrence] = patch
}

func (s *itemRun) exclude(k *work, recurrence string) error {
	if _, err := s.instance(k, recurrence); err != nil {
		return err
	}

	s.override(k, recurrence, groupware.Object{"excluded": true})

	return nil
}

// patchInstance changes one occurrence and returns it as the client expects it.
func (s *itemRun) patchInstance(k *work, recurrence string, patch groupware.Object) (groupware.Object, error) {
	is, err := s.instance(k, recurrence)
	if err != nil {
		return nil, err
	}

	expected, err := jsobj.Apply(is, patch)
	if err != nil {
		return nil, err
	}

	change := groupware.Object{}

	for pointer, v := range patch {
		name := jsobj.Path(pointer)[0]

		switch {
		case name == "utcStart" || name == "utcEnd":
		case !slices.Contains(wholeSeries, name) && jscal.Patchable(pointer):
			change[pointer] = v
		case !jsobj.Equal(is[name], expected[name]):
			return nil, wrongProperty(name, "it cannot differ for one occurrence")
		}
	}

	wanted := jsobj.Clone(expected)
	if err := s.setTimes(wanted, patch); err != nil {
		return nil, err
	}

	for _, name := range []string{"start", "timeZone", "duration"} {
		if !jsobj.Equal(wanted[name], expected[name]) {
			change[name] = wanted[name]
		}
	}

	before := jsobj.Clone(jsobj.Inner(k.view["recurrenceOverrides"], recurrence))
	if before == nil {
		before = groupware.Object{}
	}

	if err := merge(before, change); err != nil {
		return nil, err
	}

	s.override(k, recurrence, before)

	return withoutUTC(expected), nil
}

// merge adds a patch to another one that comes before it.
func merge(before, patch groupware.Object) error {
	for _, pointer := range jsobj.SortedKeys(patch) {
		inside := false

		for at := range before {
			switch {
			case strings.HasPrefix(at, pointer+"/"):
				delete(before, at)
			case strings.HasPrefix(pointer, at+"/"):
				inside = true

				o, err := jsobj.Apply(groupware.Object{"v": before[at]}, groupware.Object{"v" + pointer[len(at):]: patch[pointer]})
				if err != nil {
					return err
				}

				before[at] = o["v"]
			}
		}

		if !inside {
			before[pointer] = patch[pointer]
		}
	}

	return nil
}

func withoutUTC(o groupware.Object) groupware.Object {
	delete(o, "utcStart")
	delete(o, "utcEnd")

	return o
}

func readUTC(o groupware.Object, name string) (time.Time, error) {
	t, err := caltime.ParseUTCSeconds(jsobj.Text(o, name))
	if err != nil {
		return t, wrongProperty(name, "not a time in UTC")
	}

	return t, nil
}

// setTimes turns utcStart and utcEnd into start and duration. given has the
// properties that the client set.
func (s *itemRun) setTimes(o, given groupware.Object) error {
	defer withoutUTC(o)

	for name, other := range map[string]string{"utcStart": "start", "utcEnd": "duration"} {
		if o[name] != nil && s.kind == store.Task {
			return wrongProperty(name, "only for events")
		}

		if given[name] != nil && given[other] != nil {
			return wrongProperty(name, "not together with "+other)
		}
	}

	if o["utcStart"] == nil && o["utcEnd"] == nil {
		return nil
	}

	if o["timeZone"] == nil {
		o["timeZone"] = s.zoneOf(jsobj.Keys(o["calendarIds"]))
	}

	zone, ok := s.w.Rules.Get(jsobj.Text(o, "timeZone"))
	if !ok {
		return wrongProperty("timeZone", "not known")
	}

	if o["utcStart"] != nil {
		t, err := readUTC(o, "utcStart")
		if err != nil {
			return err
		}

		o["start"] = caltime.Of(t, zone).String()
	}

	return setEnd(o, zone)
}

// setEnd turns utcEnd into the duration.
func setEnd(o groupware.Object, zone *time.Location) error {
	if o["utcEnd"] == nil {
		return nil
	}

	end, err := readUTC(o, "utcEnd")
	if err != nil {
		return err
	}

	start, err := caltime.ParseLocal(jsobj.Text(o, "start"))
	if err != nil {
		return wrongProperty("start", err.Error())
	}

	if start.In(zone).After(end) {
		return wrongProperty("utcEnd", "before the start")
	}

	o["duration"] = caltime.Between(start, zone, caltime.Of(end, time.UTC), time.UTC).String()

	return nil
}

// zoneOf is the time zone that all of the calendars have, or UTC.
func (s *itemRun) zoneOf(calendars []string) string {
	name := ""

	for _, c := range s.collections {
		if !slices.Contains(calendars, c.ID) {
			continue
		}

		own := jsobj.Text(c.Data, "timeZone")
		if own == "" || name != "" && own != name {
			return caltime.UTC
		}

		name = own
	}

	if name == "" {
		return caltime.UTC
	}

	return name
}
