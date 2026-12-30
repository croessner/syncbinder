// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/davxml"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// Collections of others lie in the home of the user, next to their own. They
// have names that say where they come from.

// meet reads who shares something with the user, if the request may be about
// that, and goes to the account that the address means.
func (q *request) meet(also ...address) error {
	hosted := func(a address) bool {
		_, _, is := groupware.ReadHostedName(a.collection)

		return is
	}

	if q.at.level >= atCollection && !hosted(q.at) && !slices.ContainsFunc(also, hosted) {
		return nil
	}

	var err error
	if q.hosts, err = q.service.Hosts(q.ctx, q.person); err != nil || !hosted(q.at) {
		return err
	}

	there := q.visitor(q.at)
	if there == nil {
		return store.ErrNotFound
	}

	q.user = there

	return nil
}

// meetAll reads who shares something with the user, whatever the address is.
func (q *request) meetAll() (err error) {
	if q.hosts == nil {
		q.hosts, err = q.service.Hosts(q.ctx, q.person)
	}

	return err
}

// visitor is the user in the account where a collection lies, nil if it is not
// shared with them.
func (q *request) visitor(a address) *groupware.User {
	account, _, hosted := groupware.ReadHostedName(a.collection)
	if !hosted {
		return q.person
	}

	if h := q.host(account); h != nil && h.of(q.collection) {
		return q.person.In(h.Account)
	}

	return nil
}

type host struct{ *groupware.Host }

func (h *host) of(k store.Kind) bool {
	return k == store.Calendar && (h.Calendars || h.TaskLists) || k == store.AddressBook && h.Contacts
}

func (q *request) host(account int64) *host {
	for _, h := range q.hosts {
		if h.ID == account {
			return &host{h}
		}
	}

	return nil
}

// collectionNamed finds a collection by its name in the home of the user.
func (q *request) collectionNamed(r *groupware.Reader, name string) (*store.Collection, error) {
	account, id, hosted := groupware.ReadHostedName(name)

	switch {
	case !hosted && r.IsOwner():
		for _, k := range q.kinds {
			if c, err := r.CollectionNamed(q.ctx, k, name); !errors.Is(err, store.ErrNotFound) {
				return c, err
			}
		}

		return nil, store.ErrNotFound
	case !hosted || r.IsOwner() || r.ID != account:
		return nil, store.ErrNotFound
	}

	all, err := q.collections(r)
	if at := slices.IndexFunc(all, func(c *store.Collection) bool { return c.ID == id }); at >= 0 {
		return all[at], err
	}

	return nil, errors.Join(err, store.ErrNotFound)
}

// collections are those that lie in a home.
func (q *request) collections(r *groupware.Reader) (all []*store.Collection, _ error) {
	for _, k := range q.kinds {
		some, err := r.Collections(q.ctx, k)
		if err != nil {
			return nil, err
		}

		all = append(all, some...)
	}

	return all, nil
}

// homeName is the name of a collection in the home of the user.
func homeName(r *groupware.Reader, c *store.Collection) string {
	if r.IsOwner() {
		return c.Name
	}

	return groupware.HostedName(r.ID, c.ID)
}

// guests calls f with the collections of others to which the user subscribes.
func (q *request) guests(f func(*resource) error) error {
	for _, h := range q.hosts {
		if !h.Subscribed && !h.TaskLists || !(&host{h}).of(q.collection) {
			continue
		}

		err := q.service.Read(q.ctx, q.person.In(h.Account), func(r *groupware.Reader) error {
			all, err := q.collections(r)
			if err != nil {
				return err
			}

			for _, c := range all {
				if c.Data["isSubscribed"] == false {
					continue
				}

				if err := f(&resource{at: address{atCollection, q.person.Account, homeName(r, c), ""}, r: r, c: c}); err != nil {
					return err
				}
			}

			return nil
		})
		if err != nil && !errors.Is(err, groupware.ErrNotFound) { // the share may just have ended
			return err
		}
	}

	return nil
}

// aggregated are the privileges that others contain (RFC 6638, section 6.3).
var aggregated = map[level][]string{
	atInbox:  {"schedule-deliver", "schedule-deliver-invite", "schedule-deliver-reply", "schedule-query-freebusy"},
	atOutbox: {"schedule-send", "schedule-send-invite", "schedule-send-reply", "schedule-send-freebusy"},
}

// privileges are what the user may do with a resource (RFC 3744).
func (q *request) privileges(s *resource) []string {
	all := []string{"read", "read-current-user-privilege-set"}

	switch {
	case s.at.level == atInbox:
		return append(all, "all", "write", "write-properties", "write-content", "unbind", "read-acl")
	case s.r.IsOwner() && owned(s) && s.at.account == q.person.Account:
		return append(all, "all", "write", "write-properties", "write-content", "bind", "unbind", "read-acl")
	case s.c == nil:
		return all
	}

	// Properties are those of each person.
	switch rights := s.r.Rights(s.c); {
	case rights&groupware.MayWriteAll != 0:
		return append(all, "write", "write-properties", "write-content", "bind", "unbind")
	case rights&groupware.MayWriteOwn != 0:
		return append(all, "write-properties", "write-content", "bind", "unbind")
	}

	return append(all, "write-properties")
}

