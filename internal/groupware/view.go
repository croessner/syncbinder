// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// What somebody else than the owner sees of an account, and what of it is their
// own.

// personal are the properties of an event that each person has for themselves
// (draft-ietf-jmap-calendars, section 5.4).
var personal = []string{"keywords", "color", "freeBusyStatus", "useDefaultAlerts", "alerts"}

// basic are the properties of a private event that others see (section 5.7 of
// the draft, section 3.4.3 of JSCalendar).
var basic = []string{
	"@type", "version", "uid", "relatedTo", "prodId", "created", "updated", "sequence", "privacy", "isDraft", "start", "timeZone", "endTimeZone", "duration",
	"showWithoutTime", "status", "due", "estimatedDuration", "recurrenceId", "recurrenceIdTimeZone", "recurrenceRule", "recurrenceOverrides", "excluded",
}

const overrides = "recurrenceOverrides"

func isPersonal(pointer string) bool { return slices.Contains(personal, jsobj.Path(pointer)[0]) }

// split takes the personal properties out of an event. own has them, and those
// of single occurrences below recurrenceOverrides.
func split(o Object) (shared, own Object) {
	shared, own = maps.Clone(o), Object{}

	for name, v := range o {
		if isPersonal(name) {
			own[name] = v
			delete(shared, name)
		}
	}

	all, ok := o[overrides].(Object)
	if !ok {
		return shared, own
	}

	rest, mine := Object{}, Object{}

	for id, v := range all {
		patch, _ := v.(Object)
		left, taken := maps.Clone(patch), Object{}

		for pointer, v := range patch {
			if isPersonal(pointer) {
				taken[pointer] = v
				delete(left, pointer)
			}
		}

		rest[id] = left

		if len(taken) > 0 {
			mine[id] = taken
		}
	}

	shared[overrides] = rest
	if len(mine) > 0 {
		own[overrides] = mine
	}

	return shared, own
}

// regular tells which occurrences come from the rule of an event.
type regular struct {
	r *Reader
	o Object
	s *jscal.Series
}

func (g *regular) is(id string) bool {
	if g.o["recurrenceRule"] == nil {
		return false
	}

	if g.s == nil {
		s, err := jscal.Open(g.o, g.r.Rules, time.UTC)
		if err != nil {
			return false
		}

		g.s = s
	}

	l, err := caltime.ParseLocal(id)
	if err != nil {
		return false
	}

	ok, err := g.s.IsRegular(l)

	return err == nil && ok
}

// tidy leaves out the occurrences that differ in nothing, unless they exist
// only by being named. all has them before they were split.
func (r *Reader) tidy(shared, all Object) {
	rest, ok := shared[overrides].(Object)
	if !ok {
		return
	}

	g := &regular{r: r, o: shared}

	for id, v := range rest {
		if patch, _ := v.(Object); len(patch) == 0 && len(jsobj.Inner(all[overrides], id)) > 0 && g.is(id) {
			delete(rest, id)
		}
	}

	if len(rest) == 0 {
		delete(shared, overrides)
	}
}

// join puts personal properties into an event that has none.
func (r *Reader) join(shared, own Object) Object {
	o := maps.Clone(shared)

	for name, v := range own {
		if name != overrides && isPersonal(name) {
			o[name] = v
		}
	}

	mine, ok := own[overrides].(Object)
	if !ok {
		return o
	}

	all, _ := shared[overrides].(Object)
	if all = maps.Clone(all); all == nil {
		all = Object{}
	}

	g := &regular{r: r, o: shared}

	for id, v := range mine {
		patch, there := all[id].(Object)
		if !there && !g.is(id) || patch["excluded"] == true {
			continue
		}

		if patch = maps.Clone(patch); patch == nil {
			patch = Object{}
		}

		maps.Copy(patch, v.(Object))
		all[id] = patch
	}

	if len(all) > 0 {
		o[overrides] = all
	}

	return o
}

