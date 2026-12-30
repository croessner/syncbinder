// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package main

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/croessner/syncbinder/internal/admin"
	"github.com/croessner/syncbinder/internal/config"
	"github.com/croessner/syncbinder/internal/davserver"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/storetest"
)

type fixture struct {
	*testing.T

	dir, url string
	log      bytes.Buffer
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	f := &fixture{T: t, dir: t.TempDir()}
	s := groupware.New(storetest.Open(t))
	a := &admin.Admin{Service: s, Files: davserver.Files{Service: s, ProdID: "-//Test//EN"}, Log: slog.New(slog.NewTextHandler(&f.log, nil))}

	for _, name := range []string{"one", "two"} {
		a.Tenants = append(a.Tenants, &groupware.Tenant{Name: name, TimeZone: "Europe/Berlin", CalendarName: "Calendar", TaskListName: "Tasks", AddressBookName: "Contacts", Limits: groupware.DefaultLimits, Links: map[string]string{"one": "https://calendars.example.org"}[name],
			People: groupware.People{Sharing: groupware.WholeTenant, Delegates: true}})
	}

	storetest.LetShare(t, s.Store, "one", "two")

	f.file("read", "synthetic-token-that-reads")
	f.file("write", "synthetic-token-that-writes")

	keys, err := admin.Keys([]config.Token{{Name: "reader", File: f.at("read"), Role: config.RoleRead}, {Name: "writer", File: f.at("write"), Role: config.RoleWrite}})
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(a.Handler(keys, false))
	t.Cleanup(server.Close)

	f.url = server.URL

	return f
}

func (f *fixture) at(name string) string { return filepath.Join(f.dir, name) }

func (f *fixture) file(name, text string) {
	f.Helper()

	if err := os.WriteFile(f.at(name), []byte(text), 0o600); err != nil {
		f.Fatal(err)
	}
}

// run calls the program; want is a text of the output, or of the error after "!".
func (f *fixture) run(want string, args ...string) string {
	f.Helper()

	var out bytes.Buffer

	p := program()
	p.SetOut(&out)
	p.SetArgs(append([]string{"--url", f.url, "--token-file", f.at("write")}, args...))

	err := p.ExecuteContext(f.Context())
	got := out.String()

	text, fails := strings.CutPrefix(want, "!")

	if err != nil {
		got = err.Error()
	}

	if !strings.Contains(got, text) || (err != nil) != fails {
		f.Errorf("%v: %q, not %q", args, got, want)
	}

	return got
}

func (f *fixture) match(want string, args ...string) string {
	f.Helper()

	got := f.run("", args...)
	if !regexp.MustCompile(want).MatchString(got) {
		f.Errorf("%v: %q, not %q", args, got, want)
	}

	return got
}

const events = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\nMETHOD:PUBLISH\r\n" +
	"BEGIN:VEVENT\r\nUID:a\r\nDTSTAMP:20260101T000000Z\r\nDTSTART;TZID=Europe/Berlin:20260105T090000\r\nRRULE:FREQ=WEEKLY\r\nSUMMARY:Weekly\r\nEND:VEVENT\r\n" +
	"BEGIN:VEVENT\r\nUID:a\r\nDTSTAMP:20260101T000000Z\r\nRECURRENCE-ID;TZID=Europe/Berlin:20260112T090000\r\nDTSTART;TZID=Europe/Berlin:20260112T110000\r\nSUMMARY:Later\r\nEND:VEVENT\r\n" +
	"BEGIN:VEVENT\r\nUID:bad\r\nDTSTAMP:20260101T000000Z\r\nDTSTART:nonsense\r\nEND:VEVENT\r\n" +
	"BEGIN:VEVENT\r\nUID:b\r\nDTSTAMP:20260101T000000Z\r\nDTSTART;VALUE=DATE:20260105\r\nSUMMARY:Whole day\r\nEND:VEVENT\r\n" +
	"END:VCALENDAR\r\n"

const cards = "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:c1\r\nFN:Jane Doe\r\nN:Doe;Jane;;;\r\nEND:VCARD\r\nBEGIN:VCARD\r\nVERSION:4.0\r\nUID:c2\r\nFN:Max\r\nEND:VCARD\r\n"

var defaults = regexp.MustCompile(`(?m)^(\S+)\s+(calendar|tasklist|addressbook)\s+default `)

