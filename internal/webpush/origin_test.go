// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package webpush

import (
	"net/url"
	"testing"
)

func TestOrigin(t *testing.T) {
	for address, want := range map[string]string{
		"https://push.example.org/a":          "https://push.example.org",
		"https://Push.example.org:443/send":   "https://push.example.org",
		"https://push.example.org:8443/a?b=c": "https://push.example.org:8443",
	} {
		if u, err := url.Parse(address); err != nil || origin(u) != want {
			t.Errorf("%s: %v %v", address, origin(u), err)
		}
	}

	if CheckURL("https://b\u00fccher.example/") == nil {
		t.Error("a name with other letters than those of ASCII is taken")
	}
}
