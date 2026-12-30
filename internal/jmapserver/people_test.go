// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package jmapserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
)

// Without a rule nobody finds anybody, and what was shared before rests.
func TestPeopleRules(t *testing.T) {
	f := newFixture(t)
	acts := f.with(delegatesURI)

	session := func(want ...string) {
		t.Helper()

		const at = "accounts/max-1/accountCapabilities/https:~1~1syncbinder.de~1jmap~1"

		var s object
		if err := json.Unmarshal(f.do("GET", "/jmap/session", "").Body.Bytes(), &s); err != nil {
			t.Fatal(err)
		}

		for i := range want {
			want[i] = at + want[i]
		}

		(&result{f, s}).want(want...)
	}
	eva := f.as("eva", "Sales")
	f.as("tom")

	put := func(r store.PeopleRule) {
		t.Helper()

		if err := f.s.PutPeopleRule(t.Context(), f.u.Tenant, &r); err != nil {
			t.Fatal(err)
		}
	}

	eva.call("Principal/get", `{"accountId":"eva","ids":null}`).keep("g = list/1/id")
	f.call("Calendar/set", `{"create":{"c":{"name":"Team","shareWith":{"eva":{`+reading+`},"$g":{`+reading+`}}}}}`).want("notCreated = {}").keep("c = created/c/id")
	acts.call("DelegateSettings/set", `{"update":{"singleton":{"delegates":{"tom":{"mayReadPrivate":false}}}}}`).want("notUpdated = {}")
	eva.call("Calendar/get", `{"accountId":"max-1","ids":null}`).want(`list/0/name = "Team"`)

	session("sharing/mayShare = true", "sharing/domains = null", "delegates/maxDelegates = ?")
	put(store.PeopleRule{}) // for all: nothing
	session("sharing/mayShare = false", "sharing/domains = []", "delegates/maxDelegates = 0")

	eva.call("Calendar/get", `{"accountId":"max-1","ids":null}`).want(`type = "accountNotFound"`)
	f.call("Principal/query", `{"filter":{"email":"tom2@example.org"}}`).want("ids = []")
	f.call("Principal/get", `{"ids":["nobody"]}`).want(`notFound = ["nobody"]`)
	eva.call("Principal/query", `{"accountId":"eva","filter":{"email":"max@example.org"}}`).want("ids = []")
	eva.call("Principal/get", `{"accountId":"eva","ids":["max-1","tom"]}`).want("list = []", `notFound = ["max-1","tom"]`)
	eva.call("Calendar/set", `{"accountId":"eva","create":{"c":{"name":"X","shareWith":{"tom":{`+reading+`}}},"d":{"name":"Y","shareWith":{"$g":{`+reading+`}}}}}`).
		want(`notCreated/c/type = "forbidden"`, `notCreated/d/type = "forbidden"`)

	// Whom he chose he can still see and take away.
	f.call("Principal/get", `{"ids":["eva"]}`).want(`list/0/name = ?`, "list/0/capabilities/urn:ietf:params:jmap:calendars/mayShareWith = false")
	f.call("Calendar/set", `{"update":{"$c":{"shareWith/$g":null}}}`).want("notUpdated = {}")

	put(store.PeopleRule{Domain: "Example.org", Sharing: true})
	session("sharing/mayShare = true", `sharing/domains = ["example.org"]`, "delegates/maxDelegates = 0")

	eva.call("Calendar/get", `{"accountId":"max-1","ids":null}`).want(`list/0/name = "Team"`, "list/1 = -")
	f.as("tom").call("Calendar/get", `{"accountId":"max-1","ids":null}`).want(`type = "accountNotFound"`) // a delegate only
	eva.call("Principal/query", `{"accountId":"eva","filter":{"email":"tom@example.org"}}`).want(`ids = ["tom"]`)
	acts.call("DelegateSettings/set", `{"update":{"singleton":{"delegates":{"eva":{"mayReadPrivate":false}}}}}`).want(`notUpdated/singleton/type = "forbidden"`)

	put(store.PeopleRule{Domain: "example.org", Sharing: true, Delegates: true})
	f.as("tom").call("Calendar/get", `{"accountId":"max-1","ids":null}`).want(`list/1/name = ?`)

	// Somebody of another domain is as unknown as nobody, even for a login server
	// that knows them.
	f.u.Tenant.Directory = func(_ context.Context, _ *groupware.User, _ string) (*store.Person, error) {
		return &store.Person{Subject: "far", Name: "far@example.net", Display: "Far"}, nil
	}
	f.call("Principal/query", `{"filter":{"email":"far@example.net"}}`).want("ids = []")

	if all, err := f.s.Store.Principals(t.Context(), "t", []string{store.PersonPrefix + "far"}); err != nil || len(all) > 0 {
		t.Error("noted:", all, err)
	}

	put(store.PeopleRule{Domain: "example.org", Sharing: true, Others: []string{"example.net"}})
	f.call("Principal/query", `{"filter":{"email":"far@example.net"}}`).want("ids = []")
	put(store.PeopleRule{Domain: "example.net", Sharing: true, Others: []string{"EXAMPLE.org"}})
	session(`sharing/domains = ["example.net","example.org"]`)
	f.call("Principal/query", `{"filter":{"email":"far@example.net"}}`).want(`ids = ["far"]`)

	// The configuration is the limit.
	f.u.Tenant.People = groupware.People{Sharing: groupware.SameDomain}
	f.call("Principal/get", `{"ids":["far"]}`).want(`notFound = ["far"]`)

	for _, r := range []store.PeopleRule{{Sharing: true, Delegates: true}, {Sharing: true, Others: []string{"*"}}} {
		if err := f.s.PutPeopleRule(t.Context(), f.u.Tenant, &r); !errors.Is(err, groupware.ErrForbidden) {
			t.Error(r, err)
		}
	}

	f.u.Tenant.People = groupware.People{}

	eva.call("Calendar/get", `{"accountId":"max-1","ids":null}`).want(`type = "accountNotFound"`)

	for _, r := range []store.PeopleRule{{Domain: "a b"}, {Domain: "@x"}, {Others: []string{""}}, {Delegates: true}} {
		if err := f.s.PutPeopleRule(t.Context(), f.u.Tenant, &r); !errors.Is(err, groupware.ErrInvalid) {
			t.Error(r, err)
		}
	}

	if err := f.s.DeletePeopleRule(t.Context(), f.u.Tenant, "nowhere"); !errors.Is(err, groupware.ErrNotFound) {
		t.Error(err)
	}

	session("sharing/mayShare = false", "delegates/maxDelegates = 0")

	// Who acts for him can still be seen and dismissed, and does not come back.
	acts.call("DelegateSettings/get", `{"ids":null}`).want(`list/0/delegates = {"tom":{"mayReadPrivate":false}}`)
	acts.call("DelegateSettings/set", `{"update":{"singleton":{"delegates":{}}}}`).want("notUpdated = {}")
	acts.call("DelegateSettings/get", `{"ids":null}`).want("list/0/delegates = {}")
}