func (f *fixture) ids(tenant, subject string) (calendar, book string) {
	f.Helper()

	for _, m := range defaults.FindAllStringSubmatch(f.run("Subject", "accounts", "show", tenant, subject), -1) {
		switch m[2] {
		case kindCalendar:
			calendar = m[1]
		case kindContacts:
			book = m[1]
		}
	}

	if calendar == "" || book == "" {
		f.Fatal("no default collections")
	}

	return calendar, book
}

func TestAccounts(t *testing.T) {
	f := newFixture(t)

	f.run("0 accounts behind", "status")
	f.run("Europe/Berlin", "tenants")
	f.run("!no such tenant (not_found)", "accounts", "list", "three")
	f.run("!no such account (not_found)", "accounts", "show", "one", "a/b")
	f.run("!needs attribute and name", "accounts", "create", "one", "a/b")
	f.run("a/b (uid)", "accounts", "create", "one", "a/b", "--attribute", "uid", "--name", "anna@example.com")
	f.run("Asia/Tokyo", "accounts", "set", "one", "a/b", "--time-zone", "Asia/Tokyo")
	f.run("!time zone is not known", "accounts", "set", "one", "a/b", "--time-zone", "Mars/Base")
	f.run("ignore", "accounts", "set", "one", "a/b", "--invitations", "ignore")
	f.run("ignore", "accounts", "show", "one", "a/b")
	f.run("!enter or ignore", "accounts", "set", "one", "a/b", "--invitations", "no")
	f.run("a/b", "accounts", "list", "one")

	if got := f.run("SUBJECT", "accounts", "list", "two"); strings.Contains(got, "a/b") {
		t.Errorf("the other tenant has it: %s", got)
	}

	f.run("!--yes", "accounts", "delete", "one", "a/b")
	f.run("!not good for this", "--token-file", f.at("read"), "accounts", "delete", "one", "a/b", "--yes")
	f.run("", "accounts", "delete", "one", "a/b", "--yes")
	f.run("!not_found", "accounts", "show", "one", "a/b")

	f.file("other", "synthetic-token-of-somebody")
	f.run("!unauthorized", "--token-file", f.at("other"), "status")

	if log := f.log.String(); !strings.Contains(log, `caller=writer operation="DELETE `) || strings.Contains(log, "synthetic") {
		t.Errorf("log: %s", log)
	}
}

func TestContents(t *testing.T) {
	f := newFixture(t)
	f.run("", "accounts", "create", "one", "anna", "--attribute", "uid", "--name", "anna@example.com")

	cal, book := f.ids("one", "anna")

	f.file("events.ics", events)
	f.file("cards.vcf", cards)

	if got := f.run("refused bad", "collections", "import", "one", "anna", cal, f.at("events.ics")); !regexp.MustCompile(`\n +2 +0 +0 +1\n`).MatchString(got) {
		t.Error(got)
	}

	f.run(`"unchanged": 2`, "--json", "collections", "import", "one", "anna", cal, f.at("events.ics"))
	f.run(`"replaced": 2`, "--json", "collections", "import", "one", "anna", cal, f.at("events.ics"), "--replace")
	f.run(`"added": 2`, "--json", "collections", "import", "one", "anna", book, f.at("cards.vcf"))
	f.run("!cannot be read", "collections", "import", "one", "anna", cal, f.at("cards.vcf"))
	f.run("!not_found", "collections", "import", "one", "anna", "nothing", f.at("cards.vcf"))

	text := f.run("RECURRENCE-ID", "collections", "export", "one", "anna", cal)
	if strings.Count(text, "BEGIN:VEVENT") != 3 || strings.Count(text, "BEGIN:VCALENDAR") != 1 || strings.Count(text, "BEGIN:VTIMEZONE") != 1 {
		t.Error(text)
	}

	if text := f.run("UID;VALUE=text:c2", "collections", "export", "one", "anna", book); strings.Count(text, "BEGIN:VCARD") != 2 {
		t.Error(text)
	}

	id := regexp.MustCompile(`"id": "([^"]+)"`).FindStringSubmatch(f.run(`"path": "work"`, "collections", "create", "one", "anna", "calendar", "--name", "Work", "--path", "work", "--settings", `{"color":"#0a84ff"}`))[1]
	f.run("!exists", "collections", "create", "one", "anna", "calendar", "--name", "Work", "--path", "work")
	f.run("!invalid", "collections", "create", "one", "anna", "calendar", "--name", "Work", "--settings", `{"nonsense":1}`)
	f.run(`"default": true`, "collections", "set", "one", "anna", id, "--default", "--name", "Work 2")
	f.run("!not_empty", "collections", "delete", "one", "anna", cal)
	f.run("!--yes", "collections", "delete", "one", "anna", cal, "--contents")

	// Everything goes through a backup into the other tenant.
	f.run("1 accounts written", "backup", "one", f.at("backup"))
	f.run("1 accounts read", "restore", "two", f.at("backup"))

	cal2, book2 := f.ids("two", "anna")
	if again := f.run("", "collections", "export", "two", "anna", cal2); again != text {
		t.Errorf("before:\n%s\nafter:\n%s", text, again)
	}

	f.run("UID;VALUE=text:c1", "collections", "export", "two", "anna", book2)
	f.run("Work 2", "accounts", "show", "two", "anna")

	f.run("", "collections", "delete", "one", "anna", cal, "--contents", "--yes")
	f.run("!not_found", "collections", "export", "one", "anna", cal)
}

