// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package login

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/config"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/imip"
	"github.com/croessner/syncbinder/internal/nauthilus"
)

const (
	// listTime is how long the list of all accounts may take.
	listTime = 2 * time.Minute
	// tries is how often one person is asked for before all is given up.
	tries = 3
)

// People returns everybody whom Nauthilus lists. It fails if one of them cannot
// be asked for, so that nobody seems to be gone who is not.
func (k *Checker) People(ctx context.Context, names config.DirectoryAttributes) ([]groupware.Contact, error) {
	accounts, err := k.accounts(ctx)
	if err != nil {
		return nil, err
	}

	people := make([]groupware.Contact, 0, len(accounts))
	seen := map[string]bool{}
	unknown := 0

	for _, account := range accounts {
		v, attributes, err := k.person(ctx, account)
		if err != nil {
			return nil, err
		}

		if v.Result != nauthilus.OK {
			unknown++ // gone in the meantime, or without an identifier

			continue
		}

		if seen[v.UniqueID] {
			continue // a second name
		}

		seen[v.UniqueID] = true
		people = append(people, contact(v, attributes, names))
	}

	// Such a list says more about the login server than about the people.
	if unknown > len(accounts)/2 {
		return nil, fmt.Errorf("the login server lists %d accounts and does not know %d of them", len(accounts), unknown)
	}

	return people, nil
}

func (k *Checker) facts() nauthilus.Facts {
	return nauthilus.Facts{Protocol: names[config.JMAP], Method: "plain", SessionID: rand.Text()}
}

func (k *Checker) accounts(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, listTime)
	defer cancel()

	all, v := k.password.Accounts(ctx, k.facts())

	switch {
	case v.Result != nauthilus.OK:
		return nil, fmt.Errorf("the accounts cannot be listed: %s", v.Cause)
	case len(all) == 0:
		return nil, errors.New("the login server lists no accounts")
	}

	return all, nil
}

func (k *Checker) person(ctx context.Context, account string) (v nauthilus.Verdict, attributes map[string][]string, err error) {
	for n := range tries {
		one, cancel := context.WithTimeout(ctx, k.settings.Timeout.Std())
		v, attributes = k.password.Person(one, account, k.facts())

		cancel()

		// An answer without an identifier is one too: it is no person.
		if v.Result != nauthilus.Unavailable || v.Cause == nauthilus.CauseNoUniqueID || v.Cause == nauthilus.CauseContract {
			return v, attributes, nil
		}

		if n == tries-1 {
			break
		}

		select {
		case <-ctx.Done():
			return v, nil, ctx.Err()
		case <-time.After(time.Duration(n) * retryPause):
		}
	}

	return v, nil, fmt.Errorf("a person cannot be asked for: %s", v.Cause)
}

// retryPause is the pause after the second try.
const retryPause = 5 * time.Second

func contact(v nauthilus.Verdict, attributes map[string][]string, names config.DirectoryAttributes) groupware.Contact {
	all := func(name string) (some []string) {
		if name == "" {
			return nil
		}

		for _, s := range attributes[name] {
			if s = strings.TrimSpace(s); s != "" {
				some = append(some, s)
			}
		}

		return some
	}
	first := func(name string) string {
		if some := all(name); len(some) > 0 {
			return some[0]
		}

		return ""
	}

	c := groupware.Contact{
		Subject: v.UniqueID, Account: v.Account, Name: v.DisplayName, Given: first(names.GivenName), Surname: first(names.Surname), Phones: sorted(all(names.Phone)), Mobiles: sorted(all(names.Mobile)),
		Organization: first(names.Organization), Department: first(names.Department), Title: first(names.Title),
	}

	if c.Name == "" {
		c.Name = strings.TrimSpace(c.Given + " " + c.Surname)
	}

	mails := all(names.Mail)
	if len(mails) == 0 {
		mails = []string{v.Account}
	}

	for _, m := range mails {
		if at, err := imip.Address(m); err == nil {
			c.Mails = append(c.Mails, at)
		}
	}

	// A directory gives several values in any order. The address that is the name
	// of the account comes first.
	c.Mails = sorted(c.Mails)
	if i := slices.IndexFunc(c.Mails, func(m string) bool { return strings.EqualFold(m, v.Account) }); i > 0 {
		c.Mails = slices.Insert(slices.Delete(c.Mails, i, i+1), 0, v.Account)
	}

	return c
}

func sorted(all []string) []string {
	slices.Sort(all)

	return slices.Compact(all)
}
