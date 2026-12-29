package jscal

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/jsschema"
)

func zones(t *testing.T) *caltime.Zones {
	t.Helper()

	z, err := caltime.Shipped()
	if err != nil {
		t.Fatal(err)
	}

	return z
}

// event is a valid event with the given properties added; null removes one.
func event1(t *testing.T, more string) Object {
	t.Helper()

	e := Object{"@type": "Event", "uid": "1", "updated": "2026-01-01T00:00:00Z", "start": "2026-03-27T02:30:00", "timeZone": "Europe/Berlin"}

	var o Object
	if err := json.Unmarshal([]byte("{"+more+"}"), &o); err != nil {
		t.Fatalf("%s: %v", more, err)
	}

	for k, v := range o {
		if v == nil {
			delete(e, k)
		} else {
			e[k] = v
		}
	}

	return e
}

func TestValidate(t *testing.T) {
	z := zones(t)

	for _, good := range []string{
		``,
		`"example.com:x":{"any":null},"newThing":[1],"version":"2.0","color":"red"`,
		`"timeZone":null,"showWithoutTime":true,"duration":"P1D"`,
		`"participants":{"a":{"calendarAddress":"mailto:a@example.org","role":"example.org:guest"}},"organizerCalendarAddress":"mailto:a@example.org"`,
		`"participants":{"a":{"name":"Anna"}}`,
		`"alerts":{"a":{"trigger":{"offset":"-PT5M"}},"b":{"trigger":{"@type":"AbsoluteTrigger","when":"2026-01-01T00:00:05Z"}},"c":{"trigger":{"@type":"Later","x":1}}}`,
		`"recurrenceRule":{"frequency":"weekly","byDay":[{"day":"mo"}],"byMonth":["3"]},"recurrenceOverrides":{"2026-03-30T02:30:00":{"title":"x","start":"2026-03-30T04:00:00"},"2026-04-06T02:30:00":{"excluded":true}}`,
		`"locations":{"a":{"name":"x","coordinates":"geo:1,2"}},"mainLocationId":"a"`,
		`"description":"a","descriptionContentType":"text/html; charset=\"UTF-8\"","duration":"P1W1DT1H0M2S"`,
		`"links":{"a":{"href":"data:image/png;base64,cG5n","rel":"icon","display":{"badge":true}}},"locale":"de-DE-1996-x-a","sequence":2147483647`,
		`"recurrenceRule":{"frequency":"yearly","byDay":[{"day":"mo","nthOfPeriod":20}],"bySetPosition":[1]}`,
	} {
		if err := Validate(event1(t, good), z); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}

	for bad, property := range map[string]string{
		`"uid":null`:                              "uid",
		`"@type":"Group"`:                         "@type",
		`"start":"2026"`:                          "start",
		`"start":"2300-01-01T00:00:00"`:           "start",
		`"timeZone":"Berlin"`:                     "timeZone",
		`"timeZone":null,"endTimeZone":"Etc/UTC"`: "timeZone",
		`"Title":"x"`:                             "Title",
		`"title":"a\u0000"`:                       "title",
		`"excluded":true`:                         "excluded",
		`"duration":"PT1H2S"`:                     "duration",
		`"sequence":2147483648`:                   "sequence",
		`"locale":"x"`:                            "locale",
		`"descriptionContentType":"text/plain; charset=iso-8859-1"`:                                     "descriptionContentType",
		`"locations":{"a":{"@type":"Location"}}`:                                                        "locations/a",
		`"locations":{"a":{"coordinates":"geo:abc"}}`:                                                   "locations/a/coordinates",
		`"locations":{"a":{"coordinates":"geo:1,2"}},"mainLocationId":"a"`:                              "mainLocationId",
		`"links":{"a":{"href":"https://example.org/","rel":"enclosure","display":{"badge":true}}}`:      "links/a/display",
		`"links":{"a":{"href":"https://example.org/","rel":"icon","contentType":"text/plain"}}`:         "links/a/rel",
		`"links":{"a":{"href":"data:text/plain;base64,SGk=","rel":"icon"}}`:                             "links/a/rel",
		`"recurrenceRule":{"frequency":"weekly","byMonthDay":[2]}`:                                      "recurrenceRule/byMonthDay",
		`"recurrenceRule":{"frequency":"monthly","byYearDay":[2]}`:                                      "recurrenceRule/byYearDay",
		`"recurrenceRule":{"frequency":"monthly","byWeekNo":[2]}`:                                       "recurrenceRule/byWeekNo",
		`"recurrenceRule":{"frequency":"daily","byDay":[{"day":"mo","nthOfPeriod":1}]}`:                 "recurrenceRule/byDay",
		`"recurrenceRule":{"frequency":"yearly","byWeekNo":[2],"byDay":[{"day":"mo","nthOfPeriod":1}]}`: "recurrenceRule/byDay",
		`"recurrenceRule":{"frequency":"monthly","bySetPosition":[1]}`:                                  "recurrenceRule/bySetPosition",
		`"no good":1`:            "no good",
		`"priority":10`:          "priority",
		`"priority":1.5`:         "priority",
		`"duration":"-PT1H"`:     "duration",
		`"keywords":{"a":false}`: "keywords/a",
		`"links":{"a b":{"href":"https://example.org"}}`:                                  "links/a b",
		`"links":{"a":{"href":"no"}}`:                                                     "links/a/href",
		`"mainLocationId":"x","locations":{}`:                                             "mainLocationId",
		`"participants":{"a":{"calendarAddress":"mailto:a@b.c"}}`:                         "organizerCalendarAddress",
		`"participants":{"a":{"email":"a@b.c"}}`:                                          "participants/a/calendarAddress",
		`"recurrenceRule":{"frequency":"weekly","byDay":[]}`:                              "recurrenceRule/byDay",
		`"recurrenceRule":{"frequency":"weekly","count":1,"until":"2026-04-01T00:00:00"}`: "recurrenceRule/until",
		`"recurrenceId":"2026-04-01T00:00:00","recurrenceRule":{"frequency":"weekly"}`:    "recurrenceId",
		`"recurrenceRule":{"frequency":"yearly","rscale":"hebrew","byMonth":["5"]}`:       "recurrenceRule/rscale",
		`"recurrenceOverrides":{"2026-04-01T00:00:00":{"excluded":true,"title":"x"}}`:     "recurrenceOverrides/2026-04-01T00:00:00",
		`"recurrenceOverrides":{"2026-04-01T00:00:00":{"uid":"x"}}`:                       "recurrenceOverrides/2026-04-01T00:00:00/uid",
		`"recurrenceOverrides":{"2026-04-01T00:00:00":{"priority":11}}`:                   "recurrenceOverrides/2026-04-01T00:00:00/priority",
		`"recurrenceOverrides":{"2026-04-01T00:00:00":{"links/a/title":"x"}}`:             "recurrenceOverrides/2026-04-01T00:00:00",
	} {
		var p *jsschema.PropertyError
		if err := Validate(event1(t, bad), z); !errors.As(err, &p) || p.Property != property {
			t.Errorf("%s: %v, want %s", bad, err, property)
		}
	}
}

