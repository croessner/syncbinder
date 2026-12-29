// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package davserver_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func (f *fixture) query(path, filter string, want ...string) {
	f.Helper()

	got := f.want(207, "REPORT", path, filter, depth1)

	var found []string

	for _, part := range strings.Split(got, "<D:href>")[1:] {
		ref, _, _ := strings.Cut(part, "<")
		found = append(found, ref[strings.LastIndex(ref, "/")+1:])
	}

	if !slices.Equal(found, want) {
		f.Errorf("%s: %v instead of %v", filter, found, want)
	}
}

func TestCalendarQuery(t *testing.T) {
	f := newFixture(t)

	for name, more := range map[string]string{
		"day":    "DTSTART;VALUE=DATE:20260201\nSUMMARY:Holiday\nCATEGORIES:A,B\n",
		"float":  "DTSTART:20260301T000000\nDTEND:20260301T010000\nSUMMARY:Äpfel\n",
		"zero":   "DTSTART:20260310T120000Z\nSUMMARY:Moment\nBEGIN:VALARM\nACTION:DISPLAY\nDESCRIPTION:x\nTRIGGER:-P1D\nREPEAT:2\nDURATION:PT1H\nEND:VALARM\n",
		"series": weekly + "ATTENDEE;PARTSTAT=ACCEPTED:mailto:eva@example.org\nATTENDEE;PARTSTAT=DECLINED:mailto:bob@example.org\nORGANIZER:mailto:max@example.org\n",
	} {
		f.want(201, "PUT", cal+name, vevent(name, more), nil)
	}

	// One occurrence of the series moves from 12 January to 1 June 2027.
	text := vevent("series", weekly+"END:VEVENT\nBEGIN:VEVENT\nUID:series\nDTSTAMP:20260101T000000Z\nRECURRENCE-ID;TZID=Europe/Berlin:20260112T090000\nDTSTART;TZID=Europe/Berlin:20270601T200000\nDTEND;TZID=Europe/Berlin:20270601T210000\nSUMMARY:Moved\n")
	f.want(204, "PUT", cal+"series", text, nil)

	in := func(body string) string {
		return `<C:calendar-query` + xmlns + `><prop><getetag/></prop><C:filter><C:comp-filter name="VCALENDAR">` + body + `</C:comp-filter></C:filter></C:calendar-query>`
	}
	event := func(body string) string { return in(`<C:comp-filter name="VEVENT">` + body + `</C:comp-filter>`) }
	between := func(from, to string) string {
		s := `<C:time-range`
		if from != "" {
			s += ` start="` + from + `"`
		}

		if to != "" {
			s += ` end="` + to + `"`
		}

		return s + `/>`
	}
	prop := func(name, body string) string {
		return `<C:prop-filter name="` + name + `">` + body + `</C:prop-filter>`
	}

	f.query(cal, in(""), "day", "float", "series", "zero")
	f.query(cal, event(""), "day", "float", "series", "zero")
	f.query(cal, in(`<C:comp-filter name="VTODO"/>`))
	f.query(cal, in(`<C:comp-filter name="VTODO"><C:is-not-defined/></C:comp-filter>`), "day", "float", "series", "zero")

	// Events without a zone lie in that of the owner, one hour before UTC.
	f.query(cal, event(between("20260201T220000Z", "20260201T230000Z")), "day")
	f.query(cal, event(between("20260201T230000Z", "20260202T080000Z")))
	f.query(cal, event(between("20260228T230000Z", "20260228T230001Z")), "float")
	f.query(cal, event(between("20260310T120000Z", "20260310T120001Z")), "zero")
	f.query(cal, event(between("20260310T110000Z", "20260310T120000Z")))
	f.query(cal, event(between("20260112T000000Z", "20260113T000000Z")))
	f.query(cal, event(between("20260401T000000Z", "")), "series")
	f.query(cal, event(between("", "20260106T000000Z")), "series")
	f.query(cal, strings.Replace(event(between("20260301T080000Z", "20260301T083000Z")), "</C:filter>", "</C:filter><C:timezone-id>America/Los_Angeles</C:timezone-id>", 1), "float")

	// The exception is a component of its own.
	f.query(cal, event(between("20270601T000000Z", "20270602T000000Z")+prop("SUMMARY", `<C:text-match>moved</C:text-match>`)), "series")
	f.query(cal, event(between("20270601T000000Z", "20270602T000000Z")+prop("SUMMARY", `<C:text-match>weekly</C:text-match>`)))
	f.query(cal, event(between("20270607T000000Z", "")+prop("SUMMARY", `<C:text-match>weekly</C:text-match>`)), "series")

	f.query(cal, event(prop("CATEGORIES", "")), "day")
	f.query(cal, event(prop("CATEGORIES", "<C:is-not-defined/>")), "float", "series", "zero")
	f.query(cal, event(prop("SUMMARY", `<C:text-match negate-condition="yes">o</C:text-match>`)), "float", "series")
	f.query(cal, event(prop("SUMMARY", `<C:text-match>äpfel</C:text-match>`)))
	f.query(cal, event(prop("SUMMARY", `<C:text-match collation="i;unicode-casemap">äpfel</C:text-match>`)), "float")
	f.query(cal, event(prop("DTSTART", between("20260310T120000Z", "20260310T120001Z"))), "zero")
	f.query(cal, event(`<C:comp-filter name="VALARM">`+between("20260309T140000Z", "20260309T140001Z")+`</C:comp-filter>`), "zero")
	f.query(cal, event(`<C:comp-filter name="VALARM">`+between("20260309T150000Z", "20260309T160000Z")+`</C:comp-filter>`))

	f.want(403, "REPORT", cal, event(between("1", "")), depth1, "valid-filter")
	f.want(403, "REPORT", cal, event(prop("SUMMARY", `<C:text-match collation="x">a</C:text-match>`)), depth1, "supported-collation")
	f.want(403, "REPORT", cal, `<C:calendar-query`+xmlns+`/>`, depth1, "valid-filter")
	f.want(207, "REPORT", cal+"day", in(""), nil, "day")
	f.query(book, `<A:addressbook-query`+xmlns+`><A:filter/></A:addressbook-query>`)

	data := func(body string) string {
		return `<C:calendar-multiget` + xmlns + `><prop><C:calendar-data>` + body + `</C:calendar-data></prop><href>` + cal + `series</href><href>/caldav/x%40y</href></C:calendar-multiget>`
	}

	f.want(207, "REPORT", cal, data(""), nil, "RRULE", "RECURRENCE-ID", "VTIMEZONE", "/caldav/x%40y</D:href><D:status>HTTP/1.1 404")
	f.want(207, "REPORT", cal, data(`<C:expand start="20260105T000000Z" end="20260120T000000Z"/>`), nil,
		"DTSTART:20260105T080000Z", "RECURRENCE-ID:20260105T080000Z", "20260119T080000Z", "!20260112", "!RRULE", "!VTIMEZONE")
	f.want(207, "REPORT", cal, data(`<C:expand start="20270601T000000Z" end="20270602T000000Z"/>`), nil, "DTSTART:20270601T180000Z", "RECURRENCE-ID:20260112T080000Z", "Moved")
	f.want(207, "REPORT", cal, data(`<C:limit-recurrence-set start="20260201T000000Z" end="20260202T000000Z"/>`), nil, "RRULE", "!RECURRENCE-ID")
	f.want(207, "REPORT", cal, data(`<C:limit-recurrence-set start="20260112T000000Z" end="20260113T000000Z"/>`), nil, "RRULE", "RECURRENCE-ID")
	f.want(207, "REPORT", cal, data(`<C:comp name="VCALENDAR"><C:prop name="VERSION"/><C:comp name="VEVENT"><C:prop name="UID"/><C:prop name="SUMMARY" novalue="yes"/></C:comp></C:comp>`), nil,
		"VERSION", "UID:series", "SUMMARY:\r\n", "!DTSTART", "!PRODID", "!VTIMEZONE")
	f.want(403, "REPORT", cal, data(`<C:expand start="20260105T000000Z" end="20860120T000000Z"/>`), nil, "number-of-matches")

	busy := `<C:free-busy-query` + xmlns + `>` + between("20260201T120000Z", "20260210T000000Z") + `</C:free-busy-query>`
	f.want(200, "REPORT", cal, busy, depth1, "FREEBUSY;FBTYPE=BUSY:20260202T080000Z/20260202T090000Z", "FREEBUSY;FBTYPE=BUSY:20260209T080000Z")
}

