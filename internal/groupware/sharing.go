// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// MaxShares bounds with how many principals one collection is shared.
const MaxShares = 500

// ShareWith returns the rights of others in the collections of the account, by
// collection and principal. It has only the collections whose shares the user
// may know, and to anybody but the owner only those with whom they can share
// themselves.
func (r *Reader) ShareWith(ctx context.Context) (map[string]map[string]Rights, error) {
	all, err := r.whole.Shares(ctx)
	if err != nil {
		return nil, err
	}

	shares := map[string]map[string]Rights{}

	if !r.IsOwner() {
		all = slices.DeleteFunc(all, func(s *store.Share) bool { return r.rights[s.Collection]&MayShare == 0 })

		if all, err = r.sharesSeen(ctx, all); err != nil {
			return nil, err
		}
	}

	for _, s := range all {
		if shares[s.Collection] == nil {
			shares[s.Collection] = map[string]Rights{}
		}

		shares[s.Collection][s.ID] = Rights(s.Rights)
	}

	return shares, nil
}

// sharesSeen are those of the shares of somebody else whose principal the user
// can find.
func (r *Reader) sharesSeen(ctx context.Context, all []*store.Share) ([]*store.Share, error) {
	if len(all) == 0 || r.whole.Kind != store.Human {
		return all, nil
	}

	ids := make([]string, len(all))
	for i, s := range all {
		ids[i] = s.ID
	}

	found, err := r.whole.Principals(ctx, ids)
	if err != nil {
		return nil, err
	}

	p, err := r.reach(ctx, namesIn(found, r.User.Name)...)
	if err != nil {
		return nil, err
	}

	can := map[string]bool{}
	for _, o := range found {
		can[o.ID] = p.sees(r.User, o)
	}

	return slices.DeleteFunc(all, func(s *store.Share) bool { return !can[s.ID] }), nil
}

// Known returns the principals with these IDs that anybody has heard of.
func (r *Reader) Known(ctx context.Context, ids []string) ([]store.Principal, error) {
	return r.whole.Principals(ctx, ids)
}

// Share sets the rights of principals in a collection. Nobody can give a right
// that they do not have themselves. Those without any lose the share.
func (w *Writer) Share(ctx context.Context, c *store.Collection, want map[string]Rights) error {
	have, changed, err := w.MayGive(ctx, c, want)
	if err != nil {
		return err
	}

	name := c.Data["name"]
	if whole, err := w.wholeCollection(ctx, c); err != nil {
		return err
	} else if whole != nil {
		name = whole.Data["name"]
	}

	for _, who := range jsobj.SortedKeys(changed) {
		if err := errors.Join(w.c.PutShare(ctx, c, who, int32(changed[who]), int32(MayReadItems)), w.tell(ctx, c, name, who, have[who], changed[who])); err != nil {
			return err
		}
	}

	return nil
}

// MayGive refuses rights that the user cannot give. It returns those that the
// principals have and those that change.
func (w *Writer) MayGive(ctx context.Context, c *store.Collection, want map[string]Rights) (have, changed map[string]Rights, _ error) {
	mine := w.Rights(c)
	if mine&MayShare == 0 {
		return nil, nil, errRights
	}

	all, err := w.ShareWith(ctx)
	if err != nil {
		return nil, nil, err
	}

	have, changed = all[c.ID], map[string]Rights{}
	count := len(have)

	for who, rights := range want {
		switch {
		case rights == have[who]:
			continue
		case who == store.PersonPrefix+w.Subject:
			return nil, nil, invalid(shareWith, "the owner has all rights already")
		case rights&^(mine|have[who]) != 0:
			return nil, nil, &Refusal{Kind: ErrForbidden, Property: shareWith, Text: "nobody can give a right that they do not have"}
		case rights&^have[who]&MayReadPrivate != 0 && !w.IsOwner():
			return nil, nil, &Refusal{Kind: ErrForbidden, Property: shareWith, Text: "only the owner shows what stands in private events"}
		case have[who] == 0:
			count++
		case rights == 0:
			count--
		}

		changed[who] = rights
	}

	if count > MaxShares {
		return nil, nil, &Refusal{Kind: ErrTooMany, Property: shareWith}
	}

	return have, changed, w.known(ctx, shareWith, jsobj.SortedKeys(changed), have)
}

const shareWith = "shareWith"

// known refuses principals that nobody has heard of. property is where they stand.
func (w *Writer) known(ctx context.Context, property string, principals []string, have map[string]Rights) error {
	if slices.ContainsFunc(principals, func(id string) bool {
		return strings.HasPrefix(id, store.RoomPrefix) || id == store.Everybody && !w.General
	}) {
		return &Refusal{Kind: ErrForbidden, Property: property, Text: "nothing can be shared with a room, and only the administration shares with everybody"}
	}

	principals = slices.DeleteFunc(principals, func(id string) bool { return have[id] != 0 })

	if len(principals) == 0 {
		return nil
	}

	found, err := w.whole.Principals(ctx, principals)
	if err != nil {
		return err
	}

	if found, err = w.allowed(ctx, property == delegates, found); err != nil {
		return err
	}

	for _, id := range principals {
		if !slices.ContainsFunc(found, func(p store.Principal) bool { return p.ID == id }) {
			return invalid(property+"/"+jsobj.Pointer(PublicID(id)), "does not exist")
		}
	}

	return nil
}