// shares are the rights of others in a collection.
func (q *request) shares(s *resource) (map[string]groupware.Rights, error) {
	if q.shared[s.r] == nil {
		all, err := s.r.ShareWith(q.ctx)
		if err != nil {
			return nil, err
		}

		if q.shared == nil {
			q.shared = map[*groupware.Reader]map[string]map[string]groupware.Rights{}
		}

		q.shared[s.r] = all
	}

	return q.shared[s.r][s.c.ID], nil
}

func resourceType(q *request, s *resource) (*node, error) {
	n := dav("resourcetype")

	switch s.at.level {
	case atObject:
		return n, nil
	case atPrincipal:
		return n.Add(dav("collection"), dav("principal")), nil
	case atInbox, atOutbox:
		return n.Add(dav("collection"), davxml.New(davxml.CalDAV, map[level]string{atInbox: "schedule-inbox", atOutbox: "schedule-outbox"}[s.at.level])), nil
	case atCollection:
		n.Add(dav("collection"), davxml.New(q.space, map[store.Kind]string{store.Calendar: "calendar", store.AddressBook: "addressbook"}[q.collection]))

		if !s.r.IsOwner() {
			return n.Add(davxml.New(davxml.Server, "shared")), nil
		}

		all, err := q.shares(s)
		if len(all) > 0 {
			n.Add(davxml.New(davxml.Server, "shared-owner"))
		}

		return n, err
	}

	return n.Add(dav("collection")), nil
}

// Sharing in the way of CalendarServer: caldav-sharing by Daboo and York.

func mayShare(s *resource) bool {
	return s.at.level == atCollection && s.r.Rights(s.c)&groupware.MayShare != 0
}

var sharingProperties = map[davxml.Name]property{
	name(davxml.Server, "allowed-sharing-modes"): only(mayShare, fixed(func(*request, *resource) *node {
		return davxml.New(davxml.Server, "allowed-sharing-modes", davxml.New(davxml.Server, "can-be-shared"))
	})),
	name(davxml.Server, "invite"): only(at(atCollection), invite),
}

const (
	// urn begins the address of a principal that has no other.
	urn = "urn:syncbinder:principal:"

	readingRights = groupware.MayReadFreeBusy | groupware.MayReadItems | groupware.MayUpdatePrivate
	writingRights = readingRights | groupware.MayWriteAll | groupware.MayWriteOwn | groupware.MayRSVP
)

func shareAddress(id, name string) string {
	if !strings.HasPrefix(id, store.GroupPrefix) {
		if all := groupware.AddressesOf(name); len(all) > 0 {
			return all[0]
		}
	}

	return urn + groupware.PublicID(id)
}

func sharee(id, name, display string, rights groupware.Rights) *node {
	if display == "" {
		display = name
	}

	access := "read"
	if rights&groupware.MayWriteAll != 0 {
		access = "read-write"
	}

	return davxml.New(davxml.Server, "user", davxml.Href(shareAddress(id, name)), davxml.Text(davxml.Server, "common-name", display),
		davxml.New(davxml.Server, "invite-accepted"), davxml.New(davxml.Server, "access", davxml.New(davxml.Server, access)))
}

// invite says with whom a calendar is shared. Who may not share it learns only
// of its owner and of themselves.
func invite(q *request, s *resource) (*node, error) {
	n := davxml.New(davxml.Server, "invite")

	if !s.r.IsOwner() {
		n.Add(davxml.New(davxml.Server, "organizer", davxml.Href(q.href(address{level: atPrincipal, account: s.r.ID})),
			davxml.Text(davxml.Server, "common-name", s.r.Shown())))
	}

	if !mayShare(s) {
		return n.Add(sharee(store.PersonPrefix+q.person.Subject, q.person.Name, q.person.DisplayName, s.r.Rights(s.c))), nil
	}

	all, err := q.shares(s)
	if err != nil {
		return nil, err
	}

	if len(all) == 0 && s.r.IsOwner() {
		return nil, nil //nolint:nilnil // it is not shared
	}

	known, err := s.r.Known(q.ctx, jsobj.SortedKeys(all))

	for _, p := range known {
		if rights := all[p.ID]; rights&groupware.MayReadItems != 0 {
			n.Add(sharee(p.ID, p.Name, p.Display, rights))
		}
	}

	return n, err
}

// wish is what a request wants to give a principal.
type wish struct {
	ref     string
	id      string // of the principal, empty if nobody knows it
	on, all bool   // whether to read, and to write
}

// maxWishes bounds the names that Nauthilus is asked for at once.
const maxWishes = 100

func (q *request) wishes() (all []*wish, _ error) {
	for _, c := range q.body.Children {
		set := c.Is(davxml.Server, "set")
		if !set && !c.Is(davxml.Server, "remove") {
			continue
		}

		if len(all) == maxWishes {
			return nil, refuse(http.StatusForbidden, "the request names too many")
		}

		w := &wish{ref: c.Get(davxml.DAV, "href").Value(), on: set, all: c.Get(davxml.Server, "read-write") != nil}
		all = append(all, w)

		var err error
		if w.id, err = q.sharee(w.ref); err != nil {
			return nil, err
		}
	}

	if len(all) == 0 {
		return nil, refuse(http.StatusBadRequest, "the request names nobody")
	}

	return all, nil
}

