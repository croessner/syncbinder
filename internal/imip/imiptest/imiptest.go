// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package imiptest reads the mails that this program writes, as a mail server
// does.
package imiptest

import (
	"bytes"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"testing"
)

// Mail is what the mail server of a recipient learns.
type Mail struct{ ID, From, Calendar string }

// Read takes a mail apart.
func Read(t testing.TB, content []byte) Mail {
	t.Helper()

	m, err := mail.ReadMessage(bytes.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}

	from, err := mail.ParseAddress(m.Header.Get("From"))
	if err != nil {
		t.Fatal(err)
	}

	_, params, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}

	for parts := multipart.NewReader(m.Body, params["boundary"]); ; {
		p, err := parts.NextRawPart()
		if err != nil {
			t.Fatal(err)
		}

		if kind, _, _ := mime.ParseMediaType(p.Header.Get("Content-Type")); kind == "text/calendar" {
			text, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, p))
			if err != nil {
				t.Fatal(err)
			}

			return Mail{m.Header.Get("Message-ID"), from.Address, string(text)}
		}
	}
}
