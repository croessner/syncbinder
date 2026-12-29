// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davclient

import (
	"net/http"
	"net/url"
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