// asSeen is an item of somebody else as the user sees it.
func (r *Reader) asSeen(i *store.Item, own Object) *store.Item {
	n := *i
	n.Whole = i
	n.In = slices.DeleteFunc(slices.Clone(i.In), func(id string) bool { return r.rights[id]&MayReadItems == 0 })

	if !i.Kind.Scheduled() {
		return &n
	}

	n.Data = r.join(r.shared(i), own)
	if own := jsobj.Text(own, "updated"); own > jsobj.Text(n.Data, "updated") {
		n.Data["updated"] = own
	}

	return &n
}

// readsPrivate reports whether the owner lets the user see what stands in a
// private event.
func (r *Reader) readsPrivate(i *store.Item) bool {
	return slices.ContainsFunc(i.In, func(id string) bool { return r.rights[id]&MayReadPrivate != 0 })
}

// shared is what others see of an event that is not their own.
func (r *Reader) shared(i *store.Item) Object {
	o, _ := split(i.Data)
	r.tidy(o, i.Data)

	switch {
	case i.Private && !r.readsPrivate(i):
		maps.DeleteFunc(o, func(name string, _ any) bool { return !slices.Contains(basic, name) })

		for _, id := range jsobj.Keys(o[overrides]) {
			maps.DeleteFunc(jsobj.Inner(o[overrides], id), func(pointer string, _ any) bool { return !slices.Contains(basic, jsobj.Path(pointer)[0]) })
		}
	case o["hideAttendees"] == true && !r.mayWrite(i.Data, i.In):
		o = hideAttendees(o, r.Addresses())
	}

	return o
}

// hideAttendees leaves out the participants of an event that are neither owners
// nor the user (section 5.7 of the draft).
func hideAttendees(o Object, own []string) Object {
	o = jsobj.Clone(o)
	delete(o, "iCalendar") // it may name them

	ReduceParticipants(o, own)

	return o
}

// ReduceParticipants takes the participants that are neither owners nor have
// one of the addresses out of an event.
func ReduceParticipants(o Object, own []string) {
	keep := func(v any) bool {
		p, _ := v.(Object)

		return p["isOwner"] == true || has(own, jsobj.Text(p, "calendarAddress"))
	}

	before, _ := o["participants"].(Object)
	after := maps.Clone(before)
	maps.DeleteFunc(after, func(_ string, p any) bool { return !keep(p) })

	for _, id := range jsobj.Keys(o[overrides]) {
		reducePatch(jsobj.Inner(o[overrides], id), before, after, keep)
	}

	if before != nil {
		o["participants"] = after
	}
}

// reducePatch changes a patch so that it leads from the reduced participants to
// those of the occurrence, reduced by themselves.
func reducePatch(patch, before, after Object, keep func(any) bool) {
	mine := Object{}

	for pointer, v := range patch {
		if jsobj.Path(pointer)[0] == "participants" {
			mine[pointer] = v
			delete(patch, pointer)
		}
	}

	if len(mine) == 0 {
		return
	}

	is := Object{}
	if before != nil {
		is["participants"] = before
	}

	is, err := jsobj.Apply(is, mine)
	if err != nil {
		return // such a patch has no effect
	}

	there, _ := is["participants"].(Object)
	there = maps.Clone(there)
	maps.DeleteFunc(there, func(_ string, p any) bool { return !keep(p) })

	if after == nil {
		if len(there) > 0 {
			patch["participants"] = there
		}

		return
	}

	maps.Copy(patch, jsobj.Diff(Object{"participants": after}, Object{"participants": orEmpty(there)}))
}

func orEmpty(o Object) Object {
	if o == nil {
		return Object{}
	}

	return o
}

