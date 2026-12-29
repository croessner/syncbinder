package caltime

import (
	"testing"
	"time"
	_ "time/tzdata"
)

func zone(t testing.TB, name string) *time.Location {
	t.Helper()

	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}

	return loc
}

func local(t testing.TB, s string) Local {
	t.Helper()

	l, err := ParseLocal(s)
	if err != nil {
		t.Fatalf("%s: %v", s, err)
	}

	return l
}

// TestIn: the expected times come from the published rules of each zone.
func TestIn(t *testing.T) {
	for _, tc := range []struct{ zone, local, utc string }{
		{"Europe/Berlin", "2027-01-15T09:00:00", "2027-01-15T08:00:00Z"},
		{"Europe/Berlin", "2027-07-15T09:00:00", "2027-07-15T07:00:00Z"},
		// Forward on 28 March 2027, 2:00 becomes 3:00.
		{"Europe/Berlin", "2027-03-28T01:59:59", "2027-03-28T00:59:59Z"},
		{"Europe/Berlin", "2027-03-28T02:30:00", "2027-03-28T01:30:00Z"},
		{"Europe/Berlin", "2027-03-28T03:00:00", "2027-03-28T01:00:00Z"},
		// Back on 31 October 2027, 3:00 becomes 2:00.
		{"Europe/Berlin", "2027-10-31T02:30:00", "2027-10-31T00:30:00Z"},
		{"Europe/Berlin", "2027-10-31T03:00:00", "2027-10-31T02:00:00Z"},
		// The examples of RFC 5545, section 3.3.5.
		{"America/New_York", "2007-11-04T01:30:00", "2007-11-04T05:30:00Z"},
		{"America/New_York", "2007-03-11T02:30:00", "2007-03-11T07:30:00Z"},
		// The examples of JSCalendar, section 1.5.5.
		{"America/Los_Angeles", "2020-11-01T01:30:00", "2020-11-01T08:30:00Z"},
		{"Australia/Melbourne", "2020-10-04T02:30:00", "2020-10-03T16:30:00Z"},
		// Half an hour: forward on 3 October 2027, back on 4 April 2027.
		{"Australia/Lord_Howe", "2027-10-03T02:15:00", "2027-10-02T15:45:00Z"},
		{"Australia/Lord_Howe", "2027-04-04T01:45:00", "2027-04-03T14:45:00Z"},
		{"Asia/Kathmandu", "2027-06-01T12:00:00", "2027-06-01T06:15:00Z"},
		// 30 December 2011 did not exist; the offset before was -10:00.
		{"Pacific/Apia", "2011-12-30T12:00:00", "2011-12-30T22:00:00Z"},
		{"Pacific/Apia", "2011-12-31T00:00:00", "2011-12-30T10:00:00Z"},
		{"Etc/UTC", "2027-03-28T02:30:00", "2027-03-28T02:30:00Z"},
		{"Europe/Berlin", "2150-07-01T12:00:00", "2150-07-01T10:00:00Z"},
	} {
		if got := local(t, tc.local).In(zone(t, tc.zone)).UTC().Format(time.RFC3339); got != tc.utc {
			t.Errorf("%s in %s: %s, want %s", tc.local, tc.zone, got, tc.utc)
		}
	}
}

func TestValid(t *testing.T) {
	if got := local(t, "2027-03-28T02:30:00").Valid(zone(t, "Europe/Berlin")); got.String() != "2027-03-28T03:30:00" {
		t.Error(got)
	}

	if got := local(t, "2011-12-30T12:00:00").Valid(zone(t, "Pacific/Apia")); got.String() != "2011-12-31T12:00:00" {
		t.Error(got)
	}
}

func TestAdd(t *testing.T) {
	for _, tc := range []struct{ zone, start, d, want string }{
		// A day over a change keeps the time of day, 24 hours do not.
		{"Europe/Berlin", "2027-03-27T12:00:00", "P1D", "2027-03-28T12:00:00"},
		{"Europe/Berlin", "2027-03-27T12:00:00", "PT24H", "2027-03-28T13:00:00"},
		{"Europe/Berlin", "2027-10-30T12:00:00", "PT24H", "2027-10-31T11:00:00"},
		{"Europe/Berlin", "2027-03-27T02:30:00", "P1D", "2027-03-28T03:30:00"},
		{"Europe/Berlin", "2027-10-31T01:30:00", "PT2H", "2027-10-31T02:30:00"},
		{"Europe/Berlin", "2027-03-28T12:00:00", "-PT24H", "2027-03-27T11:00:00"},
		{"Europe/Berlin", "2027-03-29T02:30:00", "-P1D", "2027-03-28T03:30:00"},
		{"", "2027-03-28T02:30:00", "P1DT1H", "2027-03-29T03:30:00"},
		{"", "2027-03-01T00:00:00", "-P1D", "2027-02-28T00:00:00"},
	} {
		var loc *time.Location
		if tc.zone != "" {
			loc = zone(t, tc.zone)
		}

		d, err := ParseDuration(tc.d, true)
		if err != nil {
			t.Fatal(err)
		}

		if got := local(t, tc.start).Add(d, loc).String(); got != tc.want {
			t.Errorf("%s + %s in %q: %s, want %s", tc.start, tc.d, tc.zone, got, tc.want)
		}
	}
}

