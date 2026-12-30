// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"testing"

	"github.com/croessner/syncbinder/internal/store"
)

func TestReach(t *testing.T) {
	const a, b, c = "x@a.example", "y@B.example", "z@c.example"

	rule := func(domain string, sharing, delegates bool, others ...string) *store.PeopleRule {
		return &store.PeopleRule{Domain: domain, Sharing: sharing, Delegates: delegates, Others: others}
	}

	for _, test := range []struct {
		name           string
		limit          People
		rules          []*store.PeopleRule
		one, other     string
		finds, appoint bool
	}{
		{"nothing said", People{}, []*store.PeopleRule{rule("", true, true, "*")}, a, a, false, false},
		{"no rule", People{WholeTenant, true}, nil, a, "w@a.example", false, false},
		{"own domain", People{SameDomain, true}, []*store.PeopleRule{rule("", true, true)}, a, "W@A.EXAMPLE", true, true},
		{"another domain", People{WholeTenant, true}, []*store.PeopleRule{rule("", true, true)}, a, b, false, false},
		{"all", People{WholeTenant, true}, []*store.PeopleRule{rule("", true, true, "*")}, a, b, true, true},
		{"the limit is the domain", People{SameDomain, true}, []*store.PeopleRule{rule("", true, true, "*")}, a, b, false, false},
		{"one side only", People{WholeTenant, true}, []*store.PeopleRule{rule("", true, true), rule("a.example", true, true, "b.example")}, a, b, false, false},
		{"both sides", People{WholeTenant, true}, []*store.PeopleRule{rule("b.example", true, false, "a.example"), rule("a.example", true, true, "b.example")}, a, b, true, false},
		{"a third", People{WholeTenant, true}, []*store.PeopleRule{rule("", true, true, "*"), rule("a.example", true, true, "b.example")}, a, c, false, false},
		{"all but one", People{WholeTenant, true}, []*store.PeopleRule{rule("", true, true, "*"), rule("b.example", false, false)}, a, b, false, false},
		{"no delegates", People{WholeTenant, false}, []*store.PeopleRule{rule("", true, true, "*")}, a, b, true, false},
		{"without a domain", People{WholeTenant, true}, []*store.PeopleRule{rule("", true, true)}, "x", "y", false, false},
		{"without a domain, all", People{WholeTenant, true}, []*store.PeopleRule{rule("", true, true, "*")}, "x", a, true, true},
	} {
		p, err := reachOf(t.Context(), test.limit, func(context.Context, []string) ([]*store.PeopleRule, error) { return test.rules, nil })
		if err != nil {
			t.Fatal(err)
		}

		for _, two := range [][2]string{{test.one, test.other}, {test.other, test.one}} {
			if got := p.finds(two[0], two[1]); got != test.finds {
				t.Errorf("%s: %v find %v", test.name, two, got)
			}

			if got := p.appoints(two[0], two[1]); got != test.appoint {
				t.Errorf("%s: %v appoint %v", test.name, two, got)
			}
		}
	}

	for name, want := range map[string]string{"x@Y.example": "y.example", "x": "", "x@": "", `"a@b"@c`: "c"} {
		if got := DomainOf(name); got != want {
			t.Errorf("%q: %q", name, got)
		}
	}
}
