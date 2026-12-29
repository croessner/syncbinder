// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// Rights are what somebody may do in a collection.
type Rights int32

// The rights. A task list has all but MayReadFreeBusy. Those of an address book
// are MayReadItems, MayWriteAll, MayShare and MayDelete.
const (
	MayReadFreeBusy Rights = 1 << iota
	MayReadItems
	MayWriteAll
	MayWriteOwn
	MayUpdatePrivate
	MayRSVP
	MayShare
	MayDelete
)

type right struct {
	name string
	is   Rights
	// with are the rights that come with it.
	with Rights
}

var rightsOf = map[store.Kind][]right{
	store.Calendar: {
		{"mayReadFreeBusy", MayReadFreeBusy, 0},
		{"mayReadItems", MayReadItems, MayReadFreeBusy},
		{"mayWriteAll", MayWriteAll, MayReadFreeBusy | MayReadItems | MayWriteOwn | MayUpdatePrivate | MayRSVP},
		{"mayWriteOwn", MayWriteOwn, MayReadFreeBusy | MayReadItems},
		{"mayUpdatePrivate", MayUpdatePrivate, MayReadFreeBusy | MayReadItems},
		{"mayRSVP", MayRSVP, MayReadFreeBusy | MayReadItems},
		{"mayShare", MayShare, MayReadFreeBusy | MayReadItems},
		{"mayDelete", MayDelete, MayReadFreeBusy | MayReadItems},
	},
	store.TaskList: {
		{"mayReadItems", MayReadItems, 0},
		{"mayWriteAll", MayWriteAll, MayReadItems | MayWriteOwn | MayUpdatePrivate | MayRSVP},
		{"mayWriteOwn", MayWriteOwn, MayReadItems},
		{"mayUpdatePrivate", MayUpdatePrivate, MayReadItems},
		{"mayRSVP", MayRSVP, MayReadItems},
		{"mayShare", MayShare, MayReadItems},
		{"mayDelete", MayDelete, MayReadItems},
	},
	store.AddressBook: {
		{"mayRead", MayReadItems, 0},
		{"mayWrite", MayWriteAll, MayReadItems},
		{"mayShare", MayShare, MayReadItems},
		{"mayDelete", MayDelete, MayReadItems},
	},
}

// AllRights are those of the owner of a collection.
func AllRights(k store.Kind) (all Rights) {
	for _, r := range rightsOf[k] {
		all |= r.is
	}

	return all
}

// Object lists the rights in a collection of a kind by their names in JMAP.
func (r Rights) Object(k store.Kind) Object {
	o := Object{}
	for _, one := range rightsOf[k] {
		o[one.name] = r&one.is != 0
	}

	return o
}

// ReadRights reads rights by their names in JMAP. Rights that others need come
// with them.
func ReadRights(k store.Kind, v any) (all Rights, _ error) {
	o, ok := v.(Object)
	if !ok {
		return 0, invalid("", "rights are an object")
	}

	left := len(o)

	for _, one := range rightsOf[k] {
		v, given := o[one.name]
		if !given {
			continue
		}

		on, ok := v.(bool)
		if !ok {
			return 0, invalid("", "%s is not true or false", one.name)
		}

		if left--; on {
			all |= one.is | one.with
		}
	}

	if left > 0 {
		return 0, invalid("", "no such right")
	}

	return all, nil
}

// Grantees are the principals that the user is.
func (u *User) Grantees() []string {
	all := []string{store.PersonPrefix + u.Subject, store.Everybody}
	for _, g := range u.Groups {
		all = append(all, store.GroupPrefix+g)
	}

	return all
}

// In is the user in the account of somebody else. Their rights there are found
// out at each access.
func (u *User) In(a *store.Account) *User {
	if a.Subject == u.Subject {
		return u
	}

	n := *u
	n.Account, n.Host, n.home = a.ID, a, u.own()

	return &n
}

// host is the user with all rights in the account.
func (u *User) host() *User {
	n := *u
	n.Host = nil

	return &n
}

// The IDs of principals in JMAP. That of a person is the ID of their account,
// so that clients can compare both.
const (
	groupID  = "g_"
	personID = "p_"
	longID   = 255

	// roomID begins the identifiers of rooms and equipment, orgID that of the
	// address book of the organization.
	roomID = "room_"
	orgID  = "org_"
)

// placed reports whether an identifier is that of something that is no person.
func placed(id string) bool { return strings.HasPrefix(id, roomID) || strings.HasPrefix(id, orgID) }

// escaped reports whether the identifier of a person looks like that of
// something else.
func escaped(id string) bool {
	return strings.HasPrefix(id, groupID) || strings.HasPrefix(id, personID) || placed(id)
}