// see shows items as the user sees them.
func (r *Reader) see(ctx context.Context, items []*store.Item, err error) ([]*store.Item, error) {
	if err != nil || r.IsOwner() || len(items) == 0 {
		return items, err
	}

	var own map[string]Object

	if items[0].Kind.Scheduled() {
		ids := make([]string, len(items))
		for n, i := range items {
			ids[n] = i.ID
		}

		if own, err = r.whole.ItemSettings(ctx, r.User.Subject, ids); err != nil {
			return nil, err
		}
	}

	for n, i := range items {
		items[n] = r.asSeen(i, own[i.ID])
	}

	return items, nil
}

// Items returns the items with these IDs that the user sees.
func (r *Reader) Items(ctx context.Context, k store.Kind, ids []string) ([]*store.Item, error) {
	items, err := r.View.Items(ctx, k, ids)

	return r.see(ctx, items, err)
}

// ItemsWith returns the items with these UIDs that the user sees.
func (r *Reader) ItemsWith(ctx context.Context, k store.Kind, uids ...string) ([]*store.Item, error) {
	items, err := r.View.ItemsWith(ctx, k, uids...)

	return r.see(ctx, items, err)
}

// ItemsIn returns the items that may lie in the range and that the user sees.
func (r *Reader) ItemsIn(ctx context.Context, k store.Kind, in store.Range) ([]*store.Item, error) {
	items, err := r.View.ItemsIn(ctx, k, in)

	return r.see(ctx, items, err)
}

// Each calls f with the items that may lie in the range and that the user sees.
func (r *Reader) Each(ctx context.Context, k store.Kind, in store.Range, f func(*store.Item) error) error {
	return r.View.Each(ctx, k, in, func(some []*store.Item) error {
		some, err := r.see(ctx, some, nil)
		if err != nil {
			return err
		}

		for _, i := range some {
			if err := f(i); err != nil {
				return err
			}
		}

		return nil
	})
}

// The properties of a collection that each person has for themselves. The first
// ones begin as the owner has them.
var (
	inherited = []string{"name", "color", "timeZone"}
	separate  = []string{"sortOrder", "isSubscribed", "isVisible", "includeInAvailability", "defaultAlertsWithTime", "defaultAlertsWithoutTime", DAVProperties}
)

const availability = "includeInAvailability"

// seeCollections shows collections as the user has set them for themselves.
func (r *Reader) seeCollections(all []*store.Collection, err error) ([]*store.Collection, error) {
	if err != nil || r.IsOwner() {
		return all, err
	}

	for _, c := range all {
		data := maps.Clone(c.Data)

		for _, name := range separate {
			delete(data, name)
		}

		if c.Kind == store.Calendar {
			data[availability] = "none"
		}

		for name, v := range r.settings[c.ID] {
			if data[name] = v; v == nil {
				delete(data, name)
			}
		}

		c.Data = data
	}

	return all, nil
}

// Collections returns the collections of a kind that the user sees.
func (r *Reader) Collections(ctx context.Context, k store.Kind) ([]*store.Collection, error) {
	return r.seeCollections(r.View.Collections(ctx, k))
}

// CollectionNamed returns the collection with a name.
func (r *Reader) CollectionNamed(ctx context.Context, k store.Kind, name string) (*store.Collection, error) {
	c, err := r.View.CollectionNamed(ctx, k, name)
	if err != nil {
		return nil, err
	}

	_, err = r.seeCollections([]*store.Collection{c}, nil)

	return c, err
}

// HostedName is the name that a collection of somebody else has in the home of
// the user in CalDAV and CardDAV.
func HostedName(account int64, id string) string {
	return hostedPrefix + strconv.FormatInt(account, 36) + "-" + id
}

const hostedPrefix = "shared-"

var hostedForm = regexp.MustCompile(`^shared-([0-9a-z]+)-([0-9a-z]+)$`)

// ReadHostedName reads what HostedName wrote.
func ReadHostedName(name string) (account int64, id string, ok bool) {
	m := hostedForm.FindStringSubmatch(name)
	if m == nil {
		return 0, "", false
	}

	account, err := strconv.ParseInt(m[1], 36, 64)

	return account, m[2], err == nil && HostedName(account, m[2]) == name
}
