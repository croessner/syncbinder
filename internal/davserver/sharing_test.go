// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package davserver_test

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
)

// as is somebody else at the same server.
func (f *fixture) as(subject string, groups ...string) *fixture {
	f.Helper()

	u := *f.u
	u.Subject, u.Name, u.DisplayName, u.Groups = subject, subject+"@example.org", strings.ToUpper(subject), groups

	if err := f.s.Open(f.Context(), &u, nil); err != nil {
		f.Fatal(err)
	}

	o := *f
	o.u = &u

	return &o
}

var sharedName = regexp.MustCompile(`shared-[0-9a-z]+-[0-9a-z]+`)

func share(body string) string {
	return `<S:share xmlns="DAV:" xmlns:S="http://calendarserver.org/ns/">` + body + `</S:share>`
}

func TestSharedCalendar(t *testing.T) {
	f := newFixture(t)
	eva, tom := f.as("eva"), f.as("tom", "Sales Team")

	const (
		evas  = "/caldav/calendars/2/"
		toms  = "/caldav/calendars/3/"
		props = `<propfind` + xmlns + ` xmlns:S="http://calendarserver.org/ns/"><prop><resourcetype/><S:invite/><S:allowed-sharing-modes/><current-user-privilege-set/><owner/><displayname/><quota-used-bytes/><sync-token/></prop></propfind>`
	)

	f.want(207, "PROPFIND", cal, props, depth0, "can-be-shared", "!shared-owner", "quota-used-bytes>")
	f.want(207, "POST", cal, share(`<S:set><href>mailto:eva@example.org</href><S:read/></S:set><S:set><href>mailto:nobody@example.org</href><S:read/></S:set>`), nil, "404", "424")
	eva.want(207, "PROPFIND", evas, props, depth1, "!shared-")
	f.want(200, "POST", cal, share(`<S:set><href>mailto:Eva@example.org</href><S:summary>x</S:summary><S:read/></S:set>`), nil)
	f.want(207, "PROPFIND", cal, props, depth0, "shared-owner", "mailto:eva@example.org", "EVA", "<S:read/>", "invite-accepted")

	f.want(201, "PUT", cal+"a.ics", vevent("a", weekly), nil)
	f.want(201, "PUT", cal+"p.ics", vevent("p", weekly+"CLASS:PRIVATE\n"), nil)
	f.want(201, "PUT", cal+"s.ics", vevent("s", weekly+"CLASS:CONFIDENTIAL\n"), nil)

	got := eva.want(207, "PROPFIND", evas, props, depth1, "S:shared/>")
	name := sharedName.FindString(got)

	if name == "" {
		t.Fatal(got)
	}

	at := evas + name + "/"

	eva.want(207, "PROPFIND", at, props, depth0, "S:shared/>", "<S:organizer><D:href>/caldav/principals/1/", "EVA", "!can-be-shared><", "!shared-owner", "!<D:write/>", "!quota-used-bytes>")
	eva.want(200, "GET", at+"a.ics", "", nil, "SUMMARY:Weekly")
	eva.want(200, "GET", at+"p.ics", "", nil, "!SUMMARY", "CLASS:PRIVATE")
	eva.want(404, "GET", at+"s.ics", "", nil)
	eva.want(403, "PUT", at+"a.ics", vevent("a", weekly+"LOCATION:x\n"), nil, "need-privileges")
	eva.want(403, "PUT", at+"n.ics", vevent("n", weekly), nil, "need-privileges")
	eva.want(403, "DELETE", at+"a.ics", "", nil)
	eva.want(207, "PROPFIND", "/caldav/principals/1/", `<propfind`+xmlns+`><prop><displayname/><C:calendar-user-address-set/><C:calendar-home-set/></prop></propfind>`, depth0, "Max", "mailto:max@example.org", "404", "!calendars/1")
	eva.want(207, "REPORT", "/caldav/principals/", `<principal-property-search`+xmlns+`><property-search><prop><displayname/></prop><match>max</match></property-search><prop><displayname/></prop></principal-property-search>`, depth0, "Max", "!EVA")
	eva.want(207, "REPORT", at, `<acl-principal-prop-set`+xmlns+`><prop><displayname/></prop></acl-principal-prop-set>`, depth0, "Max", "!EVA")
	tom.want(404, "PROPFIND", toms+name+"/", "", depth0)
	tom.want(404, "PROPFIND", "/caldav/principals/1/", "", depth0)
	tom.want(404, "MKCALENDAR", toms+name+"/", "", nil)
	eva.want(405, "MKCALENDAR", at, "", nil)
	eva.want(404, "MKCALENDAR", evas+"shared-9-c9/", "", nil)

	// What she sets is hers.
	eva.want(207, "PROPPATCH", at, `<propertyupdate`+xmlns+`><set><prop><displayname>Of Max</displayname><I:calendar-color>#112233</I:calendar-color><x:y>1</x:y></prop></set></propertyupdate>`, nil, "200", "!403")
	eva.want(207, "PROPFIND", at, `<propfind`+xmlns+`><prop><displayname/><I:calendar-color/><x:y/></prop></propfind>`, depth0, "Of Max", "#112233", "!404")
	f.want(207, "PROPFIND", cal, `<propfind`+xmlns+`><prop><displayname/><I:calendar-color/><x:y/></prop></propfind>`, depth0, ">Calendar<", "!#112233")

	sync := func(token string) string {
		return `<sync-collection` + xmlns + `><sync-token>` + token + `</sync-token><sync-level>1</sync-level><prop><getetag/></prop></sync-collection>`
	}
	got = eva.want(207, "REPORT", at, sync(""), nil, at+"a.ics", at+"p.ics", "!s.ics")
	token := tokenIn.FindString(got)

	eva.want(207, "REPORT", at, `<C:calendar-query`+xmlns+`><prop><C:calendar-data/></prop><C:filter><C:comp-filter name="VCALENDAR"><C:comp-filter name="VEVENT"/></C:comp-filter></C:filter></C:calendar-query>`, depth1, at+"a.ics", "!s.ics")
	eva.want(207, "REPORT", at, `<C:calendar-multiget`+xmlns+`><prop><getetag/></prop><href>`+at+`a.ics</href><href>`+cal+`a.ics</href></C:calendar-multiget>`, nil, at+"a.ics", "404")

	// A event that becomes secret is gone for her.
	f.want(204, "PUT", cal+"p.ics", vevent("p", weekly+"CLASS:CONFIDENTIAL\n"), nil)
	eva.want(207, "REPORT", at, sync(token), nil, at+"p.ics</D:href><D:status>HTTP/1.1 404", "!a.ics")
	f.want(204, "DELETE", cal+"p.ics", "", nil)
	f.want(204, "DELETE", cal+"s.ics", "", nil)
	eva.want(207, "REPORT", at, sync(token), nil, at+"p.ics</D:href><D:status>HTTP/1.1 404", "!a.ics", "!s.ics")

	eva.want(200, "REPORT", at, `<C:free-busy-query`+xmlns+`><C:time-range start="20260101T000000Z" end="20270101T000000Z"/></C:free-busy-query>`, depth1, "FREEBUSY")
}

