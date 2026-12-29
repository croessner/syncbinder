// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package imip_test

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/icalconv"
	"github.com/croessner/syncbinder/internal/imip"
	"github.com/croessner/syncbinder/internal/itip"
)

const people = `"organizerCalendarAddress":"mailto:max@example.org","participants":{
	"m":{"@type":"Participant","name":"Max","calendarAddress":"mailto:max@example.org","roles":{"owner":true}},
	"e":{"@type":"Participant","calendarAddress":"mailto:eva@example.net","roles":{"attendee":true},"participationStatus":"accepted"}}`

func write(t *testing.T, language, method, more string) (header mail.Header, text, calendar string) {
	t.Helper()

	z, err := caltime.Shipped()
	if err != nil {
		t.Fatal(err)
	}

	var e imip.Object
	if err := json.Unmarshal([]byte(`{"@type":"Event","version":"2.0","uid":"u1","updated":"2026-01-01T00:00:00Z",`+people+more+`}`), &e); err != nil {
		t.Fatal(err)
	}

	c := &icalconv.Converter{Zones: z, Now: time.Now, ProdID: "-//Test//EN"}

	written, err := c.WriteMessage(method, e)
	if err != nil {
		t.Fatal(err)
	}

	raw, err := imip.Write(z, imip.Mail{
		ID: "job1@example.org", From: mail.Address{Name: `Max "Mäx" Müller`, Address: "max@example.org"}, To: mail.Address{Address: "eva@example.net"},
		Date: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Language: language, Message: itip.Message{Method: method, Events: []imip.Object{e}}, Calendar: written,
	})
	if err != nil {
		t.Fatal(err)
	}

	for line := range strings.SplitSeq(strings.TrimSuffix(string(raw), "\r\n"), "\r\n") {
		if len(line) > 200 || strings.ContainsAny(line, "\r\n") || strings.ContainsFunc(line, func(r rune) bool { return r > 126 }) {
			t.Errorf("line %q", line)
		}
	}

	m, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}

	_, params, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}

	parts := multipart.NewReader(m.Body, params["boundary"])

	p, err := parts.NextRawPart()
	if err != nil {
		t.Fatal(err)
	}

	plain, _ := io.ReadAll(quotedprintable.NewReader(p))

	if p, err = parts.NextRawPart(); err != nil {
		t.Fatal(err)
	}

	if want := "text/calendar; charset=utf-8; method=" + strings.ToUpper(method) + "; component=VEVENT"; p.Header.Get("Content-Type") != want {
		t.Error(p.Header)
	}

	ics, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, p))
	if err != nil {
		t.Fatal(err)
	}

	return m.Header, strings.ReplaceAll(string(plain), "\r\n", "\n"), string(ics)
}

func TestWrite(t *testing.T) {
	const meeting = `,"title":"Über\nuns","start":"2026-03-05T10:00:00","timeZone":"Europe/Berlin","duration":"PT1H30M","description":"One\nTwo"`

	h, text, ics := write(t, "de", itip.Request, meeting+`,"locations":{"1":{"@type":"Location","name":"Room 1"}},"recurrenceRule":{"@type":"RecurrenceRule","frequency":"weekly"}`)

	subject, _ := new(mime.WordDecoder).DecodeHeader(h.Get("Subject"))
	if subject != "Einladung: Über uns" || h.Get("Message-ID") != "<job1@example.org>" || h.Get("Auto-Submitted") == "" {
		t.Error(h)
	}

	if from, err := h.AddressList("From"); err != nil || from[0].Name != `Max "Mäx" Müller` || from[0].Address != "max@example.org" {
		t.Error(h, err)
	}

	if want := `Max "Mäx" Müller lädt zu einem Termin ein.

Über uns

Wann: Donnerstag, 5. März 2026, 10:00 bis 11:30 Uhr (Europe/Berlin)
Dieser Termin wiederholt sich.
Wo: Room 1
Organisiert von: Max

Beschreibung:
One
Two
`; text != want {
		t.Error(text)
	}

	for _, want := range []string{"METHOD:REQUEST\r\n", "UID:u1\r\n", "BEGIN:VTIMEZONE"} {
		if !strings.Contains(ics, want) {
			t.Errorf("no %q in %s", want, ics)
		}
	}

	for more, want := range map[string]string{
		`,"start":"2026-03-05T00:00:00","duration":"P1D","showWithoutTime":true`:                   "When: Thursday, 5 March 2026\n",
		`,"start":"2026-03-05T00:00:00","duration":"P3D","showWithoutTime":true`:                   "When: Thursday, 5 March 2026 to Saturday, 7 March 2026\n",
		`,"start":"2026-03-05T22:00:00","duration":"PT4H","timeZone":"Etc/UTC"`:                    "When: Thursday, 5 March 2026, 22:00 to Friday, 6 March 2026, 02:00 (Etc/UTC)\n",
		`,"start":"2026-03-29T01:00:00","duration":"PT2H","timeZone":"Europe/Berlin","sequence":1`: "Max has changed an event.",
		`,"start":"2026-03-05T22:00:00"`:                                                           "Untitled event\n\nWhen: Thursday, 5 March 2026, 22:00\n",
	} {
		if _, text, _ := write(t, "xx", itip.Request, more); !strings.Contains(strings.ReplaceAll(text, `Max "Mäx" Müller`, "Max"), want) {
			t.Errorf("no %q in %s", want, text)
		}
	}

	h, text, _ = write(t, "en", itip.Reply, meeting)
	if s, _ := new(mime.WordDecoder).DecodeHeader(h.Get("Subject")); s != "Accepted: Über uns" || !strings.Contains(text, "accepts the invitation") {
		t.Error(s, text)
	}
}

func TestAddress(t *testing.T) {
	for in, want := range map[string]string{
		"mailto:a@example.org": "a@example.org", "MAILTO:a+b@example.org": "a+b@example.org", "mailto:": "", "http://example.org": "", "mailto:a@b?subject=x y": "",
		"mailto:a@b@c": "", "mailto:a@example.org\r\nBcc: x@y": "", "mailto:<a@b>": "", "mailto:a": "", "": "",
	} {
		if got, err := imip.AddressOf(in); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
}
