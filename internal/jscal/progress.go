// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jscal

import (
	"cmp"
	"slices"

	"github.com/croessner/syncbinder/internal/jsobj"
)

const (
	progressName = "progress"
	completed    = "completed"
)

// Progress is how far a task is. If it does not say so itself, that follows from
// what the participants say (section 4.2.5).
func Progress(task Object) string {
	if own := jsobj.Text(task, progressName); own != "" {
		return own
	}

	var all []string

	for _, id := range jsobj.Keys(task["participants"]) {
		all = append(all, cmp.Or(jsobj.Text(jsobj.Inner(task["participants"], id), progressName), "needs-action"))
	}

	switch {
	case len(all) == 0:
	case !slices.ContainsFunc(all, func(p string) bool { return p != completed }):
		return completed
	case slices.Contains(all, "failed"):
		return "failed"
	case slices.Contains(all, "in-process"):
		return "in-process"
	}

	return "needs-action"
}

// Finished reports whether nobody has to be reminded of a task any more.
func Finished(o Object) bool {
	return IsTask(o) && slices.Contains([]string{completed, "cancelled"}, Progress(o))
}

// RingsWithout is the ID of an alert that depends on a time that the task does
// not have, "" if there is none. An event always has both.
func RingsWithout(o Object) string {
	if !IsTask(o) {
		return ""
	}

	for _, id := range jsobj.Keys(o["alerts"]) {
		t := jsobj.Inner(jsobj.Inner(o["alerts"], id), triggerName)
		if kind := t["@type"]; kind != nil && kind != "OffsetTrigger" {
			continue
		}

		if needed := cmp.Or(map[any]string{"end": "due"}[t["relativeTo"]], "start"); o[needed] == nil {
			return id
		}
	}

	return ""
}
