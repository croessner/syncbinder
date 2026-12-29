// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"slices"
	"time"

	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// How busy somebody is (draft-ietf-jmap-calendars, section 2.2).
const (
	Confirmed   = "confirmed"
	Unavailable = "unavailable"
	Tentative   = "tentative"
)

// Slot is a time in which the owner of an account is busy.
type Slot struct {
	Start, End time.Time
	Status     string
	// Item is the event as the user sees it, and Occurrence says which one of
	// a series it is. Without a right to see it, or if nobody asked, it is nil.
	Item       *store.Item
	Occurrence string
}

// Available returns when the owner of the account is busy.
func (r *Reader) Available(ctx context.Context, from, to time.Time, details bool) ([]*Slot, error) {
	calendars, err := r.whole.Collections(ctx, store.Calendar)
	if err != nil {
		return nil, err
	}

	a := &agenda{r: r, from: from, to: to, details: details, calendars: calendars, attending: map[string]bool{}, left: r.User.Tenant.Limits.Occurrences}

	for _, c := range calendars {
		if include := c.Data[availability]; r.Rights(c)&MayReadFreeBusy != 0 && c.Data["isSubscribed"] != false && include != "none" {
			a.attending[c.ID] = include == "attending"
		}
	}

	if len(a.attending) == 0 {
		return nil, nil
	}

	if err := r.whole.Each(ctx, store.Event, store.Range{From: from, To: to, Collections: jsobj.SortedKeys(a.attending)}, a.add); err != nil {
		return nil, err
	}

	if err := r.seeSlots(ctx, a.events); err != nil {
		return nil, err
	}

	all := append(a.events, merge(a.hidden)...)
	slices.SortStableFunc(all, func(a, b *Slot) int { return a.Start.Compare(b.Start) })

	return all, nil
}

// agenda collects the times of an account.
type agenda struct {
	r              *Reader
	from, to       time.Time
	details        bool
	calendars      []*store.Collection
	attending      map[string]bool // of the calendars that count, by ID, whether only attended events do
	left           int
	events, hidden []*Slot
}

func (a *agenda) add(items []*store.Item) error {
	for _, i := range items {
		if i.Secret && !a.r.IsOwner() {
			continue
		}

		// The event counts once, whatever number of calendars it is in.
		attending := !slices.ContainsFunc(i.In, func(id string) bool {
			only, counts := a.attending[id]

			return counts && !only
		})

		loc := a.r.Location(slices.DeleteFunc(slices.Clone(a.calendars), func(c *store.Collection) bool { return !slices.Contains(i.In, c.ID) }))

		found, err := a.r.slots(i, a.from, a.to, loc, attending, a.left)
		if err != nil {
			return err
		}

		a.left -= len(found)

		show := a.details && !i.Private && slices.ContainsFunc(i.In, func(id string) bool { return a.r.IsOwner() || a.r.rights[id]&MayReadItems != 0 })

		for _, s := range found {
			if s.Item = i; show {
				a.events = append(a.events, s)
			} else {
				a.hidden = append(a.hidden, s)
			}
		}
	}

	return nil
}

func (r *Reader) seeSlots(ctx context.Context, all []*Slot) error {
	items := map[string]*store.Item{}

	for _, s := range all {
		if items[s.Item.ID] == nil {
			seen, err := r.see(ctx, []*store.Item{s.Item}, nil)
			if err != nil {
				return err
			}

			items[s.Item.ID] = seen[0]
		}

		s.Item = items[s.Item.ID]
	}

	return nil
}

// slots returns when an event makes the owner busy.
func (r *Reader) slots(i *store.Item, from, to time.Time, loc *time.Location, attending bool, limit int) ([]*Slot, error) {
	s, err := jscal.Open(i.Data, r.Rules, loc)
	if err != nil {
		return nil, err
	}

	found, err := s.Between(from, to, limit, func(o jscal.Occurrence) bool {
		return o.Start.Before(to) && o.End.After(from) && o.End.After(o.Start) && r.busy(o.Event, attending) != ""
	})

	all := make([]*Slot, len(found))
	for n, o := range found {
		if all[n] = (&Slot{Start: o.Start, End: o.End, Status: r.busy(o.Event, attending)}); s.Recurs() {
			all[n].Occurrence = o.ID
		}
	}

	return all, err
}

// busy says how busy an event makes the owner, empty if not at all.
func (r *Reader) busy(o Object, attending bool) string {
	if o["freeBusyStatus"] == "free" || o["status"] == "cancelled" {
		return ""
	}

	part, owner := r.participation(o)

	switch part {
	case "accepted", Tentative:
	case "declined", "delegated":
		return ""
	default:
		if attending {
			return ""
		}
	}

	return howBusy(o, part, owner)
}

func howBusy(o Object, part string, owner bool) string {
	confirmed := o["status"] == nil || o["status"] == Confirmed

	switch {
	case confirmed && (part == "" || part == "accepted" || owner && part == "needs-action"):
		return Confirmed
	case o["status"] == Tentative || part == Tentative:
		return Tentative
	}

	return Unavailable
}

// participation is the status of the owner of the account in an event, empty
// if they are no participant.
func (r *Reader) participation(o Object) (status string, owner bool) {
	for _, id := range jsobj.Keys(o["participants"]) {
		p := jsobj.Inner(o["participants"], id)
		if !has(r.OwnerAddresses(), jsobj.Text(p, "calendarAddress")) {
			continue
		}

		if owner = p["isOwner"] == true; p["participationStatus"] != nil {
			status = jsobj.Text(p, "participationStatus")
		} else {
			status = "needs-action"
		}
	}

	return status, owner
}

// merge joins what overlaps, so that every moment has one status.
func merge(all []*Slot) (merged []*Slot) {
	var times []time.Time
	for _, s := range all {
		times = append(times, s.Start, s.End)
	}

	slices.SortFunc(times, time.Time.Compare)
	times = slices.CompactFunc(times, time.Time.Equal)

	slices.SortFunc(all, func(a, b *Slot) int { return a.Start.Compare(b.Start) })

	var (
		open []*Slot
		next int
	)

	for n := 1; n < len(times); n++ {
		from, to := times[n-1], times[n]

		open = slices.DeleteFunc(open, func(s *Slot) bool { return !s.End.After(from) })
		for ; next < len(all) && !all[next].Start.After(from); next++ {
			open = append(open, all[next])
		}

		status := ""

		for _, one := range []string{Confirmed, Unavailable, Tentative} {
			if status == "" && slices.ContainsFunc(open, func(s *Slot) bool { return s.Status == one }) {
				status = one
			}
		}

		if status == "" {
			continue
		}

		if last := len(merged) - 1; last >= 0 && merged[last].Status == status && merged[last].End.Equal(from) {
			merged[last].End = to
		} else {
			merged = append(merged, &Slot{Start: from, End: to, Status: status})
		}
	}

	return merged
}
