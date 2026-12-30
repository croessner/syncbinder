// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package davserver_test

import (
	"strconv"
	"strings"
	"testing"
)

const inbox = "/caldav/scheduling/1/inbox/"

func propfind(props string) string {
	return `<propfind` + xmlns + `><prop>` + props + `</prop></propfind>`
}

func propset(props string) string {
	return `<propertyupdate` + xmlns + `><set><prop>` + props + `</prop></set></propertyupdate>`
}

// TestDefaultCalendar: RFC 6638, sections 4.3 and 9.2.
func TestDefaultCalendar(t *testing.T) {
	f := newScheduling(t)

	set := func(ref string) string {
		return propset(`<C:schedule-default-calendar-URL><href>` + ref + `</href></C:schedule-default-calendar-URL>`)
	}

	f.want(201, "MKCALENDAR", home+"two/", "", nil)
	f.want(403, "DELETE", cal, "", nil, "default-calendar-needed")
	f.want(207, "PROPPATCH", inbox, set(home+"none/"), nil, "valid-schedule-default-calendar-URL", "403")
	f.want(207, "PROPPATCH", inbox, set(home+"tasks/"), nil, "valid-schedule-default-calendar-URL")
	f.want(207, "PROPPATCH", inbox, set("https://elsewhere.example"+home+"two/"), nil, "valid-schedule-default-calendar-URL")
	f.want(207, "PROPPATCH", inbox, propset(`<C:schedule-default-calendar-URL/>`), nil, "default-calendar-needed")
	f.want(207, "PROPPATCH", inbox, set("https://example.org"+home+"two/"), nil, "200")
	f.want(207, "PROPFIND", inbox, propfind(`<C:schedule-default-calendar-URL/>`), depth0, home+"two/")
	f.want(403, "DELETE", home+"two/", "", nil, "default-calendar-needed")
	f.want(204, "DELETE", cal, "", nil)

	f.want(207, "PROPFIND", inbox, propfind(`<supported-privilege-set/><current-user-privilege-set/>`), depth0,
		"schedule-deliver-invite", "schedule-deliver-reply", "schedule-query-freebusy", `xml:lang="en"`)
	f.want(207, "PROPFIND", "/caldav/scheduling/1/outbox/", propfind(`<supported-privilege-set/>`), depth0, "schedule-send-invite", "schedule-send-freebusy")
	f.want(200, "REPORT", "/caldav/principals/", `<principal-search-property-set xmlns="DAV:"/>`, depth0, "calendar-user-type")
}

// TestReferences: a reference to another server means nothing here.
func TestReferences(t *testing.T) {
	f := newFixture(t)

	f.want(201, "PUT", cal+"a.ics", vevent("a", weekly), nil)
	f.want(502, "MOVE", cal+"a.ics", "", []string{"Destination: https://elsewhere.example" + cal + "b.ics"})
	f.want(502, "COPY", cal+"a.ics", "", []string{"Destination: ftp://example.org" + cal + "b.ics"})
	f.want(400, "COPY", cal+"a.ics", "", nil)
	f.want(403, "COPY", cal, "", []string{"Destination: " + home + "x/"})
	f.want(200, "GET", cal+"a.ics", "", nil)

	// Each address once, all in the same form (RFC 4918, sections 8.3 and 14.24).
	got := f.want(207, "REPORT", cal, `<C:calendar-multiget`+xmlns+`><prop><getetag/></prop><href>https://example.org`+cal+`a.ics</href><href>`+cal+`a.ics</href><href>https://example.org`+cal+
		`x.ics</href><href>`+cal+`x.ics</href></C:calendar-multiget>`, nil, "<D:href>"+cal+"x.ics</D:href>", "!https://example.org")
	if n := strings.Count(got, "<D:response>"); n != 2 {
		t.Errorf("%d answers: %s", n, got)
	}
}

