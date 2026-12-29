// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"net/http"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/davxml"
)

const (
	asciiCasemap   = "i;ascii-casemap"
	octet          = "i;octet"
	unicodeCasemap = "i;unicode-casemap"
)

// collations are the ways to compare texts (RFC 4790, RFC 5051).
var collations = map[string]func(string) string{
	octet:        func(s string) string { return s },
	asciiCasemap: lowerASCII,
	unicodeCasemap: func(s string) string {
		return norm.NFKD.String(strings.ToTitle(s))
	},
}

func lowerASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}

		return r
	}, s)
}

func collationSet(space string) *node {
	n := davxml.New(space, "supported-collation-set")
	for _, c := range []string{asciiCasemap, octet, unicodeCasemap} {
		n.Add(davxml.Text(space, "supported-collation", c))
	}

	return n
}

func collation(n *node) (string, bool) {
	c, _ := n.Attr("collation")
	if c == "" || c == "default" {
		c = map[bool]string{true: asciiCasemap, false: unicodeCasemap}[n.Name.Space == davxml.CalDAV]
	}

	_, ok := collations[c]

	return c, ok
}

// checkFilter refuses a filter that cannot be evaluated.
func checkFilter(n *node) error {
	for _, c := range n.Children {
		switch c.Name.Local {
		case "comp-filter", "prop-filter", "param-filter":
			if v, _ := c.Attr("name"); v == "" {
				return invalidFilter(n.Name.Space, "a filter needs a name")
			}
		case "text-match":
			if _, ok := collation(c); !ok {
				return condition(http.StatusForbidden, davxml.New(n.Name.Space, "supported-collation"), "the collation is not supported")
			}
		case "time-range":
			if _, err := parseRange(c); err != nil {
				return err
			}
		case "is-not-defined":
		default:
			return condition(http.StatusForbidden, davxml.New(n.Name.Space, "supported-filter", davxml.New(c.Name.Space, c.Name.Local)), "the filter is not supported")
		}

		if err := checkFilter(c); err != nil {
			return err
		}
	}

	return nil
}

func invalidFilter(space, text string) error {
	if space == davxml.CardDAV {
		return refuse(http.StatusBadRequest, text)
	}

	return condition(http.StatusForbidden, davxml.New(space, "valid-filter"), text)
}

// matchText compares values with a text-match.
func matchText(n *node, values ...string) bool {
	c, _ := collation(n)
	form := collations[c]
	want := form(n.Text)
	how, _ := n.Attr("match-type")

	hit := slices.ContainsFunc(values, func(v string) bool {
		v = form(v)

		switch how {
		case "equals":
			return v == want
		case "starts-with":
			return strings.HasPrefix(v, want)
		case "ends-with":
			return strings.HasSuffix(v, want)
		}

		return strings.Contains(v, want)
	})

	negate, _ := n.Attr("negate-condition")

	return hit != (negate == "yes")
}

func matchParam(n *node, p *contentline.Property) bool {
	name, _ := n.Attr("name")
	values := p.ParamValues(strings.ToUpper(name))

	if n.Get(n.Name.Space, "is-not-defined") != nil {
		return len(values) == 0
	}

	if len(values) == 0 {
		return false
	}

	text := n.Get(n.Name.Space, "text-match")

	return text == nil || matchText(text, values...)
}

// named returns the properties that a name in a request means.
func named(all []contentline.Property, name string) (found []*contentline.Property) {
	group, name := splitGroup(name)

	for i := range all {
		if all[i].Name == name && (group == "" || strings.EqualFold(all[i].Group, group)) {
			found = append(found, &all[i])
		}
	}

	return found
}

func splitGroup(name string) (group, rest string) {
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return name[:i], strings.ToUpper(name[i+1:])
	}

	return "", strings.ToUpper(name)
}

// pick reduces the properties of a component to those that a request names.
func pick(c *contentline.Component, wanted []*node) {
	var kept []contentline.Property

	for i := range c.Properties {
		p := c.Properties[i]

		for _, w := range wanted {
			name, _ := w.Attr("name")
			if len(named([]contentline.Property{p}, name)) == 0 {
				continue
			}

			if v, _ := w.Attr("novalue"); v == "yes" {
				p.Value = ""
			}

			kept = append(kept, p)

			break
		}
	}

	c.Properties = kept
}
