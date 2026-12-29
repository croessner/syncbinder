package icalconv

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
)

func converter(t *testing.T, prefer ...string) *Converter {
	t.Helper()

	z, err := caltime.Shipped()
	if err != nil {
		t.Fatal(err)
	}

	return &Converter{
		Zones: z, Prefer: prefer, ProdID: "-//Test//Test//EN",
		Now: func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) },
	}
}

func calendar(parts ...string) string {
	return "BEGIN:VCALENDAR\nVERSION:2.0\n" + strings.Join(parts, "\n") + "\nEND:VCALENDAR\n"
}

func vevent(lines string) string {
	return "BEGIN:VEVENT\nUID:1\nDTSTAMP:20260101T000000Z\n" + strings.TrimSpace(lines) + "\nEND:VEVENT"
}

func parse(t *testing.T, s string) Object {
	t.Helper()

	var o Object
	if err := json.Unmarshal([]byte("{"+s+"}"), &o); err != nil {
		t.Fatalf("%v: %s", err, s)
	}

	return o
}

func show(v any) string {
	raw, _ := json.MarshalIndent(v, "", " ")

	return string(raw)
}

// TestRead: each text gives the object, and the object gives a text that gives
// the object again.
func TestRead(t *testing.T) {
	c := converter(t)

	for name, tc := range map[string]struct{ ical, js string }{
		"zone and end": {
			"DTSTART;TZID=Europe/Berlin:20260327T133000\nDTEND;TZID=Europe/Berlin:20260327T143000\nSUMMARY;LANGUAGE=de;X-FOO=bar:Tee\\, Kaffee\nX-BAR:bam",
			`"start":"2026-03-27T13:30:00","timeZone":"Europe/Berlin","duration":"PT1H","title":"Tee, Kaffee","locale":"de",
			"iCalendar":{"name":"vevent","convertedProperties":{"duration":{"name":"dtend"},"title":{"name":"summary","parameters":{"x-foo":"bar"}}},
			"properties":[["x-bar",{},"unknown","bam"]]}`,
		},
		"end in another zone": {
			"DTSTART;TZID=Europe/Berlin:20241017T130000\nDTEND;TZID=Asia/Bangkok:20241018T040000",
			`"start":"2024-10-17T13:00:00","timeZone":"Europe/Berlin","duration":"PT10H","endTimeZone":"Asia/Bangkok",
			"iCalendar":{"name":"vevent","convertedProperties":{"duration":{"name":"dtend"}}}`,
		},
		"end after the clock change": {
			"DTSTART;TZID=Europe/Berlin:20260328T120000\nDTEND;TZID=Europe/Berlin:20260329T120000",
			`"start":"2026-03-28T12:00:00","timeZone":"Europe/Berlin","duration":"PT23H",
			"iCalendar":{"name":"vevent","convertedProperties":{"duration":{"name":"dtend"}}}`,
		},
		"one day over the clock change": {
			"DTSTART;TZID=Europe/Berlin:20260328T120000\nDURATION:P1D",
			`"start":"2026-03-28T12:00:00","timeZone":"Europe/Berlin","duration":"P1D"`,
		},
		"date":     {"DTSTART;VALUE=DATE:20260102", `"start":"2026-01-02T00:00:00","duration":"P1D","showWithoutTime":true`},
		"days":     {"DTSTART;VALUE=DATE:20260102\nDTEND;VALUE=DATE:20260107", `"start":"2026-01-02T00:00:00","duration":"P5D","showWithoutTime":true`},
		"floating": {"DTSTART:20260102T100000", `"start":"2026-01-02T10:00:00"`},
		"utc":      {"DTSTART:20260102T100000Z\nSHOW-WITHOUT-TIME;VALUE=BOOLEAN:TRUE", `"start":"2026-01-02T10:00:00","timeZone":"Etc/UTC","showWithoutTime":true`},
		"series": {
			`DTSTART;TZID=Europe/Berlin:20240101T010000
RRULE:FREQ=YEARLY;INTERVAL=2;BYMONTH=1;BYDAY=SU,-1MO;BYHOUR=8,9;BYMINUTE=30;WKST=SU;UNTIL=20300930T120000Z
EXDATE;TZID=Europe/Berlin:20260104T083000,20260104T093000
RDATE:20260201T110000Z
RDATE;VALUE=PERIOD:20260301T110000Z/PT2H`,
			`"start":"2024-01-01T01:00:00","timeZone":"Europe/Berlin","recurrenceRule":{"frequency":"yearly","interval":2,"byMonth":["1"],
			"byDay":[{"day":"su"},{"day":"mo","nthOfPeriod":-1}],"byHour":[8,9],"byMinute":[30],"firstDayOfWeek":"su","until":"2030-09-30T14:00:00"},
			"recurrenceOverrides":{"2026-01-04T08:30:00":{"excluded":true},"2026-01-04T09:30:00":{"excluded":true},"2026-02-01T12:00:00":{},
			"2026-03-01T12:00:00":{"duration":"PT2H"}}`,
		},
		"day of all months": {
			"DTSTART;VALUE=DATE:20260115\nRRULE:FREQ=YEARLY;BYMONTHDAY=15",
			`"start":"2026-01-15T00:00:00","duration":"P1D","showWithoutTime":true,
			"recurrenceRule":{"frequency":"yearly","byMonthDay":[15],"byMonth":["1","2","3","4","5","6","7","8","9","10","11","12"]}`,
		},
		"weeks and hours": {"DTSTART:20260102T100000Z\nDURATION:P7DT1H", `"start":"2026-01-02T10:00:00","timeZone":"Etc/UTC","duration":"P7DT1H"`},
		"yearly date": {
			"DTSTART;VALUE=DATE:20200229\nRRULE:FREQ=YEARLY;COUNT=5;SKIP=BACKWARD;RSCALE=GREGORIAN\nEXDATE;VALUE=DATE:20210228",
			`"start":"2020-02-29T00:00:00","duration":"P1D","showWithoutTime":true,"recurrenceRule":{"frequency":"yearly","count":5,"skip":"backward"},
			"recurrenceOverrides":{"2021-02-28T00:00:00":{"excluded":true}}`,
		},
		"words": {
			`DTSTART:20260102T100000Z
CATEGORIES:a\,b,c
CATEGORIES:d
CONCEPT:https://example.org/x
CLASS:CONFIDENTIAL
COLOR:maroon
SEQUENCE:3
PRIORITY:1
STATUS:TENTATIVE
TRANSP:TRANSPARENT
CREATED:20250101T000000Z
RELATED-TO;RELTYPE=CHILD:u1
RELATED-TO:u2`,
			`"start":"2026-01-02T10:00:00","timeZone":"Etc/UTC","keywords":{"a,b":true,"c":true,"d":true},"categories":{"https://example.org/x":true},
			"privacy":"secret","color":"maroon","sequence":3,"priority":1,"status":"tentative","freeBusyStatus":"free","created":"2025-01-01T00:00:00Z",
			"relatedTo":{"u1":{"relation":{"child":true}},"u2":{}}`,
		},
		"links": {
			`DTSTART:20260102T100000Z
ATTACH;JSID=a;FMTTYPE=text/plain;FILENAME=x.txt;SIZE=5;MANAGED-ID=m:https://example.org/x
ATTACH;JSID=b;ENCODING=BASE64;VALUE=BINARY;FMTTYPE=application/octet-stream:AAECAwQF
IMAGE;JSID=c;VALUE=URI;DISPLAY=BADGE,THUMBNAIL:https://example.org/y
URL;JSID=d:https://example.org/z
LINK;JSID=e;VALUE=URI;LINKREL="https://example.org/rel";LABEL=Venue:https://example.org/v
CONFERENCE;JSID=f;VALUE=URI;FEATURE=AUDIO,VIDEO;LABEL="code=1":https://chat.example.org/1`,
			`"start":"2026-01-02T10:00:00","timeZone":"Etc/UTC","links":{
			"a":{"href":"https://example.org/x","contentType":"text/plain","title":"x.txt","size":5},
			"b":{"href":"data:application/octet-stream;base64,AAECAwQF","contentType":"application/octet-stream"},
			"c":{"href":"https://example.org/y","rel":"icon","display":{"badge":true,"thumbnail":true}},
			"d":{"href":"https://example.org/z","rel":"describedby"},
			"e":{"href":"https://example.org/v","rel":"https://example.org/rel","title":"Venue"}},
			"virtualLocations":{"f":{"uri":"https://chat.example.org/1","name":"code=1","features":{"audio":true,"video":true}}},
			"iCalendar":{"name":"vevent","convertedProperties":{"links/a":{"name":"attach","parameters":{"managed-id":"m"}}}}`,
		},
		"place": {
			"DTSTART:20260102T100000Z\nLOCATION;JSID=loc1:Taj Mahal\nGEO:27.175;78.041944",
			`"start":"2026-01-02T10:00:00","timeZone":"Etc/UTC","locations":{"loc1":{"name":"Taj Mahal","coordinates":"geo:27.175,78.041944"}}`,
		},
		"places": {
			`DTSTART:20260102T100000Z
LOCATION;DERIVED=TRUE:Fred's Bar
BEGIN:VLOCATION
JSID:loc1
UID:u1
NAME:Fred's Bar
LOCATION-TYPE:bar
END:VLOCATION
BEGIN:VLOCATION
UID:u2
NAME:Parking
COORDINATES;VALUE=URI:geo:40.7,-74.0
END:VLOCATION`,
			`"start":"2026-01-02T10:00:00","timeZone":"Etc/UTC","mainLocationId":"loc1","locations":{
			"loc1":{"name":"Fred's Bar","locationTypes":{"bar":true},"iCalendar":{"name":"vlocation","properties":[["uid",{},"text","u1"]]}},
			"u2":{"name":"Parking","coordinates":"geo:40.7,-74.0","iCalendar":{"name":"vlocation","properties":[["uid",{},"text","u2"]]}}}`,
		},
		"people": {
			`DTSTART:20260102T100000Z
ORGANIZER;JSID=o;CN=Jane;SENT-BY="mailto:sekret%C3%A4r@example.org":mailto:jane@example.org
ATTENDEE;JSID=j;PARTSTAT=ACCEPTED;CN=Jane:MAILTO:jane@example.org
ATTENDEE;JSID=r;CUTYPE=ROOM;ROLE=NON-PARTICIPANT;PARTSTAT=X-ODD;RSVP=TRUE;MEMBER="mailto:g@example.org":mailto:room@example.org
BEGIN:PARTICIPANT
UID:p
SUMMARY:Star
DESCRIPTION:Sings
END:PARTICIPANT`,
			`"start":"2026-01-02T10:00:00","timeZone":"Etc/UTC","organizerCalendarAddress":"mailto:jane@example.org","sentBy":"sekretär@example.org",
			"participants":{"j":{"calendarAddress":"MAILTO:jane@example.org","name":"Jane","participationStatus":"accepted","isOwner":true,"sentBy":"sekretär@example.org"},
			"r":{"calendarAddress":"mailto:room@example.org","kind":"location","role":"informational","expectReply":true,"memberOf":{"mailto:g@example.org":true}},
			"p":{"name":"Star","description":"Sings","iCalendar":{"name":"participant","properties":[["uid",{},"text","p"]]}}},
			"iCalendar":{"name":"vevent","convertedProperties":{"participants/r/calendarAddress":{"name":"attendee","parameters":{"partstat":"X-ODD"}}}}`,
		},
		"organizer alone": {
			"DTSTART:20260102T100000Z\nORGANIZER;JSID=o:mailto:jane@example.org",
			`"start":"2026-01-02T10:00:00","timeZone":"Etc/UTC","organizerCalendarAddress":"mailto:jane@example.org",
			"participants":{"o":{"calendarAddress":"mailto:jane@example.org","isOwner":true}}`,
		},
		"attendee without organizer": {
			"DTSTART:20260102T100000Z\nATTENDEE;CN=J:mailto:jane@example.org\nURL:www.example.org",
			`"start":"2026-01-02T10:00:00","timeZone":"Etc/UTC","iCalendar":{"name":"vevent","properties":[
			["attendee",{"cn":"J"},"cal-address","mailto:jane@example.org"],["url",{},"uri","www.example.org"]]}`,
		},
		"alarms": {
			`DTSTART:20260102T100000Z
SUMMARY:x
BEGIN:VALARM
UID:a1
TRIGGER;RELATED=END:-PT15M
ACTION:DISPLAY
DESCRIPTION:Hey
ACKNOWLEDGED:20260101T000000Z
END:VALARM
BEGIN:VALARM
UID:8297C37D-BA2D-4476-91AE-C1EAA364F8E1
JSID:a2
TRIGGER;VALUE=DATE-TIME:20260102T094500Z
RELATED-TO;RELTYPE=SNOOZE:a1
ACTION:AUDIO
ATTACH;VALUE=URI:Basso
END:VALARM`,
			`"start":"2026-01-02T10:00:00","timeZone":"Etc/UTC","title":"x","alerts":{
			"a1":{"trigger":{"@type":"OffsetTrigger","offset":"-PT15M","relativeTo":"end"},"action":"display","acknowledged":"2026-01-01T00:00:00Z",
			"iCalendar":{"name":"valarm","properties":[["uid",{},"text","a1"],["description",{},"text","Hey"]]}},
			"a2":{"trigger":{"@type":"AbsoluteTrigger","when":"2026-01-02T09:45:00Z"},"relatedTo":{"a1":{"relation":{"snooze":true}}},
			"iCalendar":{"name":"valarm","properties":[["uid",{},"text","8297C37D-BA2D-4476-91AE-C1EAA364F8E1"],["action",{},"text","AUDIO"],
			["attach",{},"uri","Basso"]]}}}`,
		},
		"styled in another charset": {
			"DTSTART:20260102T100000Z\nSTYLED-DESCRIPTION;FMTTYPE=\"text/html;charset=latin1\":<p>\nDESCRIPTION:a",
			`"start":"2026-01-02T10:00:00","timeZone":"Etc/UTC","description":"a",
			"iCalendar":{"name":"vevent","properties":[["styled-description",{"fmttype":"text/html;charset=latin1"},"unknown","<p>"]]}`,
		},
		"image that is none, place that is none": {
			"DTSTART:20260102T100000Z\nIMAGE;VALUE=URI;FMTTYPE=text/plain:https://example.org/y\nGEO:91;0\nSUMMARY;LANGUAGE=x:a\nBEGIN:VLOCATION\nUID:u\nEND:VLOCATION",
			`"start":"2026-01-02T10:00:00","timeZone":"Etc/UTC","title":"a","locations":{"u":{"iCalendar":{"name":"vlocation","properties":[["uid",{},"text","u"]]}}},
			"iCalendar":{"name":"vevent","properties":[["geo",{},"unknown","91;0"],["image",{"fmttype":"text/plain"},"uri","https://example.org/y"]],
			"convertedProperties":{"title":{"name":"summary","parameters":{"language":"x"}}}}`,
		},
		"times of a day": {
			"DTSTART;VALUE=DATE:20260102\nRRULE:FREQ=DAILY;BYHOUR=0;COUNT=2",
			`"start":"2026-01-02T00:00:00","duration":"P1D","showWithoutTime":true,"recurrenceRule":{"frequency":"daily","count":2}`,
		},
		"styled": {
			"DTSTART:20260102T100000Z\nSTYLED-DESCRIPTION;FMTTYPE=text/html:<p>a\\, <b>b</b></p>\nDESCRIPTION;DERIVED=TRUE:a\\, b",
			`"start":"2026-01-02T10:00:00","timeZone":"Etc/UTC","description":"<p>a, <b>b</b></p>","descriptionContentType":"text/html"`,
		},
		"extension": {
			"DTSTART:20260102T100000Z\nLINK;JSID=a;VALUE=URI;LINKREL=x:https://example.org/\nJSPROP;JSPTR=\"links/a/example.org:foo\":{\"b\":[1\\,2]}\nJSPROP;JSPTR=\"example.org:c\":true",
			`"start":"2026-01-02T10:00:00","timeZone":"Etc/UTC","links":{"a":{"href":"https://example.org/","rel":"x","example.org:foo":{"b":[1,2]}}},"example.org:c":true`,
		},
		"components": {
			"DTSTART:20260102T100000Z\nBEGIN:X-BAZ\nX-N;VALUE=INTEGER:5\nX-B;VALUE=BOOLEAN:TRUE\nX-D;VALUE=DATE:20260102\nX-L;VALUE=TEXT:a,b\nEND:X-BAZ",
			`"start":"2026-01-02T10:00:00","timeZone":"Etc/UTC","iCalendar":{"name":"vevent","components":[["x-baz",[["x-n",{},"integer",5],
			["x-b",{},"boolean",true],["x-d",{},"date","2026-01-02"],["x-l",{"value":"text"},"unknown","a,b"]],[]]]}`,
		},
	} {
		want := parse(t, `"@type":"Event","uid":"1","version":"2.0","updated":"2026-01-01T00:00:00Z",`+tc.js)

		got, err := c.Read(calendar(vevent(tc.ical)))
		if err != nil {
			t.Errorf("%s: %v", name, err)

			continue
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

		again, err := c.Read(text)
		if err != nil {
			t.Errorf("%s: %v\n%s", name, err, text)

			continue
		}

		// The end is remembered and the text names a product.
		for _, o := range []Object{got[0], again[0]} {
			delete(o, "prodId")
			delete(jsobj.Inner(jsobj.Inner(o, "iCalendar"), "convertedProperties"), "duration")
		}

		if !jsobj.Equal(jscal.Simplify(got[0]), jscal.Simplify(again[0])) {
			t.Errorf("%s: came back with %s\n%s", name, show(jsobj.Diff(got[0], again[0])), text)
		}
	}
}

// TestOverrides: an occurrence that differs becomes a patch and comes back.
func TestOverrides(t *testing.T) {
	c := converter(t)
	base := vevent("DTSTART;TZID=Europe/Berlin:20260102T100000\nDURATION:PT1H\nRRULE:FREQ=DAILY\nSUMMARY:a\nLOCATION;JSID=l:x\nCLASS:PRIVATE")
	one := vevent("RECURRENCE-ID:20260103T090000Z\nDTSTART;TZID=America/New_York:20260103T120000\nDURATION:PT2H\nSUMMARY:b\nCLASS:CONFIDENTIAL")

	got, err := c.Read(calendar(one, base))
	if err != nil {
		t.Fatal(err)
	}

	want := parse(t, `"2026-01-03T10:00:00":{"start":"2026-01-03T12:00:00","timeZone":"America/New_York","duration":"PT2H","title":"b","locations":null}`)
	if !jsobj.Equal(got[0]["recurrenceOverrides"], want) || got[0]["privacy"] != "secret" || len(got) != 1 {
		t.Fatalf("got %s", show(got))
	}

	text, err := c.Write(got...)
	if err != nil {
		t.Fatal(err)
	}

	for _, line := range []string{
		"RECURRENCE-ID;TZID=Europe/Berlin:20260103T100000", "DTSTART;TZID=America/New_York:20260103T120000",
		"TZID:America/New_York", "TZID:Europe/Berlin",
	} {
		if !strings.Contains(text, line+"\r\n") {
			t.Errorf("%s is missing in\n%s", line, text)
		}
	}

	again, err := c.Read(text)
	if err != nil || !jsobj.Equal(again[0]["recurrenceOverrides"], want) {
		t.Errorf("%v: %s", err, show(again))
	}

	// Without the series, each occurrence stands for itself.
	got, err = c.Read(calendar(one))
	if err != nil || len(got) != 1 || got[0]["recurrenceId"] != "2026-01-03T09:00:00" || got[0]["recurrenceIdTimeZone"] != "Etc/UTC" {
		t.Errorf("%v: %s", err, show(got))
	}
}

func TestReadErrors(t *testing.T) {
	c := converter(t)
	start := "DTSTART:20260102T100000Z\n"

	for name, tc := range map[string]struct {
		text string
		want error
	}{
		"garbage":            {"x", ErrInvalid},
		"no event":           {calendar(), ErrResource},
		"METHOD":             {calendar("METHOD:REQUEST", vevent(start)), ErrResource},
		"journal":            {calendar("BEGIN:VJOURNAL\nUID:1\nEND:VJOURNAL"), ErrComponent},
		"event and task":     {calendar(vevent(start), vtodo("SUMMARY:x")), ErrResource},
		"bad due":            {calendar(vtodo("DUE:20260230T100000Z")), ErrInvalid},
		"rule without time":  {calendar(vtodo("RRULE:FREQ=DAILY")), ErrInvalid},
		"two UIDs":           {calendar(vevent(start), strings.Replace(vevent(start), "UID:1", "UID:2", 1)), ErrResource},
		"two series":         {calendar(vevent(start), vevent(start)), ErrResource},
		"twice the same":     {calendar(vevent(start+"RECURRENCE-ID:20260102T100000Z"), vevent(start+"RECURRENCE-ID:20260102T100000Z")), ErrResource},
		"RANGE":              {calendar(vevent(start + "RECURRENCE-ID;RANGE=THISANDFUTURE:20260102T100000Z")), ErrInvalid},
		"no start":           {calendar(vevent("SUMMARY:x")), ErrInvalid},
		"bad start":          {calendar(vevent("DTSTART:20260230T100000Z")), ErrInvalid},
		"letters":            {calendar(vevent("DTSTART:2026A102T100000Z")), ErrInvalid},
		"end of other kind":  {calendar(vevent(start + "DTEND;VALUE=DATE:20260103")), ErrInvalid},
		"bad rule":           {calendar(vevent(start + "RRULE:FREQ=DAILY;BYHOUR=25")), ErrInvalid},
		"two rules":          {calendar(vevent(start + "RRULE:FREQ=DAILY\nRRULE:FREQ=YEARLY")), ErrInvalid},
		"rule without FREQ":  {calendar(vevent(start + "RRULE:COUNT=5")), ErrInvalid},
		"other calendar":     {calendar(vevent(start + "RRULE:RSCALE=CHINESE;FREQ=YEARLY")), ErrScale},
		"year out of range":  {calendar(vevent("DTSTART:18000102T100000Z")), ErrInvalid},
		"second of two 2:30": {calendar(vevent("DTSTART;TZID=Europe/Berlin:20261001T023000\nRRULE:FREQ=DAILY\nRDATE:20261025T013000Z")), ErrInvalid},
	} {
		if _, err := c.Read(tc.text); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestUntil: the end in UTC keeps the same occurrences near a clock change.
func TestUntil(t *testing.T) {
	c := converter(t)

	for _, tc := range []struct{ start, rule, last string }{
		{"20261024T023000", "FREQ=DAILY;UNTIL=20261025T003000Z", "2026-10-25T02:30:00"},
		{"20261024T023000", "FREQ=DAILY;UNTIL=20261025T011500Z", "2026-10-25T02:30:00"},
		{"20261024T023000", "FREQ=DAILY;UNTIL=20261025T002900Z", "2026-10-24T02:30:00"},
		{"20260328T023000", "FREQ=DAILY;UNTIL=20260329T011500Z", "2026-03-28T02:30:00"},
		{"20260328T023000", "FREQ=DAILY;UNTIL=20260329T013000Z", "2026-03-29T02:30:00"},
		{"20260601T100000", "FREQ=DAILY;UNTIL=20260603T080000Z", "2026-06-03T10:00:00"},
		{"20260601T100000", "FREQ=DAILY;UNTIL=20260603", "2026-06-03T10:00:00"},
	} {
		got, err := c.Read(calendar(vevent("DTSTART;TZID=Europe/Berlin:" + tc.start + "\nRRULE:" + tc.rule)))
		if err != nil {
			t.Errorf("%s: %v", tc.rule, err)

			continue
		}

		s, _ := jscal.Open(got[0], c.Zones, time.UTC)

		all, err := s.Between(time.Time{}, time.Time{}, 10, func(jscal.Occurrence) bool { return true })
		if err != nil || all[len(all)-1].ID != tc.last {
			t.Errorf("%s: %v, %v", tc.rule, err, all)
		}
	}

	// 2:30 becomes 3:30, after 3:00: no local end keeps both sides apart.
	_, err := c.Read(calendar(vevent("DTSTART;TZID=Europe/Berlin:20260329T000000\nRRULE:FREQ=MINUTELY;INTERVAL=30;UNTIL=20260329T011500Z")))
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("an end that cannot be expressed: %v", err)
	}
}

const outlook = `BEGIN:VTIMEZONE
TZID:%NAME
BEGIN:STANDARD
DTSTART:16010101T030000
TZOFFSETFROM:+0200
TZOFFSETTO:+0100
RRULE:FREQ=YEARLY;INTERVAL=1;BYDAY=-1SU;BYMONTH=10
END:STANDARD
BEGIN:DAYLIGHT
DTSTART:16010101T020000
TZOFFSETFROM:+0100
TZOFFSETTO:+0200
RRULE:FREQ=YEARLY;INTERVAL=1;BYDAY=-1SU;BYMONTH=3
END:DAYLIGHT
END:VTIMEZONE`

const fixed3 = "BEGIN:VTIMEZONE\nTZID:%NAME\nBEGIN:STANDARD\nDTSTART:19700101T000000\nTZOFFSETFROM:+0300\nTZOFFSETTO:+0300\nEND:STANDARD\nEND:VTIMEZONE"

// eleven follows Berlin until 2036 and then stays in winter time.
var eleven = strings.Replace(outlook, "BYMONTH=3", "BYMONTH=3;UNTIL=20360401T000000Z", 1)

func TestForeignZones(t *testing.T) {
	daily := "\nRRULE:FREQ=DAILY"

	for _, tc := range []struct{ name, zone, tzid, more, prefer, want string }{
		{"windows", outlook, "W. Europe Standard Time", daily, "", "2026-01-02T10:00:00 Europe/Berlin"},
		{"windows without rules", "", "W. Europe Standard Time", daily, "", "2026-01-02T10:00:00 Europe/Berlin"},
		{"path", outlook, "/example.org/20250101_1/Europe/Paris", daily, "", "2026-01-02T10:00:00 Europe/Paris"},
		{"unknown name, known rules", outlook, "Our office", daily, "Europe/Rome", "2026-01-02T10:00:00 Europe/Rome"},
		{"name that lies, single", fixed3, "/example.org/Europe/Berlin", "", "", "2026-01-02T10:00:00 Etc/GMT-3"},
		{"rules of no zone, single", strings.ReplaceAll(fixed3, "+0300", "+0317"), "Our office", "", "", "2026-01-02T06:43:00 Etc/UTC"},
		{"rules of no zone, series", strings.ReplaceAll(fixed3, "+0300", "+0317"), "Our office", daily, "", "unknown time zone \"Our office\""},
		{"name that lies, series", fixed3, "/example.org/Europe/Berlin", daily, "Europe/Moscow", "2026-01-02T10:00:00 Europe/Moscow"},
		{"other rules after eleven years", eleven, "Our office", daily, "Europe/Berlin", "unknown time zone \"Our office\""},
		{"other rules, but over before", eleven, "Our office", daily + ";UNTIL=20270101T000000Z", "Europe/Berlin", "2026-01-02T10:00:00 Europe/Berlin"},
		{"IANA name decides", fixed3, "Europe/Berlin", daily, "", "2026-01-02T10:00:00 Europe/Berlin"},
		{"EST with summer time", strings.NewReplacer("+0200", "-0400", "+0100", "-0500", "-1SU;BYMONTH=10", "1SU;BYMONTH=11", "-1SU;BYMONTH=3", "2SU;BYMONTH=3", "T030000", "T020000").Replace(outlook),
			"EST", daily, "America/New_York", "2026-01-02T10:00:00 America/New_York"},
		{"nothing at all", "", "Our office", "", "", "unknown time zone \"Our office\""},
	} {
		c := converter(t)
		if tc.prefer != "" {
			c.Prefer = []string{tc.prefer}
		}

		parts := []string{vevent("DTSTART;TZID=" + tc.tzid + ":20260102T100000\nDTEND;TZID=" + tc.tzid + ":20260102T110000" + tc.more)}
		if tc.zone != "" {
			parts = append(parts, strings.ReplaceAll(tc.zone, "%NAME", tc.tzid))
		}

		all, err := c.Read(calendar(parts...))

		var got string

		var z *ZoneError
		if errors.As(err, &z) {
			got = z.Error()
		} else if err != nil {
			t.Errorf("%s: %v", tc.name, err)

			continue
		} else {
			got = jsobj.Text(all[0], "start") + " " + jsobj.Text(all[0], "timeZone")

			if all[0]["duration"] != "PT1H" || all[0]["endTimeZone"] != nil {
				t.Errorf("%s: %s", tc.name, show(all))
			}
		}

		if got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// TestZoneText: the rules that are written give the same times as the zone.
func TestZoneText(t *testing.T) {
	c := converter(t)

	for _, name := range []string{
		"Europe/Berlin", "America/New_York", "Australia/Sydney", "Australia/Lord_Howe", "Asia/Kathmandu", "Pacific/Apia", "Etc/UTC",
		"Africa/Casablanca", "Asia/Gaza", "Europe/Dublin", "America/Sao_Paulo", "Asia/Tehran", "Africa/Monrovia", "Antarctica/Troll",
	} {
		loc, _ := c.Zones.Get(name)

		for _, span := range [][2]time.Time{
			{time.Date(1971, 5, 1, 0, 0, 0, 0, time.UTC), {}},
			{time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), {}},
			{time.Date(2011, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2013, 1, 1, 0, 0, 0, 0, time.UTC)},
		} {
			comp := writeZone(name, loc, span[0], span[1])

			f, err := parseZone(comp)
			if err != nil {
				t.Fatalf("%s: %v\n%s", name, err, comp)
			}

			to := span[1]
			if to.IsZero() {
				to = caltime.Max.In(time.UTC)
			}

			offset, changes := f.rules(span[0], to)
			wantOffset, want := caltime.Rules(loc, span[0], to)

			if offset != wantOffset || !slices.EqualFunc(changes, want, func(a, b caltime.Change) bool { return a.At.Equal(b.At) && a.Offset == b.Offset }) {
				t.Errorf("%s from %s: other rules\n%s", name, span[0], comp)
			}

			// Gaza announces its changes by the lunar calendar, year by year.
			if n := len(comp.Components); n > 16 && (name != "Asia/Gaza" || n > 60) {
				t.Errorf("%s from %s: %d parts", name, span[0], n)
			}
		}

		text, err := c.ZoneText(name)
		if err != nil {
			t.Fatal(err)
		}

		if got, err := c.Zone(text); err != nil || got != name {
			t.Errorf("%s came back as %q, %v", name, got, err)
		}
	}
}

// TestWriteHostile: whatever a JMAP program stores, the text stays one event.
func TestWriteHostile(t *testing.T) {
	c := converter(t)
	e := parse(t, `"@type":"Event","uid":"1\nBEGIN:VEVENT","updated":"2026-01-01T00:00:00Z","start":"2026-01-02T10:00:00","title":"a\r\nEND:VEVENT\u0007",
		"links":{"a":{"href":"data:x;base64,!!","title":"\"x\"\nY:Z"}},
		"iCalendar":{"name":5,"convertedProperties":{"title":{"name":"summary","parameters":{"a:b":"c","x-ok":["1",2],"X":{}}}},
		"properties":[["uid",{},"text","2"],["x\ny",{},"text","z"],["x-a",{},"te:xt","z"],["x-b",null,"text",null],["begin",{},"text","VEVENT"],7,["x-c",{},"unknown","a\nEND:VEVENT"]],
		"components":[["vevent",[],[]],["x",[["y",{},"text","z"]],[["deep",[],[["deeper",[],[["x",[],[]]]]]]]],"no",[1,2,3]]}`)

	text, err := c.Write(e)
	if err != nil {
		t.Fatal(err)
	}

	all, err := contentline.Parse(text, contentline.DefaultLimits)
	if err != nil || len(all) != 1 || len(all[0].Components) != 1 {
		t.Fatalf("%v\n%s", err, text)
	}

	if ev := all[0].Components[0]; ev.Name != "VEVENT" || len(ev.Components) != 1 || strings.Contains(ev.Value("SUMMARY"), "\a") {
		t.Errorf("%s", text)
	}
}

// TestWriteOnlyJSCalendar: what iCalendar cannot say survives in JSPROP.
func TestWriteOnlyJSCalendar(t *testing.T) {
	c := converter(t)
	e := parse(t, `"@type":"Event","uid":"1","updated":"2026-01-01T00:00:00Z","start":"2026-01-02T10:00:00","timeZone":"Europe/Berlin","example.org:x":{"a":null},
		"alerts":{"a":{"trigger":{"@type":"Later","x":1}},"b":{"trigger":{"offset":"PT0S"},"example.org:y":[1]}},
		"organizerCalendarAddress":"mailto:o@example.org","participants":{"o":{"calendarAddress":"mailto:o@example.org","role":"example.org:guest"}}`)

	text, err := c.Write(e)
	if err != nil {
		t.Fatal(err)
	}

	got, err := c.Read(text)
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}

	for _, path := range [][]string{{"example.org:x"}, {"alerts", "a"}, {"alerts", "b", "example.org:y"}, {"participants", "o", "role"}} {
		if !jsobj.Equal(jsobj.Get(got[0], path...), jsobj.Get(e, path...)) {
			t.Errorf("%v: %v\n%s", path, jsobj.Get(got[0], path...), text)
		}
	}
}

func FuzzRead(f *testing.F) {
	f.Add(calendar(vevent("DTSTART;TZID=Our office:20260102T100000\nRRULE:FREQ=DAILY\nEXDATE:20260103T000000Z"), strings.ReplaceAll(outlook, "%NAME", "Our office")))
	f.Add(calendar(vevent("DTSTART;VALUE=DATE:20260102\nBEGIN:VALARM\nTRIGGER:-PT5M\nEND:VALARM\nATTENDEE:mailto:a@b.c\nORGANIZER:mailto:a@b.c")))

	z, _ := caltime.Shipped()
	c := &Converter{Zones: z, Now: func() time.Time { return time.Unix(1_780_000_000, 0) }, ProdID: "x"}

	f.Fuzz(func(t *testing.T, s string) {
		got, err := c.Read(s)
		if err != nil {
			return
		}

		text, err := c.Write(got...)
		if err != nil {
			if errors.Is(err, jscal.ErrCalculate) {
				return
			}

			t.Fatal(err)
		}

		if _, err := c.Read(text); err != nil {
			t.Fatalf("%v\n%s", err, text)
		}
	})
}

// TestWriteLines: what a simple conversion would say wrongly.
func TestWriteLines(t *testing.T) {
	c := converter(t)

	for _, tc := range []struct{ js, line string }{
		{`"start":"2026-10-25T02:30:00","timeZone":"Europe/Berlin","duration":"PT1H"`, "DURATION:PT1H"},
		{`"start":"2026-10-25T01:30:00","timeZone":"Europe/Berlin","duration":"PT1H"`, "DTEND;TZID=Europe/Berlin:20261025T023000"},
		{`"start":"2026-10-25T00:30:00","timeZone":"Etc/UTC","endTimeZone":"Europe/Berlin","duration":"PT1H"`, "DURATION:PT1H"},
		{`"start":"2026-01-15T10:00:00","recurrenceRule":{"@type":"RecurrenceRule","frequency":"yearly","byMonthDay":[1,15]}`, "RRULE:FREQ=YEARLY;BYMONTHDAY=1,15;BYMONTH=1"},
	} {
		e := parse(t, `"@type":"Event","uid":"1",`+tc.js)

		text, err := c.Write(e)
		if err != nil || !strings.Contains(strings.ReplaceAll(text, "\r\n ", ""), "\r\n"+tc.line+"\r\n") {
			t.Errorf("%s: %v\n%s", tc.line, err, text)
		}
	}
}

// TestParseMessage: an answer and a cancellation need no start, and their
// components stay apart.
func TestParseMessage(t *testing.T) {
	const (
		head = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nMETHOD:%s\r\n"
		one  = "BEGIN:VEVENT\r\nUID:u\r\nDTSTAMP:20260101T000000Z\r\nORGANIZER:mailto:a@example.org\r\nATTENDEE;PARTSTAT=%s:mailto:b@example.org\r\n%sEND:VEVENT\r\n"
	)

	text := fmt.Sprintf(head, "REPLY") + fmt.Sprintf(one, "ACCEPTED", "") + fmt.Sprintf(one, "DECLINED", "RECURRENCE-ID;TZID=Europe/Berlin:20260105T100000\r\n") + "END:VCALENDAR\r\n"

	all, err := converter(t).Parse(text)
	if err != nil || len(all) != 2 {
		t.Fatal(all, err)
	}

	if all[0]["start"] != nil || all[0]["recurrenceId"] != nil || all[1]["start"] != nil || all[1]["recurrenceId"] != "2026-01-05T10:00:00" ||
		all[1]["recurrenceIdTimeZone"] != "Europe/Berlin" || all[1]["method"] != "reply" {
		t.Error(show(all))
	}

	if _, err := converter(t).Parse(strings.Replace(text, "METHOD:REPLY", "METHOD:REQUEST", 1)); err == nil {
		t.Error("an invitation without a start")
	}
}