func TestDuration(t *testing.T) {
	for in, want := range map[string]string{
		"PT0S": "PT0S", "P1W": "P1W", "P7D": "P1W", "P1W2D": "P9D", "PT1H30M": "PT1H30M", "PT1H0M5S": "PT1H0M5S",
		"P1DT2H": "P1DT2H", "PT90M": "PT1H30M", "-PT15M": "-PT15M", "+P1D": "P1D",
	} {
		if d, err := ParseDuration(in, true); err != nil || d.String() != want {
			t.Errorf("%s: %s, %v", in, d, err)
		}
	}

	for _, in := range []string{
		"", "P", "PT", "P1", "1D", "PT1D", "P1H", "P1DT", "PT1M1H", "P1D1W", "P-1D", "PT1.5S", "P1Y", "P99999999999D",
		"P9999999999W", "PTT1H", "PT1H1H", "p1d",
	} {
		if d, err := ParseDuration(in, true); err == nil {
			t.Errorf("%q accepted as %s", in, d)
		}
	}

	if _, err := ParseDuration("-P1D", false); err == nil {
		t.Error("sign accepted")
	}
}

func TestParseLocal(t *testing.T) {
	for _, in := range []string{"", "2027-02-29T00:00:00", "2027-01-01T24:00:00", "2027-01-01T00:00:00Z", "2027-01-01 00:00:00", "2027-01-01T00:00:60"} {
		if l, err := ParseLocal(in); err == nil {
			t.Errorf("%q accepted as %s", in, l)
		}
	}

	if l := local(t, "1969-12-31T23:00:00"); l.Midnight().String() != "1969-12-31T00:00:00" || l.Clock() != 23*3600 {
		t.Errorf("%s: %s, %d", l, l.Midnight(), l.Clock())
	}
}

func TestBetween(t *testing.T) {
	berlin, bangkok := zone(t, "Europe/Berlin"), zone(t, "Asia/Bangkok")

	for _, tc := range []struct {
		start, end string
		from, to   *time.Location
		want       string
	}{
		{"2027-03-27T00:00:00", "2027-03-29T00:00:00", nil, nil, "PT48H"},
		{"2027-03-27T12:00:00", "2027-03-28T12:00:00", berlin, berlin, "PT23H"},
		{"2027-03-28T01:00:00", "2027-03-28T04:00:00", berlin, berlin, "PT2H"},
		// The flight of the conversion draft: 13:00 in Berlin to 4:00 in Bangkok.
		{"2024-10-17T13:00:00", "2024-10-18T04:00:00", berlin, bangkok, "PT10H"},
	} {
		if got := Between(local(t, tc.start), tc.from, local(t, tc.end), tc.to).String(); got != tc.want {
			t.Errorf("%s to %s: %s, want %s", tc.start, tc.end, got, tc.want)
		}
	}

	if got := DaysBetween(local(t, "2024-01-02T00:00:00"), local(t, "2024-01-07T00:00:00")).String(); got != "P5D" {
		t.Error(got)
	}
}

func FuzzDuration(f *testing.F) {
	f.Add("P1DT2H")
	f.Fuzz(func(t *testing.T, s string) {
		d, err := ParseDuration(s, true)
		if err != nil {
			return
		}

		again, err := ParseDuration(d.String(), true)
		if err != nil || again != d && d.Days+int(d.Seconds) != 0 {
			t.Fatalf("%q: %v, again %v, %v", s, d, again, err)
		}
	})
}

// TestAfter: an end in the hour that occurs twice.
func TestAfter(t *testing.T) {
	for _, tc := range []struct{ zone, start, length, utc string }{
		{"Europe/Berlin", "2026-10-25T02:30:00", "PT1H", "2026-10-25T01:30:00Z"},
		{"Europe/Berlin", "2026-10-25T01:30:00", "PT2H", "2026-10-25T01:30:00Z"},
		{"Europe/Berlin", "2026-10-24T02:30:00", "P1D", "2026-10-25T00:30:00Z"},
		{"Europe/Berlin", "2026-10-24T02:30:00", "P1DT1H", "2026-10-25T01:30:00Z"},
		{"America/New_York", "2026-11-01T01:15:00", "PT1H", "2026-11-01T06:15:00Z"},
		{"Australia/Lord_Howe", "2027-04-04T01:45:00", "PT30M", "2027-04-03T15:15:00Z"},
		{"Europe/Berlin", "2026-10-25T02:30:00", "-PT1H", "2026-10-24T23:30:00Z"},
	} {
		d, err := ParseDuration(tc.length, true)
		if err != nil {
			t.Fatal(err)
		}

		if got := local(t, tc.start).After(d, zone(t, tc.zone)).UTC().Format(time.RFC3339); got != tc.utc {
			t.Errorf("%s and %s in %s: %s, want %s", tc.start, tc.length, tc.zone, got, tc.utc)
		}
	}
}
