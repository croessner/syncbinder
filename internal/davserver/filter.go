// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"net/http"
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/collate"
	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/davxml"
)

func collationSet(space string) *node {
	n := davxml.New(space, "supported-collation-set")
	for _, c := range collate.Names() {
		n.Add(davxml.Text(space, "supported-collation", c))
	}

	return n
}

// collation returns how a text-match compares, false if it wants something
// that is not supported.
func collation(n *node) (func(string) string, bool) {
	c, _ := n.Attr("collation")
	if c == "" || c == "default" {
		c = map[bool]string{true: collate.ASCII, false: collate.Unicode}[n.Name.Space == davxml.CalDAV]
	}

	return collate.Form(c)
}

// checkFilter refuses a filter that cannot be evaluated.
func checkFilter(n *node) error {
	if len(n.Children) > 1 && n.Get(n.Name.Space, "is-not-defined") != nil {
		return invalidFilter(n.Name.Space, "is-not-defined stands alone")
	}

	for _, c := range n.Children {
		if err := nested(n, c); err != nil {
			return err
		}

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

// within says in which component others lie.
var within = map[string][]string{
	"VCALENDAR": {""}, "VEVENT": {"VCALENDAR"}, "VTODO": {"VCALENDAR"}, "VJOURNAL": {"VCALENDAR"}, "VFREEBUSY": {"VCALENDAR"}, "VTIMEZONE": {"VCALENDAR"},
	"VALARM": {"VEVENT", "VTODO"}, "STANDARD": {"VTIMEZONE"}, "DAYLIGHT": {"VTIMEZONE"},
}

// nested refuses a filter for a component where it cannot be (RFC 4791, section
// 7.8).
func nested(n, c *node) error {
	if c.Name.Local != "comp-filter" {
		return nil
	}

	outer, _ := n.Attr("name")
	inner, _ := c.Attr("name")

	if in, known := within[strings.ToUpper(inner)]; known && !slices.Contains(in, strings.ToUpper(outer)) {
		return invalidFilter(n.Name.Space, inner+" cannot be there")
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
	form, _ := collation(n)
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