// TestRequestForms: requests that are not what they should be.
func TestRequestForms(t *testing.T) {
	f := newFixture(t)

	f.want(201, "PUT", cal+"a.ics", vevent("a", weekly), nil)

	for _, method := range []string{"GET", "DELETE", "COPY", "MOVE"} {
		f.want(415, method, cal+"a.ics", "x", []string{"Destination: " + cal + "b.ics"})
	}

	f.want(400, "PROPFIND", cal, propfind(`<displayname/>`)+"junk", depth0)
	f.want(400, "PROPFIND", cal, "junk"+propfind(`<displayname/>`), depth0)
	f.want(207, "PROPFIND", cal, "\uFEFF<?xml version=\"1.0\"?>\n"+propfind(`<displayname/>`)+"\n", depth0)

	tag := f.do("GET", cal+"a.ics", "").Header().Get("ETag")
	f.want(412, "GET", cal+"a.ics", "", []string{`If: (["x"])`})
	f.want(200, "GET", cal+"a.ics", "", []string{`If: ([` + tag + `])`})
	f.want(412, "PROPFIND", cal+"a.ics", "", []string{"Depth: 0", `If-Match: "x"`})
	f.want(412, "PROPFIND", cal+"a.ics", "", []string{"Depth: 0", "If-None-Match: " + tag})
	f.want(207, "PROPFIND", cal+"a.ics", "", []string{"Depth: 0", "If-Match: " + tag})
	f.want(412, "REPORT", cal, `<sync-collection`+xmlns+`><sync-token/><sync-level>1</sync-level><prop/></sync-collection>`, []string{"If-None-Match: *"})
	f.want(304, "GET", cal+"a.ics", "", []string{"If-Match: " + tag, "If-None-Match: " + tag})

	for body, headers := range map[string][]string{
		`<sync-token/><sync-level>infinite</sync-level><prop/>`: depth1, `<sync-level>1</sync-level><prop/>`: nil, `<sync-token/><prop/>`: nil, `<sync-token/><sync-level>1</sync-level>`: nil,
		`<sync-token/><sync-token/><sync-level>1</sync-level><prop/>`: depth0,
	} {
		f.want(400, "REPORT", cal, `<sync-collection`+xmlns+`>`+body+`</sync-collection>`, headers)
	}

	f.want(207, "REPORT", cal, `<sync-collection`+xmlns+`><sync-token/><prop><getetag/></prop></sync-collection>`, depth1, "a.ics")
	f.want(400, "REPORT", cal, `<sync-collection`+xmlns+`><sync-token/><sync-level>1</sync-level><prop/></sync-collection>`, []string{"Depth: infinity"})
}

// TestSyncAsAppleAsks: Calendar and Contacts of Apple send the depth 1 beside
// the level 1.
func TestSyncAsAppleAsks(t *testing.T) {
	f := newFixture(t)
	headers := []string{"Depth: 1", "Brief: t", "Prefer: return=minimal"}

	f.want(201, "PUT", cal+"a.ics", vevent("a", weekly), nil)
	f.want(201, "PUT", book+"a.vcf", "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:c\r\nFN:Max\r\nN:;Max;;;\r\nEND:VCARD\r\n", nil)

	for in, name := range map[string]string{cal: "a.ics", book: "a.vcf"} {
		ask := func(token string) string {
			return `<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<A:sync-collection xmlns:A="DAV:"><A:sync-token>` + token + `</A:sync-token><A:sync-level>1</A:sync-level><A:prop><A:getetag/><A:getcontenttype/></A:prop></A:sync-collection>`
		}

		got := f.want(207, "REPORT", in, ask(""), headers, in+name, "getetag")

		token := got[strings.LastIndex(got, "sync-token>data:")+len("sync-token>"):]
		token = token[:strings.Index(token, "<")]

		f.want(207, "REPORT", in, ask(token), headers, "!"+name)
	}
}

// TestObjectProperties: the properties describe what GET returns.
func TestObjectProperties(t *testing.T) {
	f := newFixture(t)

	f.want(201, "PUT", cal+"a.ics", vevent("a", weekly), nil)
	f.want(201, "PUT", book+"a.vcf", "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:c\r\nFN:Max\r\nN:;Max;;;\r\nEND:VCARD\r\n", nil)

	for _, in := range []string{cal, book} {
		path := map[string]string{cal: cal + "a.ics", book: book + "a.vcf"}[in]
		w := f.do("GET", path, "")
		length := "getcontentlength>" + strconv.Itoa(w.Body.Len()) + "<"

		f.want(207, "PROPFIND", path, propfind(`<getcontentlength/><getcontenttype/><current-user-privilege-set/>`), depth0, length, w.Header().Get("Content-Type")+"<")
		f.want(207, "PROPFIND", in, "", depth1, length)
	}

	f.want(207, "PROPFIND", cal+"a.ics", propfind(`<current-user-privilege-set/>`), depth0, "read-free-busy")
}

