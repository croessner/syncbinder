// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package admin

import (
	"cmp"
	"context"
	"crypto/rand"
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
)

// Room is a room or a piece of equipment that events can book.
type Room struct {
	Address     string `json:"address"`
	Subject     string `json:"subject"` // of its account
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Description string `json:"description,omitzero"`
	TimeZone    string `json:"time_zone,omitzero"`
}

func showRoom(a *store.Account) Room {
	return Room{a.Name, a.Subject, accountKinds[a.Kind], a.Display, a.About, a.TimeZone}
}

// NewRoom is what a room is created or changed with. What is not said stays as
// it is.
type NewRoom struct {
	Subject     string  `json:"subject"` // of a room from a backup
	Kind        string  `json:"kind"`
	Name        string  `json:"name"`
	Description *string `json:"description"`
	TimeZone    *string `json:"time_zone"`
}

func (a *Admin) rooms(ctx context.Context, tenant string) (*groupware.Tenant, []*store.Account, error) {
	t, err := a.tenant(tenant)
	if err != nil {
		return nil, nil, err
	}

	all, err := a.Service.Store.Places(ctx, t.Name)

	return t, slices.DeleteFunc(all, func(one *store.Account) bool { return !one.Kind.Bookable() }), err
}

// ListRooms returns the rooms and the equipment of a tenant by address.
func (a *Admin) ListRooms(ctx context.Context, tenant string) (*List[Room], error) {
	_, all, err := a.rooms(ctx, tenant)
	out := &List[Room]{Items: []Room{}}

	for _, one := range all {
		out.Items = append(out.Items, showRoom(one))
	}

	return out, err
}

func at(all []*store.Account, address string) *store.Account {
	i := slices.IndexFunc(all, func(one *store.Account) bool { return strings.EqualFold(one.Name, address) })
	if i < 0 {
		return nil
	}

	return all[i]
}

// PutRoom creates or changes a room.
func (a *Admin) PutRoom(ctx context.Context, tenant, address string, n NewRoom) (*Room, error) {
	t, all, err := a.rooms(ctx, tenant)
	if err != nil {
		return nil, err
	}

	was := at(all, address)
	if was == nil {
		was = &store.Account{Person: store.Person{Subject: "room_" + strings.ToLower(rand.Text())}, Kind: store.Room}
	}

	p := groupware.Place{
		Subject: cmp.Or(n.Subject, was.Subject), Kind: was.Kind, Address: cmp.Or(was.Name, address), Name: cmp.Or(n.Name, was.Display), About: was.About, TimeZone: was.TimeZone,
	}

	if n.Kind != "" {
		p.Kind = store.Human // which is refused

		for k, name := range accountKinds {
			if name == n.Kind {
				p.Kind = k
			}
		}
	}

	if n.Description != nil {
		p.About = *n.Description
	}

	if n.TimeZone != nil {
		p.TimeZone = *n.TimeZone
	}

	if err := a.Service.PutPlace(ctx, t, p); err != nil {
		return nil, err
	}

	found, err := a.Service.Store.Find(ctx, t.Name, p.Subject)
	if err != nil {
		return nil, err
	}

	r := showRoom(found)

	return &r, nil
}

// DeleteRoom deletes a room with its bookings. The events stay with their
// organizers.
func (a *Admin) DeleteRoom(ctx context.Context, tenant, address string) error {
	_, all, err := a.rooms(ctx, tenant)
	if err != nil {
		return err
	}

	found := at(all, address)
	if found == nil {
		return missing("room")
	}

	return a.Service.Store.DeleteAccount(ctx, found)
}
