// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package davserver_test

import (
	"strings"
	"testing"
)

const tasks = home + "tasks/"

func vtodo(uid, more string) string { return strings.ReplaceAll(vevent(uid, more), "VEVENT", "VTODO") }

func TestTaskLists(t *testing.T) {
	f := newFixture(t)

	const set = `<C:supported-calendar-component-set><C:comp name="VTODO"/></C:supported-calendar-component-set>`

	props := `<propfind` + xmlns + `><prop><displayname/><resourcetype/><C:supported-calendar-component-set/><C:schedule-calendar-transp/><I:calendar-color/></prop></propfind>`

	f.want(207, "PROPFIND", home, props, depth1, tasks, "Tasks", `name="VTODO"`, cal, `name="VEVENT"`)
	f.want(207, "PROPFIND", home, `<propfind`+xmlns+`><prop><C:supported-calendar-component-sets/></prop></propfind>`, depth0, `name="VTODO"`, `name="VEVENT"`)
	f.want(201, "MKCALENDAR", home+"shop/", `<C:mkcalendar`+xmlns+`><set><prop><displayname>Shopping</displayname><I:calendar-color>#112233</I:calendar-color>`+set+
		`<C:schedule-calendar-transp><C:transparent/></C:schedule-calendar-transp></prop></set></C:mkcalendar>`, nil)
	f.want(207, "PROPFIND", home+"shop/", props, depth0, "Shopping", `name="VTODO"`, "#112233", "<C:calendar/>", "!VEVENT", "404")
	f.want(405, "MKCALENDAR", tasks, "", nil)
	f.want(405, "MKCALENDAR", cal, `<C:mkcalendar`+xmlns+`><set><prop>`+set+`</prop></set></C:mkcalendar>`, nil)

	f.want(403, "PUT", tasks+"a.ics", vevent("a", weekly), nil, "supported-calendar-component")
	f.want(201, "PUT", tasks+"a.ics", vtodo("a", "SUMMARY:Milk\nSTATUS:NEEDS-ACTION\nX-APPLE-SORT-ORDER:7\n"), nil)
	f.want(200, "GET", tasks+"a.ics", "", nil, "BEGIN:VTODO", "STATUS:NEEDS-ACTION", "X-APPLE-SORT-ORDER:7", "!DTSTART", "!DUE")
	f.want(204, "PUT", tasks+"a.ics", vtodo("a", "SUMMARY:Milk\nSTATUS:COMPLETED\nCOMPLETED:20260103T100000Z\nPERCENT-COMPLETE:100\n"), nil)
	f.want(200, "GET", tasks+"a.ics", "", nil, "STATUS:COMPLETED", "COMPLETED:20260103T100000Z", "!X-APPLE")

	// The same UID may be an event and a task, but no object changes its kind.
	f.want(201, "PUT", cal+"a.ics", vevent("a", weekly), nil)
	f.want(403, "MOVE", cal+"a.ics", "", []string{"Destination: " + tasks + "b.ics"}, "supported-calendar-component")
	f.want(201, "MOVE", tasks+"a.ics", "", []string{"Destination: " + home + "shop/b.ics"})
	f.want(207, "REPORT", home+"shop/", `<sync-collection`+xmlns+`><sync-token/><sync-level>1</sync-level><prop><getetag/><C:calendar-data/></prop></sync-collection>`, nil, "shop/b.ics", "SUMMARY:Milk")
	f.want(200, "REPORT", tasks, `<C:free-busy-query`+xmlns+`><C:time-range start="20260101T000000Z" end="20270101T000000Z"/></C:free-busy-query>`, depth1, "!FREEBUSY;")
	f.want(204, "DELETE", home+"shop/", "", nil)
	f.want(200, "GET", cal+"a.ics", "", nil, "SUMMARY:Weekly")
}

func TestTaskQuery(t *testing.T) {
	f := newFixture(t)

	for name, more := range map[string]string{
		"both":  "DTSTART;TZID=Europe/Berlin:20260302T090000\nDUE;TZID=Europe/Berlin:20260304T090000\nSUMMARY:Report\n",
		"daily": "DTSTART;VALUE=DATE:20260401\nDUE;VALUE=DATE:20260402\nRRULE:FREQ=DAILY;COUNT=5\n",
		"done":  "CREATED:20260101T000000Z\nCOMPLETED:20260201T000000Z\nSTATUS:COMPLETED\n",
		"due":   "DUE:20260310T120000Z\n",
		"open":  "SUMMARY:Some day\nBEGIN:VALARM\nACTION:DISPLAY\nDESCRIPTION:x\nTRIGGER:-PT1H\nEND:VALARM\n",
		"start": "DTSTART:20260315T120000Z\n",
	} {
		f.want(201, "PUT", tasks+name, vtodo(name, more), nil)
	}

	in := func(body string) string {
		return `<C:calendar-query` + xmlns + `><prop><getetag/></prop><C:filter><C:comp-filter name="VCALENDAR"><C:comp-filter name="VTODO">` + body +
			`</C:comp-filter></C:comp-filter></C:filter></C:calendar-query>`
	}
	between := func(from, to string) string { return in(`<C:time-range start="` + from + `" end="` + to + `"/>`) }

	f.query(tasks, in(""), "both", "daily", "done", "due", "open", "start")
	f.query(tasks, in(`<C:prop-filter name="COMPLETED"><C:is-not-defined/></C:prop-filter>`), "both", "daily", "due", "open", "start")

	// A task without any time matches always.
	f.query(tasks, between("20260303T000000Z", "20260303T010000Z"), "both", "open")
	f.query(tasks, between("20260115T000000Z", "20260116T000000Z"), "done", "open")
	f.query(tasks, between("20260310T110000Z", "20260310T120000Z"), "due", "open")
	f.query(tasks, between("20260310T120000Z", "20260310T130000Z"), "open")
	f.query(tasks, between("20260315T120000Z", "20260315T130000Z"), "open", "start")
	f.query(tasks, between("20260404T000000Z", "20260404T010000Z"), "daily", "open")
	f.query(tasks, between("20260501T000000Z", "20260502T000000Z"), "open")
	f.query(tasks, in(`<C:comp-filter name="VALARM"><C:time-range start="20260101T000000Z" end="20270101T000000Z"/></C:comp-filter>`))

	data := func(body string) string {
		return `<C:calendar-multiget` + xmlns + `><prop><C:calendar-data>` + body + `</C:calendar-data></prop><href>` + tasks + `daily</href><href>` + tasks + `both</href></C:calendar-multiget>`
	}

	f.want(207, "REPORT", tasks, data(`<C:expand start="20260301T000000Z" end="20260403T000000Z"/>`), nil,
		"DTSTART:20260302T080000Z", "DUE:20260304T080000Z", "RECURRENCE-ID;VALUE=DATE:20260402", "DUE;VALUE=DATE:20260403", "!20260405", "!RRULE")
}