// allowed are those of the principals who can get something of the account by the
// rules for people. The administration hears why others cannot.
func (w *Writer) allowed(ctx context.Context, acting bool, all []store.Principal) ([]store.Principal, error) {
	if w.whole.Kind != store.Human {
		return all, nil
	}

	p, err := w.reach(ctx, namesIn(all, w.Name, w.User.Name)...)
	if err != nil {
		return nil, err
	}

	if off := !p.shares(w.Name) || acting && !p.mayAppoint(w.Name); off {
		return nil, &Refusal{Kind: ErrForbidden, Text: "the rules for people do not allow it"}
	}

	left := slices.DeleteFunc(slices.Clone(all), func(o store.Principal) bool {
		if !strings.HasPrefix(o.ID, store.PersonPrefix) {
			return !w.General && !p.sees(w.User, o)
		}

		return !p.finds(w.Name, o.Name) || !p.finds(w.User.Name, o.Name) || acting && !p.appoints(w.Name, o.Name)
	})
	if w.General && len(left) < len(all) {
		return nil, &Refusal{Kind: ErrForbidden, Text: "the rules for people do not allow it"}
	}

	return left, nil
}

func (w *Writer) wholeCollection(ctx context.Context, c *store.Collection) (*store.Collection, error) {
	all, err := w.whole.Collections(ctx, c.Kind)
	if at := slices.IndexFunc(all, func(o *store.Collection) bool { return o.ID == c.ID }); at >= 0 {
		return all[at], err
	}

	return nil, err
}

// The names of the types in JMAP.
var typeNames = map[store.Kind]string{store.Calendar: "Calendar", store.TaskList: "TaskList", store.AddressBook: "AddressBook"}

// tell sends a principal news of their rights in a collection.
func (w *Writer) tell(ctx context.Context, c *store.Collection, name any, who string, before, after Rights) error {
	if who == store.PersonPrefix+w.User.Subject || w.whole.Kind == store.Subscribed {
		return nil // did it themselves
	}

	if typeNames[c.Kind] == "" {
		return nil // JMAP does not show it yet
	}

	// The notices are those of the standard, which does not know this right.
	if before&^MayReadPrivate == after&^MayReadPrivate {
		return nil
	}

	w.sent = true

	rights := func(r Rights) any {
		if r == 0 {
			return nil
		}

		o := r.Object(c.Kind)
		delete(o, ReadPrivate)

		return o
	}

	return w.c.Send(ctx, who, typeNames[c.Kind]+" "+w.Subject+" "+c.ID, Object{
		"changedBy": w.User.entity(), "objectType": typeNames[c.Kind], "objectAccountId": w.Subject, "objectId": c.ID,
		"oldRights": rights(before), "newRights": rights(after), "name": name,
	})
}

// principal is the user as one with whom something is shared.
func (u *User) principal() store.Principal {
	return store.Principal{ID: store.PersonPrefix + u.Subject, Name: u.Name, Display: u.DisplayName}
}

// entity describes the user to others.
func (u *User) entity() Object {
	o := Object{"name": u.DisplayName, "email": nil, "principalId": nil}
	if u.DisplayName == "" {
		o["name"] = u.Name
	}

	if id := IDOf(store.PersonPrefix + u.Subject); id != "" {
		o["principalId"] = id
	}

	if all := u.Addresses(); len(all) > 0 {
		o["email"] = strings.TrimPrefix(all[0], "mailto:")
	}

	return o
}

// Deliver brings news about shares into the accounts of those whom it
// concerns. It reports whether there may be more.
func (s *Service) Deliver(ctx context.Context) (more bool, err error) {
	const some = 100

	all, err := s.Store.Outgoing(ctx, some)
	if err != nil {
		return false, err
	}

	for _, o := range all {
		a, err := s.Store.Find(ctx, o.Tenant, o.Person)
		if errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			return false, err
		}

		err = s.Store.Change(ctx, o.Tenant, a.ID, func(c *store.Change) error { return deliver(ctx, c, o) })
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return false, err
		}
	}

	return len(all) == some, nil
}

func deliver(ctx context.Context, c *store.Change, o *store.Outgoing) error {
	mine, err := c.Take(ctx, o)
	if err != nil || !mine {
		return err
	}

	// One about the same collection that nobody dismissed becomes one with this.
	waiting, err := c.Notices(ctx, store.ShareNotice, o.Person)
	if err != nil {
		return err
	}

	for _, n := range waiting {
		if n.About != o.About {
			continue
		}

		o.Data["oldRights"] = n.Data["oldRights"]
		if err := c.Expire(ctx, n); err != nil {
			return err
		}
	}

	if jsobj.Equal(o.Data["oldRights"], o.Data["newRights"]) {
		return nil
	}

	return c.AddNotice(ctx, &store.Notice{Kind: store.ShareNotice, About: o.About, Data: o.Data})
}

// SetDelegates sets who acts for the owner of the account in everything, and
// whether they see what stands in private events. Only the owner and the
// administration do that.
func (w *Writer) SetDelegates(ctx context.Context, all map[string]bool) error {
	if !w.IsOwner() {
		return errRights
	}

	principals := jsobj.SortedKeys(all)

	if len(principals) > MaxShares {
		return &Refusal{Kind: ErrTooMany, Property: delegates}
	}

	if slices.Contains(principals, store.PersonPrefix+w.Subject) {
		return invalid(delegates, "the owner is none")
	}

	have, err := w.Delegates(ctx)
	if err != nil {
		return err
	}

	old := map[string]Rights{}
	for _, d := range have {
		old[d.ID] = MayReadItems // is known
	}

	if err := w.known(ctx, delegates, slices.Clone(principals), old); err != nil {
		return err
	}

	return w.c.SetDelegates(ctx, all)
}

const delegates = "delegates"
