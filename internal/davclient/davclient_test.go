// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davclient

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// The password goes to nobody but the server that was named and its neighbors.
func TestMay(t *testing.T) {
	for _, c := range []struct {
		to string
		ok bool
	}{
		{"https://dav.example.com/", true}, {"https://p01-dav.example.com:8443/x", true}, {"https://EXAMPLE.com/", true},
		{"http://dav.example.com/", false}, {"https://example.org/", false}, {"https://dav.example.com.evil.org/", false}, {"https://192.0.2.1/", false}, {"ftp://dav.example.com/", false},
	} {
		k := New(http.DefaultTransport, "u", "p")
		k.home = "dav.example.com"

		u, err := url.Parse(c.to)
		if err != nil {
			t.Fatal(err)
		}

		if err := k.may(u); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.to, err)
		}
	}

	for a, b := range map[string]string{"a.b.co.uk": "b.co.uk", "x.example.de": "example.de", "192.0.2.1": "192.0.2.1", "localhost": "localhost"} {
		if got := domain(a); got != b {
			t.Errorf("%s: %s", a, got)
		}
	}
}

// folders is a server with a calendar in a folder, whose objects differ in the
// query only, and which answers with what nobody asked for.
func folders(contacts int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		one := func(path, props string) string {
			return `<response><href>` + path + `</href><propstat><prop>` + props + `</prop><status>HTTP/1.1 200 OK</status></propstat></response>`
		}

		const (
			folder   = `<resourcetype><collection/></resourcetype>`
			calendar = `<resourcetype><collection/><C:calendar/></resourcetype>`
			data     = `<C:calendar-data>%s</C:calendar-data>`
		)

		text := ""

		switch at := r.Method + " " + r.URL.RequestURI(); {
		case strings.Contains(string(body), "addressbook-home-set"):
			w.WriteHeader(contacts)

			return
		case strings.Contains(string(body), "calendar-home-set"):
			text = one("/", `<C:calendar-home-set><href>/home/</href></C:calendar-home-set>`)
		case at == "PROPFIND /home/":
			text = one("/home/", folder) + one("/home/f/", folder) + one("/home/inbox/", `<resourcetype><collection/><C:schedule-inbox/></resourcetype>`)
		case at == "PROPFIND /home/f/":
			text = one("/home/f/", folder) + one("/home/", folder) + one("/home/f/cal/", calendar)
		case at == "PROPFIND /home/f/cal/":
			text = one("/home/f/cal/", calendar) + one("/home/f/cal/o?id=1", "") + one("/home/f/cal/o?id=2", "")
		case at == "REPORT /home/f/cal/":
			text = one("/home/f/cal/o?id=1", fmt.Sprintf(data, "one")) + one("/home/f/cal/x", fmt.Sprintf(data, "extra"))
		case at == "GET /home/f/cal/o?id=2":
			_, _ = io.WriteString(w, "two")

			return
		default:
			w.WriteHeader(http.StatusTeapot)

			return
		}

		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, `<multistatus xmlns="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav">`+text+`</multistatus>`)
	}
}

func TestFolders(t *testing.T) {
	s := httptest.NewServer(folders(http.StatusNotFound))
	defer s.Close()

	k := New(http.DefaultTransport, "u", "p")

	all, err := k.Collections(t.Context(), s.URL)
	if err != nil || len(all) != 1 || all[0].Path() != "cal" || len(k.Missing) != 1 {
		t.Fatal(all, k.Missing, err)
	}

	var got []string

	if n, err := k.Objects(t.Context(), all[0], func(texts []string) error {
		got = append(got, texts...)

		return nil
	}); err != nil || n != 2 || strings.Join(got, " ") != "one two" {
		t.Error(n, got, err)
	}
}

// Some servers forget to escape a percent sign.
func TestParse(t *testing.T) {
	at := &url.URL{Scheme: "https", Host: "example.org", Path: "/a/"}

	for href, want := range map[string]string{
		"b%20c.ics": "/a/b%20c.ics", "100%.ics": "/a/100%25.ics", "/%%/5%": "/%25%25/5%25", "%2/%4g": "/a/%252/%254g",
	} {
		if u, err := parse(at, href); err != nil || u.EscapedPath() != want {
			t.Errorf("%s: %v %v", href, u, err)
		}
	}

	if u, err := parse(at, "https://[x"); err == nil {
		t.Error(u)
	}
}

// An outage of one protocol is not a server without it.
func TestOutage(t *testing.T) {
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusUnauthorized} {
		s := httptest.NewServer(folders(status))
		if all, err := New(http.DefaultTransport, "u", "p").Collections(t.Context(), s.URL); err == nil {
			t.Error(status, all)
		}

		s.Close()
	}
}
