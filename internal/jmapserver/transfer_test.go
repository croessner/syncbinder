// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package jmapserver_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/croessner/syncbinder/internal/groupware"
)

const filesURI = `,"https://syncbinder.de/jmap/files"`

func quoted(t *testing.T, s string) string {
	t.Helper()

	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

func TestImportAndExport(t *testing.T) {
	f := newFixture(t)
	f.u.Tenant.Mail = &groupware.Mailing{Language: "en", ProdID: "-//Test//EN", PerDay: 100}
	own, eva := f.with(filesURI), f.as("eva").with(filesURI)

	f.call("Calendar/get", `{"ids":null}`).keep("c = list/0/id")
	f.call("AddressBook/get", `{"ids":null}`).keep("b = list/0/id")
	f.call("Calendar/export", `{"id":"$c"}`).want(`type = "unknownMethod"`)

	event := "BEGIN:VEVENT\r\n%sDTSTAMP:20260101T000000Z\r\nDTSTART:20260105T090000Z\r\nSUMMARY:%s\r\n%sEND:VEVENT\r\n"
	guests := "ORGANIZER:mailto:max@example.org\r\nATTENDEE:mailto:guest@example.org\r\n"
	file := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\nMETHOD:REQUEST\r\n" +
		fmt.Sprintf(event, "UID:a\r\n", "One", guests) + fmt.Sprintf(event, "", "Two", "") + fmt.Sprintf(event, "", "Three", "") + fmt.Sprintf(event, "UID:bad\r\n", "Bad", "RRULE:nonsense\r\n") + "END:VCALENDAR\r\n"
	in := `{"id":"$c","text":` + quoted(t, file) + `}`

	own.call("Calendar/import", in).want(`added = 3`, `unchanged = 0`, `refused/0/uid = "bad"`, `refused/1 = -`)
	// The same file again adds nothing, also not what has no UID.
	own.call("Calendar/import", in).want(`added = 0`, `unchanged = 3`)
	f.call("CalendarEvent/query", `{"calculateTotal":true}`).want(`total = 3`)

	// The guest in the file hears nothing, only of an event that Max plans himself.
	mails := func() (n int) {
		c, err := pgx.ConnectConfig(t.Context(), f.db.ConnConfig)
		if err != nil {
			t.Fatal(err)
		}

		defer func() { _ = c.Close(t.Context()) }()

		if err := c.QueryRow(t.Context(), `SELECT count(*) FROM mails`).Scan(&n); err != nil {
			t.Fatal(err)
		}

		return n
	}

	if n := mails(); n != 0 {
		t.Error("an import sent", n)
	}

	f.call("CalendarEvent/set", `{"sendSchedulingMessages":true,"create":{"g":{"calendarIds":{"$c":true},"title":"Meet","start":"2026-02-05T10:00:00","timeZone":"Europe/Berlin","duration":"PT1H","organizerCalendarAddress":"mailto:max@example.org","participants":{"1":{"@type":"Participant","calendarAddress":"mailto:max@example.org","roles":{"owner":true,"attendee":true}},"2":{"@type":"Participant","calendarAddress":"mailto:guest@example.org","roles":{"attendee":true}}}}}}`).keep("g = created/g/id")

	if n := mails(); n != 1 {
		t.Error("an invitation sent", n)
	}

	f.call("CalendarEvent/set", `{"destroy":["$g"]}`).want(`destroyed = ["$g"]`)

	text, _ := own.call("Calendar/export", `{"id":"$c"}`).want(`type = "text/calendar"`).get("text").(string)
	if strings.Count(text, "BEGIN:VEVENT") != 3 || strings.Count(text, "BEGIN:VCALENDAR") != 1 || strings.Contains(text, "METHOD") {
		t.Error(text)
	}

	cards := "BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Anna Berg\r\nN:Berg;Anna;;;\r\nEMAIL:anna@example.org\r\nEND:VCARD\r\nBEGIN:VCARD\r\nVERSION:4.0\r\nUID:urn:uuid:4fbe8971-0bc3-424c-9c26-36c3e1eff6b1\r\nFN:Ben\r\nEND:VCARD\r\n"
	in = `{"id":"$b","text":` + quoted(t, cards) + `}`

	own.call("AddressBook/import", in).want(`added = 2`, `refused = []`)
	own.call("AddressBook/import", in).want(`added = 0`, `unchanged = 2`)

	text, _ = own.call("AddressBook/export", `{"id":"$b"}`).get("text").(string)
	if strings.Count(text, "BEGIN:VCARD") != 2 || !strings.Contains(text, "FN:Anna Berg") {
		t.Error(text)
	}

	own.call("Calendar/import", `{"id":"$c","text":"nothing"}`).want(`type = "invalidArguments"`)
	own.call("Calendar/import", `{"id":"$c"}`).want(`type = "invalidArguments"`)
	own.call("Calendar/import", `{"id":"$b","text":""}`).want(`type = "invalidArguments"`)
	own.call("Calendar/export", `{"id":"none"}`).want(`type = "invalidArguments"`)
	own.call("Calendar/export", `{}`).want(`type = "invalidArguments"`)

	// Who only reads a calendar gets its file without what is private, and adds
	// nothing.
	f.call("CalendarEvent/set", synthetic).want("notCreated = {}")
	f.call("Calendar/set", `{"update":{"$c":{"shareWith":{"eva":{"mayReadItems":true}}}}}`).want("notUpdated = {}")

	at := `{"accountId":"max-1","id":"$c"`

	text, _ = eva.call("Calendar/export", at+`}`).get("text").(string)
	if !strings.Contains(text, "SUMMARY:Plan") || strings.Contains(text, "Doctor") || strings.Contains(text, "Gift") {
		t.Error(text)
	}

	eva.call("Calendar/import", at+`,"text":`+quoted(t, strings.ReplaceAll(file, "UID:a", "UID:z"))+`}`).want(`added = 0`)
	f.call("CalendarEvent/query", `{"calculateTotal":true}`).want(`total = 9`)

	f.u.Calendars = false

	own.call("Calendar/export", `{"id":"$c"}`).want(`type = "accountNotSupportedByMethod"`)
	own.call("AddressBook/export", `{"id":"$b"}`).want(`accountId = "max-1"`)
}
