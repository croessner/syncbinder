// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package feeds

import (
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestAddress(t *testing.T) {
	for in, want := range map[string]string{
		"webcal://example.org/a.ics?k=1": "https://example.org/a.ics?k=1", " WebCals://example.org/a#x ": "https://example.org/a", "https://example.org:8443/a": "https://example.org:8443/a",
		"http://example.org/a": "", "file:///etc/passwd": "", "https://a:b@example.org/": "", "https:///x": "", "": "", "webcal://": "", "https://example.org/" + strings.Repeat("a", 3000): "",
	} {
		if got, err := Address(in); got != want || (err != nil) != (want == "") {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
}

func TestFetch(t *testing.T) {
	const file = "BEGIN:VCALENDAR\r\nX-WR-CALNAME:Holidays\r\nBEGIN:VEVENT\r\nUID:a\r\nDTSTART;VALUE=DATE:20260101\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"

	mux := http.NewServeMux()
	srv := httptest.NewTLSServer(mux)

	defer srv.Close()

	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Referer") != "" || r.Header.Get("User-Agent") != "Test/1" {
			t.Error(r.Header)
		}

		if w.Header().Set("ETag", `"1"`); r.Header.Get("If-None-Match") == `"1"` {
			w.WriteHeader(http.StatusNotModified)

			return
		}

		_, _ = w.Write([]byte(file))
	})

	for path, code := range map[string]int{"/404": 404, "/410": 410, "/401": 401, "/403": 403, "/500": 500, "/304": 304} {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) })
	}

	mux.HandleFunc("/moved", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/ok", http.StatusFound) })
	mux.HandleFunc("/plain", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http"+srv.URL[5:]+"/ok", http.StatusFound)
	})
	mux.HandleFunc("/round", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/round", http.StatusFound) })
	mux.HandleFunc("/html", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>Log in</html>")) })
	mux.HandleFunc("/half", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(file[:80])) })
	mux.HandleFunc("/nothing", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("/large", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(strings.Repeat(file, 100))) })

	trust := &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}

	c := NewClient("Test/1", []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, trust, 2000)
	defer c.Close()

	for path, want := range map[string]error{
		"/ok": nil, "/moved": nil, "/404": NotThere, "/410": NotThere, "/401": Refused, "/403": Refused, "/500": Failed, "/304": Failed, "/plain": Unreachable, "/round": Unreachable,
		"/html": NoCalendar, "/half": NoCalendar, "/nothing": NoCalendar, "/large": TooLarge,
	} {
		a, err := c.fetch(t.Context(), srv.URL+path, "", "")
		if !errors.Is(err, want) || err == nil && (a.File == nil || a.File.Name != "Holidays" || a.ETag != `"1"`) {
			t.Errorf("%s: %+v %v", path, a, err)
		}
	}

	if a, err := c.fetch(t.Context(), srv.URL+"/ok", `"1"`, ""); err != nil || a.File != nil || a.ETag != `"1"` {
		t.Errorf("%+v %v", a, err)
	}

	// Nobody gets into a network of the operator, by no way.
	inside := NewClient("Test/1", nil, trust, 2000)
	defer inside.Close()

	for _, address := range []string{srv.URL + "/ok", strings.Replace(srv.URL, "127.0.0.1", "localhost", 1) + "/ok", "https://[::ffff:127.0.0.1]" + srv.URL[strings.LastIndex(srv.URL, ":"):] + "/ok"} {
		if _, err := inside.fetch(t.Context(), address, "", ""); !errors.Is(err, Unreachable) {
			t.Errorf("%s: %v", address, err)
		}
	}
}

func TestPause(t *testing.T) {
	k := Keeper{Refresh: time.Hour}
	for before, want := range map[int]time.Duration{0: time.Hour, 1: 2 * time.Hour, 4: 16 * time.Hour, 5: 24 * time.Hour, 1000: 24 * time.Hour} {
		if got := k.pause(before); got != want {
			t.Error(before, got)
		}
	}

	if k.Refresh = 48 * time.Hour; k.pause(3) != 48*time.Hour {
		t.Error(k.pause(3))
	}
}
