// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	"github.com/croessner/syncbinder/internal/store"
)

// A calendar elsewhere to which a person subscribes lies in an account of its
// own, which is shared with that person for reading. So its events never meet
// those of the person, even with the same UID, and the rights, the colors and
// the alerts are those of any calendar of somebody else. The package feeds reads
// it.

// Feeds returns what the user subscribes to.
func (s *Service) Feeds(ctx context.Context, u *User) ([]*store.Feed, error) {
	return s.Store.Feeds(ctx, u.Tenant.Name, u.Account)
}

// AddFeed subscribes the user to a calendar elsewhere, still empty. data are the
// properties of the calendar, most is how many they may have.
func (s *Service) AddFeed(ctx context.Context, u *User, url string, data Object, most int) (*store.Feed, error) {
	name, _ := data["name"].(string)

	a, err := s.Store.PutPlace(ctx, u.Tenant.Name, &store.Account{Person: store.Person{Subject: feedID + rand.Text(), Name: name, Display: name}, Kind: store.Subscribed})
	if err != nil {
		return nil, err
	}

	f := &store.Feed{Account: a.ID, ID: a.Subject, Owner: u.Account, URL: url, Created: s.Now().UTC().Truncate(time.Second)}

	err = s.Write(ctx, FeedUser(u.Tenant, a), func(w *Writer) error {
		c, err := w.AddCollection(ctx, store.Calendar, "default", data)
		if err != nil {
			return err
		}

		f.Calendar = c.ID

		return w.Share(ctx, c, map[string]Rights{store.PersonPrefix + u.Subject: MayReadFreeBusy | MayReadItems})
	})
	if err == nil {
		err = s.Write(ctx, u, func(w *Writer) error {
			added, err := w.c.AddFeed(ctx, a.ID, url, f.Created, most)
			if err == nil && !added {
				err = &Refusal{Kind: ErrTooMany}
			}

			w.c.Tell()

			return err
		})
	}

	if err != nil {
		return nil, errors.Join(err, s.Store.DeleteAccount(context.WithoutCancel(ctx), a))
	}

	return f, nil
}

// FeedUser writes in the account of a calendar elsewhere.
func FeedUser(t *Tenant, a *store.Account) *User { return ownerOf(t, a) }

// DropFeed ends a subscription.
func (s *Service) DropFeed(ctx context.Context, t *Tenant, f *store.Feed) error {
	if err := s.Store.DeleteAccount(ctx, &store.Account{Person: store.Person{Subject: f.ID}, Tenant: t.Name, ID: f.Account, Kind: store.Subscribed}); err != nil {
		return err
	}

	return s.Store.Change(ctx, t.Name, f.Owner, func(c *store.Change) error {
		c.Tell()

		return nil
	})
}
