// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package front

import (
	"net/http"
	"testing"
)

// Somebody with a network of their own is one reader, not many.
func TestReaderOf(t *testing.T) {
	for from, want := range map[string]string{
		"192.0.2.1:4711":               "192.0.2.1",
		"[::ffff:192.0.2.1]:4711":      "192.0.2.1",
		"[2001:db8:1:2:3:4:5:6]:4711":  "2001:db8:1:2::/64",
		"[2001:db8:1:2:ffff::1]:80":    "2001:db8:1:2::/64",
		"[fe80::1%eth0]:80":            "fe80::/64",
		"something that is no address": "something that is no address",
	} {
		if got := readerOf(&http.Request{RemoteAddr: from}); got != want {
			t.Errorf("%s: %s instead of %s", from, got, want)
		}
	}
}
