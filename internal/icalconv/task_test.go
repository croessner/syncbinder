package icalconv

import (
	"strings"
	"testing"

	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
)

func vtodo(lines string) string { return strings.ReplaceAll(vevent(lines), eventName, taskName) }

// TestTasks: each task gives the object and comes back with the same lines.
func TestTasks(t *testing.T) {
	c := converter(t)

	for name, tc := range map[string]struct{ ical, js, lines string }{
		"without a time": {
			"SUMMARY:Milk\nSTATUS:NEEDS-ACTION\nPRIORITY:5", `"title":"Milk","progress":"needs-action","priority":5`, "STATUS:NEEDS-ACTION\nPRIORITY:5",
		},
		"done": {
			"SUMMARY:Milk\nSTATUS:COMPLETED\nPERCENT-COMPLETE:100\nCOMPLETED:20260103T100000Z",
			`"title":"Milk","progress":"completed","percentComplete":100,"iCalendar":{"name":"vtodo","properties":[["completed",{},"date-time","2026-01-03T10:00:00Z"]]}`,
			"STATUS:COMPLETED\nPERCENT-COMPLETE:100\nCOMPLETED:20260103T100000Z",
		},
		"due": {
			"DUE;TZID=Europe/Berlin:20260327T180000\nESTIMATED-DURATION:PT1H",
			`"due":"2026-03-27T18:00:00","timeZone":"Europe/Berlin","estimatedDuration":"PT1H"`,
			"DUE;TZID=Europe/Berlin:20260327T180000\nESTIMATED-DURATION:PT1H",
		},
		"due on a day": {
			"DUE;VALUE=DATE:20260327", `"due":"2026-03-27T00:00:00","showWithoutTime":true`, "DUE;VALUE=DATE:20260327",
		},
		"start and due in two zones": {
			"DTSTART;TZID=Europe/Berlin:20260327T100000\nDUE:20260327T100000Z",
			`"start":"2026-03-27T10:00:00","due":"2026-03-27T11:00:00","timeZone":"Europe/Berlin"`,
			"DTSTART;TZID=Europe/Berlin:20260327T100000\nDUE;TZID=Europe/Berlin:20260327T110000",
		},
		"a day and a time": {
			"DTSTART;VALUE=DATE:20260327\nDUE:20260327T100000Z", `"start":"2026-03-27T00:00:00","due":"2026-03-27T10:00:00","timeZone":"Etc/UTC"`,
			"DTSTART:20260327T000000Z\nDUE:20260327T100000Z",
		},
		"length": {
			"DTSTART:20260327T100000Z\nDURATION:PT2H", `"start":"2026-03-27T10:00:00","due":"2026-03-27T12:00:00","timeZone":"Etc/UTC"`,
			"DTSTART:20260327T100000Z\nDUE:20260327T120000Z",
		},
		"recurs by due": {
			"DUE;VALUE=DATE:20260327\nRRULE:FREQ=WEEKLY\nEXDATE;VALUE=DATE:20260403",
			`"due":"2026-03-27T00:00:00","showWithoutTime":true,"recurrenceRule":{"frequency":"weekly"},"recurrenceOverrides":{"2026-04-03T00:00:00":{"excluded":true}}`,
			"DUE;VALUE=DATE:20260327\nRRULE:FREQ=WEEKLY\nEXDATE;VALUE=DATE:20260403",
		},
		"answers": {
			"ORGANIZER:mailto:a@example.org\nATTENDEE;PARTSTAT=IN-PROCESS:mailto:b@example.org",
			`"organizerCalendarAddress":"mailto:a@example.org","participants":{"o":{"calendarAddress":"mailto:a@example.org","isOwner":true},
			"p":{"calendarAddress":"mailto:b@example.org","participationStatus":"accepted","progress":"in-process"}}`,
			"ATTENDEE;PARTSTAT=IN-PROCESS:mailto:b@example.org",
		},
		"words of events": {
			"STATUS:CONFIRMED", `"iCalendar":{"name":"vtodo","properties":[["status",{},"text","CONFIRMED"]]}`, "STATUS:CONFIRMED",
		},
	} {
		want := parse(t, `"@type":"Task","uid":"1","version":"2.0","updated":"2026-01-01T00:00:00Z",`+tc.js)

		got, err := c.Read(calendar(vtodo(tc.ical)))
		if err != nil {
			t.Errorf("%s: %v", name, err)

			continue
		}

		if all := jsobj.Inner(got[0], "participants"); all != nil { // the keys are made from the addresses
			named := Object{}

			for _, p := range all {
				key := "p"
				if p.(Object)["isOwner"] == true {
					key = "o"
				}

				named[key] = p
			}

			got[0]["participants"] = named
		}

		if !jsobj.Equal(got[0], want) {
			t.Errorf("%s: got %s", name, show(jsobj.Diff(want, got[0])))

			continue
		}

		text, err := c.Write(got...)
		if err != nil {
			t.Errorf("%s: %v", name, err)

			continue
		}

		for line := range strings.SplitSeq(tc.lines, "\n") {
			if !strings.Contains(strings.ReplaceAll(text, ";JSID=p", ""), line+"\r\n") {
				t.Errorf("%s: %s is missing in\n%s", name, line, text)
			}
		}

		again, err := c.Read(text)
		if err != nil {
			t.Errorf("%s: %v\n%s", name, err, text)

			continue
		}

		delete(again[0], "prodId")

		if !jsobj.Equal(jscal.Simplify(got[0]), jscal.Simplify(again[0])) {
			t.Errorf("%s: came back with %s\n%s", name, show(jsobj.Diff(got[0], again[0])), text)
		}
	}
}

// TestTaskSeries: one occurrence is done, the others are not.
func TestTaskSeries(t *testing.T) {
	c := converter(t)
	base := vtodo("DTSTART;TZID=Europe/Berlin:20260327T100000\nDUE;TZID=Europe/Berlin:20260327T120000\nRRULE:FREQ=DAILY\nSUMMARY:a")
	one := vtodo("RECURRENCE-ID;TZID=Europe/Berlin:20260328T100000\nDTSTART;TZID=Europe/Berlin:20260328T100000\nDUE;TZID=Europe/Berlin:20260328T120000\nSUMMARY:a\nSTATUS:COMPLETED")

	got, err := c.Read(calendar(base, one))
	if err != nil {
		t.Fatal(err)
	}

	want := parse(t, `"2026-03-28T10:00:00":{"progress":"completed"}`)
	if !jsobj.Equal(got[0]["recurrenceOverrides"], want) {
		t.Errorf("got %s", show(got[0]))
	}

	text, err := c.Write(got...)
	if err != nil || strings.Count(text, "BEGIN:VTODO") != 2 || !strings.Contains(text, "DUE;TZID=Europe/Berlin:20260328T120000\r\n") {
		t.Errorf("%v\n%s", err, text)
	}

	// Reopened, it is not completed at any time.
	o := Object{"@type": "Task", "uid": "1", "updated": "2026-01-01T00:00:00Z", "progress": "in-process", "iCalendar": Object{
		"name": "vtodo", "properties": []any{[]any{"completed", Object{}, "date-time", "2026-01-03T10:00:00Z"}},
	}}
	if text, err := c.Write(o); err != nil || strings.Contains(text, "COMPLETED") {
		t.Errorf("%v\n%s", err, text)
	}
}