func TestSharedWriting(t *testing.T) {
	f := newFixture(t)
	eva, tom := f.as("eva"), f.as("tom", "Sales Team")

	const (
		evas = "/caldav/calendars/2/"
		toms = "/caldav/calendars/3/"
	)

	f.want(200, "POST", cal, share(`<S:set><href>eva@example.org</href><S:read-write/></S:set><S:set><href>Sales Team</href><S:read/></S:set>`), nil)
	f.want(207, "PROPFIND", cal, `<propfind xmlns="DAV:" xmlns:S="http://calendarserver.org/ns/"><prop><S:invite/></prop></propfind>`, depth0, "urn:syncbinder:principal:g_", "Sales Team", "read-write")

	at := evas + sharedName.FindString(eva.want(207, "PROPFIND", evas, "", depth1)) + "/"
	his := toms + sharedName.FindString(tom.want(207, "PROPFIND", toms, "", depth1)) + "/"

	eva.want(201, "PUT", at+"a.ics", vevent("a", weekly), []string{"If-None-Match: *"})
	f.want(200, "GET", cal+"a.ics", "", nil, "SUMMARY:Weekly")

	tag := eva.do("GET", at+"a.ics", "").Header().Get("ETag")
	eva.want(204, "PUT", at+"a.ics", vevent("a", weekly+"LOCATION:Room\n"), []string{"If-Match: " + tag})
	eva.want(412, "PUT", at+"a.ics", vevent("a", weekly), []string{"If-Match: " + tag})
	eva.want(403, "PUT", at+"b.ics", vevent("a", weekly), nil, "no-uid-conflict", at+"a.ics")
	tom.want(200, "GET", his+"a.ics", "", nil, "LOCATION:Room")

	// Between two accounts.
	eva.want(201, "PUT", evas+"default/m.ics", vevent("m", weekly), nil)
	eva.want(201, "MOVE", evas+"default/m.ics", "", []string{"Destination: " + at + "m.ics"})
	eva.want(404, "GET", evas+"default/m.ics", "", nil)
	f.want(200, "GET", cal+"m.ics", "", nil, "SUMMARY:Weekly")
	eva.want(201, "COPY", at+"a.ics", "", []string{"Destination: " + evas + "default/c.ics"})
	eva.want(412, "COPY", at+"a.ics", "", []string{"Destination: " + evas + "default/c.ics", "Overwrite: F"})
	eva.want(200, "GET", evas+"default/c.ics", "", nil, "LOCATION:Room")
	tom.want(403, "MOVE", his+"a.ics", "", []string{"Destination: " + toms + "default/a.ics"}, "need-privileges")
	tom.want(201, "COPY", his+"a.ics", "", []string{"Destination: " + toms + "default/a.ics"})
	tom.want(403, "COPY", toms+"default/a.ics", "", []string{"Destination: " + his + "x.ics"})

	f.want(201, "PUT", cal+"p.ics", vevent("p", weekly+"CLASS:PRIVATE\n"), nil)
	tom.want(403, "COPY", his+"p.ics", "", []string{"Destination: " + toms + "default/p.ics"}, "need-privileges")

	// Less rights, a new view.
	token := tokenIn.FindString(eva.want(207, "PROPFIND", at, `<propfind`+xmlns+`><prop><sync-token/></prop></propfind>`, depth0))
	tag = eva.do("GET", at+"a.ics", "").Header().Get("ETag")

	f.want(200, "POST", cal, share(`<S:set><href>mailto:eva@example.org</href><S:read/></S:set>`), nil)
	eva.want(403, "REPORT", at, `<sync-collection`+xmlns+`><sync-token>`+token+`</sync-token><sync-level>1</sync-level><prop><getetag/></prop></sync-collection>`, nil, "valid-sync-token")
	eva.want(200, "GET", at+"a.ics", "", []string{"If-None-Match: " + tag})

	// She does not want it any more, and then he takes it away.
	tom.want(204, "DELETE", his, "", nil)
	tom.want(207, "PROPFIND", toms, "", depth1, "!shared-")
	f.want(200, "GET", cal+"a.ics", "", nil)
	f.want(200, "POST", cal, share(`<S:remove><href>mailto:eva@example.org</href></S:remove>`), nil)
	eva.want(404, "GET", at+"a.ics", "", nil)
	eva.want(207, "PROPFIND", evas, "", depth1, "!shared-")
	f.want(403, "POST", cal, "<a/>", nil)
	f.want(405, "POST", "/carddav/addressbooks/1/default/", share(""), nil)
}

