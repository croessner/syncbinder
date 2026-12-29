// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package imip writes scheduling messages as mails (RFC 6047), with a text for
// people whose mail program knows no calendar.
package imip

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/itip"
	"github.com/croessner/syncbinder/internal/jsobj"
)

// Object is a JSON object.
type Object = jsobj.Object

// ErrAddress is a calendar address that no mail reaches.
var ErrAddress = errors.New("not a mail address")

// Mail is a scheduling message on its way.
type Mail struct {
	ID       string // without angle brackets
	From     mail.Address
	To       mail.Address
	Date     time.Time
	Language string // of the text, en or de
	Message  itip.Message
	Calendar string // the message as iCalendar
}

// AddressOf returns the mail address of a calendar address.
func AddressOf(calendar string) (string, error) {
	const scheme = "mailto:"

	if len(calendar) <= len(scheme) || !strings.EqualFold(calendar[:len(scheme)], scheme) {
		return "", ErrAddress
	}

	return Address(calendar[len(scheme):])
}

// Address checks a mail address: it has to be nothing but local@domain.
func Address(s string) (string, error) {
	at := strings.LastIndexByte(s, '@')

	if at < 1 || at == len(s)-1 || len(s) > 254 || !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune(`<>,;:"\()[]`, r)
	}) || strings.Contains(s[:at], "@") {
		return "", ErrAddress
	}

	return s, nil
}

// Write returns the mail as it is sent, with CRLF at the end of its lines.
func Write(z *caltime.Zones, m Mail) ([]byte, error) {
	l := languageOf(m.Language)
	t := l.describe(z, m)

	var body bytes.Buffer

	parts := multipart.NewWriter(&body)

	w, err := parts.CreatePart(textproto.MIMEHeader{"Content-Type": {"text/plain; charset=utf-8"}, "Content-Transfer-Encoding": {"quoted-printable"}})
	if err != nil {
		return nil, err
	}

	q := quotedprintable.NewWriter(w)
	_, err1 := q.Write([]byte(strings.ReplaceAll(t.body, "\n", "\r\n")))

	if err := errors.Join(err1, q.Close()); err != nil {
		return nil, err
	}

	w, err = parts.CreatePart(textproto.MIMEHeader{
		"Content-Type":              {"text/calendar; charset=utf-8; method=" + strings.ToUpper(m.Message.Method) + "; component=VEVENT"},
		"Content-Transfer-Encoding": {"base64"},
	})
	if err != nil {
		return nil, err
	}

	if err := errors.Join(encode(w, m.Calendar), parts.Close()); err != nil {
		return nil, err
	}

	var out bytes.Buffer

	header := func(name, value string) { fmt.Fprintf(&out, "%s: %s\r\n", name, value) }

	header("Date", m.Date.UTC().Format("Mon, 02 Jan 2006 15:04:05 +0000"))
	header("From", person(m.From))
	header("To", person(m.To))
	header("Message-ID", "<"+m.ID+">")
	header("Subject", folded(t.subject))
	header("MIME-Version", "1.0")
	header("Content-Language", l.name)
	header("Auto-Submitted", "auto-generated")
	header("Content-Type", "multipart/alternative;\r\n boundary=\""+parts.Boundary()+`"`)
	out.WriteString("\r\n")
	out.Write(body.Bytes())

	return out.Bytes(), nil
}

// encode writes base64 in lines of 76 characters.
func encode(w interface{ Write(b []byte) (int, error) }, text string) error {
	for raw := base64.StdEncoding.EncodeToString([]byte(text)); raw != ""; {
		n := min(76, len(raw))
		if _, err := fmt.Fprintf(w, "%s\r\n", raw[:n]); err != nil {
			return err
		}

		raw = raw[n:]
	}

	return nil
}

// plain makes one line of a text from an event.
func plain(s string, most int) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	if r := []rune(s); len(r) > most {
		return string(r[:most-1]) + "…"
	}

	return s
}

// folded encodes a text for a header field, a word of it on each line.
func folded(s string) string { return fold(mime.QEncoding, s) }

func fold(e mime.WordEncoder, s string) string {
	return strings.ReplaceAll(e.Encode("utf-8", s), "?= =?", "?=\r\n =?")
}

func person(a mail.Address) string {
	name := plain(a.Name, 100)
	if name == "" || strings.EqualFold(name, a.Address) {
		return "<" + a.Address + ">"
	}

	for _, r := range name {
		if r > unicode.MaxASCII {
			// Q would leave characters that mean something in a name.
			return fold(mime.BEncoding, name) + "\r\n <" + a.Address + ">"
		}
	}

	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(name) + `" <` + a.Address + ">"
}