// TestNewCollections: RFC 4791, section 5.3.1, and RFC 5689, section 3.
func TestNewCollections(t *testing.T) {
	f := newFixture(t)

	const both = `<C:supported-calendar-component-set><C:comp name="VEVENT"/><C:comp name="VTODO"/></C:supported-calendar-component-set>`

	mkcol := func(kind, more string) string {
		return `<mkcol` + xmlns + `><set><prop><resourcetype>` + kind + `</resourcetype>` + more + `</prop></set></mkcol>`
	}

	f.want(400, "MKCALENDAR", home+"x/", "<wrong/>", nil)
	f.want(403, "MKCALENDAR", home+"x/", `<C:mkcalendar`+xmlns+`><set><prop><displayname>X</displayname>`+both+`</prop></set></C:mkcalendar>`, nil, "supported-calendar-component", "424")
	f.want(403, "MKCOL", home+"x/", mkcol(`<C:calendar/>`, ""), nil, "valid-resourcetype")
	f.want(403, "MKCOL", home+"x/", mkcol(`<collection/><C:calendar/><x:other/>`, ""), nil, "valid-resourcetype")
	f.want(403, "MKCOL", home+"x/", mkcol(`<collection/><C:calendar/>`, `<getetag/>`), nil, "mkcol-response", "resourcetype", "getetag", "424")
	f.want(404, "PROPFIND", home+"x/", "", depth0)
	f.want(412, "MKCALENDAR", home+"x/", "", []string{"If-Match: *"})
	f.want(412, "MKCALENDAR", cal, "", []string{"If-None-Match: *"})
	f.want(201, "MKCOL", home+"x/", mkcol(`<collection/><C:calendar/>`, ""), []string{"If-None-Match: *"})

	if w := f.do("MKCALENDAR", home+"x/", ""); w.Code != 405 || !strings.Contains(w.Header().Get("Allow"), "PROPFIND") {
		t.Error(w.Code, w.Header())
	}

	f.want(207, "PROPPATCH", cal, propset(`<C:calendar-description xml:lang="de">Hallo</C:calendar-description><displayname xml:lang="de">Kalender</displayname>`), nil, "200")
	f.want(207, "PROPFIND", cal, propfind(`<C:calendar-description/><displayname/>`), depth0, `xml:lang="de">Hallo<`, `xml:lang="de">Kalender<`)
	f.want(207, "PROPFIND", cal, `<propfind xmlns="DAV:"><propname/></propfind>`, depth0)
	f.want(207, "PROPPATCH", cal, propset(`<C:calendar-description>Hello</C:calendar-description>`), nil, "200")
	f.want(207, "PROPFIND", cal, propfind(`<C:calendar-description/>`), depth0, ">Hello<", "!xml:lang")
}

// TestFilterForms: RFC 4791, sections 7.8 and 9.9.
func TestFilterForms(t *testing.T) {
	f := newFixture(t)

	query := func(filter string) string {
		return `<C:calendar-query` + xmlns + `><prop><getetag/></prop><C:filter><C:comp-filter name="VCALENDAR">` + filter + `</C:comp-filter></C:filter></C:calendar-query>`
	}
	during := func(more string) string {
		return query(`<C:comp-filter name="VEVENT"><C:time-range ` + more + `/></C:comp-filter>`)
	}

	f.want(403, "REPORT", cal, query(`<C:comp-filter name="VTODO"><C:comp-filter name="VEVENT"/></C:comp-filter>`), depth1, "valid-filter")
	f.want(403, "REPORT", cal, query(`<C:comp-filter name="VEVENT"><C:is-not-defined/><C:prop-filter name="UID"/></C:comp-filter>`), depth1, "valid-filter")
	f.want(207, "REPORT", cal, query(`<C:comp-filter name="VEVENT"><C:comp-filter name="VALARM"/></C:comp-filter>`), depth1)
	f.want(403, "REPORT", cal, during(`start="20270101T000000.5Z"`), depth1, "valid-filter")
	f.want(403, "REPORT", cal, during(`start="18990101T000000Z" end="18990102T000000Z"`), depth1, "min-date-time")
	f.want(403, "REPORT", cal, during(`start="20270101T000000Z" end="22010102T000000Z"`), depth1, "max-date-time")
}

