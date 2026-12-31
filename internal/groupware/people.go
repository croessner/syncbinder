// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"errors"
	"slices"
	"strings"

	"golang.org/x/net/idna"

	"github.com/croessner/syncbinder/internal/store"
)

// Who can find whom, and share with them, is decided twice: the configuration
// says how far it can go at most, and the administration allows it for domains
// within that. Without both nobody finds anybody. Two people reach each other
// only if the rules of both domains allow it, and what the rules do not allow is
// no share either, even if it was one before.

// Scope is how far people of a tenant can reach at most.
type Scope int

// The scopes.
const (
	Nobody Scope = iota
	SameDomain
	WholeTenant
)

// People is what the administration can allow at most.
type People struct {
	Sharing   Scope
	Delegates bool
}

// DomainOf is the domain in the name of an account, empty if it has none.
func DomainOf(name string) string {
	at := strings.LastIndexByte(name, '@')
	if at < 0 {
		return ""
	}

	return domainForm(name[at+1:])
}

// domainForm is the only form in which a domain is compared and stored: with
// small letters, the ASCII form of an international one, and no dot at the end.
func domainForm(d string) string {
	d = strings.ToLower(strings.TrimSuffix(d, "."))
	if a, err := idna.Lookup.ToASCII(d); err == nil {
		return a
	}

	return d
}

// reach is what the rules say about some domains.
type reach struct {
	limit People
	rules map[string]*store.PeopleRule
}

type ruleReader func(ctx context.Context, domains []string) ([]*store.PeopleRule, error)

func reachOf(ctx context.Context, limit People, read ruleReader, names ...string) (*reach, error) {
	p := &reach{limit: limit, rules: map[string]*store.PeopleRule{}}
	if limit.Sharing == Nobody {
		return p, nil
	}

	domains := make([]string, len(names))
	for i, n := range names {
		domains[i] = DomainOf(n)
	}

	slices.Sort(domains)

	all, err := read(ctx, slices.Compact(domains))
	for _, r := range all {
		p.rules[r.Domain] = r
	}

	return p, err
}

// reach reads the rules for people with these names.
func (s *Service) reach(ctx context.Context, t *Tenant, names ...string) (*reach, error) {
	return reachOf(ctx, t.People, func(ctx context.Context, domains []string) ([]*store.PeopleRule, error) {
		return s.Store.PeopleRules(ctx, t.Name, domains)
	}, names...)
}

// reach reads the rules in the transaction of the reader.
func (r *Reader) reach(ctx context.Context, names ...string) (*reach, error) {
	return reachOf(ctx, r.User.Tenant.People, r.whole.PeopleRules, names...)
}

func (p *reach) rule(name string) *store.PeopleRule {
	if r := p.rules[DomainOf(name)]; r != nil {
		return r
	} else if r := p.rules[""]; r != nil {
		return r
	}

	return &store.PeopleRule{}
}

// shares reports whether somebody can share with anybody.
func (p *reach) shares(name string) bool {
	return p.limit.Sharing != Nobody && p.rule(name).Sharing && (DomainOf(name) != "" || p.whole(name))
}

// whole reports whether the rule of somebody goes for all domains.
func (p *reach) whole(name string) bool {
	r := p.rule(name)

	return p.limit.Sharing == WholeTenant && r.Sharing && slices.Contains(r.Others, store.AllDomains)
}

func (p *reach) towards(name, other string) bool {
	r, own, to := p.rule(name), DomainOf(name), DomainOf(other)

	switch {
	case p.limit.Sharing == Nobody || !r.Sharing:
		return false
	case own == to && own != "":
		return true
	}

	return p.whole(name) || p.limit.Sharing == WholeTenant && to != "" && slices.Contains(r.Others, to)
}

// finds reports whether two people can find each other and share something.
func (p *reach) finds(name, other string) bool {
	return p.towards(name, other) && p.towards(other, name)
}

// appoints reports whether one of two people can act for the other.
func (p *reach) appoints(name, other string) bool {
	return p.finds(name, other) && p.mayAppoint(name) && p.mayAppoint(other)
}

// mayAppoint reports whether somebody can have delegates at all.
func (p *reach) mayAppoint(name string) bool {
	return p.limit.Delegates && p.shares(name) && p.rule(name).Delegates
}

// between reports what of the shares of an account counts for somebody: shares
// at all, and acting for the owner. What belongs to no person was shared by the
// administration.
func (p *reach) between(name string, a *store.Account) (shares, acts bool) {
	switch a.Kind {
	case store.Human:
		return p.finds(name, a.Name), p.appoints(name, a.Name)
	case store.Directory:
		return p.whole(name), false
	case store.Subscribed:
		return true, false
	}

	return true, true
}

// sees reports whether the user can find a principal.
func (p *reach) sees(u *User, other store.Principal) bool {
	switch {
	case slices.Contains(u.Grantees(), other.ID):
		return true
	case strings.HasPrefix(other.ID, store.RoomPrefix+orgID), strings.HasPrefix(other.ID, store.GroupPrefix):
		return p.whole(u.Name)
	case strings.HasPrefix(other.ID, store.RoomPrefix):
		to := DomainOf(other.Name) // the administration made it, for those of its domain if it has one

		return to == "" || to == DomainOf(u.Name) || p.towards(u.Name, other.Name)
	}

	return p.finds(u.Name, other.Name)
}

