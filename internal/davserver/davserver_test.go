// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package davserver_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/croessner/syncbinder/internal/davserver"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/storetest"
)

type fixture struct {
	*testing.T
	s    *groupware.Service
	u    *groupware.User
	both map[string]*davserver.Server
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	s := groupware.New(storetest.Open(t))
	limits := groupware.DefaultLimits
	limits.ItemBytes = 100_000

	u := &groupware.User{Subject: "s", Attribute: "uid", Name: "max@example.org", DisplayName: "Max", Calendars: true, Tasks: true, Contacts: true, Tenant: &groupware.Tenant{
		Name: "t", TimeZone: "Europe/Berlin", CalendarName: "Calendar", TaskListName: "Tasks", AddressBookName: "Contacts", Limits: limits, People: groupware.People{Sharing: groupware.WholeTenant, Delegates: true},
	}}

	storetest.LetShare(t, s.Store, "t")

	if err := s.Open(t.Context(), u, nil); err != nil {
		t.Fatal(err)
	}

	f := &fixture{T: t, s: s, u: u}
	f.serve()

	return f
}

// serve prepares the servers for what the tenant has now.
func (f *fixture) serve() {
	log := slog.New(slog.NewTextHandler(f.Output(), nil))

	f.both = map[string]*davserver.Server{
		"caldav": davserver.NewCalDAV(f.s, f.u.Tenant, "-//Test//EN", "https://example.org", log), "carddav": davserver.NewCardDAV(f.s, "-//Test//EN", "https://example.org", log),
	}
}

// do sends a request. The headers are "Name: value".
func (f *fixture) do(method, path, body string, headers ...string) *httptest.ResponseRecorder {
	f.Helper()

	r := httptest.NewRequestWithContext(f.Context(), method, path, strings.NewReader(body))

	for _, h := range headers {
		name, value, _ := strings.Cut(h, ": ")
		r.Header.Add(name, value)
	}

	w := httptest.NewRecorder()
	f.both[strings.Split(path, "/")[1]].Serve(w, r, f.u)

	return w
}

// want sends a request and checks the status and what the answer contains; a
// text after "!" must not be there.
func (f *fixture) want(status int, method, path, body string, headers []string, texts ...string) string {
	f.Helper()

	w := f.do(method, path, body, headers...)
	got := strings.ReplaceAll(w.Body.String(), "&#13;\n", "\r\n")
	raw := got
	got = strings.ReplaceAll(got, "\r\n ", "")

	if w.Code != status {
		f.Errorf("%s %s: status %d instead of %d: %s", method, path, w.Code, status, got)

		return raw
	}

	for _, text := range texts {
		if no, ok := strings.CutPrefix(text, "!"); ok == strings.Contains(got, no) && (ok || !strings.Contains(got, text)) {
			f.Errorf("%s %s: %q in %s", method, path, text, got)
		}
	}

	return raw
}

const (
	home  = "/caldav/calendars/1/"
	cal   = home + "default/"
	book  = "/carddav/addressbooks/1/default/"
	xmlns = ` xmlns="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:A="urn:ietf:params:xml:ns:carddav" xmlns:I="http://apple.com/ns/ical/" xmlns:x="urn:x"`
)

var (
	depth0 = []string{"Depth: 0"}
	depth1 = []string{"Depth: 1"}
)

func vevent(uid, more string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\nBEGIN:VEVENT\r\nUID:" + uid + "\r\nDTSTAMP:20260101T000000Z\r\n" + strings.ReplaceAll(more, "\n", "\r\n") + "END:VEVENT\r\nEND:VCALENDAR\r\n"
}

const weekly = "DTSTART;TZID=Europe/Berlin:20260105T090000\nDTEND;TZID=Europe/Berlin:20260105T100000\nRRULE:FREQ=WEEKLY\nSUMMARY:Weekly\n"

