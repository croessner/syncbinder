// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"slices"
	"strconv"

	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// How somebody else than the owner changes an account. They send an item as
// they see it. What they may do turns that into a change of the whole item.

var errRights = &Refusal{Kind: ErrForbidden, Text: "the rights do not allow this"}

// trivial are the properties that change along with others.
var trivial = []string{"updated", "created", "sequence", "prodId"}

// permitted turns the drafts into those of whole items.
func (b *batch) permitted(ctx context.Context, drafts []*Draft) error {
	var ids []string

	for _, d := range drafts {
		if d.Old != nil {
			ids = append(ids, d.Old.ID)
		}
	}

	if b.kind.Scheduled() {
		var err error
		if b.own, err = b.w.whole.ItemSettings(ctx, b.w.User.Subject, ids); err != nil {
			return err
		}
	}

	for _, d := range drafts {
		if d.Err == nil {
			d.Err = b.permit(d)
		}
	}

	return nil
}

func (b *batch) mayWriteIn(id string, o Object) bool {
	r := &b.w.Reader

	return r.rights[id]&MayWriteAll != 0 || r.rights[id]&MayWriteOwn != 0 && r.owns(o)
}

func (b *batch) permit(d *Draft) error {
	if d.Old == nil {
		return b.permitNew(d.New)
	}

	old, whole := d.Old, d.Old.Whole
	d.Old = whole

	if whole.Private {
		return errRights
	}

	var in []string

	n := &store.Item{UID: whole.UID, Occurrence: whole.Occurrence, Starts: whole.Starts, Ends: whole.Ends, Data: whole.Data}

	if d.New != nil {
		if in = slices.Clone(d.New.In); len(in) == 0 {
			return errNowhere(b.kind)
		}

		if err := b.compose(d, old, n); err != nil {
			return err
		}
	}

	if err := b.permitPlaces(old.In, in, whole.Data, n.Data); err != nil {
		return err
	}

	// Where else it lies is not theirs to know or to change.
	for _, id := range whole.In {
		if !slices.Contains(old.In, id) {
			in = append(in, id)
		}
	}

	d.New = nil
	if n.In = in; len(in) > 0 {
		d.New = n
	}

	return nil
}

func (b *batch) permitNew(n *store.Item) error {
	for _, id := range n.In {
		if err := b.permitPlace(id, n.Data); err != nil {
			return err
		}
	}

	if !b.kind.Scheduled() {
		return nil
	}

	if privacy(n.Data) != "public" {
		return errPublic
	}

	shared, own := split(n.Data)
	b.w.tidy(shared, n.Data)
	n.Data, n.Own = shared, own

	return nil
}

var errPublic = invalid("privacy", "in a collection of somebody else it is always public")

func (b *batch) permitPlace(id string, o Object) error {
	if b.w.rights[id]&MayReadItems == 0 {
		return invalid(placesOf[b.kind]+"/"+id, "does not exist")
	}

	if !b.mayWriteIn(id, o) {
		return errRights
	}

	return nil
}

func (b *batch) permitPlaces(before, after []string, was, is Object) error {
	for _, id := range after {
		if !slices.Contains(before, id) {
			if err := b.permitPlace(id, is); err != nil {
				return err
			}
		}
	}

	for _, id := range before {
		if !slices.Contains(after, id) && !b.mayWriteIn(id, was) {
			return errRights
		}
	}

	return nil
}

// compose finds out what the user changed and sets the data of the whole item.
func (b *batch) compose(d *Draft, old, n *store.Item) error {
	r := &b.w.Reader

	if !b.kind.Scheduled() {
		if jsobj.Equal(old.Data, d.New.Data) {
			return nil
		}

		n.Data = d.New.Data

		if !r.mayWrite(old.Data, old.Whole.In) {
			return errRights
		}

		return nil
	}

	was, ownWas := split(old.Data)
	r.tidy(was, old.Data)

	is, own := split(d.New.Data)
	r.tidy(is, d.New.Data)

	mayWrite := r.mayWrite(old.Whole.Data, old.Whole.In)

	if !jsobj.Equal(ownWas, own) {
		if !mayWrite && !r.everywhere(old.Whole.In, MayUpdatePrivate) {
			return errRights
		}

		if at := jsobj.Text(d.New.Data, "updated"); at != "" {
			own["updated"] = at
		}

		n.Own = own
	}

	changes := jsobj.Diff(was, is)
	if !significant(changes) {
		return nil
	}

	whole, ownersOwn := split(old.Whole.Data)

	switch {
	case mayWrite:
		if privacy(is) != "public" {
			return errPublic
		}

		whole = is
	case r.everywhere(old.Whole.In, MayRSVP):
		r.tidy(whole, old.Whole.Data)

		a := &answer{r: r, before: was, whole: jsobj.Clone(whole)}
		if err := a.apply(changes); err != nil {
			return err
		}

		whole = a.whole
	default:
		return errRights
	}

	n.Data = r.join(whole, ownersOwn)

	return nil
}

