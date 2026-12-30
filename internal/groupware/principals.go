// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/store"
)

// Directory finds a person by exactly their name for a user, nil if there is
// nobody.
type Directory func(ctx context.Context, u *User, name string) (*store.Person, error)

// Nobody can find out by trying who has an account.
const (
	maxMisses  = 30
	missPeriod = time.Minute
)

type misses struct {
	since time.Time
	n     int
}

// mayMiss refuses somebody who asked for too much that does not exist.
func (s *Service) mayMiss(u *User) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if m := s.missed[u.Tenant.Name+"\x00"+u.Subject]; m != nil && s.Now().Sub(m.since) < missPeriod && m.n >= maxMisses {
		return &Refusal{Kind: ErrTooMany, Text: "too many principals that do not exist, try again later"}
	}

	return nil
}

func (s *Service) miss(u *User, n int) {
	if n <= 0 {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.Now()
	for key, m := range s.missed {
		if now.Sub(m.since) >= missPeriod {
			delete(s.missed, key)
		}
	}

	key := u.Tenant.Name + "\x00" + u.Subject
	if s.missed[key] == nil {
		s.missed[key] = &misses{since: now}
	}

	s.missed[key].n += n
}

// Around returns the principals that a user has to do with: themselves, their
// groups, and those with whom they share something in either direction.
func (s *Service) Around(ctx context.Context, u *User) ([]store.Principal, error) {
	own, err := s.Store.Principals(ctx, u.Tenant.Name, u.Grantees())
	if err != nil {
		return nil, err
	}

	// Nobody can share with everybody, so it would only be in the way.
	own = slices.DeleteFunc(own, func(p store.Principal) bool { return p.ID == store.Everybody })

	near, err := s.Store.Around(ctx, u.Tenant.Name, u.own(), u.Grantees())
	if err != nil {
		return nil, err
	}

	// Whom somebody chose they can take away again, whatever the rules say now.
	var others, giving []store.Principal

	for _, p := range near {
		if p.Chosen {
			others = append(others, p.Principal)
		} else {
			giving = append(giving, p.Principal)
		}
	}

	giving, err = s.seen(ctx, u, giving)

	for _, p := range append(others, giving...) {
		if !slices.ContainsFunc(own, func(o store.Principal) bool { return o.ID == p.ID }) {
			own = append(own, p)
		}
	}

	return own, err
}

// Principals returns the principals with these IDs. What is not around the
// user counts as a guess.
func (s *Service) Principals(ctx context.Context, u *User, ids []string) ([]store.Principal, error) {
	around, err := s.Around(ctx, u)
	if err != nil {
		return nil, err
	}

	var (
		found []store.Principal
		rest  []string
	)

	for _, id := range ids {
		if at := slices.IndexFunc(around, func(p store.Principal) bool { return p.ID == id }); at >= 0 {
			found = append(found, around[at])
		} else {
			rest = append(rest, id)
		}
	}

	if len(rest) == 0 {
		return found, nil
	}

	if err := s.mayMiss(u); err != nil {
		return nil, err
	}

	others, err := s.Store.Principals(ctx, u.Tenant.Name, rest)
	if err != nil {
		return nil, err
	}

	// Whom the rules do not let them find is not there, for all that they hear.
	others, err = s.seen(ctx, u, others)
	s.miss(u, len(rest)-len(others))

	return append(found, others...), err
}

// Named returns the principals with exactly this name or calendar address.
func (s *Service) Named(ctx context.Context, u *User, name string) ([]store.Principal, error) {
	if len(name) > 7 && strings.EqualFold(name[:7], "mailto:") {
		name = name[7:]
	}

	if name = strings.TrimSpace(name); name == "" || len(name) > 255 {
		return nil, nil
	}

	if err := s.mayMiss(u); err != nil {
		return nil, err
	}

	found, err := s.Store.PrincipalsNamed(ctx, u.Tenant.Name, name)
	if err != nil {
		return nil, err
	}

	if found, err = s.seen(ctx, u, found); err != nil {
		return nil, err
	}

	if slices.ContainsFunc(found, func(p store.Principal) bool { return strings.HasPrefix(p.ID, store.RoomPrefix) }) {
		return found, nil
	}

	// A name can pass to somebody else, and only the directory hears of it.
	if u.Tenant.Directory != nil {
		found = slices.DeleteFunc(found, func(p store.Principal) bool { return strings.HasPrefix(p.ID, store.PersonPrefix) })

		one, err := s.lookUp(ctx, u, name)
		if err != nil {
			return nil, err
		}

		found = append(found, one...)
	}

	if len(found) == 0 {
		s.miss(u, 1)
	}

	return found, nil
}

// lookUp asks the directory for a person whom the user may find.
func (s *Service) lookUp(ctx context.Context, u *User, name string) ([]store.Principal, error) {
	// Nobody is asked for whom the user could not find: that would take longer
	// for those who exist.
	if p, err := s.reach(ctx, u.Tenant, u.Name, name); err != nil || !u.isNamed(name) && (!p.shares(u.Name) || DomainOf(name) != "" && !p.finds(u.Name, name)) {
		return nil, err
	}

	person, err := u.Tenant.Directory(ctx, u, name)
	if err != nil || person == nil {
		return nil, err
	}

	one, err := s.seen(ctx, u, []store.Principal{{ID: store.PersonPrefix + person.Subject, Name: person.Name, Display: person.Display}})
	if err != nil || len(one) == 0 {
		return nil, err
	}

	return one, s.Store.PutPrincipals(ctx, u.Tenant.Name, one...)
}

func (u *User) isNamed(name string) bool { return strings.EqualFold(u.Name, name) }

// own is the account that belongs to the user.
func (u *User) own() int64 {
	if u.Host != nil {
		return u.home
	}

	return u.Account
}

// OwnerAddresses are the calendar addresses of the person whose account is
// read or changed.
func (u *User) OwnerAddresses() []string {
	if u.Host != nil {
		return AddressesOf(u.Host.Name)
	}

	return u.Addresses()
}