func between(t *testing.T, e Object, from, to string) string {
	t.Helper()

	s, err := Open(e, zones(t), time.UTC)
	if err != nil {
		t.Fatal(err)
	}

	a, _ := time.Parse(time.RFC3339, from)
	b, _ := time.Parse(time.RFC3339, to)

	all, err := s.Between(a, b, 100, func(o Occurrence) bool { return o.Start.Before(b) && o.End.After(a) })
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, o := range all {
		got = append(got, strings.TrimSuffix(o.ID, ":00")+" "+o.Start.UTC().Format("02T15:04")+"-"+o.End.UTC().Format("02T15:04"))
	}

	return strings.Join(got, "\n")
}

// TestBetween: a series at 2:30 in Berlin over the change of 2026-03-29, with
// one occurrence moved, one removed and one added.
func TestBetween(t *testing.T) {
	e := event1(t, `"duration":"PT1H","recurrenceRule":{"frequency":"daily"},"recurrenceOverrides":{
		"2026-03-30T02:30:00":{"excluded":true},
		"2026-03-31T02:30:00":{"start":"2026-03-28T20:00:00","duration":"PT2H"},
		"2026-06-01T12:00:00":{},
		"2026-08-01T02:30:00":{"start":"2026-03-29T12:00:00","timeZone":"America/New_York"}}`)

	want := `2026-03-28T02:30 28T01:30-28T02:30
2026-03-31T02:30 28T19:00-28T21:00
2026-03-29T02:30 29T01:30-29T02:30
2026-08-01T02:30 29T16:00-29T17:00
2026-04-01T02:30 01T00:30-01T01:30`

	if got := between(t, e, "2026-03-28T00:00:00Z", "2026-04-02T00:00:00Z"); got != want {
		t.Errorf("got\n%s", got)
	}

	if got := between(t, e, "2026-06-01T10:00:00Z", "2026-06-01T10:01:00Z"); got != "2026-06-01T12:00 01T10:00-01T11:00" {
		t.Errorf("added: %s", got)
	}

	if got := between(t, event1(t, `"timeZone":null,"duration":"P1D"`), "2026-03-28T00:00:00Z", "2026-03-29T00:00:00Z"); got != " 27T02:30-28T02:30" {
		t.Errorf("floating: %q", got)
	}
}