// Who may share a calendar of somebody else hears only of those whom they could
// find themselves, and changes nothing for others.
func TestSharesOutOfReach(t *testing.T) {
	f := newFixture(t)
	eva := f.as("eva")

	far := *f.u
	far.Subject, far.Name, far.DisplayName = "far", "far@example.net", "Far"

	if err := f.s.Open(t.Context(), &far, nil); err != nil {
		t.Fatal(err)
	}

	f.call("Calendar/set", `{"create":{"c":{"name":"Team","shareWith":{"eva":{`+writing+`,"mayShare":true},"far":{`+reading+`}}}}}`).want("notCreated = {}").keep("c = created/c/id")

	at := `{"accountId":"max-1",`
	eva.call("Calendar/get", at+`"ids":["$c"]}`).want("list/0/shareWith/far = ?")

	for _, r := range []store.PeopleRule{{Sharing: true}, {Domain: "example.org", Sharing: true}} {
		if err := f.s.PutPeopleRule(t.Context(), f.u.Tenant, &r); err != nil {
			t.Fatal(err)
		}
	}

	eva.call("Calendar/get", at+`"ids":["$c"]}`).want("list/0/shareWith/eva = ?", "list/0/shareWith/far = -")
	eva.call("Calendar/set", at+`"update":{"$c":{"shareWith/far":{`+writing+`}}}}`).want("notUpdated/$c = ?")
	eva.call("Calendar/set", at+`"update":{"$c":{"shareWith":{"eva":{`+writing+`,"mayShare":true}}}}}`).want("notUpdated = {}")
	f.call("Calendar/get", `{"ids":["$c"]}`).want("list/0/shareWith/far/mayReadItems = true", "list/0/shareWith/far/mayWriteAll = false")
}

// A rule goes for a domain in every form of its name.
func TestDomainForms(t *testing.T) {
	f := newFixture(t)

	u := *f.u
	u.Subject, u.Name = "ute", "ute@BÜRO.example."

	if err := f.s.Open(t.Context(), &u, nil); err != nil {
		t.Fatal(err)
	}

	r := &store.PeopleRule{Domain: "Büro.Example", Sharing: true, Others: []string{"example.org.", "EXAMPLE.org", "xn--bro-hoa.example"}}
	if err := f.s.PutPeopleRule(t.Context(), f.u.Tenant, r); err != nil {
		t.Fatal(err)
	}

	if r.Domain != "xn--bro-hoa.example" || len(r.Others) != 1 || r.Others[0] != "example.org" {
		t.Error(r)
	}

	if got, err := f.s.Reach(t.Context(), &u); err != nil || !got.Sharing || len(got.Domains) != 2 {
		t.Error(got, err)
	}

	many := make([]string, 1001)
	for i := range many {
		many[i] = "example.net"
	}

	for _, some := range []struct {
		others []string
		want   error
	}{{many, groupware.ErrTooMany}, {many[:1000], nil}, {[]string{strings.Repeat("a", 254)}, groupware.ErrInvalid}} {
		if err := f.s.PutPeopleRule(t.Context(), f.u.Tenant, &store.PeopleRule{Domain: "example.com", Sharing: true, Others: some.others}); !errors.Is(err, some.want) {
			t.Error(len(some.others), err)
		}
	}

	if err := f.s.DeletePeopleRule(t.Context(), f.u.Tenant, "BÜRO.example"); err != nil {
		t.Error(err)
	}
}
