// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package collate compares texts by the collations that the protocols name
// (RFC 4790, RFC 5051).
package collate

import (
	"strings"

	"golang.org/x/text/unicode/norm"
)

// The collations that are supported.
const (
	ASCII   = "i;ascii-casemap"
	Octet   = "i;octet"
	Unicode = "i;unicode-casemap"
)

// Names returns the names of all collations.
func Names() []string { return []string{ASCII, Octet, Unicode} }

// Form returns the function that gives equal texts the same form, false for a
// name that is not known.
func Form(name string) (func(string) string, bool) {
	switch name {
	case ASCII:
		return lowerASCII, true
	case Octet:
		return func(s string) string { return s }, true
	case Unicode:
		return Fold, true
	}

	return nil, false
}

// Fold is the form of i;unicode-casemap.
func Fold(s string) string { return norm.NFKD.String(strings.ToTitle(s)) }

func lowerASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}

		return r
	}, s)
}