func TestSharedTaskList(t *testing.T) {
	f := newFixture(t)
	eva := f.as("eva")

	const evas = "/caldav/calendars/2/"

	f.want(201, "PUT", tasks+"a.ics", vtodo("a", "SUMMARY:Milk\n"), nil)
	f.want(201, "PUT", tasks+"p.ics", vtodo("p", "SUMMARY:Gift\nDUE:20260310T120000Z\nCLASS:PRIVATE\n"), nil)
	f.want(200, "POST", tasks, share(`<S:set><href>mailto:eva@example.org</href><S:read/></S:set>`), nil)

	name := sharedName.FindString(eva.want(207, "PROPFIND", evas, `<propfind`+xmlns+`><prop><C:supported-calendar-component-set/></prop></propfind>`, depth1))
	at := evas + name + "/"

	eva.want(200, "GET", at+"a.ics", "", nil, "SUMMARY:Milk")
	eva.want(200, "GET", at+"p.ics", "", nil, "!Gift", "DUE:20260310T120000Z")
	eva.want(403, "PUT", at+"a.ics", vtodo("a", "SUMMARY:Milk\nSTATUS:COMPLETED\n"), nil, "need-privileges")
	f.want(200, "POST", tasks, share(`<S:set><href>mailto:eva@example.org</href><S:read-write/></S:set>`), nil)
	eva.want(204, "PUT", at+"a.ics", vtodo("a", "SUMMARY:Milk\nSTATUS:COMPLETED\n"), nil)
	f.want(200, "GET", tasks+"a.ics", "", nil, "STATUS:COMPLETED")

	// Without a subscription programs find it in JMAP by the person only.
	hosts, err := f.s.Hosts(t.Context(), eva.u)
	if err != nil || len(hosts) != 1 || !hosts[0].TaskLists || hosts[0].Calendars || hosts[0].Subscribed {
		t.Errorf("%+v, %v", hosts, err)
	}
}

// A task stays due at the same moment when the clock changes meanwhile.
func TestTaskClock(t *testing.T) {
	f := newFixture(t)

	const berlin = "DTSTART;TZID=Europe/Berlin:"

	f.want(201, "PUT", tasks+"twice", vtodo("twice", berlin+"20261025T013000\nDUE:20261025T013000Z\n"), nil)
	f.want(200, "GET", tasks+"twice", "", nil, "DTSTART:20261024T233000Z", "DUE:20261025T013000Z")
	f.want(201, "PUT", tasks+"long", vtodo("long", berlin+"20261025T013000\nDURATION:PT2H\n"), nil)
	f.want(200, "GET", tasks+"long", "", nil, "DTSTART:20261024T233000Z", "DUE:20261025T013000Z")

	f.want(201, "PUT", tasks+"spring", vtodo("spring", berlin+"20260329T013000\nDUE;TZID=Europe/Berlin:20260329T033000\n"), nil)
	f.want(201, "PUT", tasks+"autumn", vtodo("autumn", berlin+"20251026T013000\nDUE;TZID=Europe/Berlin:20251026T033000\n"), nil)

	between := func(from, to string) string {
		return `<C:calendar-query` + xmlns + `><prop><getetag/></prop><C:filter><C:comp-filter name="VCALENDAR"><C:comp-filter name="VTODO"><C:time-range start="` + from + `" end="` + to + `"/>` +
			`</C:comp-filter></C:comp-filter></C:filter></C:calendar-query>`
	}

	f.query(tasks, between("20260329T014500Z", "20260329T020000Z"))
	f.query(tasks, between("20251026T014500Z", "20251026T020000Z"), "autumn")

	for name, more := range map[string]string{
		"both ends": "DTSTART:20260310T090000Z\nDURATION:PT1H\nDUE:20260310T100000Z\n", "no start": "DURATION:PT1H\n", "backwards": "DTSTART:20260310T090000Z\nDUE:20260310T080000Z\n",
	} {
		t.Run(name, func(*testing.T) { f.want(403, "PUT", tasks+"bad", vtodo("bad", more), nil, "valid-calendar-data") })
	}
}
