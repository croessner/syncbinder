// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// ErrCalculate is a series that takes too much work to calculate, or a period
// with too many occurrences.
var ErrCalculate = jscal.ErrCalculate

// Period is a time in which somebody is busy.
type Period struct {
	Start, End time.Time
	Tentative  bool
	Item       *store.Item
	Event      Object // as it is at this time
}

// Busy returns when the events of a calendar make the user busy, in the order
// of their start. Events without a time zone lie in that of the calendar.
func (r *Reader) Busy(ctx context.Context, c *store.Collection, from, to time.Time) ([]Period, error) {
	var (
		all  []Period
		loc  = r.Location([]*store.Collection{c})
		left = r.User.Tenant.Limits.Occurrences
	)

	if r.Rights(c)&MayReadFreeBusy == 0 {
		return nil, errRights
	}

	each := func(i *store.Item) error {
		if i.Secret && !r.IsOwner() {
			return nil
		}

		s, err := jscal.Open(i.Data, r.Rules, loc)
		if err != nil {
			return err
		}

		found, err := s.Between(from, to, left, func(o jscal.Occurrence) bool {
			return o.Start.Before(to) && o.End.After(from) && o.End.After(o.Start) && o.Event["freeBusyStatus"] != "free" && o.Event["status"] != "cancelled"
		})
		if err != nil {
			return err
		}

		left -= len(found)

		for _, o := range found {
			all = append(all, Period{Start: o.Start, End: o.End, Tentative: o.Event["status"] == "tentative", Item: i, Event: o.Event})
		}

		return nil
	}

	if err := r.whole.Each(ctx, store.Event, store.Range{From: from, To: to, Collections: []string{c.ID}}, func(some []*store.Item) error {
		for _, i := range some {
			if err := each(i); err != nil {
				return err
			}
		}

		return nil
	}); err != nil {
		return nil, err
	}

	slices.SortStableFunc(all, func(a, b Period) int { return a.Start.Compare(b.Start) })

	return all, nil
}

// Renew moves an account to the active version of the time zone rules. The
// resources of DAV whose zones differ get new ETags.
func (s *Service) Renew(ctx context.Context, a *store.Account) error {
	err := s.Store.Change(ctx, a.Tenant, a.ID, func(c *store.Change) error {
		version, err := c.ActiveZones(ctx)
		if err != nil || version == c.Zones {
			return err
		}

		before, err1 := s.zonesFrom(ctx, c.ZoneRules, c.Zones)
		after, err2 := s.zonesFrom(ctx, c.ZoneRules, version)

		if err := errors.Join(err1, err2); err != nil {
			return err
		}

		differs := map[string]bool{}
		differ := func(name string) bool { return caltime.Differ(name, before, after) }

		if err := errors.Join(renew(ctx, c, store.Calendar, differs, differ), renew(ctx, c, store.TaskList, differs, differ)); err != nil {
			return err
		}

		c.Zones = version

		return nil
	})
	if err != nil {
		return err
	}

	return s.Store.StirClocks(ctx, a.Tenant, []int64{a.ID}) // the alerts may ring at other times
}

// renew gives the resources in the collections of a kind new ETags if their
// zones differ. differs collects what differ found out.
func renew(ctx context.Context, c *store.Change, k store.Kind, differs map[string]bool, differ func(string) bool) error {
	items, err := c.ItemsIn(ctx, k.Of(), store.Range{})
	if err != nil {
		return err
	}

	done := map[string]bool{}

	for _, i := range items {
		zones := map[string]bool{}
		zonesOf(i.Data, zones)

		for name := range zones {
			if _, known := differs[name]; !known {
				differs[name] = differ(name)
			}
		}

		if done[i.UID] || !slices.ContainsFunc(jsobj.SortedKeys(zones), func(name string) bool { return differs[name] }) {
			continue
		}

		done[i.UID] = true

		entries, err := c.EntriesWith(ctx, k, i.UID)
		if err != nil {
			return err
		}

		for _, e := range entries {
			e.Minor = true
			if err := c.PutEntry(ctx, k.Of(), e, e.Secret()); err != nil {
				return err
			}
		}
	}

	return nil
}

// RenewAll moves some of the accounts that are behind to the active version. It
// returns how many it moved.
func (s *Service) RenewAll(ctx context.Context, limit int) (int, error) {
	behind, err := s.Store.Behind(ctx, limit)
	if err != nil {
		return 0, err
	}

	for n, a := range behind {
		if err := s.Renew(ctx, a); err != nil && !errors.Is(err, store.ErrNotFound) {
			return n, err
		}
	}

	return len(behind), nil
}
