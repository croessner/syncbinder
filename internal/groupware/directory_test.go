//go:build pgtest

// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
)

func TestDirectory(t *testing.T) {
	max := newFixture(t)

	var people []groupware.Contact
	for i := range 450 {
		people = append(people, groupware.Contact{Subject: fmt.Sprint("u", i), Account: fmt.Sprintf("p%d@example.org", i), Name: fmt.Sprint("Person ", i), Mails: []string{fmt.Sprintf("p%d@example.org", i)}})
	}

	people[0] = groupware.Contact{
		Subject: "u0", Account: "a", Name: "Dr. Eva Zimmer", Given: "Eva", Surname: "Zimmer", Mails: []string{"eva@example.org", "e@example.org"}, Phones: []string{"+49 30 1"}, Mobiles: []string{"+49 170 1"},
		Organization: "Example", Department: "Sales", Title: "Head",
	}

	put := func(name string, want groupware.Changed) {
		t.Helper()

		if n, err := max.s.PutDirectory(t.Context(), max.u.Tenant, name, people); err != nil || n != want {
			t.Errorf("%+v %v, not %+v", n, err, want)
		}
	}

	due := func(every time.Duration, want bool) {
		t.Helper()

		if got, err := max.s.DirectoryDue(t.Context(), max.u.Tenant, every); err != nil || got != want {
			t.Errorf("due %v %v", got, err)
		}
	}

	due(time.Hour, true)
	put("People", groupware.Changed{Written: 450})
	put("People", groupware.Changed{})
	due(time.Hour, false)

	if err := max.s.DirectoryFailed(t.Context(), max.u.Tenant, time.Hour, 0); err != nil {
		t.Fatal(err)
	}

	due(time.Hour, true)
	due(time.Hour, false)

	a, err := max.s.Store.Find(t.Context(), "t", "org_contacts")
	if err != nil {
		t.Fatal(err)
	}

	guest := &fixture{t, max.s, max.u.In(a)}
	before := guest.items(store.Contact)

	if len(before) != 450 {
		t.Fatal(len(before), "contacts")
	}

	// Only one at a time.
	if err := max.s.DirectoryAlone(t.Context(), max.u.Tenant, func() error {
		return max.s.DirectoryAlone(t.Context(), max.u.Tenant, func() error {
			t.Error("two at once")

			return nil
		})
	}); err != nil {
		t.Error(err)
	}

	again := false
	if err := max.s.DirectoryAlone(t.Context(), max.u.Tenant, func() error {
		again = true

		return nil
	}); err != nil || !again {
		t.Error("the lock stays", err)
	}

	// The names of the store come and go with the people.
	people = people[1:]
	people[0].Name = "Renamed"

	put("All", groupware.Changed{Written: 1, Removed: 1})

	if _, err := max.s.PutDirectory(t.Context(), max.u.Tenant, "All", nil); err == nil {
		t.Error("nobody is left, and that counts")
	}

	after := guest.items(store.Contact)
	if len(after) != 449 || guest.collections(store.AddressBook)[0].Data["name"] != "All" {
		t.Error(len(after), guest.collections(store.AddressBook)[0].Data)
	}

	// Everybody reads it, and nobody writes.
	i := *after[0]
	n := i
	n.Data = object{"@type": "Card", "version": "1.0", "uid": i.UID, "name": object{"full": "x"}}

	d := &groupware.Draft{Old: &i, New: &n}
	guest.apply(store.Contact, d)
	refused(t, d.Err, groupware.ErrForbidden)

	for range 2 {
		if err := max.s.RemoveDirectory(t.Context(), max.u.Tenant); err != nil {
			t.Fatal(err)
		}
	}

	if hosts, err := max.s.Hosts(t.Context(), max.u); err != nil || len(hosts) != 0 {
		t.Error(hosts, err)
	}
}
