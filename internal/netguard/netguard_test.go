// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package netguard

import (
	"net/netip"
	"testing"
)

func TestPublic(t *testing.T) {
	for a, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true, "10.0.0.1": false, "127.0.0.1": false, "169.254.169.254": false, "::1": false, "fd00::1": false,
		"100.64.0.1": false, "::ffff:10.0.0.1": false, "64:ff9b::a00:1": false, "fe80::1": false, "0.0.0.0": false, "224.0.0.1": false,
	} {
		if public(netip.MustParseAddr(a)) != want {
			t.Error(a)
		}
	}
}