// TestSharedRules: what somebody may do in the calendar of another person
// (caldav-sharing, section 5.5).
func TestSharedRules(t *testing.T) {
	f := newScheduling(t)
	eva := f.as("eva")

	const evas = "/caldav/calendars/2/"

	f.want(200, "POST", cal, share(`<S:set><href>eva@example.org</href><S:read-write/></S:set>`), nil)

	at := evas + sharedName.FindString(eva.want(207, "PROPFIND", evas, "", depth1)) + "/"

	f.want(201, "PUT", cal+"a.ics", vevent("a", weekly), nil)
	eva.want(403, "MOVE", at+"a.ics", "", []string{"Destination: " + evas + "default/a.ics"}, "need-privileges", "<D:resource><D:href>"+at+"</D:href>", "<D:unbind/>")
	f.want(200, "GET", cal+"a.ics", "", nil)
	eva.want(404, "GET", evas+"default/a.ics", "", nil)
	eva.want(201, "MOVE", at+"a.ics", "", []string{"Destination: " + at + "b.ics"})

	organized := func(who string) string {
		return vevent("m", "DTSTART:21000105T100000Z\nDTEND:21000105T110000Z\nORGANIZER:mailto:"+who+"@example.org\nATTENDEE:mailto:"+who+"@example.org\nATTENDEE:mailto:tom@example.net\n")
	}

	eva.want(403, "PUT", at+"m.ics", organized("eva"), nil, "valid-organizer")
	eva.want(201, "PUT", at+"m.ics", organized("max"), nil)

	eva.want(207, "PROPPATCH", at, propset(`<C:calendar-description>Hers</C:calendar-description>`), nil, "200", "!403")
	eva.want(207, "PROPFIND", at, propfind(`<C:calendar-description/>`), depth0, ">Hers<")
	f.want(207, "PROPFIND", cal, propfind(`<C:calendar-description/>`), depth0, "!Hers")
}

// TestACL: RFC 3744, section 8.
func TestACL(t *testing.T) {
	f := newFixture(t)
	eva, tom := f.as("eva"), f.as("tom", "Sales Team")

	const (
		evas = "/caldav/calendars/2/"
		read = `<grant><privilege><read/></privilege></grant>`
	)

	acl := func(entries string) string { return `<acl` + xmlns + `>` + entries + `</acl>` }
	ace := func(who, more string) string {
		return `<ace><principal>` + who + `</principal>` + more + `</ace>`
	}

	const hers = `<href>mailto:eva@example.org</href>`

	f.want(200, "ACL", cal, acl(ace(hers, read)+ace(`<href>Sales Team</href>`, `<grant><privilege><read/></privilege><privilege><write/></privilege></grant>`)), nil)
	f.want(207, "PROPFIND", cal, propfind(`<acl/>`), depth0, "<D:protected/>", "mailto:eva@example.org", "<D:write/>")

	at := evas + sharedName.FindString(eva.want(207, "PROPFIND", evas, "", depth1)) + "/"
	eva.want(207, "PROPFIND", at, propfind(`<current-user-privilege-set/>`), depth0, "<D:read/>", "!<D:write/>")
	eva.want(403, "ACL", at, acl(""), nil, "need-privileges", "<D:write-acl/>")
	tom.want(207, "PROPFIND", "/caldav/calendars/3/", propfind(`<displayname/>`), depth1, "shared-")

	for body, cond := range map[string]string{
		ace(hers, `<deny><privilege><read/></privilege></deny>`):                      "grant-only",
		ace(hers, `<grant><privilege><unlock/></privilege></grant>`):                  "not-supported-privilege",
		ace(hers, read) + ace(hers, read):                                             "no-ace-conflict",
		ace(`<href>mailto:nobody@example.org</href>`, read):                           "recognized-principal",
		ace(`<property><owner/></property>`, read):                                    "no-protected-ace-conflict",
		ace(`<self/>`, read):                                                          "allowed-principal",
		`<ace><invert><principal>` + hers + `</principal></invert>` + read + `</ace>`: "no-invert",
	} {
		f.want(403, "ACL", cal, acl(body), nil, cond)
	}

	f.want(207, "PROPFIND", cal, propfind(`<acl/>`), depth0, "mailto:eva@example.org")
	f.want(200, "ACL", cal, acl(ace(hers, `<grant><privilege><C:read-free-busy/></privilege></grant>`)), nil)
	eva.want(404, "PROPFIND", at, "", depth0)
	f.want(200, "ACL", cal, acl(""), nil)
	f.want(207, "PROPFIND", cal, propfind(`<acl/>`), depth0, "!eva@example.org")

	// Address books too.
	f.want(200, "ACL", book, acl(ace(hers, read)), nil)
	eva.want(207, "PROPFIND", "/carddav/addressbooks/2/", propfind(`<displayname/>`), depth1, "shared-")
}