func TestDiscovery(t *testing.T) {
	f := newFixture(t)

	f.want(207, "PROPFIND", "/caldav/", `<propfind`+xmlns+`><prop><current-user-principal/><resourcetype/><x:y/></prop></propfind>`, depth0,
		"<D:href>/caldav/principals/1/</D:href>", "HTTP/1.1 404", "X:y")
	f.want(207, "PROPFIND", "/caldav/principals/1/", `<propfind`+xmlns+`><prop><C:calendar-home-set/><C:calendar-user-address-set/><displayname/></prop></propfind>`, depth0,
		home, "mailto:max@example.org", "Max")
	f.want(207, "PROPFIND", home, `<propfind`+xmlns+`><prop><resourcetype/><C:supported-calendar-component-set/><sync-token/><current-user-privilege-set/><supported-report-set/><quota-available-bytes/></prop></propfind>`, depth1,
		cal, "<C:calendar/>", `name="VEVENT"`, "data:,", "sync-collection", "<D:write/>", "quota-available-bytes")
	f.want(207, "PROPFIND", home, "", depth1, "Calendar", "!calendar-timezone", "!sync-token")
	f.want(207, "PROPFIND", home, `<propfind`+xmlns+`><propname/></propfind>`, depth1, "<D:sync-token/>")
	f.want(207, "PROPFIND", "/carddav/principals/1/", `<propfind`+xmlns+`><prop><A:addressbook-home-set/></prop></propfind>`, depth0, "/carddav/addressbooks/1/")
	f.want(403, "PROPFIND", home, "", nil, "propfind-finite-depth")
	f.want(404, "PROPFIND", "/caldav/calendars/2/", "", depth0)
	f.want(404, "PROPFIND", "/caldav/calendars/1/none/", "", depth0)
	f.want(404, "PROPFIND", "/caldav/calendars/01/", "", depth0)
	f.want(400, "PROPFIND", home, "<a", depth0)
	f.want(405, "PUT", home, "", nil)

	w := httptest.NewRecorder()
	f.both["caldav"].Options(w, httptest.NewRequestWithContext(t.Context(), http.MethodOptions, cal, nil))

	if !strings.Contains(w.Header().Get("DAV"), "calendar-access") || !strings.Contains(w.Header().Get("Allow"), "MKCALENDAR") {
		t.Error(w.Header())
	}

	f.want(207, "REPORT", "/caldav/", `<expand-property`+xmlns+`><property name="current-user-principal"><property name="calendar-home-set" namespace="urn:ietf:params:xml:ns:caldav"><property name="owner"/></property></property></expand-property>`, nil,
		`<D:owner><D:href>/caldav/principals/1/`)
	f.want(207, "REPORT", "/caldav/principals/", `<principal-property-search`+xmlns+`><property-search><prop><displayname/></prop><match>mA</match></property-search><prop><displayname/></prop></principal-property-search>`, depth0, "Max")
	f.want(207, "REPORT", "/caldav/principals/", `<principal-property-search`+xmlns+`><property-search><prop><displayname/></prop><match>eva</match></property-search><prop><displayname/></prop></principal-property-search>`, depth0, "!Max")
	f.want(207, "REPORT", "/caldav/principals/", `<principal-match`+xmlns+`><self/><prop><displayname/></prop></principal-match>`, depth0, "Max")
	f.want(207, "REPORT", home, `<principal-match`+xmlns+`><principal-property><owner/></principal-property><prop><displayname/></prop></principal-match>`, depth0, cal)
	f.want(200, "REPORT", "/caldav/principals/", `<principal-search-property-set`+xmlns+`/>`, depth0, "calendar-user-address-set")
	f.want(207, "REPORT", cal, `<acl-principal-prop-set`+xmlns+`><prop><displayname/></prop></acl-principal-prop-set>`, depth0, "Max")
	f.want(403, "REPORT", home, `<sync-collection`+xmlns+`/>`, nil, "supported-report")
}

