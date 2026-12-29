package jscal

import (
	"errors"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/jsschema"
)

const asTask = `"@type":"Task",`

func TestValidateTask(t *testing.T) {
	z := zones(t)

	for _, good := range []string{
		`"start":null,"timeZone":null`,
		`"due":"2026-03-28T00:00:00","progress":"in-process","percentComplete":40,"estimatedDuration":"PT2H"`,
		`"start":null,"due":"2026-03-28T00:00:00","timeZone":null,"showWithoutTime":true`,
		`"start":null,"due":"2026-03-28T00:00:00","recurrenceRule":{"frequency":"weekly"},"recurrenceOverrides":{"2026-04-04T00:00:00":{"progress":"completed"}}`,
		`"organizerCalendarAddress":"mailto:a@example.org","participants":{"a":{"calendarAddress":"mailto:a@example.org","participationStatus":"accepted","progress":"completed","percentComplete":100}}`,
	} {
		if err := Validate(event1(t, asTask+good), z); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}

	for bad, property := range map[string]string{
		`"start":null`: "timeZone",
		`"start":null,"timeZone":null,"showWithoutTime":true`:                  "showWithoutTime",
		`"start":null,"timeZone":null,"recurrenceRule":{"frequency":"weekly"}`: "recurrenceRule",
		`"start":null,"timeZone":null,"recurrenceOverrides":{}`:                "recurrenceOverrides",
		`"duration":"PT1H"`:                             "duration",
		`"status":"confirmed"`:                          "status",
		`"percentComplete":101`:                         "percentComplete",
		`"progress":"nearly"`:                           "progress",
		`"due":"2300-01-01T00:00:00"`:                   "due",
		`"participants":{"a":{"progress":"completed"}}`: "participants/a/calendarAddress",
		`"participants":{"a":{"calendarAddress":"mailto:a@b.c","progress":"failed"}}`: "participants/a/progress",
	} {
		var p *jsschema.PropertyError
		if err := Validate(event1(t, asTask+bad), z); !errors.As(err, &p) || p.Property != property {
			t.Errorf("%s: %v, want %s", bad, err, property)
		}
	}
}

// TestTaskSeries: a task is due as long after its start each time, by the
// clock, and one without a start recurs by the time it is due.
func TestTaskSeries(t *testing.T) {
	daily := `"recurrenceRule":{"frequency":"daily"}`

	if got := between(t, event1(t, asTask+`"due":"2026-03-28T02:30:00",`+daily), "2026-03-28T02:00:00Z", "2026-03-29T01:00:00Z"); got !=
		"2026-03-28T02:30 28T01:30-29T01:30" {
		t.Errorf("start and due:\n%s", got)
	}

	s, err := Open(event1(t, asTask+`"start":null,"due":"2026-03-27T18:00:00","recurrenceOverrides":{"2026-03-29T18:00:00":{"due":"2026-03-30T09:00:00"}},`+daily), zones(t), time.UTC)
	if err != nil {
		t.Fatal(err)
	}

	for id, due := range map[string]string{"2026-03-28T18:00:00": "2026-03-28T18:00:00", "2026-03-29T18:00:00": "2026-03-30T09:00:00"} {
		one, ok, err := s.Occurrence(id)
		if err != nil || !ok || one["due"] != due || one["start"] != nil || one["recurrenceId"] != id {
			t.Errorf("%s: %v, %v", id, one, err)
		}
	}
}

func TestTaskWithoutTime(t *testing.T) {
	s, err := Open(event1(t, asTask+`"start":null,"timeZone":null`), zones(t), time.UTC)
	if err != nil {
		t.Fatal(err)
	}

	from, to, err := s.Span()
	if err != nil || !from.IsZero() || !to.IsZero() || s.Recurs() {
		t.Errorf("%v %v, %v", from, to, err)
	}

	n := 0
	if err := s.Each(time.Now(), time.Now(), func(o Occurrence) bool { n++; return o.Start.IsZero() && o.ID == "" }); err != nil || n != 1 {
		t.Errorf("%d occurrences, %v", n, err)
	}
}
