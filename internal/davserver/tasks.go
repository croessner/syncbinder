// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/davxml"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jcal"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// Task lists lie next to the calendars, as calendars for tasks only. Programs
// tell both apart by the components that they can hold.

// componentOf is the component that the objects of a collection are.
func componentOf(k store.Kind) string {
	if k == store.TaskList {
		return "VTODO"
	}

	return "VEVENT"
}

func componentSet(k store.Kind) *node {
	return davxml.New(davxml.CalDAV, "supported-calendar-component-set", davxml.New(davxml.CalDAV, "comp").With("name", componentOf(k)))
}

// begins reports whether the period begins before a time, or with it if that is
// enough.
func (p period) begins(t time.Time, same bool) bool {
	return p.from.Before(t) || same && p.from.Equal(t)
}

// ends reports whether the period ends after a time, or with it if that is
// enough. A period without an end does.
func (p period) ends(t time.Time, same bool) bool {
	return p.to.IsZero() || p.to.After(t) || same && p.to.Equal(t)
}

// concerns reports whether an occurrence matches the period of a request (RFC
// 4791, section 9.9).
func (p period) concerns(o jscal.Occurrence) bool {
	if !jscal.IsTask(o.Event) {
		return p.touches(o.Start, o.End)
	}

	switch starts, due := o.Event["start"] != nil, o.Event["due"] != nil; {
	case starts && due:
		return (p.begins(o.End, false) || p.begins(o.Start, true)) && (p.ends(o.Start, false) || p.ends(o.End, true))
	case starts:
		return p.begins(o.Start, true) && p.ends(o.Start, false)
	case due:
		return p.begins(o.End, false) && p.ends(o.End, true)
	}

	return p.untimed(o.Event)
}

// untimed is concerns for a task that has neither a start nor a due time.
func (p period) untimed(e groupware.Object) bool {
	created, err := time.Parse(time.RFC3339, jsobj.Text(e, "created"))
	completed, done := completedAt(e)

	switch {
	case err == nil && done:
		return (p.begins(created, true) || p.begins(completed, true)) && (p.ends(created, true) || p.ends(completed, true))
	case done:
		return p.begins(completed, true) && p.ends(completed, true)
	case err == nil:
		return p.ends(created, false)
	}

	return true
}

// completedAt is the time at which a task was completed, false if it does not
// say one. JSCalendar has no such property, so that of iCalendar is preserved.
func completedAt(e groupware.Object) (time.Time, bool) {
	all, _ := jsobj.Inner(e, "iCalendar")["properties"].([]any)
	for _, v := range all {
		if p, ok := jcal.ParseProperty(v); ok && p.Name == "COMPLETED" {
			t, err := time.Parse("20060102T150405Z", p.Value)

			return t, err == nil
		}
	}

	return time.Time{}, false
}

// taskInUTC changes the times of an occurrence of a task to UTC.
func taskInUTC(e groupware.Object, o jscal.Occurrence) groupware.Object {
	for name, t := range map[string]time.Time{"start": o.Start, "due": o.End} {
		if e[name] != nil {
			e[name] = caltime.Of(t, time.UTC).String()
		}
	}

	e["timeZone"] = caltime.UTC

	return e
}
