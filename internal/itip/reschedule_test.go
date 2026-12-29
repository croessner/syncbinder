// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package itip

import (
	"testing"

	"github.com/croessner/syncbinder/internal/jsobj"
)

// cleoAt is the answer that is noted for one occurrence, or for the event.
func cleoAt(t *testing.T, e Object, id string) string {
	t.Helper()

	if id != "" {
		one, err := at(e, id)
		if err != nil {
			t.Fatal(err)
		}

		e = one
	}

	_, p := find(e, cleo)

	return jsobj.Text(p, status)
}

func TestReschedule(t *testing.T) {
	const (
		second = "2026-05-11T10:00:00"
		third  = "2026-05-18T10:00:00"
	)

	for name, c := range map[string]struct {
		before, after string
		moved         bool
		all, one      string // what is noted then for the event and the second occurrence
	}{
		"title":          {`{}`, `{"title":"New"}`, false, "tentative", ""},
		"start":          {`{}`, `{"start":"2026-05-04T11:00:00"}`, true, needsAction, ""},
		"new rule":       {`{}`, `{` + weekly + `}`, true, needsAction, needsAction},
		"ends earlier":   {`{"recurrenceRule":{"frequency":"weekly"}}`, `{"recurrenceRule":{"frequency":"weekly","until":"2026-06-01T00:00:00"}}`, false, "tentative", "tentative"},
		"ends later":     {`{"recurrenceRule":{"frequency":"weekly","until":"2026-06-01T00:00:00"}}`, `{"recurrenceRule":{"frequency":"weekly","until":"2026-07-01T00:00:00"}}`, true, needsAction, needsAction},
		"one moves":      {`{` + weekly + `}`, `{` + weekly + `,"recurrenceOverrides":{"` + second + `":{"start":"2026-05-11T12:00:00"}}}`, true, "tentative", needsAction},
		"one is renamed": {`{` + weekly + `}`, `{` + weekly + `,"recurrenceOverrides":{"` + second + `":{"title":"x"}}}`, false, "tentative", "tentative"},
		"one comes back": {`{` + weekly + `,"recurrenceOverrides":{"` + second + `":{"excluded":true}}}`, `{` + weekly + `}`, true, "tentative", needsAction},
		"one is gone":    {`{` + weekly + `}`, `{` + weekly + `,"recurrenceOverrides":{"` + third + `":{"excluded":true}}}`, false, "tentative", "tentative"},
		"answers of one": {
			`{` + weekly + `}`, `{` + weekly + `,"duration":"PT2H","recurrenceOverrides":{"` + second + `":{"participants/c/participationStatus":"declined"}}}`, true, needsAction, needsAction,
		},
		"another person at one": {
			`{` + weekly + `}`, `{` + weekly + `,"duration":"PT2H","recurrenceOverrides":{"` + second + `":{"participants/c":{"calendarAddress":"mailto:cleo@example.net","participationStatus":"accepted","scheduleSequence":1}}}}`,
			true, needsAction, needsAction,
		},
	} {
		before, after := event(t, c.before), event(t, c.after)

		moved, err := side(t, ann).Reschedule(before, after)
		if err != nil || moved != c.moved {
			t.Errorf("%s: %v %v", name, moved, err)
		}

		if got := cleoAt(t, after, ""); got != c.all {
			t.Errorf("%s: %s", name, got)
		}

		if c.one != "" {
			if got := cleoAt(t, after, second); got != c.one {
				t.Errorf("%s: second %s", name, got)
			}
		}

		if _, p := find(after, ann); p[status] != "accepted" {
			t.Errorf("%s: the organizer is asked", name)
		}
	}

	// An attendee cannot ask others.
	after := event(t, `{"start":"2026-05-04T11:00:00"}`)
	if moved, err := side(t, ben).Reschedule(event(t, `{}`), after); moved || err != nil || cleoAt(t, after, "") != "tentative" {
		t.Error(moved, err)
	}
}

func TestKeepAnswers(t *testing.T) {
	const second = "2026-05-11T10:00:00"

	stored := event(t, `{`+weekly+`,"participants/b/participationStatus":"accepted","recurrenceOverrides":{"`+second+`":{"participants/c/participationStatus":"declined"}}}`)
	sent := event(t, `{`+weekly+`,"title":"New","participants/c/participationStatus":null,"participants/a/participationStatus":"declined"}`)

	if err := side(t, ann).KeepAnswers(stored, sent); err != nil {
		t.Fatal(err)
	}

	if a, b, c := cleoAt(t, sent, ""), cleoAt(t, sent, second), cleoAt(t, sent, "2026-05-18T10:00:00"); a != "tentative" || b != "declined" || c != "tentative" {
		t.Error(a, b, c)
	}

	_, b := find(sent, ben)
	_, a := find(sent, ann)

	if b[status] != "accepted" || a[status] != "declined" || sent["title"] != "New" || len(jsobj.Keys(sent[overrides])) != 1 {
		t.Errorf("%v", sent)
	}

	if !OnlyAnswers(event(t, `{`+weekly+`}`), stored) || OnlyAnswers(stored, sent) {
		t.Error("only the answers differ")
	}
}