// PublicID is the ID of a principal in JMAP, empty if it cannot have one.
func PublicID(principal string) string {
	if name, ok := strings.CutPrefix(principal, store.GroupPrefix); ok {
		if id := groupID + base64.RawURLEncoding.EncodeToString([]byte(name)); len(id) <= longID {
			return id
		}

		return ""
	}

	if room, ok := strings.CutPrefix(principal, store.RoomPrefix); ok {
		return room
	}

	subject := strings.TrimPrefix(principal, store.PersonPrefix)
	if escaped(subject) {
		subject = personID + subject
	}

	return subject
}

// PrincipalOf is the principal with an ID of JMAP.
func PrincipalOf(id string) string {
	if coded, ok := strings.CutPrefix(id, groupID); ok {
		name, err := base64.RawURLEncoding.Strict().DecodeString(coded)
		if err != nil {
			return ""
		}

		return store.GroupPrefix + string(name)
	}

	if placed(id) {
		return store.RoomPrefix + id
	}

	return store.PersonPrefix + strings.TrimPrefix(id, personID)
}

// PublicID is the ID of a principal in the JMAP of a tenant, empty if it cannot
// have one.
func (t *Tenant) PublicID(p store.Principal) string {
	if !t.ByName || !strings.HasPrefix(p.ID, store.PersonPrefix) {
		return PublicID(p.ID)
	}

	id := strings.ToLower(p.Name)
	if escaped(id) {
		id = personID + id
	}

	if len(id) > longID {
		return ""
	}

	return id
}

// Identify returns the principals with these IDs of JMAP. An ID that means
// nobody is missing. Before somebody is given a right, now has to be true: only
// Nauthilus knows who has a name today.
func (s *Service) Identify(ctx context.Context, u *User, ids []string, now bool) (map[string]store.Principal, error) {
	found := map[string]store.Principal{}

	var rest []string

	for _, id := range ids {
		if u.Tenant.ByName && !strings.HasPrefix(id, groupID) && !placed(id) {
			rest = append(rest, id)
		} else if p := PrincipalOf(id); p != "" {
			found[id] = store.Principal{ID: p}
		}
	}

	if len(rest) == 0 {
		return found, nil
	}

	around, err := s.Around(ctx, u)
	if err != nil {
		return nil, err
	}

	asked := 0

	for _, id := range rest {
		is := func(p store.Principal) bool { return u.Tenant.PublicID(p) == id }

		at := slices.IndexFunc(around, is)
		if at >= 0 {
			found[id] = around[at]

			if !now || u.Tenant.Directory == nil {
				continue
			}
		} else if asked++; asked > maxAsked {
			return nil, &Refusal{Kind: ErrTooMany, Text: "too many principals that are not known yet in one request"}
		}

		named, err := s.Named(ctx, u, strings.TrimPrefix(id, personID))
		if err != nil {
			return nil, err
		}

		if at := slices.IndexFunc(named, is); at >= 0 {
			found[id] = named[at]
		}
	}

	return found, nil
}

// maxAsked bounds the names that Nauthilus is asked for at once.
const maxAsked = 20

// admit finds out what the user may do in the account of somebody else.
func (r *Reader) admit(ctx context.Context) error {
	if r.User.Host == nil {
		return nil
	}

	given, delegate, err := r.whole.Rights(ctx, r.User.Grantees(), int32(MayReadItems))
	if err != nil {
		return err
	}

	r.rights, r.delegate = map[string]Rights{}, delegate >= 0
	began := map[string]int64{}
	r.began = began

	for id, n := range given {
		r.rights[id], began[id] = Rights(n.Rights), n.Began
	}

	if r.delegate {
		for _, k := range Collections {
			all, err := r.whole.Collections(ctx, k)
			if err != nil {
				return err
			}

			for _, c := range all {
				if at, shared := began[c.ID]; !shared || r.rights[c.ID]&MayReadItems == 0 || at > delegate {
					began[c.ID] = delegate
				}

				r.rights[c.ID] = AllRights(k)
			}
		}
	}

	if len(r.rights) == 0 && !r.delegate {
		return &Refusal{Kind: ErrNotFound}
	}

	r.limit()

	r.settings, err = r.whole.CollectionSettings(ctx, r.User.Subject)

	return err
}

// limit shows only what the user may read, since they may.
func (r *Reader) limit() {
	seen := map[string]int64{}

	for id, n := range r.rights {
		if n&MayReadItems != 0 {
			seen[id] = r.began[id]
		}
	}

	r.View = r.whole.Only(seen)
}

// IsOwner reports whether the account belongs to the user.
func (r *Reader) IsOwner() bool { return r.User.Host == nil }

// MayManage reports whether the user may create collections in the account.
func (r *Reader) MayManage() bool { return r.IsOwner() || r.delegate }

