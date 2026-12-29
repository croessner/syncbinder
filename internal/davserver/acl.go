// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"net/http"
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/davxml"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// The shares of a collection as an ACL (RFC 3744): one entry for each person or
// group, which only grants, and one of the owner that nobody can change.

// grants are the privileges that stand for rights.
func (q *request) grants(rights groupware.Rights) (all []davxml.Name) {
	switch {
	case rights&groupware.MayReadItems != 0:
		all = append(all, name(davxml.DAV, "read"))
	case rights&groupware.MayReadFreeBusy != 0:
		return []davxml.Name{name(davxml.CalDAV, "read-free-busy")}
	}

	switch {
	case rights&groupware.MayWriteAll != 0:
		all = append(all, name(davxml.DAV, "write"))
	case rights&groupware.MayWriteOwn != 0: // new objects, and only those later on
		all = append(all, name(davxml.DAV, "bind"))
	}

	return all
}

func acl(q *request, s *resource) (*node, error) {
	out := dav("acl", dav("ace", dav("principal", dav("property", dav("owner"))), dav("grant", dav("privilege", dav("all"))), dav("protected")))

	if s.c == nil {
		return out, nil
	}

	all, err := q.shares(s)
	if err != nil || len(all) == 0 {
		return out, err
	}

	if err := q.meetAll(); err != nil {
		return nil, err
	}

	known, err := s.r.Known(q.ctx, jsobj.SortedKeys(all))

	for _, p := range known {
		who := dav("authenticated")
		if p.ID != store.Everybody {
			who = davxml.Href(q.principalOf(p))
		}

		grant := dav("grant")
		for _, n := range q.grants(all[p.ID]) {
			grant.Add(dav("privilege", davxml.New(n.Space, n.Local)))
		}

		if len(grant.Children) > 0 {
			out.Add(dav("ace", dav("principal", who), grant))
		}
	}

	return out, err
}

// principalOf is the address of a principal: that of its resource if the user
// can see it.
func (q *request) principalOf(p store.Principal) string {
	for _, h := range q.hosts {
		if h.PrincipalID() == p.ID {
			return q.href(address{level: atPrincipal, account: h.ID})
		}
	}

	return shareAddress(p.ID, p.Name)
}

// setACL answers the method ACL, which replaces all entries that are not
// protected.
func (q *request) setACL() error {
	if !q.body.Is(davxml.DAV, "acl") {
		return refuse(http.StatusBadRequest, "the body is no acl")
	}

	entries := q.body.All(davxml.DAV, "ace")
	if len(entries) > maxWishes {
		return condition(http.StatusForbidden, dav("limited-number-of-aces"), "the request names too many")
	}

	want := map[string][]davxml.Name{}

	for _, e := range entries {
		id, err := q.entry(e)
		if err != nil {
			return err
		}

		if want[id] != nil {
			return condition(http.StatusForbidden, dav("no-ace-conflict"), "a principal can have one entry only")
		}

		for _, p := range e.Get(davxml.DAV, "grant").All(davxml.DAV, "privilege") {
			for _, n := range p.Children {
				want[id] = append(want[id], n.Name)
			}
		}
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

		give := map[string]groupware.Rights{}
		for id := range have {
			give[id] = 0
		}

		for id, names := range want {
			if give[id], err = q.granted(have[id], names); err != nil {
				return err
			}

			give[id] &= groupware.AllRights(s.c.Kind)
		}

		return w.Share(q.ctx, s.c, give)
	}); err != nil {
		return err
	}

	q.w.Header().Set("Cache-Control", "no-cache")
	q.w.WriteHeader(http.StatusOK)

	return nil
}

// entry finds the principal of an entry.
func (q *request) entry(e *node) (string, error) {
	who := e.Get(davxml.DAV, "principal")

	switch {
	case e.Get(davxml.DAV, "invert") != nil:
		return "", condition(http.StatusForbidden, dav("no-invert"), "an entry cannot mean all others")
	case e.Get(davxml.DAV, "deny") != nil:
		return "", condition(http.StatusForbidden, dav("grant-only"), "an entry can only grant")
	case who == nil || len(who.Children) != 1 || e.Get(davxml.DAV, "grant") == nil:
		return "", refuse(http.StatusBadRequest, "an entry needs a principal and a grant")
	case who.Get(davxml.DAV, "property").Get(davxml.DAV, "owner") != nil:
		return "", condition(http.StatusForbidden, dav("no-protected-ace-conflict"), "the owner has all rights")
	case who.Get(davxml.DAV, "authenticated") != nil:
		return store.Everybody, nil
	case who.Get(davxml.DAV, "href") == nil:
		return "", condition(http.StatusForbidden, dav("allowed-principal"), "only persons, groups and all users are possible")
	}

	id, err := q.sharee(who.Get(davxml.DAV, "href").Value())
	if err == nil && id == "" {
		err = condition(http.StatusForbidden, dav("recognized-principal"), "nobody knows the principal")
	}

	return id, err
}

// granted turns privileges into rights. Finer ones that somebody has stay if
// the entry is still what it was.
func (q *request) granted(have groupware.Rights, names []davxml.Name) (groupware.Rights, error) {
	order := func(a, b davxml.Name) int { return strings.Compare(a.Space+a.Local, b.Space+b.Local) }

	names = slices.CompactFunc(slices.SortedFunc(slices.Values(names), order), func(a, b davxml.Name) bool { return a == b })
	if was := slices.SortedFunc(slices.Values(q.grants(have)), order); slices.Equal(names, was) {
		return have, nil
	}

	if len(names) == 1 && names[0] == name(davxml.CalDAV, "read-free-busy") {
		return groupware.MayReadFreeBusy, nil
	}

	read, write := false, false

	for _, n := range names {
		switch n {
		case name(davxml.DAV, "read"):
			read = true
		case name(davxml.DAV, "write"):
			write = true
		case name(davxml.CalDAV, "read-free-busy"): // a part of read
		default:
			return 0, condition(http.StatusForbidden, dav("not-supported-privilege"), n.Local+" cannot be granted")
		}
	}

	if !read {
		return 0, condition(http.StatusForbidden, dav("not-supported-privilege"), "nobody can write without reading")
	}

	return newRights(have, true, write), nil
}