func TestCollections(t *testing.T) {
	f := newFixture(t)

	f.want(201, "MKCALENDAR", home+"wörk/", `<C:mkcalendar`+xmlns+`><set><prop><displayname>Work</displayname><I:calendar-color>#FF2968FF</I:calendar-color><x:y a="1">z<x:q/></x:y></prop></set></C:mkcalendar>`, nil)
	f.want(405, "MKCALENDAR", home+"wörk/", "", nil)
	f.want(207, "PROPFIND", home+"w%C3%B6rk/", `<propfind`+xmlns+`><prop><displayname/><I:calendar-color/><x:y/></prop></propfind>`, depth0,
		"/w%C3%B6rk/", "Work", "#FF2968<", `a="1">z<X:q`, "!404")

	f.want(207, "PROPPATCH", home+"wörk/", `<propertyupdate`+xmlns+`><set><prop><displayname>Job</displayname><getetag>1</getetag></prop></set></propertyupdate>`, nil, "403", "424", "cannot-modify-protected-property")
	f.want(207, "PROPPATCH", home+"wörk/", `<propertyupdate`+xmlns+`><set><prop><displayname>Job</displayname><C:schedule-calendar-transp><C:transparent/></C:schedule-calendar-transp><I:calendar-order>7</I:calendar-order></prop></set><remove><prop><x:y/></prop></remove></propertyupdate>`, nil, "!403", "200")
	f.want(207, "PROPPATCH", home+"wörk/", `<propertyupdate`+xmlns+`><set><prop><I:calendar-color>red</I:calendar-color></prop></set></propertyupdate>`, nil, "409")
	f.want(207, "PROPFIND", home+"wörk/", `<propfind`+xmlns+`><prop><displayname/><C:schedule-calendar-transp/><I:calendar-order/><x:y/></prop></propfind>`, depth0, "Job", "transparent", ">7<", "404")

	zone := "BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:x\nBEGIN:VTIMEZONE\nTZID:America/New_York\nBEGIN:STANDARD\nDTSTART:20001029T020000\nTZOFFSETFROM:-0400\nTZOFFSETTO:-0500\nEND:STANDARD\nEND:VTIMEZONE\nEND:VCALENDAR\n"
	f.want(207, "PROPPATCH", home+"wörk/", `<propertyupdate`+xmlns+`><set><prop><C:calendar-timezone>`+zone+`</C:calendar-timezone></prop></set></propertyupdate>`, nil, "200")
	f.want(207, "PROPFIND", home+"wörk/", `<propfind`+xmlns+`><prop><C:calendar-timezone/></prop></propfind>`, depth0, "TZID:America/New_York")

	f.want(201, "MKCOL", "/carddav/addressbooks/1/b/", `<mkcol`+xmlns+`><set><prop><resourcetype><collection/><A:addressbook/></resourcetype><displayname>B</displayname></prop></set></mkcol>`, nil)
	f.want(403, "MKCOL", "/carddav/addressbooks/1/c/", "", nil, "valid-resourcetype")
	f.want(403, "MKCOL", home+"diary/", `<mkcol`+xmlns+`><set><prop><resourcetype><collection/><C:calendar/></resourcetype><C:supported-calendar-component-set><C:comp name="VJOURNAL"/></C:supported-calendar-component-set></prop></set></mkcol>`, nil, "supported-calendar-component")
	f.want(403, "MKCOL", home+"bad/", `<mkcol`+xmlns+`><set><prop><resourcetype><collection/><C:calendar/></resourcetype><displayname>x</displayname><I:calendar-color>1</I:calendar-color></prop></set></mkcol>`, nil, "mkcol-response", "409", "424")

	f.want(204, "DELETE", home+"wörk/", "", nil)
	f.want(404, "DELETE", home+"wörk/", "", nil)
}

var tokenIn = regexp.MustCompile(`data:,[^<]+`)