func TestAddressBookQuery(t *testing.T) {
	f := newFixture(t)

	for i, more := range []string{"FN:Anna Berg\nN:Berg;Anna;;;\nEMAIL;TYPE=work:anna@example.org\nitem1.TEL:1\n", "FN:Bernd Öl\nN:Öl;Bernd;;;\nEMAIL;TYPE=home:b@example.net\n", "FN:Chris\nN:;Chris;;;\n"} {
		f.want(201, "PUT", fmt.Sprint(book, i), "BEGIN:VCARD\nVERSION:3.0\nUID:"+fmt.Sprint(i)+"\n"+more+"END:VCARD\n", nil)
	}

	q := func(attr, body, more string) string {
		return `<A:addressbook-query` + xmlns + `><prop><A:address-data><A:prop name="FN"/></A:address-data></prop><A:filter` + attr + `>` + body + `</A:filter>` + more + `</A:addressbook-query>`
	}
	prop := func(name, body string) string {
		return `<A:prop-filter name="` + name + `">` + body + `</A:prop-filter>`
	}

	f.query(book, q("", "", ""), "0", "1", "2")
	f.query(book, q("", prop("FN", `<A:text-match>ÖL</A:text-match>`), ""), "1")
	f.query(book, q("", prop("FN", `<A:text-match match-type="starts-with">b</A:text-match>`), ""), "1")
	f.query(book, q("", prop("FN", `<A:text-match match-type="equals">chris</A:text-match>`)+prop("TEL", ""), ""), "0", "2")
	f.query(book, q(` test="allof"`, prop("FN", `<A:text-match>berg</A:text-match>`)+prop("EMAIL", `<A:param-filter name="TYPE"><A:text-match>home</A:text-match></A:param-filter>`), ""))
	f.query(book, q("", prop("EMAIL", `<A:is-not-defined/>`), ""), "2")
	f.query(book, q("", "", "<A:limit><A:nresults>1</A:nresults></A:limit>"), "0", "")
	f.want(207, "REPORT", book, q("", "", ""), depth1, "FN:Anna", "!EMAIL")
	f.want(207, "REPORT", book, `<A:addressbook-multiget`+xmlns+`><prop><A:address-data version="4.0"/></prop><href>`+book+`0</href></A:addressbook-multiget>`, nil, "VERSION:4.0")
	f.want(403, "REPORT", book, `<A:addressbook-multiget`+xmlns+`><prop><A:address-data version="2.1"/></prop><href>`+book+`0</href></A:addressbook-multiget>`, nil, "supported-address-data")
}
