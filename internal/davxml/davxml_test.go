// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davxml

import (
	"strings"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	const text = `<?xml version="1.0"?><propfind xmlns="DAV:" xmlns:q="urn:x" xmlns:C="urn:ietf:params:xml:ns:caldav">
		<prop><q:a xml:lang="de" q:b="1&quot;">a &lt; b&#13;&amp;</q:a><C:calendar-data/><none xmlns=""/></prop></propfind>`

	n, err := Parse(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}

	p := n.Get(DAV, "prop")
	if !n.Is(DAV, "propfind") || len(p.Children) != 3 || p.Children[0].Value() != "a < b\r&" || p.Get(CalDAV, "calendar-data") == nil {
		t.Fatalf("%+v", n)
	}

	for _, again := range []string{n.String(), string(n.Document())} {
		m, err := Parse(strings.NewReader(again))
		if err != nil {
			t.Fatalf("%v: %s", err, again)
		}

		if m.String() != n.String() {
			t.Errorf("%s\n%s", n, m)
		}
	}

	if got := Text(DAV, "x", "a\x01b").String(); got != "<D:x xmlns:D=\"DAV:\">a\uFFFDb</D:x>" {
		t.Error(got)
	}
}

func TestMixed(t *testing.T) {
	const text = `<X:l xmlns:X="urn:x">Before<X:em>important</X:em>After<X:b/> </X:l>`

	n, err := Parse(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}

	if got := strings.ReplaceAll(n.String(), ` xmlns:X="urn:x"`, ""); got != strings.ReplaceAll(text, ` xmlns:X="urn:x"`, "") {
		t.Error(got)
	}
}

func TestErrors(t *testing.T) {
	for name, text := range map[string]string{
		"open": `<a>`, "document type": `<!DOCTYPE a [<!ENTITY x "y">]><a>&x;</a>`, "entity": `<a>&x;</a>`, "two": `<a/><b/>`,
		"deep": strings.Repeat("<a>", 100) + strings.Repeat("</a>", 100), "wide": "<a>" + strings.Repeat("<b/>", maxNodes) + "</a>",
	} {
		if n, err := Parse(strings.NewReader(text)); err == nil {
			t.Errorf("%s: %v", name, n)
		}
	}

	if n, err := Parse(strings.NewReader("")); n != nil || err != nil {
		t.Errorf("nothing: %v, %v", n, err)
	}
}

func FuzzParse(f *testing.F) {
	f.Add(`<a xmlns="DAV:" b="c">d<e/></a>`)
	f.Fuzz(func(t *testing.T, text string) {
		n, err := Parse(strings.NewReader(text))
		if err != nil || n == nil {
			return
		}

		m, err := Parse(strings.NewReader(n.String()))
		if err != nil {
			t.Fatalf("%v: %q", err, n)
		}

		if m.String() != n.String() {
			t.Fatalf("%q\n%q", n, m)
		}
	})
}
