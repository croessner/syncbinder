// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package netguard connects to addresses that somebody else chose, and keeps
// them out of the networks of the operator.
package netguard

import (
	"errors"
	"net"
	"net/netip"
	"slices"
	"syscall"
	"time"
)

// ErrAddress is a server that lies in a network of its own.
var ErrAddress = errors.New("the address of the server is not public")

const dialTime = 10 * time.Second

// Dialer connects to public addresses only, and to those in the given networks.
// It looks at the address at each connection, so no name can lead elsewhere
// after it was checked. A proxy must not be used with it: that would connect to
// where this server must not.
func Dialer(networks []netip.Prefix) *net.Dialer {
	return &net.Dialer{Timeout: dialTime, Control: func(_, address string, _ syscall.RawConn) error {
		a, err := netip.ParseAddrPort(address)
		if err != nil || !public(a.Addr()) && !slices.ContainsFunc(networks, func(p netip.Prefix) bool { return p.Contains(a.Addr().Unmap()) }) {
			return ErrAddress
		}

		return nil
	}}
}

// special are networks that lead to nobody on the internet, or to somebody
// else than it seems.
var special = func() (all []netip.Prefix) {
	for _, p := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"::/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16", "fec0::/10",
	} {
		all = append(all, netip.MustParsePrefix(p))
	}

	return all
}()

func public(a netip.Addr) bool {
	a = a.Unmap()

	return a.IsGlobalUnicast() && !a.IsPrivate() && a.Zone() == "" && !slices.ContainsFunc(special, func(p netip.Prefix) bool { return p.Contains(a) })
}
