// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package feeds

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/croessner/syncbinder/internal/davserver"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
)

const (
	// look is the pause before looking again whether something is due.
	look = 30 * time.Second
	// lease is how long nobody else takes up a calendar that somebody reads.
	lease = 15 * time.Minute
	// lostAge is how old an account without a subscription is before it goes.
	lostAge = time.Hour
	// longest is the longest pause after failures, unless all are longer.
	longest = 24 * time.Hour
	// writeTime bounds how long a new subscription waits for its events. The
	// rest comes later.
	writeTime = 45 * time.Second
	workers   = 2
)

// Keeper looks after the calendars that the people of a tenant subscribe to.
type Keeper struct {
	Service *groupware.Service
	Files   davserver.Files
	Tenant  *groupware.Tenant
	Client  *Client // nil if nobody can subscribe
	// Most is how many one person may have.
	Most    int
	Refresh time.Duration
	Log     *slog.Logger
	// Count is told what became of each attempt; it may be nil.
	Count func(result string)
}

// Run reads what is due until ctx ends.
func (k *Keeper) Run(ctx context.Context) error {
	g := errgroup.Group{}

	for range workers {
		g.Go(func() error {
			for {
				if err := k.round(ctx); err != nil && ctx.Err() == nil {
					k.Log.Warn("subscribed calendars not read", "error", err)
				}

				select {
				case <-ctx.Done():
					return nil
				case <-time.After(look):
				}
			}
		})
	}

	return g.Wait()
}

// round does everything that is due.
func (k *Keeper) round(ctx context.Context) error {
	lost, err := k.Service.Store.LostFeeds(ctx, k.Tenant.Name, lostAge)
	if err != nil {
		return err
	}

	for _, a := range lost {
		if err := k.Service.Store.DeleteAccount(ctx, a); err != nil {
			return err
		}
	}

	for k.Client != nil {
		f, err := k.Service.Store.ClaimFeed(ctx, k.Tenant.Name, lease)
		if err != nil || f == nil {
			return err
		}

		if err := k.renew(ctx, f); err != nil {
			return err
		}
	}

	return nil
}

// renew reads one calendar again.
func (k *Keeper) renew(ctx context.Context, f *store.Feed) error {
	unwanted, err := k.Service.Store.Unwanted(ctx, k.Tenant.Name, f)
	if err != nil {
		return err
	} else if unwanted {
		return k.Service.DropFeed(ctx, k.Tenant, f)
	}

	a, err := k.Client.fetch(ctx, f.URL, f.ETag, f.Modified)
	if err != nil {
		if ctx.Err() != nil {
			return nil // the server ends, not the calendar
		}

		return k.failed(ctx, f, err)
	}

	return k.take(ctx, f, a)
}

func (k *Keeper) failed(ctx context.Context, f *store.Feed, err error) error {
	why := Failed
	_ = errors.As(err, &why)

	k.count(string(why))
	k.Log.Info("subscribed calendar not read", "subscription", f.ID, "cause", string(why), "failures", f.Failures+1)

	return k.Service.Store.FeedFailed(ctx, k.Tenant.Name, f, string(why), k.pause(f.Failures))
}

// pause is the time until the next attempt after some failures in a row.
func (k *Keeper) pause(before int) time.Duration {
	return min(k.Refresh<<min(before, 10), max(longest, k.Refresh))
}

// take makes the calendar here be like the one there. Only one at a time does
// that; who comes second leaves it.
func (k *Keeper) take(ctx context.Context, f *store.Feed, a *answer) error {
	_, err := k.Service.Store.Alone(ctx, k.Tenant.Name, f.ID, func() error {
		now, known, err := k.Service.Store.Feed(ctx, k.Tenant.Name, f.Account)
		if errors.Is(err, store.ErrNotFound) || err == nil && now.URL != f.URL {
			return nil // it ended or moved in the meantime
		} else if err != nil {
			return err
		}

		now.ETag, now.Modified = a.ETag, a.Modified

		var items map[string]string

		if a.File != nil {
			var n *davserver.Report

			items, n, err = k.Files.Mirror(ctx, groupware.FeedUser(k.Tenant, &store.Account{Person: store.Person{Subject: f.ID}, ID: f.Account}), now.Calendar, a.File, known)
			if err != nil {
				return fmt.Errorf("subscription %s: %w", f.ID, err)
			}

			if n.Added+n.Replaced+len(n.Refused) > 0 {
				k.Log.Info("subscribed calendar", "subscription", f.ID, "added", n.Added, "replaced", n.Replaced, "refused", len(n.Refused))
			}
		}

		k.count("ok")

		return k.Service.Store.FeedRead(ctx, k.Tenant.Name, now, items, k.Service.Now(), k.Refresh)
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil // likewise
	}

	return err
}

func (k *Keeper) count(result string) {
	if k.Count != nil {
		k.Count(result)
	}
}

// Subscribe reads a calendar and enters it for the user. Without a name it has
// the one that it gives itself.
func (k *Keeper) Subscribe(ctx context.Context, u *groupware.User, address string, data groupware.Object) (*store.Feed, error) {
	all, err := k.Service.Feeds(ctx, u)
	if err != nil {
		return nil, err
	} else if len(all) >= k.Most {
		return nil, &groupware.Refusal{Kind: groupware.ErrTooMany} // before anybody is asked
	}

	a, err := k.Client.fetch(ctx, address, "", "")
	if err != nil {
		return nil, err
	}

	if data["name"] == nil {
		data["name"] = nameOf(address, a.File)
	}

	f, err := k.Service.AddFeed(ctx, u, address, data, k.Most)
	if err != nil {
		return nil, err
	}

	return f, k.first(ctx, f, a)
}

// Move gives a subscription another address, or reads it at once if it is the
// same.
func (k *Keeper) Move(ctx context.Context, f *store.Feed, address string) error {
	a, err := k.Client.fetch(ctx, address, "", "")
	if err != nil {
		return err
	}

	if err := k.Service.Store.MoveFeed(ctx, k.Tenant.Name, f.Account, address); err != nil {
		return err
	}

	f.URL = address

	return k.first(ctx, f, a)
}

// first enters the events as far as time allows. What is missing then comes with
// the next round, for which the calendar is due.
func (k *Keeper) first(ctx context.Context, f *store.Feed, a *answer) error {
	some, cancel := context.WithTimeout(ctx, writeTime)
	defer cancel()

	err := k.take(some, f, a)
	if err != nil {
		k.Log.Info("subscribed calendar not complete yet", "subscription", f.ID, "error", err)
	}

	return ctx.Err()
}

func nameOf(address string, file *davserver.Foreign) string {
	if file.Name != "" {
		return file.Name
	}

	u, err := url.Parse(address)
	if err != nil {
		return address
	}

	return u.Hostname()
}