// The rules for people count for CalDAV and CardDAV too.
func TestRulesForPeople(t *testing.T) {
	f := newFixture(t)
	eva := f.as("eva")

	far := *f.u
	far.Subject, far.Name, far.DisplayName = "far", "far@example.net", "Far"

	if err := f.s.Open(t.Context(), &far, nil); err != nil {
		t.Fatal(err)
	}

	const (
		evas   = "/caldav/calendars/2/"
		invite = `<propfind` + xmlns + ` xmlns:S="http://calendarserver.org/ns/"><prop><S:invite/><acl/></prop></propfind>`
		search = `<principal-property-search` + xmlns + `><property-search><prop><displayname/></prop><match>max</match></property-search><prop><displayname/></prop></principal-property-search>`
	)

	f.want(200, "POST", cal, share(`<S:set><href>mailto:eva@example.org</href><S:read-write/></S:set><S:set><href>mailto:far@example.net</href><S:read/></S:set>`), nil)

	name := sharedName.FindString(eva.want(207, "PROPFIND", evas, invite, depth1))
	if name == "" {
		t.Fatal("nothing is shared")
	}

	// She may pass it on.
	if err := f.s.Write(t.Context(), f.u, func(w *groupware.Writer) error {
		c, err := w.Collections(t.Context(), store.Calendar)
		if err != nil {
			return err
		}

		b, err := w.Collections(t.Context(), store.AddressBook)
		if err != nil {
			return err
		}

		return errors.Join(w.Share(t.Context(), c[0], map[string]groupware.Rights{store.PersonPrefix + "eva": groupware.AllRights(store.Calendar) &^ groupware.MayReadPrivate}),
			w.Share(t.Context(), b[0], map[string]groupware.Rights{store.PersonPrefix + "eva": groupware.MayReadItems}))
	}); err != nil {
		t.Fatal(err)
	}

	eva.want(207, "PROPFIND", evas+name+"/", invite, depth0, "mailto:far@example.net")
	eva.want(207, "PROPFIND", "/carddav/addressbooks/2/", invite, depth1, "shared-")

	rule := func(r store.PeopleRule) {
		t.Helper()

		if err := f.s.PutPeopleRule(t.Context(), f.u.Tenant, &r); err != nil {
			t.Fatal(err)
		}
	}

	rule(store.PeopleRule{Sharing: true}) // within the own domain
	eva.want(207, "PROPFIND", evas+name+"/", invite, depth0, "!example.net", "!Far")
	f.want(207, "PROPFIND", cal, invite, depth0, "mailto:far@example.net") // the owner knows whom they chose
	eva.want(207, "POST", evas+name+"/", share(`<S:set><href>mailto:far@example.net</href><S:read-write/></S:set>`), nil, "404")
	f.want(207, "POST", cal, share(`<S:set><href>mailto:other@example.net</href><S:read/></S:set>`), nil, "404")
	eva.want(207, "REPORT", "/caldav/principals/", search, depth0, "Max")

	rule(store.PeopleRule{}) // nobody
	eva.want(404, "PROPFIND", evas+name+"/", invite, depth0)
	eva.want(207, "PROPFIND", evas, invite, depth1, "!shared-")
	eva.want(207, "PROPFIND", "/carddav/addressbooks/2/", invite, depth1, "!shared-")
	eva.want(207, "REPORT", "/caldav/principals/", search, depth0, "!Max")
	eva.want(404, "PROPFIND", "/caldav/principals/1/", "", depth0)

	rule(store.PeopleRule{Sharing: true})
	eva.want(207, "PROPFIND", evas+name+"/", invite, depth0, "mailto:eva@example.org")
}
