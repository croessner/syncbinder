// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package itip

import (
	"testing"

	"github.com/croessner/syncbinder/internal/jsobj"
)

// TestCancellation: the status says whether an event ends for all or only for
// one person, and the number is always a new one (RFC 5546, section 3.2.5).
func TestCancellation(t *testing.T) {
	second := `"recurrenceOverrides":{"2026-05-11T10:00:00":`

	for _, c := range []struct {
		name, before, after string
		ends                bool
		number              float64
	}{
		{"deleted", `{}`, ``, true, 2},
		{"deleted without a number", `{"sequence":null}`, ``, true, 1},
		{"deleted with the last number", `{"sequence":2147483647}`, ``, true, 2147483647},
		{"cancelled", `{}`, `{"status":"cancelled","sequence":7}`, true, 7},
		{"taken out", `{}`, `{"participants/c":null}`, false, 2},
		{"taken out without a number", `{"sequence":null}`, `{"sequence":null,"participants/c":null}`, false, 1},
		{"excluded", `{` + weekly + `}`, `{` + weekly + `,` + second + `{"excluded":true}}}`, true, 2},
		{"one cancelled", `{` + weekly + `}`, `{` + weekly + `,` + second + `{"status":"cancelled"}}}`, true, 2},
		{"taken out of one", `{` + weekly + `}`, `{` + weekly + `,` + second + `{"participants/c":null}}}`, false, 2},
	} {
		var after Object
		if c.after != "" {
			after = event(t, c.after)
		}

		all, err := side(t, ann).Messages(event(t, c.before), after, Wish{})
		if err != nil {
			t.Fatal(c.name, err)
		}

		found := false

		for _, m := range all {
			if m.Method != Cancel || !Same(m.To, cleo) {
				continue
			}

			found = true

			if e := m.Events[0]; (e["status"] == cancelled) != c.ends || e[sequence] != c.number {
				t.Errorf("%s: status %v, number %v", c.name, e["status"], e[sequence])
			}
		}

		if !found {
			t.Errorf("%s: no cancellation", c.name)
		}
	}
}

// TestAddresses: a mail names participants by their mail address only (RFC 6047,
// section 2.3).
func TestAddresses(t *testing.T) {
	e := event(t, `{"participants/c/calendarAddress":"urn:example:c","participants/d":{"calendarAddress":"/principals/dan","email":"dan@example.org"},
		"participants/g":{"name":"Guest"}}`)

	all, err := side(t, ann).Messages(nil, e, Wish{})
	if err != nil {
		t.Fatal(err)
	}

	for _, m := range all {
		if !Same(m.To, ben) {
			continue
		}

		in := m.Events[0][participants]
		if jsobj.Inner(in, "c") != nil || jsobj.Inner(in, "g") == nil || jsobj.Text(jsobj.Inner(in, "d"), address) != "mailto:dan@example.org" {
			t.Errorf("%s", jsonOf(t, m.Events[0]))
		}
	}

	if jsobj.Text(jsobj.Inner(e[participants], "d"), address) != "/principals/dan" {
		t.Error("the event itself changed")
	}
}
