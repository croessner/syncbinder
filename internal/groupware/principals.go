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

	others, err := s.Store.Around(ctx, u.Tenant.Name, u.own(), u.Grantees())

	for _, p := range others {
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

	if slices.ContainsFunc(found, func(p store.Principal) bool { return strings.HasPrefix(p.ID, store.RoomPrefix) }) {
		return found, nil
	}

	// A name can pass to somebody else, and only the directory hears of it.
	if u.Tenant.Directory != nil {
		found = slices.DeleteFunc(found, func(p store.Principal) bool { return strings.HasPrefix(p.ID, store.PersonPrefix) })

		person, err := u.Tenant.Directory(ctx, u, name)
		if err != nil {
			return nil, err
		}

		if person != nil {
			p := store.Principal{ID: store.PersonPrefix + person.Subject, Name: person.Name, Display: person.Display}
			found = append(found, p)

			return found, s.Store.PutPrincipals(ctx, u.Tenant.Name, p)
		}
	}

	if len(found) == 0 {
		s.miss(u, 1)
	}

	return found, nil
}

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