func TestObjects(t *testing.T) {
	f := newFixture(t)

	sync := func(token string, more ...string) (string, string) {
		got := f.want(207, "REPORT", cal, `<sync-collection`+xmlns+`><sync-token>`+token+`</sync-token><sync-level>1</sync-level>`+strings.Join(more, "")+`<prop><getetag/></prop></sync-collection>`, nil)

		return tokenIn.FindString(got), got
	}

	f.want(201, "PUT", cal+"a.ics", vevent("a", weekly), []string{"Content-Type: text/calendar; charset=utf-8", "If-None-Match: *"})
	f.want(412, "PUT", cal+"a.ics", vevent("a", weekly), []string{"If-None-Match: *"})
	f.want(403, "PUT", cal+"b.ics", vevent("a", weekly), nil, "no-uid-conflict", cal+"a.ics")
	f.want(403, "PUT", cal+"b.ics", "x", nil, "valid-calendar-data")
	f.want(403, "PUT", cal+"b.ics", strings.ReplaceAll(vevent("b", weekly), "VEVENT", "VTODO"), nil, "supported-calendar-component")
	f.want(403, "PUT", cal+"b.ics", vevent("b", weekly+"DESCRIPTION:"+strings.Repeat("x", 200_000)+"\n"), nil, "max-resource-size")
	f.want(403, "PUT", cal+"b.ics", vevent("b", strings.ReplaceAll(weekly, "Europe/Berlin", "Mars")), nil, "known-time-zone")
	f.want(403, "PUT", cal+"b.ics", "{}", []string{"Content-Type: application/json"}, "supported-calendar-data")
	f.want(409, "PUT", home+"none/b.ics", vevent("b", weekly), nil)

	start, got := sync("")
	if !strings.Contains(got, "a.ics") {
		t.Fatal(got)
	}

	w := f.do("GET", cal+"a.ics", "")
	tag := w.Header().Get("ETag")

	if w.Code != 200 || tag == "" || !strings.Contains(w.Body.String(), "SUMMARY:Weekly") {
		t.Fatal(w.Code, w.Body)
	}

	f.want(304, "GET", cal+"a.ics", "", []string{"If-None-Match: " + tag})
	f.want(412, "PUT", cal+"a.ics", vevent("a", weekly), []string{`If-Match: "0"`})
	f.want(412, "PUT", cal+"a.ics", vevent("a", weekly), []string{`If: (["0"])`})
	f.want(204, "PUT", cal+"a.ics", strings.Replace(w.Body.String(), "SUMMARY:Weekly", "SUMMARY:New", 1), []string{"If-Match: " + tag, "If: (<urn:x>) (Not <urn:x> [" + tag + "])"})
	f.want(200, "GET", cal+"a.ics", "", nil, "SUMMARY:New")

	f.want(201, "MKCALENDAR", home+"two/", "", nil)
	f.want(201, "COPY", cal+"a.ics", "", []string{"Destination: http://example.org" + home + "two/c.ics"})
	f.want(412, "COPY", cal+"a.ics", "", []string{"Destination: " + home + "two/c.ics", "Overwrite: F"})
	f.want(201, "MOVE", cal+"a.ics", "", []string{"Destination: " + cal + "d.ics"})
	f.want(502, "MOVE", cal+"d.ics", "", []string{"Destination: /x"})
	f.want(409, "MOVE", cal+"d.ics", "", []string{"Destination: " + home + "none/x"})

	next, got := sync(start)
	if !strings.Contains(got, "d.ics") || !strings.Contains(got, "a.ics</D:href><D:status>HTTP/1.1 404") {
		t.Error(got)
	}

	if _, got = sync(next); strings.Contains(got, "ics") {
		t.Error(got)
	}

	f.want(204, "DELETE", cal+"d.ics", "", nil)
	f.want(200, "GET", home+"two/c.ics", "", nil)

	// The same event as in the other calendar gets in, another one does not.
	f.want(403, "PUT", cal+"e.ics", vevent("a", weekly), nil, "same-uid-elsewhere")
	f.want(201, "PUT", cal+"e.ics", f.want(200, "GET", home+"two/c.ics", "", nil), nil)

	for _, uid := range []string{"p", "q", "r"} {
		f.want(201, "PUT", cal+uid, vevent(uid, weekly), nil)
	}

	token, seen := "", ""

	for range 4 {
		token, got = sync(token, "<limit><nresults>1</nresults></limit>")
		seen += got
	}

	for _, name := range []string{"e.ics", "/p", "/q", "/r"} {
		if strings.Count(seen, cal+strings.TrimPrefix(name, "/")+"<") != 1 {
			t.Errorf("%s is not there once: %s", name, seen)
		}
	}

	if strings.Count(seen, "507") != 3 {
		t.Error(seen)
	}

	f.want(403, "REPORT", cal, `<sync-collection`+xmlns+`><sync-token>data:,c/1/1</sync-token><sync-level>1</sync-level><prop/></sync-collection>`, nil, "valid-sync-token")
}

