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
// may know.
func (r *Reader) ShareWith(ctx context.Context) (map[string]map[string]Rights, error) {
	all, err := r.whole.Shares(ctx)
	if err != nil {
		return nil, err
	}

	shares := map[string]map[string]Rights{}

	for _, s := range all {
		if !r.IsOwner() && r.rights[s.Collection]&MayShare == 0 {
			continue
		}

		if shares[s.Collection] == nil {
			shares[s.Collection] = map[string]Rights{}
		}

		shares[s.Collection][s.ID] = Rights(s.Rights)
	}

	return shares, nil
}

// Sharees returns the principals that the shares of the account name.
func (r *Reader) Sharees(ctx context.Context) ([]store.Principal, error) {
	all, err := r.whole.Shares(ctx)
	out := make([]store.Principal, len(all))

	for i, s := range all {
		out[i] = s.Principal
	}

	return out, err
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

	return have, changed, w.known(ctx, jsobj.SortedKeys(changed), have)
}

const shareWith = "shareWith"

// known refuses principals that nobody has heard of.
func (w *Writer) known(ctx context.Context, principals []string, have map[string]Rights) error {
	principals = slices.DeleteFunc(principals, func(id string) bool { return have[id] != 0 })

	found, err := w.whole.Principals(ctx, principals)
	if err != nil {
		return err
	}

	for _, id := range principals {
		if strings.HasPrefix(id, store.RoomPrefix) || id == store.Everybody && !w.General {
			return &Refusal{Kind: ErrForbidden, Property: shareWith, Text: "nothing can be shared with a room, and only the administration shares with everybody"}
		}

		if !slices.ContainsFunc(found, func(p store.Principal) bool { return p.ID == id }) {
			return invalid(shareWith+"/"+jsobj.Pointer(PublicID(id)), "does not exist")
		}
	}

	return nil
}

func (w *Writer) wholeCollection(ctx context.Context, c *store.Collection) (*store.Collection, error) {
	all, err := w.whole.Collections(ctx, c.Kind)
	if at := slices.IndexFunc(all, func(o *store.Collection) bool { return o.ID == c.ID }); at >= 0 {
		return all[at], err
	}

	return nil, err
}

// The names of the types in JMAP.
var typeNames = map[store.Kind]string{store.Calendar: "Calendar", store.AddressBook: "AddressBook"}

// tell sends a principal news of their rights in a collection.
func (w *Writer) tell(ctx context.Context, c *store.Collection, name any, who string, before, after Rights) error {
	if who == store.PersonPrefix+w.User.Subject {
		return nil // did it themselves
	}

	if typeNames[c.Kind] == "" {
		return nil // JMAP does not show it yet
	}

	w.sent = true

	rights := func(r Rights) any {
		if r == 0 {
			return nil
		}

		return r.Object(c.Kind)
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

	if id := u.Tenant.PublicID(u.principal()); id != "" {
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

// SetDelegates sets who acts for the owner of the account in everything. Only
// the administration does that.
func (w *Writer) SetDelegates(ctx context.Context, principals []string) error {
	if len(principals) > MaxShares {
		return &Refusal{Kind: ErrTooMany}
	}

	if slices.Contains(principals, store.PersonPrefix+w.Subject) {
		return invalid("delegates", "the owner is none")
	}

	if err := w.known(ctx, slices.Clone(principals), nil); err != nil {
		return err
	}

	return w.c.SetDelegates(ctx, principals)
}
