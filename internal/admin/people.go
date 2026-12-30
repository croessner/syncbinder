// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package admin

import (
	"context"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
)

// People is who can find whom in a tenant, and share with them.
type People struct {
	// Limit is what the configuration permits at most.
	Limit PeopleLimit  `json:"limit"`
	Items []PeopleRule `json:"items"`
}

// PeopleLimit is what rules can allow at most.
type PeopleLimit struct {
	Sharing   string `json:"sharing"` // none, domain or tenant
	Delegates bool   `json:"delegates"`
}

// PeopleRule goes for the people of a domain, * for all without a rule.
type PeopleRule struct {
	Domain string `json:"domain"`
	NewPeopleRule
}

// NewPeopleRule is what a rule is set with. What is not said is not allowed.
type NewPeopleRule struct {
	Sharing   bool     `json:"sharing"`
	Delegates bool     `json:"delegates"`
	Others    []string `json:"others"` // domains besides their own, * for all
}

var scopeNames = map[groupware.Scope]string{groupware.Nobody: "none", groupware.SameDomain: "domain", groupware.WholeTenant: "tenant"}

func showRule(r *store.PeopleRule) PeopleRule {
	out := PeopleRule{r.Domain, NewPeopleRule{r.Sharing, r.Delegates, append([]string{}, r.Others...)}}
	if r.Domain == "" {
		out.Domain = store.AllDomains
	}

	return out
}

func readDomain(name string) string {
	if name == store.AllDomains {
		return ""
	}

	return name
}

// PeopleRules returns the rules of a tenant.
func (a *Admin) PeopleRules(ctx context.Context, tenant string) (*People, error) {
	t, err := a.tenant(tenant)
	if err != nil {
		return nil, err
	}

	all, err := a.Service.Store.PeopleRules(ctx, t.Name, nil)
	out := &People{PeopleLimit{scopeNames[t.People.Sharing], t.People.Delegates}, []PeopleRule{}}

	for _, r := range all {
		out.Items = append(out.Items, showRule(r))
	}

	return out, err
}

// PutPeopleRule sets what the people of a domain can do.
func (a *Admin) PutPeopleRule(ctx context.Context, tenant, domain string, n NewPeopleRule) (*PeopleRule, error) {
	t, err := a.tenant(tenant)
	if err != nil {
		return nil, err
	}

	if domain == "" {
		return nil, wrong("a domain is needed")
	}

	r := &store.PeopleRule{Domain: readDomain(domain), Sharing: n.Sharing, Delegates: n.Delegates, Others: n.Others}
	if err := a.Service.PutPeopleRule(ctx, t, r); err != nil {
		return nil, err
	}

	out := showRule(r)

	return &out, nil
}

// DeletePeopleRule ends the rule of a domain.
func (a *Admin) DeletePeopleRule(ctx context.Context, tenant, domain string) error {
	t, err := a.tenant(tenant)
	if err != nil {
		return err
	}

	return a.Service.DeletePeopleRule(ctx, t, readDomain(domain))
}
