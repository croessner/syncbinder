// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package main

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/croessner/syncbinder/internal/davserver"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/storetest"
)

// other is another server, for which SyncBinder stands in, with some habits of
// others.
func (f *fixture) other() *httptest.Server {
	f.Helper()

	s := groupware.New(storetest.Open(f.T))
	u := &groupware.User{Subject: "o", Attribute: "uid", Name: "o@example.net", Calendars: true, Tasks: true, Contacts: true, Tenant: &groupware.Tenant{
		Name: "o", TimeZone: "UTC", CalendarName: "Main", TaskListName: "Tasks", AddressBookName: "People", Limits: groupware.DefaultLimits, People: groupware.People{Sharing: groupware.WholeTenant, Delegates: true},
	}}

	storetest.LetShare(f, s.Store, "o")

	if err := s.Open(f.Context(), u, nil); err != nil {
		f.Fatal(err)
	}

	// Somebody else shares a calendar.
	more := &groupware.User{Subject: "p", Attribute: "uid", Name: "p@example.net", Calendars: true, Tasks: true, Contacts: true, Tenant: u.Tenant}
	if err := s.Open(f.Context(), more, nil); err != nil {
		f.Fatal(err)
	}

	if err := s.Write(f.Context(), more, func(w *groupware.Writer) error {
		all, err := w.Collections(f.Context(), store.Calendar)
		if err != nil {
			return err
		}

		return w.Share(f.Context(), all[0], map[string]groupware.Rights{store.PersonPrefix + "o": groupware.MayReadItems})
	}); err != nil {
		f.Fatal(err)
	}

	log := slog.New(slog.DiscardHandler)
	cal, card := davserver.NewCalDAV(s, u.Tenant, "x", "https://example.org", log), davserver.NewCardDAV(s, "x", "https://example.org", log)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, password, _ := r.BasicAuth(); password != "synthetic" {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		switch {
		case strings.HasPrefix(r.URL.Path, "/.well-known/"):
			http.Redirect(w, r, strings.TrimPrefix(r.URL.Path, "/.well-known")+"/", http.StatusMovedPermanently)
		case r.Method == "REPORT" && strings.HasPrefix(r.URL.Path, "/carddav/"):
			w.WriteHeader(http.StatusNotImplemented)
		case strings.HasPrefix(r.URL.Path, "/caldav/"):
			cal.Serve(w, r, u)
		case strings.HasPrefix(r.URL.Path, "/carddav/"):
			card.Serve(w, r, u)
		default:
			http.NotFound(w, r)
		}
	}))
	f.Cleanup(server.Close)

	put := func(path, text string) {
		r, err := http.NewRequestWithContext(f.Context(), http.MethodPut, server.URL+path, strings.NewReader(strings.ReplaceAll(text, "\n", "\r\n")))
		if err != nil {
			f.Fatal(err)
		}

		r.SetBasicAuth("o", "synthetic")
		r.Header.Set("Content-Type", map[bool]string{true: "text/vcard", false: "text/calendar"}[strings.HasPrefix(path, "/carddav")])

		w, err := http.DefaultClient.Do(r)
		if err != nil || w.StatusCode != http.StatusCreated {
			f.Fatal(path, w, err)
		}

		_ = w.Body.Close()
	}

	const head, tail = "BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:x\n", "END:VCALENDAR\n"

	for _, uid := range []string{"a", "b"} {
		put("/caldav/calendars/1/default/"+uid+".ics", head+"BEGIN:VEVENT\nUID:"+uid+"\nDTSTAMP:20260101T000000Z\nDTSTART:20260105T090000Z\nSUMMARY:Event\nORGANIZER:mailto:o@example.net\n"+
			"ATTENDEE:mailto:x@example.net\nEND:VEVENT\n"+tail)
	}

	put("/caldav/calendars/1/tasks/t.ics", head+"BEGIN:VTODO\nUID:t\nDTSTAMP:20260101T000000Z\nSUMMARY:Task\nEND:VTODO\n"+tail)
	put("/carddav/addressbooks/1/default/c.vcf", "BEGIN:VCARD\nVERSION:3.0\nUID:c\nFN:Jane\nN:;Jane;;;\nEND:VCARD\n")

	return server
}

func TestFetch(t *testing.T) {
	f := newFixture(t)
	from := f.other().URL
	f.run("", "accounts", "create", "one", "anna", "--attribute", "uid", "--name", "anna@example.com")
	f.file("password", "synthetic")
	f.file("wrong", "synthetic-too")

	args := func(more ...string) []string {
		return append([]string{"fetch", "one", "anna", from, "--user", "o", "--password-file", f.at("password")}, more...)
	}

	f.run("!app password", "fetch", "one", "anna", from, "--user", "o", "--password-file", f.at("wrong"))
	f.run("!not encrypted", "fetch", "one", "anna", "http://dav.example.net", "--user", "o", "--password-file", f.at("password"))
	f.run("!--list shows", args("--only", "nothing")...)
	f.run("!--into needs", args("--into", "x")...)

	if got := f.run("People", args("--list")...); !strings.Contains(got, "Main") || !strings.Contains(got, "default") {
		t.Error(got)
	}

	fields := func(s string) string { return strings.Join(strings.Fields(s), " ") }

	got := fields(f.run("COLLECTION", args()...))
	for _, want := range []string{"default (calendar) 2 0 0 0", "tasks (tasklist) 1 0 0 0", "default (addressbook) 1 0 0 0"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is not in %s", want, got)
		}
	}

	if got := fields(f.run("", args("--only", "default")...)); !strings.Contains(got, "default (calendar) 0 0 2 0") || strings.Contains(got, "tasks") {
		t.Error(got)
	}

	if got := fields(f.run("", args("--replace")...)); !strings.Contains(got, "default (calendar) 0 2 0 0") {
		t.Error(got)
	}

	// Into one calendar, whose path the address book has as well, and again.
	for _, want := range []string{"default (calendar) 0 0 2 0", "tasks (tasklist) 0 0 1 0"} {
		into, _ := f.ids("one", "anna")

		if got := fields(f.run("", args("--only", strings.Fields(want)[0], "--into", into)...)); !strings.Contains(got, want) || strings.Contains(got, "addressbook") {
			t.Errorf("%q is not in %s", want, got)
		}
	}

	if got := f.run("", args("--list")...); strings.Count(got, "somebody else") != 1 {
		t.Error(got)
	}

	cal, book := f.ids("one", "anna")
	f.run("ATTENDEE", "collections", "export", "one", "anna", cal)
	f.run("FN:Jane", "collections", "export", "one", "anna", book)
}