// post answers the request CS:share.
func (q *request) post() error {
	if q.at.level == atOutbox {
		return q.freeTime()
	}

	if !q.body.Is(davxml.Server, "share") {
		return refuse(http.StatusForbidden, "only a request to share is possible here")
	}

	wishes, err := q.wishes()
	if err != nil {
		return err
	}

	if slices.ContainsFunc(wishes, func(w *wish) bool { return w.id == "" }) { // either all changes count or none
		out := dav("multistatus")

		for _, w := range wishes {
			status := http.StatusFailedDependency
			if w.id == "" {
				status = http.StatusNotFound
			}

			out.Add(dav("response", davxml.Href(w.ref), statusLine(status)))
		}

		q.xml(http.StatusMultiStatus, out)

		return nil
	}

	if err := q.write(func(w *groupware.Writer) error {
		s, err := q.open(&w.Reader, q.at)
		if err != nil {
			return err
		}

		if err := q.fits(true); err != nil {
			return err
		}

		have, err := q.shares(s)
		if err != nil {
			return err
		}

		want := map[string]groupware.Rights{}
		for _, one := range wishes {
			want[one.id] = newRights(have[one.id], one.on, one.all) & groupware.AllRights(s.c.Kind)
		}

		return w.Share(q.ctx, s.c, want)
	}); err != nil {
		return err
	}

	q.w.Header().Set("Cache-Control", "no-cache")
	q.w.WriteHeader(http.StatusOK)

	return nil
}

// newRights turns the two levels that a program knows into rights. Finer ones
// stay as long as they are on the same level.
func newRights(have groupware.Rights, on, all bool) groupware.Rights {
	reads, writes := have&groupware.MayReadItems != 0, have&groupware.MayWriteAll != 0

	switch {
	case !on:
		return 0
	case reads && writes == all:
		return have
	case all:
		return have | writingRights
	}

	return groupware.Kept(have, readingRights)
}

// sharee finds the principal that an address means, "" if there is none.
func (q *request) sharee(ref string) (string, error) {
	var (
		found []store.Principal
		err   error
	)

	if id, ok := strings.CutPrefix(ref, urn); ok {
		found, err = q.service.Principals(q.ctx, q.person, []string{groupware.PrincipalOf(id)})
	} else if a := q.refer(ref); a.level == atPrincipal {
		if err := q.meetAll(); err != nil {
			return "", err
		}

		if h := q.host(a.account); h != nil {
			return h.PrincipalID(), nil
		}
	} else if ref != "" {
		found, err = q.service.Named(q.ctx, q.person, ref)
	}

	if err != nil || len(found) == 0 {
		return "", err
	}

	// A person comes before a group with the same name.
	if at := slices.IndexFunc(found, func(p store.Principal) bool { return strings.HasPrefix(p.ID, store.PersonPrefix) }); at >= 0 {
		return found[at].ID, nil
	}

	return found[0].ID, nil
}

// across copies or moves an object between two accounts: it is written as a
// program would write it that read it before.
func (q *request) across(there *groupware.User, to address) (created bool, err error) {
	err = q.service.WriteBoth(q.ctx, q.user, there, func(from, into *groupware.Writer) error {
		text, err := q.leaving(&from.Reader)
		if err != nil {
			return err
		}

		q.organize(into)

		if created, err = q.store(into, to, text, q.overwrite); err == nil {
			err = q.tagAt(into, to)
		}

		if err != nil || q.r.Method != "MOVE" {
			return err
		}

		q.organize(from)

		s, err := q.open(&from.Reader, q.at)
		if err != nil {
			return err
		}

		return from.DeleteResource(q.ctx, s.c, s.entry)
	})

	return created, err
}

// errLeaves refuses to move an object out of a collection of somebody else
// (caldav-sharing, section 5.5.5).
var errLeaves = condition(http.StatusForbidden, dav("need-privileges"), "the object cannot leave its collection")

// leaving returns the text of an object that goes to another account.
func (q *request) leaving(r *groupware.Reader) (string, error) {
	q.access = r.Access()

	s, err := q.open(r, q.at)
	if err != nil {
		return "", err
	}

	if err := errors.Join(q.condition(r), q.matches(s.entry), q.load(s)); err != nil {
		return "", err
	}

	if !r.IsOwner() {
		if q.r.Method == "MOVE" {
			return "", errLeaves
		}

		if slices.ContainsFunc(s.items, func(i *store.Item) bool { return i.Private }) {
			return "", condition(http.StatusForbidden, dav("need-privileges"), "what is private cannot be copied")
		}
	}

	var want *node
	if q.collection == store.AddressBook {
		want = davxml.New(davxml.CardDAV, "address-data").With("version", "4.0")
	}

	text, _, err := q.tree.write(q.ctx, r, s.c, s.items, want)

	return text, err
}