func TestPeople(t *testing.T) {
	f := newFixture(t)
	for _, name := range []string{"anna@example.com", "max@example.com", "eva@example.net"} {
		f.run("", "accounts", "create", "one", name[:4], "--attribute", "uid", "--name", name)
	}

	cal, _ := f.ids("one", "anna")

	f.match(`\* +yes +yes +\*\n\(at most\) +tenant +yes`, "people", "list", "one")
	f.run("", "people", "set", "one", "*", "--sharing")
	f.run("", "people", "set", "one", "example.net")
	f.match(`\* +yes +no *\nexample.net +no +no`, "people", "list", "one")
	f.run("", "shares", "set", "one", "anna", cal, "person:max@", "mayReadItems")
	f.run("!the rules for people", "shares", "set", "one", "anna", cal, "person:eva@", "mayReadItems")
	f.run("!the rules for people", "delegates", "add", "one", "anna", "person:max@")
	f.run("", "people", "set", "one", "example.com", "--sharing", "--others", "example.net,example.org")
	f.match(`example.com +yes +no +example.net,example.org\n`, "people", "list", "one")
	f.run("!delegates need sharing", "people", "set", "one", "example.com", "--delegates")
	f.run("!no domain", "people", "set", "one", "a b")
	f.run("", "people", "delete", "one", "example.com")
	f.run("!not_found", "people", "delete", "one", "example.com")
}

func TestShares(t *testing.T) {
	f := newFixture(t)
	f.run("", "accounts", "create", "one", "anna", "--attribute", "uid", "--name", "anna@example.com")
	f.run("", "accounts", "create", "one", "max", "--attribute", "uid", "--name", "max@example.com")

	cal, book := f.ids("one", "anna")

	f.run("!no such right", "shares", "set", "one", "anna", cal, "person:max", "mayFly")
	f.run("!a principal is", "shares", "set", "one", "anna", cal, "max", "mayReadItems")
	f.run("!does not exist", "shares", "set", "one", "anna", cal, "person:nobody", "mayReadItems")
	f.run("!the owner", "shares", "set", "one", "anna", cal, "person:anna", "mayReadItems")
	f.run("!not_found", "shares", "set", "one", "anna", "nothing", "person:max", "mayReadItems")

	f.run("", "shares", "set", "one", "anna", cal, "person:max", "mayWriteOwn,mayRSVP")
	f.run("", "shares", "set", "one", "anna", book, "group:sales/north", "mayWrite")

	got := f.run("mayRSVP,mayReadFreeBusy,mayReadItems,mayWriteOwn", "shares", "list", "one", "anna")
	if !strings.Contains(got, "person:max") || !regexp.MustCompile(`group:sales/north +sales/north +mayRead,mayWrite\n`).MatchString(got) {
		t.Error(got)
	}

	f.run("", "delegates", "add", "one", "anna", "person:max")
	f.run("", "delegates", "add", "one", "anna", "person:max")
	f.run("", "delegates", "add", "one", "anna", "group:office", "--private")
	f.run("", "delegates", "add", "one", "anna", "group:office")
	f.match(`group:office +office +true\n`, "delegates", "list", "one", "anna")
	f.run("", "delegates", "add", "one", "anna", "group:office", "--private=false")
	f.match(`group:office +office +false\n`, "delegates", "list", "one", "anna")
	f.run("", "shares", "set", "one", "anna", cal, "person:max", "mayReadPrivate")
	f.run("mayReadFreeBusy,mayReadItems,mayReadPrivate", "shares", "list", "one", "anna")
	f.run("", "shares", "set", "one", "anna", cal, "person:max", "mayWriteOwn,mayRSVP")

	made := f.run("https://calendars.example.org/calendar-links/", "links", "add", "one", "anna", cal, "--name", "Family", "--details", "--expires", "2099-01-01T00:00:00Z")
	link := regexp.MustCompile(`(?m)^(\S+) +https`).FindStringSubmatch(made)[1]

	if got := f.match(`Family +true +2099-01-01T00:00:00Z`, "links", "list", "one", "anna"); !strings.Contains(got, link) || strings.Contains(got, "https:") {
		t.Error(got)
	}

	next := f.run("https://calendars.example.org/calendar-links/", "links", "renew", "one", "anna", link)
	f.run("!not_found", "links", "delete", "one", "anna", link)
	f.run("", "links", "delete", "one", "anna", regexp.MustCompile(`(?m)^(\S+) +https`).FindStringSubmatch(next)[1])

	if got := f.run("person:max", "delegates", "list", "one", "anna"); !strings.Contains(got, "group:office") {
		t.Error(got)
	}

	f.run("", "delegates", "remove", "one", "anna", "group:office")
	f.run("", "shares", "delete", "one", "anna", book, "group:sales/north")

	// Whoever is deleted loses what others gave them.
	f.run("", "accounts", "delete", "one", "max", "--yes")

	if got := f.run("WITH", "shares", "list", "one", "anna"); strings.Contains(got, ":") {
		t.Error(got)
	}

	if got := f.run("PRINCIPAL", "delegates", "list", "one", "anna"); strings.Contains(got, ":") {
		t.Error(got)
	}
}