func namesIn(all []store.Principal, more ...string) []string {
	for _, p := range all {
		if strings.HasPrefix(p.ID, store.PersonPrefix) {
			more = append(more, p.Name)
		}
	}

	return more
}

// seen are those of the principals that the user can find.
func (s *Service) seen(ctx context.Context, u *User, all []store.Principal) ([]store.Principal, error) {
	if len(all) == 0 {
		return nil, nil
	}

	p, err := s.reach(ctx, u.Tenant, namesIn(all, u.Name)...)
	if err != nil {
		return nil, err
	}

	return slices.DeleteFunc(all, func(o store.Principal) bool { return !p.sees(u, o) }), nil
}

// Shareable returns the IDs of the principals with whom the user can share.
func (s *Service) Shareable(ctx context.Context, u *User, all []store.Principal) (map[string]bool, error) {
	p, err := s.reach(ctx, u.Tenant, namesIn(all, u.Name)...)
	if err != nil {
		return nil, err
	}

	can := map[string]bool{}

	for _, o := range all {
		can[o.ID] = p.shares(u.Name) && o.ID != store.PersonPrefix+u.Subject && o.ID != store.Everybody && !strings.HasPrefix(o.ID, store.RoomPrefix) && p.sees(u, o)
	}

	return can, nil
}

// Reach is what a program can tell a user about whom they can share with.
type Reach struct {
	Sharing, Delegates bool
	// Domains are those of the people whom they can find, nil for all.
	Domains []string
}

// Reach says with whom the user can share.
func (s *Service) Reach(ctx context.Context, u *User) (*Reach, error) {
	p, err := s.reach(ctx, u.Tenant, u.Name)
	if err != nil || !p.shares(u.Name) {
		return &Reach{Domains: []string{}}, err
	}

	out, others := &Reach{Sharing: true, Delegates: p.mayAppoint(u.Name)}, p.rule(u.Name).Others
	if p.whole(u.Name) {
		return out, nil
	}

	out.Domains = []string{}
	if own := DomainOf(u.Name); own != "" {
		out.Domains = append(out.Domains, own)
	}

	names := make([]string, len(others))
	for i, d := range others {
		names[i] = "@" + d
	}

	if p, err = s.reach(ctx, u.Tenant, append(names, u.Name)...); err != nil {
		return nil, err
	}

	for i, d := range others {
		if !slices.Contains(out.Domains, d) && p.finds(u.Name, names[i]) {
			out.Domains = append(out.Domains, d)
		}
	}

	slices.Sort(out.Domains)

	return out, nil
}

// The limits of a rule.
const (
	maxDomain = 253
	maxOthers = 1000
)

// isDomain checks a domain in the form of domainForm.
func isDomain(d string) bool {
	return d != "" && len(d) <= maxDomain && !strings.ContainsFunc(d, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '.' && r != '-' && r != '_'
	})
}

// PutPeopleRule sets what the people of a domain can do. It refuses what the
// configuration does not permit.
func (s *Service) PutPeopleRule(ctx context.Context, t *Tenant, r *store.PeopleRule) error {
	if err := formRule(r); err != nil {
		return err
	}

	switch {
	case r.Delegates && !r.Sharing:
		return invalid("delegates", "delegates need sharing")
	case r.Sharing && t.People.Sharing == Nobody, r.Delegates && !t.People.Delegates, len(r.Others) > 0 && t.People.Sharing != WholeTenant:
		return &Refusal{Kind: ErrForbidden, Text: "the configuration of the tenant does not permit this (people)"}
	}

	return s.Store.PutPeopleRule(ctx, t.Name, r)
}

// formRule checks the domains of a rule and brings them into their form.
func formRule(r *store.PeopleRule) error {
	if len(r.Others) > maxOthers {
		return &Refusal{Kind: ErrTooMany, Property: "others"}
	}

	if r.Domain != "" {
		if r.Domain = domainForm(r.Domain); !isDomain(r.Domain) {
			return invalid("domain", "this is no domain")
		}
	}

	others := make([]string, 0, len(r.Others))

	for _, d := range r.Others {
		if d != store.AllDomains {
			d = domainForm(d)
		}

		if d != store.AllDomains && !isDomain(d) {
			return invalid("others", "this is no domain")
		}

		if d != r.Domain {
			others = append(others, d)
		}
	}

	slices.Sort(others)
	r.Others = slices.Compact(others)

	return nil
}

// DeletePeopleRule ends a rule. The one for all others counts instead.
func (s *Service) DeletePeopleRule(ctx context.Context, t *Tenant, domain string) error {
	err := s.Store.DeletePeopleRule(ctx, t.Name, domainForm(domain))
	if errors.Is(err, store.ErrNotFound) {
		return &Refusal{Kind: ErrNotFound}
	}

	return err
}
