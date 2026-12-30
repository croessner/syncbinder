// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"math"
	"slices"
	"strconv"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// Tasks follow draft-ietf-jmap-tasks-07 of November 2026. Most of it is as for
// events, here is what is not.

// checkTask checks what the draft demands beyond JSCalendar. A task that came
// over CalDAV and does not meet it can still be changed otherwise.
func (s *itemRun) checkTask(o, old groupware.Object) error {
	if s.kind != store.Task {
		return nil
	}

	if v := o["sortOrder"]; v != nil {
		if n, ok := v.(float64); !ok || n < 0 || n > math.MaxInt32 || n != math.Trunc(n) {
			return wrongProperty("sortOrder", "not a number from 0 to 2147483647")
		}
	}

	timeless := func(o groupware.Object) bool { return o["recurrenceRule"] != nil && o["start"] == nil }
	if timeless(o) && !timeless(old) {
		return wrongProperty("recurrenceRule", "a task that recurs needs a start")
	}

	if id := ringsWithout(o); id != "" && ringsWithout(old) == "" {
		return wrongProperty("alerts", "the alert "+strconv.Quote(clip(id))+" depends on a time that the task does not have")
	}

	return nil
}

// ringsWithout looks for an alert without the time that it depends on, also in
// the occurrences that differ.
func ringsWithout(o groupware.Object) string {
	if id := jscal.RingsWithout(o); id != "" {
		return id
	}

	for _, at := range jsobj.Keys(o["recurrenceOverrides"]) {
		patch := jsobj.Inner(o["recurrenceOverrides"], at)
		if patch["excluded"] == true {
			continue
		}

		// One that cannot be read is refused with its reason later.
		if one, err := jscal.OccurrenceOf(o, at, patch); err == nil {
			if id := jscal.RingsWithout(one); id != "" {
				return id
			}
		}
	}

	return ""
}

// inProgress is the condition progress.
func inProgress(raw jsontext.Value) (func(groupware.Object) bool, *methodError) {
	var wanted []string
	if raw.Kind() != '[' || !fits(raw, &wanted) || json.Unmarshal(raw, &wanted) != nil {
		return nil, invalidArguments("progress is not a list of strings")
	}

	return func(o groupware.Object) bool { return slices.Contains(wanted, jscal.Progress(o)) }, nil
}

// progressOrder is the order of the states of a task.
var progressOrder = []string{"needs-action", "in-process", "completed", "failed", "cancelled"}

// numberKey writes a number so that its text has the same order.
func numberKey(n float64) string {
	s := strconv.FormatInt(int64(n), 10)

	return ("0000000000" + s)[min(len(s), 10):]
}

// taskKey is what a task is sorted by, "" for what it does not have.
func taskKey(o groupware.Object, property string) string {
	if property == "progress" {
		at := slices.Index(progressOrder, jscal.Progress(o))
		if at < 0 {
			at = len(progressOrder)
		}

		return numberKey(float64(at))
	}

	n, ok := o[property].(float64)
	if !ok && property != "sortOrder" {
		return ""
	}

	return numberKey(n)
}