// Rights returns what the user may do in a collection.
func (r *Reader) Rights(c *store.Collection) Rights {
	if r.IsOwner() {
		return AllRights(c.Kind)
	}

	return r.rights[c.ID]
}

// everywhere reports whether the user has a right in all of the collections.
func (r *Reader) everywhere(in []string, right Rights) bool {
	return r.IsOwner() || !slices.ContainsFunc(in, func(id string) bool { return r.rights[id]&right == 0 })
}

// Access names what the user sees of the account, empty for the owner. A state
// that a client has counts only as long as it stays the same.
func (r *Reader) Access() string {
	if r.IsOwner() {
		return ""
	}

	h := sha256.New()
	for _, id := range jsobj.SortedKeys(r.rights) {
		_, _ = fmt.Fprintf(h, "%s:%d\n", id, r.rights[id])
	}

	return hex.EncodeToString(h.Sum(nil)[:5])
}

// Addresses are the calendar addresses by which the user acts in the account:
// a delegate acts as its owner.
func (r *Reader) Addresses() []string {
	if r.delegate {
		return r.OwnerAddresses()
	}

	return r.User.Addresses()
}

// OwnerAddresses are the calendar addresses of the owner of the account.
func (r *Reader) OwnerAddresses() []string { return AddressesOf(r.Name) }

func has(all []string, address string) bool {
	return slices.ContainsFunc(all, func(a string) bool { return strings.EqualFold(a, address) })
}

// owns reports whether the user is an owner of an event, or whether it has
// none.
func (r *Reader) owns(o Object) bool {
	none := true

	for _, id := range jsobj.Keys(o["participants"]) {
		p := jsobj.Inner(o["participants"], id)
		if p == nil || p["isOwner"] != true {
			continue
		}

		if none = false; has(r.Addresses(), jsobj.Text(p, "calendarAddress")) {
			return true
		}
	}

	return none
}

// mayWrite reports whether the user may change an object in all of the
// collections.
func (r *Reader) mayWrite(o Object, in []string) bool {
	return r.everywhere(in, MayWriteAll) || r.everywhere(in, MayWriteAll|MayWriteOwn) && r.owns(o)
}

// Host is an account that somebody else shares with the user.
type Host struct {
	*store.Account

	// Kinds of the collections in which the user may read, Subscribed whether
	// they want to see any of the calendars and address books.
	Calendars, TaskLists, Contacts bool
	Subscribed                     bool
	Delegate                       bool
	// FreeBusy says whether the user may ask when the person is busy.
	FreeBusy bool
}

// Hosts returns the accounts that others share with the user.
func (s *Service) Hosts(ctx context.Context, u *User) ([]*Host, error) {
	grants, err := s.Store.Grants(ctx, u.Tenant.Name, u.Subject, u.Grantees())
	if err != nil {
		return nil, err
	}

	var all []*Host

	for _, g := range grants {
		if len(all) == 0 || all[len(all)-1].ID != g.Account {
			all = append(all, &Host{Account: &store.Account{ID: g.Account}})
		}

		all[len(all)-1].add(u, g)
	}

	accounts, err := s.Store.ByIDs(ctx, u.Tenant.Name, idsOf(all))
	if err != nil {
		return nil, err
	}

	return slices.DeleteFunc(all, func(h *Host) bool {
		a := accounts[h.ID]
		if a != nil {
			h.Account = a
		}

		return a == nil
	}), nil
}

func (h *Host) add(u *User, g *store.Grant) {
	h.Delegate = h.Delegate || g.Delegate
	h.FreeBusy = h.FreeBusy || g.Kind == store.Calendar && (g.Delegate || Rights(g.Rights)&MayReadFreeBusy != 0)

	if !u.May(g.Kind) || !g.Delegate && Rights(g.Rights)&MayReadItems == 0 {
		return
	}

	if g.Kind == store.TaskList { // JMAP does not show them yet
		h.TaskLists = true

		return
	}

	h.Subscribed = h.Subscribed || g.Subscribed
	h.Calendars = h.Calendars || g.Kind == store.Calendar
	h.Contacts = h.Contacts || g.Kind == store.AddressBook
}

func idsOf(all []*Host) []int64 {
	ids := make([]int64, len(all))
	for i, h := range all {
		ids[i] = h.ID
	}

	return ids
}

// Visit returns the user in the account of a person. It fails if nothing there
// is shared with them.
func (s *Service) Visit(ctx context.Context, u *User, subject string) (*User, error) {
	if subject == u.Subject {
		return u, nil
	}

	a, err := s.Store.Find(ctx, u.Tenant.Name, subject)
	if err != nil {
		return nil, err
	}

	n := u.In(a)

	return n, s.Read(ctx, n, func(*Reader) error { return nil })
}