func TestOccurrence(t *testing.T) {
	s, err := Open(event1(t, `"title":"a","recurrenceRule":{"frequency":"weekly","count":4},"recurrenceOverrides":{
		"2026-04-03T02:30:00":{"title":"b"},"2026-04-10T02:30:00":{"excluded":true},"2026-05-01T00:00:00":{}}`), zones(t), time.UTC)
	if err != nil {
		t.Fatal(err)
	}

	for id, title := range map[string]any{
		"2026-03-27T02:30:00": "a", "2026-04-03T02:30:00": "b", "2026-04-17T02:30:00": "a", "2026-05-01T00:00:00": "a",
		"2026-04-10T02:30:00": nil, "2026-04-24T02:30:00": nil, "2026-03-20T02:30:00": nil, "x": nil,
	} {
		one, ok, err := s.Occurrence(id)
		if err != nil || ok != (title != nil) || one["title"] != title {
			t.Errorf("%s: %v, %t, %v", id, one, ok, err)
		}

		if ok && (one["recurrenceId"] != id || one["recurrenceIdTimeZone"] != "Europe/Berlin" || one["recurrenceRule"] != nil) {
			t.Errorf("%s: %v", id, one)
		}
	}
}

func TestSpan(t *testing.T) {
	for more, want := range map[string]string{
		`"duration":"PT1H"`:                                                                   "2026-03-25 2026-03-29",
		`"recurrenceRule":{"frequency":"daily"}`:                                              "2026-03-25 0001-01-01",
		`"recurrenceRule":{"frequency":"daily","count":11}`:                                   "2026-03-25 2026-04-08",
		`"recurrenceRule":{"frequency":"daily","until":"2026-04-30T00:00:00"}`:                "2026-03-25 2026-05-02",
		`"recurrenceOverrides":{"2026-04-01T00:00:00":{"start":"2020-01-10T00:00:00"}}`:       "2020-01-08 2026-03-29",
		`"recurrenceRule":{"frequency":"yearly","byMonth":["2"],"byMonthDay":[31],"count":3}`: "2026-03-25 2026-03-29",
	} {
		s, err := Open(event1(t, more), zones(t), time.UTC)
		if err != nil {
			t.Fatal(err)
		}

		from, to, err := s.Span()
		if got := from.Format(time.DateOnly) + " " + to.Format(time.DateOnly); err != nil || got != want {
			t.Errorf("%s: %s, %v", more, got, err)
		}
	}
}

func TestLimits(t *testing.T) {
	s, err := Open(event1(t, `"recurrenceRule":{"frequency":"secondly"}`), zones(t), time.UTC)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.Between(time.Time{}, time.Time{}, 1000, func(Occurrence) bool { return true }); !errors.Is(err, ErrCalculate) {
		t.Error(err)
	}

	if _, err := Open(event1(t, `"recurrenceRule":{"frequency":"yearly","rscale":"hebrew"}`), zones(t), time.UTC); !errors.Is(err, ErrCalculate) {
		t.Error(err)
	}
}

func TestSimplify(t *testing.T) {
	a := event1(t, `"title":"","sequence":0,"alerts":{"a":{"@type":"Alert","action":"display","trigger":{"@type":"OffsetTrigger","offset":"PT0S","relativeTo":"start"}}}`)
	b := event1(t, `"alerts":{"a":{"trigger":{"offset":"PT0S"}}}`)

	if !jsobj.Equal(Simplify(a), Simplify(b)) || a["title"] != "" {
		t.Errorf("%v", Simplify(a))
	}
}

func TestEachStops(t *testing.T) {
	e := event1(t, `"start":"2026-01-01T10:00:00","recurrenceRule":{"frequency":"daily"},"recurrenceOverrides":{"2026-01-01T10:00:00":{"title":"a"},"2026-01-02T10:00:00":{"title":"b"}}`)

	s, err := Open(e, zones(t), time.UTC)
	if err != nil {
		t.Fatal(err)
	}

	calls := 0
	if err := s.Each(time.Time{}, time.Time{}, func(Occurrence) bool { calls++; return false }); err != nil || calls != 1 {
		t.Errorf("%d calls, %v", calls, err)
	}
}

// TestCheck: what a rule costs is known before it is stored.
func TestCheck(t *testing.T) {
	for rule, ok := range map[string]bool{
		`{"frequency":"daily"}`: true,
		`{"frequency":"yearly","byMonth":["2"],"byMonthDay":[29]}`:                    true,
		`{"frequency":"daily","count":5000}`:                                          true,
		`{"frequency":"hourly","byHour":[8,12]}`:                                      true,
		`{"frequency":"yearly","byMonth":["2"],"byMonthDay":[30]}`:                    true, // only the start
		`{"frequency":"secondly","count":2000000000}`:                                 false,
		`{"frequency":"secondly"}`:                                                    false,
		`{"frequency":"secondly","interval":2,"bySecond":[1]}`:                        false,
		`{"frequency":"secondly","byMonth":["2"],"byMonthDay":[30]}`:                  true,
		`{"frequency":"daily","byHour":[1,2,3,4,5,6,7,8],"bySecond":[1],"count":2e9}`: false,
	} {
		s, err := Open(event1(t, `"recurrenceRule":`+rule), zones(t), time.UTC)
		if err != nil {
			t.Fatal(rule, err)
		}

		if err := s.Check(); (err == nil) != ok || err != nil && !errors.Is(err, ErrCalculate) {
			t.Errorf("%s: %v", rule, err)
		}
	}
}