func significant(changes Object) bool {
	return slices.ContainsFunc(jsobj.Keys(changes), func(pointer string) bool { return !slices.Contains(trivial, jsobj.Path(pointer)[0]) })
}

// answer is a change by somebody who may only answer for themselves (the right
// mayRSVP).
type answer struct {
	r      *Reader
	before Object // as the user sees the event
	whole  Object // that is changed
}

var (
	answered   = []string{"participationStatus", "expectReply", "scheduleSequence", "scheduleUpdated"}
	progressed = []string{"progress", "percentComplete"} // of tasks only
)

func (a *answer) apply(changes Object) error {
	for _, pointer := range jsobj.SortedKeys(changes) {
		var (
			v    = changes[pointer]
			path = jsobj.Path(pointer)
			err  error
		)

		switch {
		case path[0] == "updated":
			a.whole["updated"] = v
		case slices.Contains(trivial, path[0]):
		case path[0] == "participants":
			err = a.base(path[1:], v)
		case path[0] == overrides:
			err = a.occurrences(path[1:], v)
		default:
			err = errRights
		}

		if err != nil {
			return err
		}
	}

	return nil
}

func (a *answer) base(path []string, v any) error {
	if len(path) == 0 {
		all, _ := v.(Object)
		if len(all) == 0 {
			return errRights
		}

		for _, id := range jsobj.SortedKeys(all) {
			if err := a.base([]string{id}, all[id]); err != nil {
				return err
			}
		}

		return nil
	}

	all, _ := a.whole["participants"].(Object)
	if all == nil {
		all = Object{}
		a.whole["participants"] = all
	}

	if len(path) == 1 {
		return a.invite(all, all, path[0], v)
	}

	if err := a.mine(path); err != nil {
		return err
	}

	p, name := jsobj.Inner(all, path[0]), path[len(path)-1]
	if p[name] = v; v == nil {
		delete(p, name)
	}

	return nil
}

// mine checks that a path leads to an answer of the user.
func (a *answer) mine(path []string) error {
	p := jsobj.Inner(a.before["participants"], path[0])
	if len(path) != 2 || p == nil || !has(a.r.Addresses(), jsobj.Text(p, "calendarAddress")) || !slices.Contains(answered, path[1]) && (!jscal.IsTask(a.whole) || !slices.Contains(progressed, path[1])) {
		return errRights
	}

	return nil
}

// invite adds a participant to one of the sets. all are those of the event.
func (a *answer) invite(all, to Object, id string, v any) error {
	p, _ := v.(Object)
	address := jsobj.Text(p, "calendarAddress")
	self := has(a.r.Addresses(), address)

	there := func(match func(string) bool) bool {
		return slices.ContainsFunc(jsobj.Keys(all), func(id string) bool { return match(jsobj.Text(jsobj.Inner(all, id), "calendarAddress")) })
	}

	switch {
	case p == nil || address == "" || p["isOwner"] == true || jsobj.Inner(a.before["participants"], id) != nil:
		return errRights
	case self && a.whole["mayInviteSelf"] == true:
	case a.whole["mayInviteOthers"] == true && there(func(at string) bool { return has(a.r.Addresses(), at) }):
	default:
		return errRights
	}

	// The user may not know that somebody is there already.
	if there(func(at string) bool { return has([]string{at}, address) }) {
		return nil
	}

	free := id
	for n := 1; all[free] != nil || to[free] != nil; n++ {
		free = id + "-" + strconv.Itoa(n)
	}

	to[free] = p

	return nil
}

func (a *answer) occurrences(path []string, v any) error {
	if len(path) < 2 {
		all, ok := v.(Object)
		if !ok {
			return errRights
		}

		for _, key := range jsobj.SortedKeys(all) {
			if err := a.occurrences(append(slices.Clone(path), key), all[key]); err != nil {
				return err
			}
		}

		return nil
	}

	pointer := jsobj.Path(path[1])

	switch {
	case slices.Contains(trivial, pointer[0]):
		return nil
	case len(path) > 2 || pointer[0] != "participants" || len(pointer) < 2:
		return errRights
	}

	return a.occurrence(path[0], path[1], pointer, v)
}

func (a *answer) occurrence(id, name string, pointer []string, v any) error {
	all, _ := a.whole[overrides].(Object)
	if all == nil {
		all = Object{}
	}

	patch := jsobj.Inner(all, id)
	if patch == nil {
		if !(&regular{r: a.r, o: a.whole}).is(id) {
			return errRights
		}

		patch = Object{}
	}

	if len(pointer) == 2 {
		news := Object{}
		if err := a.invite(orEmpty(jsobj.Inner(a.whole, "participants")), news, pointer[1], v); err != nil {
			return err
		}

		for who, p := range news {
			if at := jsobj.Pointer("participants", who); patch[at] == nil {
				patch[at] = p
			}
		}
	} else {
		if err := a.mine(pointer[1:]); err != nil {
			return err
		}

		if patch[name] = v; v == nil {
			delete(patch, name)
		}
	}

	all[id], a.whole[overrides] = patch, all

	return nil
}