// TestMerge writes through a program that forgets what it does not know.
// TestConditions: ETags of the forms of a contact, weak ones, and collections.
func TestConditions(t *testing.T) {
	f := newFixture(t)
	tag := func(path string, headers ...string) string {
		w := f.do("GET", path, "", headers...)

		return w.Header().Get("ETag")
	}

	const v4 = "Accept: text/vcard; version=4.0"

	card := "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:c\r\nFN:Max\r\nN:;Max;;;\r\nEND:VCARD\r\n"
	f.want(201, "PUT", book+"c.vcf", card, nil)

	three, four := tag(book+"c.vcf"), tag(book+"c.vcf", v4)
	if three == four || three == "" {
		t.Fatalf("%s, %s", three, four)
	}

	f.want(304, "GET", book+"c.vcf", "", []string{"If-None-Match: W/" + three})
	f.want(304, "GET", book+"c.vcf", "", []string{v4, "If-None-Match: " + four})
	f.want(200, "GET", book+"c.vcf", "", []string{v4, "If-None-Match: " + three}, "VERSION:4.0")
	f.want(412, "PUT", book+"c.vcf", card, []string{"If-None-Match: W/" + three})
	f.want(412, "PUT", book+"c.vcf", card, []string{"If-Match: W/" + three})
	f.want(204, "PUT", book+"c.vcf", strings.Replace(card, "FN:Max", "FN:Eva", 1), []string{"If-Match: " + four})

	f.want(412, "DELETE", book, "", []string{"If-None-Match: *"})
	f.want(412, "DELETE", book, "", []string{`If-Match: "x"`})
	f.want(200, "GET", book+"c.vcf", "", nil, "FN:Eva")
	f.want(204, "DELETE", book, "", []string{"If-Match: *"})

	f.want(201, "PUT", cal+"a.ics", vevent("a", weekly+"SEQUENCE:2\n"), nil)
	f.want(201, "MKCALENDAR", home+"two/", "", nil)
	f.want(403, "PUT", home+"two/a.ics", vevent("a", weekly+"SEQUENCE:3\n"), nil)
	f.want(403, "PUT", home+"two/a.ics", vevent("a", weekly+"SEQUENCE:1\n"), nil)
	f.want(201, "PUT", home+"two/a.ics", vevent("a", weekly+"SEQUENCE:2\n"), nil)
	f.want(403, "PUT", cal+"b.ics", vevent("b", "DTSTART:20261210T120000Z\nDTEND:20261210T110000Z\n"), nil, "valid-calendar-data")

	f.want(207, "PROPPATCH", cal, `<propertyupdate`+xmlns+` xml:lang="de"><set><prop><x:l>Vor<x:em>wichtig</x:em>Nach</x:l></prop></set></propertyupdate>`, nil, "200")
	f.want(207, "PROPFIND", cal, `<propfind`+xmlns+`><prop><x:l/></prop></propfind>`, depth0, `xml:lang="de">Vor<X:em`, ">wichtig</X:em>Nach<")
}

