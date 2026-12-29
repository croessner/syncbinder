// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package icalconv

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// These tests follow what the standards demand of the text.

func lines(t *testing.T, c *Converter, method, event string) []string {
	t.Helper()

	text, err := c.WriteMessage(method, parse(t, `"@type":"Event","uid":"1","version":"2.0","updated":"2026-01-01T00:00:00Z",`+event))
	if err != nil {
		t.Fatal(err)
	}

	return strings.Split(strings.ReplaceAll(text, "\r\n ", ""), "\r\n")
}

func TestConformity(t *testing.T) {
	c := converter(t)
	date := `"start":"2026-01-02T00:00:00"`

	for _, tc := range []struct {
		name, method, event string
		want, not           []string
	}{
		{"request without a title", "request", date, []string{"SUMMARY:"}, nil},
		{"event without a title", "", date, nil, []string{"SUMMARY:"}},
		{
			"alarm", "", date + `,"alerts":{"my_alarm":{"trigger":{"offset":"-P1W1D"}},"8297c37d-ba2d-4476-91ae-c1eaa364f8e1":{"trigger":{"offset":"PT0S"}}}`,
			[]string{"TRIGGER:-P8D", "UID:" + uidOf("1", "my_alarm"), "JSID:my_alarm", "UID:8297c37d-ba2d-4476-91ae-c1eaa364f8e1"},
			[]string{"UID:my_alarm", "JSID:8297c37d-ba2d-4476-91ae-c1eaa364f8e1"},
		},
		{
			"participants", "", date + `,"organizerCalendarAddress":"mailto:a@example.org","participants":{"x":{"name":"Guest"},
			"y":{"calendarAddress":"mailto:b@example.org","role":"informational","description":"Hi"}}`,
			[]string{"PARTICIPANT-TYPE:ACTIVE", "PARTICIPANT-TYPE:INACTIVE"}, nil,
		},
		{
			"description", "", date + `,"description":"Hi","descriptionContentType":"text/html"`,
			[]string{"STYLED-DESCRIPTION;VALUE=TEXT;FMTTYPE=text/html:Hi", "DESCRIPTION;DERIVED=TRUE:Hi"}, nil,
		},
		{
			"days with hours", "", date + `,"duration":"P1D","showWithoutTime":true,"recurrenceRule":{"frequency":"daily","byHour":[0],"count":2}`,
			[]string{"DTSTART:20260102T000000", "RRULE:FREQ=DAILY;BYHOUR=0;COUNT=2", "SHOW-WITHOUT-TIME;VALUE=BOOLEAN:TRUE"}, []string{"DTSTART;VALUE=DATE:20260102"},
		},
		{
			"place", "", date + `,"locations":{"y":{"name":"Park","coordinates":"geo:1,2"}}`,
			[]string{"LOCATION;DERIVED=TRUE:Park", "GEO;DERIVED=TRUE:1;2", "COORDINATES;VALUE=URI:geo:1,2", "NAME:Park"}, []string{"GEO:1;2"},
		},
		{"point", "", date + `,"locations":{"y":{"coordinates":"geo:1,2"}}`, []string{"GEO;DERIVED=TRUE:1;2", "COORDINATES;VALUE=URI:geo:1,2"}, nil},
		{
			"icon from a file that is no image", "", date + `,"links":{"x":{"rel":"icon","href":"data:text/plain;base64,SGk="}}`,
			[]string{"LINK;VALUE=URI;JSID=x;LINKREL=icon:data:text/plain;base64,SGk="}, nil,
		},
	} {
		got := lines(t, c, tc.method, tc.event)

		for _, line := range tc.want {
			if !slices.Contains(got, line) {
				t.Errorf("%s: %s is missing in\n%s", tc.name, line, strings.Join(got, "\n"))
			}
		}

		for _, line := range tc.not {
			if slices.Contains(got, line) {
				t.Errorf("%s: %s is in the text", tc.name, line)
			}
		}
	}
}

func TestInvalidKeys(t *testing.T) {
	c := converter(t)

	for _, more := range []string{
		"ATTACH;JSID=a@example.org:https://example.org/x", "BEGIN:VALARM\nTRIGGER:PT0S\nACTION:DISPLAY\nDESCRIPTION:x\nJSID:a.b\nEND:VALARM",
	} {
		text := calendar(vevent("DTSTART:20260102T100000Z\n" + more))
		if _, err := c.Read(text); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", more, err)
		}

		// A mail or a file is not refused for that.
		if _, err := c.Parse(text); err != nil {
			t.Errorf("%s: %v", more, err)
		}
	}
}
