// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jscal

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAlerts(t *testing.T) {
	const (
		before = `"a":{"trigger":{"offset":"-PT15M"}}`
		weekly = `"recurrenceRule":{"frequency":"weekly"}`
		snooze = `"s":{"trigger":{"@type":"AbsoluteTrigger","when":"%s"},"relatedTo":{"a":{"relation":{"snooze":true}}}}`
	)

	defaults := Object{}
	if err := json.Unmarshal([]byte(`{"d":{"trigger":{"offset":"-PT5M"}},"e":{"trigger":{"offset":"PT0S"},"action":"email"}}`), &defaults); err != nil {
		t.Fatal(err)
	}

	// The event is at 02:30 in Berlin on Friday, 2026-03-27, which is 01:30 in
	// UTC. The clocks change on Sunday.
	for _, c := range []struct{ name, more, from, to, want string }{
		{"offset", `"alerts":{` + before + `}`, "2026-03-27T00:00:00Z", "2026-03-28T00:00:00Z", "a 2026-03-27T01:15:00Z"},
		{"half open", `"alerts":{` + before + `,"b":{"trigger":{"offset":"-PT10M"}}}`, "2026-03-27T01:15:00Z", "2026-03-27T01:20:00Z", "a 2026-03-27T01:15:00Z"},
		{"end", `"duration":"PT2H","alerts":{"a":{"trigger":{"offset":"PT1M","relativeTo":"end"}}}`, "2026-03-27T00:00:00Z", "2026-03-28T00:00:00Z", "a 2026-03-27T03:31:00Z"},
		{"days on the calendar", `"start":"2026-03-30T08:00:00","alerts":{"a":{"trigger":{"offset":"-P2D"}}}`, "2026-03-27T00:00:00Z", "2026-03-30T00:00:00Z", "a 2026-03-28T07:00:00Z"},
		{"all day", `"timeZone":null,"start":"2026-03-28T00:00:00","showWithoutTime":true,"alerts":{"a":{"trigger":{"offset":"-PT4H"}}}`, "2026-03-27T00:00:00Z", "2026-03-30T00:00:00Z", "a 2026-03-27T10:00:00Z"},
		{"unknown trigger", `"alerts":{"a":{"trigger":{"@type":"Later","offset":"PT0S"}}}`, "2026-03-01T00:00:00Z", "2026-04-30T00:00:00Z", ""},
		{"seen", `"alerts":{"a":{"trigger":{"offset":"-PT15M"},"acknowledged":"2026-03-27T01:15:00Z"}}`, "2026-03-27T00:00:00Z", "2026-03-28T00:00:00Z", ""},
		{"seen once", weekly + `,"alerts":{"a":{"trigger":{"offset":"-PT15M"},"acknowledged":"2026-03-27T01:15:00Z"}}`, "2026-03-27T00:00:00Z", "2026-04-04T00:00:00Z", "a 2026-04-03T00:15:00Z 2026-04-03T02:30:00"},
		{
			"override", weekly + `,"alerts":{` + before + `},"recurrenceOverrides":{"2026-04-03T02:30:00":{"alerts/a/trigger/offset":"-PT30M"},"2026-04-10T02:30:00":{"excluded":true},
				"2026-04-17T02:30:00":{"start":"2026-04-18T02:30:00"}}`, "2026-04-01T00:00:00Z", "2026-04-20T00:00:00Z",
			"a 2026-04-03T00:00:00Z 2026-04-03T02:30:00, a 2026-04-18T00:15:00Z 2026-04-17T02:30:00",
		},
		{"long before", weekly + `,"alerts":{"a":{"trigger":{"offset":"-P4W"}}}`, "2027-01-01T00:00:00Z", "2027-01-02T00:00:00Z", "a 2027-01-01T01:30:00Z 2027-01-29T02:30:00"},
		{"fixed", `"alerts":{"a":{"trigger":{"@type":"AbsoluteTrigger","when":"2026-01-01T00:00:00Z"},"action":"email"}}`, "2026-01-01T00:00:00Z", "2026-01-02T00:00:00Z", "a 2026-01-01T00:00:00Z email"},
		{
			"snoozed while it lasts", weekly + `,"alerts":{` + before + `,` + strings.Replace(snooze, "%s", "2026-04-03T00:20:00Z", 1) + `}`, "2026-04-03T00:16:00Z", "2026-04-04T00:00:00Z",
			"s 2026-04-03T00:20:00Z 2026-04-03T02:30:00",
		},
		{
			"snoozed for long", weekly + `,"alerts":{` + before + `,` + strings.Replace(snooze, "%s", "2026-04-08T00:00:00Z", 1) + `}`, "2026-04-08T00:00:00Z", "2026-04-08T01:00:00Z",
			"s 2026-04-08T00:00:00Z 2026-04-03T02:30:00",
		},
		{
			"snoozed with a changed occurrence", weekly + `,"recurrenceOverrides":{"2026-04-10T02:30:00":{"title":"x"}},"alerts":{` + before + `,` + strings.Replace(snooze, "%s", "2026-04-08T00:00:00Z", 1) + `}`,
			"2026-04-08T00:00:00Z", "2026-04-08T01:00:00Z", "s 2026-04-08T00:00:00Z 2026-04-03T02:30:00",
		},
		{"the next one", weekly + `,"alerts":{"a":{"trigger":{"@type":"AbsoluteTrigger","when":"2026-04-08T00:00:00Z"}}}`, "2026-04-08T00:00:00Z", "2026-04-08T01:00:00Z", "a 2026-04-08T00:00:00Z 2026-04-10T02:30:00"},
		{"far away", weekly + `,"alerts":{"a":{"trigger":{"@type":"AbsoluteTrigger","when":"2025-01-01T00:00:00Z"}}}`, "2025-01-01T00:00:00Z", "2025-01-01T01:00:00Z", "a 2025-01-01T00:00:00Z 2026-03-27T02:30:00"},
		{"default", `"useDefaultAlerts":true,"alerts":{"x":{"trigger":{"offset":"-PT15M"}}}`, "2026-03-27T00:00:00Z", "2026-03-28T00:00:00Z", "d 2026-03-27T01:25:00Z, e 2026-03-27T01:30:00Z email"},
		{
			"default seen and snoozed", `"useDefaultAlerts":true,"alerts":{"d":{"trigger":{"offset":"-PT15M"},"acknowledged":"2026-03-27T01:26:00Z"},
				"s":{"trigger":{"@type":"AbsoluteTrigger","when":"2026-03-27T01:28:00Z"},"relatedTo":{"d":{"relation":{"snooze":true}}}}}`, "2026-03-27T00:00:00Z", "2026-03-27T01:29:00Z",
			"s 2026-03-27T01:28:00Z",
		},
	} {
		s, err := Open(event1(t, c.more), zones(t), time.FixedZone("", 10*3600))
		if err != nil {
			t.Fatal(c.name, err)
		}

		from, _ := time.Parse(time.RFC3339, c.from)
		to, _ := time.Parse(time.RFC3339, c.to)

		var got []string

		if err := s.Alerts(from, to, 1000, func(e Object) Object { return WithDefaults(e, defaults) }, func(a Alert) {
			text := a.ID + " " + a.At.UTC().Format(time.RFC3339)
			if a.Occurrence.ID != "" {
				text += " " + a.Occurrence.ID
			}

			if a.Email {
				text += " email"
			}

			got = append(got, text)
		}); err != nil {
			t.Error(c.name, err)
		}

		slices.Sort(got)

		if text := strings.Join(got, ", "); text != c.want {
			t.Errorf("%s: %q instead of %q", c.name, text, c.want)
		}
	}

	s, err := Open(event1(t, `"recurrenceRule":{"frequency":"secondly"},"alerts":{`+before+`}`), zones(t), time.UTC)
	if err != nil {
		t.Fatal(err)
	}

	if err := s.Alerts(time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC), 1000, func(e Object) Object { return WithDefaults(e, nil) }, func(Alert) {}); !errors.Is(err, ErrCalculate) {
		t.Error(err)
	}
}