func TestRooms(t *testing.T) {
	f := newFixture(t)

	f.run("!name", "rooms", "set", "one", "berlin@example.com")
	f.run("!kind", "rooms", "set", "one", "berlin@example.com", "--name", "Berlin", "--kind", "person")
	f.run("!time_zone", "rooms", "set", "one", "berlin@example.com", "--name", "Berlin", "--time-zone", "Mars/Base")

	if got := f.run("ADDRESS", "rooms", "list", "one"); strings.Contains(got, "berlin") {
		t.Error("a refused room is there")
	}

	subject := regexp.MustCompile(`"subject": "(room_[^"]+)"`).FindStringSubmatch(f.run(`"kind": "room"`, "rooms", "set", "one", "berlin@example.com", "--name", "Berlin", "--description", "12 seats"))[1]
	f.run(`"description": "12 seats"`, "rooms", "set", "one", "Berlin@example.com", "--name", "Room Berlin")
	f.run("", "rooms", "set", "one", "beamer@example.com", "--name", "Beamer", "--kind", "equipment")
	f.run("!exists", "rooms", "set", "one", "beamer@example.com", "--kind", "room")
	f.run("!no person", "accounts", "set", "one", subject, "--time-zone", "Asia/Tokyo")

	if got := f.run("Room Berlin", "rooms", "list", "one"); !strings.Contains(got, "equipment") {
		t.Error(got)
	}

	f.run("everybody", "shares", "list", "one", subject)

	id := regexp.MustCompile(`(?m)^(\S+)\s+calendar`).FindStringSubmatch(f.run("Room Berlin", "accounts", "show", "one", subject))[1]
	f.run("", "shares", "set", "one", subject, id, "group:staff", "mayReadFreeBusy")
	f.run("", "shares", "delete", "one", subject, id, "everybody")
	f.run("", "collections", "import", "one", subject, id, func() string { f.file("events.ics", events); return f.at("events.ics") }())
	f.run("!only the administration", "delegates", "add", "one", subject, "everybody")

	f.run("2 accounts written", "backup", "one", f.at("backup"))
	f.run("2 accounts read", "restore", "two", f.at("backup"))
	f.run(subject, "rooms", "list", "two")
	f.run("Holds        2 events", "accounts", "show", "two", subject)

	f.run("!--yes", "rooms", "delete", "one", "berlin@example.com")
	f.run("", "rooms", "delete", "one", "berlin@example.com", "--yes")
	f.run("!no such room", "rooms", "delete", "one", "berlin@example.com", "--yes")
}

func TestZones(t *testing.T) {
	f := newFixture(t)

	f.run("yes", "zones", "list")
	f.run("!not_found", "zones", "activate", "2099a")
	f.run("!", "zones", "add", f.dir)
}

func TestConnection(t *testing.T) {
	f := newFixture(t)

	f.run("!--url is no https address", "--url", "http://sync.example.com", "status")
	f.run("!token file: ", "--token-file", f.at("missing"), "status")
}