// A program that has contacts in the form that an older version wrote is told
// to read them again: its sync token and its ETags are not known any more.
func TestFormOfContacts(t *testing.T) {
	f := newFixture(t)
	f.want(201, "PUT", book+"c.vcf", "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:c\r\nFN:Max\r\nN:;Max;;;\r\nTEL;type=IPHONE;type=CELL;type=VOICE:+49305550100\r\nEND:VCARD\r\n", nil)
	f.want(200, "GET", book+"c.vcf", "", nil, "TEL;TYPE=iphone,cell,voice;")

	report := func(token string) string {
		return `<sync-collection` + xmlns + `><sync-token>` + token + `</sync-token><sync-level>1</sync-level><prop><getetag/></prop></sync-collection>`
	}
	read := f.want(207, "REPORT", book, report(""), nil, "c.vcf")

	token := regexp.MustCompile(`data:,[^<]*`).FindString(read)
	if !strings.HasSuffix(token, "/2") {
		t.Fatal(token)
	}

	f.want(207, "REPORT", book, report(token), nil, "!c.vcf")
	f.want(403, "REPORT", book, report(strings.TrimSuffix(token, "/2")), nil, "valid-sync-token")

	tag := f.do("GET", book+"c.vcf", "").Header().Get("ETag")
	f.want(412, "DELETE", book+"c.vcf", "", []string{"If-Match: " + strings.Replace(tag, ".2", "", 1)})
	f.want(204, "DELETE", book+"c.vcf", "", []string{"If-Match: " + tag})
}

func TestMerge(t *testing.T) {
	f := newFixture(t)

	const png = "iVBORw0KGgo="

	f.want(201, "PUT", cal+"a", vevent("a", weekly+"X-OWN:1\nJSPROP;JSPTR=showWithoutTime:true\nJSPROP;JSPTR=\"example.org:x\":{\"a\":1}\nBEGIN:VALARM\nUID:1\nACTION:DISPLAY\nDESCRIPTION:x\nTRIGGER:-PT5M\nEND:VALARM\nATTACH;ENCODING=BASE64;VALUE=BINARY;FMTTYPE=image/png:"+png+"\n"), nil)
	full := f.want(200, "GET", cal+"a", "", nil, "example.org:x", "TRIGGER:-PT5M", png, "X-OWN")

	// The program drops the extensions and changes the title.
	less := regexp.MustCompile(`(?m)^(JSPROP|JSID)[^\n]*\r?\n( [^\n]*\r?\n)*`).ReplaceAllString(full, "")
	less = regexp.MustCompile(`;JSID=[^;:]*`).ReplaceAllString(less, "")

	if strings.Contains(less, "JS") {
		t.Fatal(less)
	}

	f.want(204, "PUT", cal+"a", strings.Replace(less, "Weekly", "Other", 1), nil)
	f.want(200, "GET", cal+"a", "", nil, "SUMMARY:Other", "example.org:x", "TRIGGER:-PT5M", png)
	f.want(204, "PUT", cal+"a", regexp.MustCompile(`(?s)BEGIN:VALARM.*END:VALARM\r?\n`).ReplaceAllString(strings.Replace(less, png, "aGVsbG8=", 1), ""), nil)
	f.want(200, "GET", cal+"a", "", nil, "SUMMARY:Weekly", "example.org:x", "!VALARM", "!"+png, "aGVsbG8=")

	card := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:c\r\nFN:Max Muster\r\nN:Muster;Max;;;\r\nEMAIL;TYPE=work:max@example.org\r\nJSPROP;JSPTR=\"example.org:x\":1\r\nPHOTO:data:image/png;base64," + png + "\r\nEND:VCARD\r\n"
	f.want(201, "PUT", book+"c.vcf", card, nil)
	old := f.want(200, "GET", book+"c.vcf", "", nil, "VERSION:3.0", png, "example.org:x")
	f.want(200, "GET", book+"c.vcf", "", []string{"Accept: text/vcard; version=4.0"}, "VERSION:4.0")

	old = regexp.MustCompile(`JSPROP[^\n]*\n`).ReplaceAllString(old, "")
	f.want(204, "PUT", book+"c.vcf", strings.Replace(old, "END:VCARD", "TEL:123\r\nEND:VCARD", 1), nil)
	f.want(200, "GET", book+"c.vcf", "", nil, "123", png, "example.org:x", "max@example.org")
	f.want(403, "PUT", book+"d.vcf", strings.Replace(card, "4.0", "2.1", 1), nil, "supported-address-data")
}
