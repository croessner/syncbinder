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
	"regexp"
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
	// MayReadPrivate shows what stands in private events. It is an extension, see
	// User.Standard.
	MayReadPrivate
)

type right struct {
	name string
	is   Rights
	// with are the rights that come with it.
	with Rights
}

// ReadPrivate is the name of the right that is an extension.
const ReadPrivate = "mayReadPrivate"

// Kept adds the extension to rights from somebody who does not know it, if it was
// there and what it needs still is.
func Kept(before, after Rights) Rights {
	if after&MayReadItems != 0 {
		after |= before & MayReadPrivate
	}

	return after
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
		{ReadPrivate, MayReadPrivate, MayReadFreeBusy | MayReadItems},
	},
	store.TaskList: {
		{"mayReadItems", MayReadItems, 0},
		{"mayWriteAll", MayWriteAll, MayReadItems | MayWriteOwn | MayUpdatePrivate | MayRSVP},
		{"mayWriteOwn", MayWriteOwn, MayReadItems},
		{"mayUpdatePrivate", MayUpdatePrivate, MayReadItems},
		{"mayRSVP", MayRSVP, MayReadItems},
		{"mayShare", MayShare, MayReadItems},
		{"mayDelete", MayDelete, MayReadItems},
		{ReadPrivate, MayReadPrivate, MayReadItems},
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

// PublicID names a principal to clients, empty if that would be too long. JMAP
// is stricter, see IDOf.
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

// ValidID reports whether a text can be an ID of JMAP (RFC 8620, section 1.2).
func ValidID(id string) bool { return idForm.MatchString(id) }

var idForm = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)

// IDOf is the ID of a principal in JMAP, empty if it cannot have one: because
// their identifier has other characters, or is too long for the prefix.
func IDOf(principal string) string {
	if id := PublicID(principal); ValidID(id) {
		return id
	}

	return ""
}

// admit finds out what the user may do in the account of somebody else.
func (r *Reader) admit(ctx context.Context) error {
	if r.User.Host == nil {
		return nil
	}

	given, acts, err := r.whole.Rights(ctx, r.User.Grantees(), int32(MayReadItems))
	if err != nil {
		return err
	}

	p, err := r.reach(ctx, r.User.Name, r.Name)
	if err != nil {
		return err
	}

	if shares, may := p.between(r.User.Name, r.whole.Account); !shares {
		given, acts = nil, nil
	} else if !may {
		acts = nil
	}

	r.rights, r.delegate = map[string]Rights{}, acts != nil
	r.began = map[string]int64{}

	for id, n := range given {
		r.rights[id], r.began[id] = Rights(n.Rights), n.Began
	}

	if r.delegate {
		if err := r.act(ctx, acts); err != nil {
			return err
		}
	}

	if len(r.rights) == 0 && !r.delegate {
		return &Refusal{Kind: ErrNotFound}
	}

	// It is the same for all programs, because news name only one state.
	r.access = accessOf(r.rights)

	if r.User.Standard {
		for id := range r.rights {
			r.rights[id] &^= MayReadPrivate
		}
	}

	r.limit()

	r.settings, err = r.whole.CollectionSettings(ctx, r.User.Subject)

	return err
}

// act gives the user the rights of a delegate in all collections.
func (r *Reader) act(ctx context.Context, acts *store.Acting) error {
	for _, k := range Collections {
		all, err := r.whole.Collections(ctx, k)
		if err != nil {
			return err
		}

		for _, c := range all {
			if at, shared := r.began[c.ID]; !shared || r.rights[c.ID]&MayReadItems == 0 || at > acts.Began {
				r.began[c.ID] = acts.Began
			}

			private := r.rights[c.ID] & MayReadPrivate
			if acts.Private {
				private = AllRights(k) & MayReadPrivate
			}

			r.rights[c.ID] = AllRights(k)&^MayReadPrivate | private
		}
	}

	return nil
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
func (r *Reader) Access() string { return r.access }

func accessOf(rights map[string]Rights) string {
	h := sha256.New()
	for _, id := range jsobj.SortedKeys(rights) {
		_, _ = fmt.Fprintf(h, "%s:%d\n", id, rights[id])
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

	if len(grants) == 0 {
		return nil, nil
	}

	accounts, err := s.Store.ByIDs(ctx, u.Tenant.Name, givers(grants))
	if err != nil {
		return nil, err
	}

	names := []string{u.Name}

	for _, a := range accounts {
		if a.Kind == store.Human {
			names = append(names, a.Name)
		}
	}

	p, err := s.reach(ctx, u.Tenant, names...)
	if err != nil {
		return nil, err
	}

	var all []*Host

	for _, g := range grants {
		a := accounts[g.Account]
		if a == nil {
			continue
		}

		if shares, may := p.between(u.Name, a); !may && g.Rights == 0 || !shares {
			continue
		} else if !may {
			g.Delegate = false
		}

		if len(all) == 0 || all[len(all)-1].ID != g.Account {
			all = append(all, &Host{Account: a})
		}

		all[len(all)-1].add(u, g)
	}

	return all, nil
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

func givers(all []*store.Grant) []int64 {
	ids := make([]int64, len(all))
	for i, g := range all {
		ids[i] = g.Account
	}

	return slices.Compact(ids) // they come by account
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
