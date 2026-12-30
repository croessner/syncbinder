// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/davxml"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
)

// maxAnswer bounds the contents of objects in one answer, in bytes.
const maxAnswer = 64 << 20

// batch is how many objects are read at once.
const batch = 200

var (
	davReports = map[string]func(*request) error{
		"expand-property": (*request).expand, "principal-match": (*request).match, "principal-property-search": (*request).search,
		"principal-search-property-set": (*request).searchable, "acl-principal-prop-set": (*request).aclPrincipals, "sync-collection": (*request).sync,
	}
	protocolReports = map[store.Kind][]string{
		store.Calendar: {"calendar-query", "calendar-multiget", "free-busy-query"}, store.AddressBook: {"addressbook-query", "addressbook-multiget"},
	}
)

// reports are the reports that a resource knows.
func (t *tree) reports(l level) []davxml.Name {
	all := []davxml.Name{name(davxml.DAV, "expand-property"), name(davxml.DAV, "principal-match"), name(davxml.DAV, "principal-property-search"), name(davxml.DAV, "principal-search-property-set")}

	if l >= atHome {
		all = append(all, name(davxml.DAV, "acl-principal-prop-set"))
	}

	if l == atCollection {
		all = append(all, name(davxml.DAV, "sync-collection"))
	}

	if l == atInbox {
		all = append(all, name(t.space, "calendar-query"), name(t.space, "calendar-multiget"))
	}

	if l >= atCollection {
		for _, r := range protocolReports[t.collection] {
			if l == atCollection || r != "free-busy-query" {
				all = append(all, name(t.space, r))
			}
		}
	}

	return all
}

func (q *request) report() error {
	if q.body == nil {
		return refuse(http.StatusBadRequest, "the body is missing")
	}

	if !slices.Contains(q.reports(q.at.level), q.body.Name) {
		return condition(http.StatusForbidden, dav("supported-report"), "the report is not possible here")
	}

	if q.body.Name.Space == davxml.DAV {
		return davReports[q.body.Name.Local](q)
	}

	if q.at.level == atInbox {
		return q.reportInbox()
	}

	return q.tree.report(q.ctx, q, q.body.Name.Local)
}

// each calls f with resources of one collection until f returns false. If data is
// set, they have their contents.
func (q *request) each(all []*resource, data bool, f func(*resource) (bool, error)) error {
	for part := range slices.Chunk(all, batch) {
		var (
			uids []string
			with = map[string][]*resource{}
		)

		if data {
			for _, s := range part {
				if s.entry != nil && s.items == nil && !s.entry.Gone {
					uids, with[s.entry.UID] = append(uids, s.entry.UID), append(with[s.entry.UID], s)
				}
			}
		}

		if len(uids) > 0 {
			first := part[slices.IndexFunc(part, func(s *resource) bool { return s.entry != nil })]

			items, err := first.r.ItemsWith(q.ctx, first.c.Kind.Of(), uids...)
			if err != nil {
				return err
			}

			for _, i := range items {
				for _, s := range with[i.UID] {
					if slices.Contains(i.In, s.c.ID) {
						s.items = append(s.items, i)
					}
				}
			}
		}

		for _, s := range part {
			more, err := f(s)
			if !more || err != nil {
				return err
			}

			s.items, s.text = nil, ""
		}
	}

	return nil
}

// wantsData reports whether the client asked for the contents of objects.
func (q *request) wantsData() bool {
	p := q.body.Get(davxml.DAV, "prop")

	return p.Get(davxml.CalDAV, "calendar-data") != nil || p.Get(davxml.CardDAV, "address-data") != nil
}

// candidates are the objects at or in the place of the request that may have
// something in the period that during returns for the collection.
func (q *request) candidates(r *groupware.Reader, during func(*store.Collection) store.Range) (*resource, []*resource, error) {
	s, err := q.open(r, q.at)
	if err != nil {
		return nil, nil, err
	}

	in := during(s.c)
	in.Collections = []string{s.c.ID}

	if s.at.level == atObject {
		all, err := q.within(r, s.c, []*resource{s}, in)

		return s, all, err
	}

	// Without a header the depth is 0, and at a collection nothing matches.
	if d := q.r.Header.Get("Depth"); d != "1" && d != "infinity" {
		return s, nil, nil
	}

	if in.From.IsZero() && in.To.IsZero() {
		all, err := q.members(s)
		if err == nil {
			all, err = q.within(r, s.c, all, in)
		}

		return s, all, err
	}

	// A period has only a few of many.
	uids, err := r.UIDsIn(q.ctx, s.c.Kind.Of(), in)
	if err != nil {
		return nil, nil, err
	}

	entries, err := r.EntriesOf(q.ctx, s.c.ID, uids)
	if err != nil {
		return nil, nil, err
	}

	all := make([]*resource, len(entries))
	for i, e := range entries {
		all[i] = q.object(s, e)
	}

	return s, all, nil
}

// named returns the name of the object that an address in a request means, ""
// if it does not lie where the request goes.
func (q *request) named(ref *node) string {
	a := q.refer(ref.Value())
	if a.level != atObject || a.account != q.person.Account || a.collection != q.at.collection || q.at.level == atObject && a != q.at {
		return ""
	}

	return a.name
}

// path is a reference of the client in the form of all others in the answer (RFC
// 4918, section 8.3).
func (q *request) path(ref *node) string {
	if a := q.refer(ref.Value()); a.level != nowhere {
		return q.href(a)
	}

	if u, err := url.Parse(ref.Value()); err == nil && strings.HasPrefix(u.EscapedPath(), "/") {
		return u.EscapedPath()
	}

	return ref.Value()
}

// references are the addresses that the client names, each once.
func (q *request) references() []*node {
	known := map[string]bool{}

	return slices.DeleteFunc(q.body.All(davxml.DAV, "href"), func(ref *node) bool {
		p := q.path(ref)
		twice := known[p]
		known[p] = true

		return twice
	})
}

// multiget returns the objects that the client names.
func (q *request) multiget() error {
	out := dav("multistatus")
	refs := q.references()
	names := []string{}

	for _, ref := range refs {
		if n := q.named(ref); n != "" {
			names = append(names, n)
		}
	}

	if err := q.read(func(r *groupware.Reader) error {
		found, err := q.fetch(r, names)
		if err != nil {
			return err
		}

		for _, ref := range refs {
			n := found[q.named(ref)]
			if n == nil {
				n = dav("response", davxml.Href(q.path(ref)), statusLine(http.StatusNotFound))
			}

			out.Add(n)
		}

		return nil
	}); err != nil {
		return err
	}

	q.xml(http.StatusMultiStatus, out)

	return nil
}

// fetch describes the objects with these names.
func (q *request) fetch(r *groupware.Reader, names []string) (map[string]*node, error) {
	in, err := q.open(r, q.at)
	if err != nil {
		return nil, err
	}

	entries, err := r.Entries(q.ctx, in.c.ID, names)
	if err != nil {
		return nil, err
	}

	all := make([]*resource, len(entries))
	for i, e := range entries {
		all[i] = q.object(in, e)
	}

	found := map[string]*node{}

	return found, q.each(all, q.wantsData(), func(s *resource) (bool, error) {
		if q.size >= maxAnswer {
			found[s.at.name] = dav("response", davxml.Href(q.href(s.at)), statusLine(http.StatusInsufficientStorage))

			return true, nil
		}

		n, err := q.describe(s, q.body)
		found[s.at.name] = n

		return true, err
	})
}

// answerQuery describes the objects for which keep is true.
func (q *request) answerQuery(all []*resource, most int, keep func(*resource) (bool, error)) (*node, error) {
	out := dav("multistatus")

	return out, q.each(all, true, func(s *resource) (bool, error) {
		if err := q.ctx.Err(); err != nil {
			return false, err
		}

		switch ok, err := keep(s); {
		case errors.Is(err, groupware.ErrCalculate):
			return true, nil // one object must not hide the others
		case err != nil || !ok:
			return true, err
		}

		if len(out.Children) >= most {
			out.Add(q.cut())

			return false, nil
		}

		n, err := q.describe(s, q.body)
		if err != nil {
			return false, err
		}

		if out.Add(n); q.size >= maxAnswer {
			return false, condition(http.StatusForbidden, dav("number-of-matches-within-limits"), "the answer is too large, ask for less")
		}

		return true, nil
	})
}

// within returns the resources that may have something in the range.
func (q *request) within(r *groupware.Reader, c *store.Collection, all []*resource, in store.Range) ([]*resource, error) {
	uids, err := r.UIDsIn(q.ctx, c.Kind.Of(), in)
	if err != nil {
		return nil, err
	}

	there := make(map[string]bool, len(uids))
	for _, uid := range uids {
		there[uid] = true
	}

	return slices.DeleteFunc(all, func(s *resource) bool { return !there[s.entry.UID] }), nil
}

// expand answers expand-property (RFC 3253, section 3.8).
func (q *request) expand() error {
	out := dav("multistatus")

	if err := q.read(func(r *groupware.Reader) error {
		n, err := q.follow(r, q.at, q.body)
		out.Add(n)

		return err
	}); err != nil {
		return err
	}

	q.xml(http.StatusMultiStatus, out)

	return nil
}

func (q *request) follow(r *groupware.Reader, at address, want *node) (*node, error) {
	s, err := q.open(r, at)
	if err != nil {
		return nil, err
	}

	var found, missing []*node

	for _, w := range want.All(davxml.DAV, "property") {
		local, _ := w.Attr("name")

		space, ok := w.Attr("namespace")
		if !ok {
			space = davxml.DAV
		}

		p, err := q.property(s, name(space, local))
		if err != nil {
			return nil, err
		}

		if p == nil {
			missing = append(missing, davxml.New(space, local))

			continue
		}

		if len(w.Children) > 0 {
			for i, ref := range p.Children {
				if a := q.refer(ref.Value()); ref.Is(davxml.DAV, "href") && a.level != nowhere {
					if p.Children[i], err = q.follow(r, a, w); err != nil {
						return nil, err
					}
				}
			}
		}

		found = append(found, p)
	}

	return response(q.href(at), found, missing), nil
}

// principal answers with the principals for which wanted says so: that of the
// user, and more.
func (q *request) principal(wanted func(*resource) (bool, error), more ...int64) error {
	out := dav("multistatus")

	if err := q.read(func(r *groupware.Reader) error {
		for _, account := range slices.Compact(append([]int64{q.person.Account}, more...)) {
			s, err := q.open(r, address{level: atPrincipal, account: account})
			if err != nil {
				return err
			}

			ok, err := wanted(s)
			if err != nil {
				return err
			}

			if !ok {
				continue
			}

			n, err := q.describe(s, dav("propfind", orEmpty(q.body.Get(davxml.DAV, "prop"))))
			if err != nil {
				return err
			}

			out.Add(n)
		}

		return nil
	}); err != nil {
		return err
	}

	q.xml(http.StatusMultiStatus, out)

	return nil
}

// match answers principal-match (RFC 3744, section 9.3).
func (q *request) match() error {
	by := q.body.Get(davxml.DAV, "principal-property")
	if by == nil {
		return q.principal(func(*resource) (bool, error) { return q.at.level <= atPrincipal, nil })
	}

	if len(by.Children) != 1 {
		return refuse(http.StatusBadRequest, "one property is needed")
	}

	out := dav("multistatus")
	want := dav("propfind", orEmpty(q.body.Get(davxml.DAV, "prop")))

	var walk func(s *resource) error

	walk = func(s *resource) error {
		all, err := q.members(s)
		if err != nil {
			return err
		}

		for _, m := range all {
			p, err := q.property(m, by.Children[0].Name)
			if err != nil {
				return err
			}

			if p != nil && slices.ContainsFunc(p.All(davxml.DAV, "href"), func(h *node) bool { return h.Value() == own(q, atPrincipal) }) {
				n, err := q.describe(m, want)
				if err != nil {
					return err
				}

				out.Add(n)
			}

			if m.at.level < atObject {
				if err := walk(m); err != nil {
					return err
				}
			}
		}

		return nil
	}

	if err := q.read(func(r *groupware.Reader) error {
		s, err := q.open(r, q.at)
		if err != nil {
			return err
		}

		return walk(s)
	}); err != nil {
		return err
	}

	q.xml(http.StatusMultiStatus, out)

	return nil
}

// search answers principal-property-search (RFC 3744, section 9.4).
// It finds the user and those who share something with them.
func (q *request) search() error {
	test, _ := q.body.Attr("test")

	var hosts []int64
	for _, h := range q.hosts {
		hosts = append(hosts, h.ID)
	}

	return q.principal(func(s *resource) (bool, error) {
		if q.at.level > atPrincipals && q.body.Get(davxml.DAV, "apply-to-principal-collection-set") == nil {
			return false, nil
		}

		all := q.body.All(davxml.DAV, "property-search")

		for _, one := range all {
			hit, err := q.holds(s, one)
			if err != nil {
				return false, err
			}

			if hit == (test == "anyof") {
				return hit, nil
			}
		}

		return test != "anyof" && len(all) > 0, nil
	}, hosts...)
}

// holds reports whether all properties of a part of a search contain the text.
func (q *request) holds(s *resource, one *node) (bool, error) {
	text := strings.ToLower(one.Get(davxml.DAV, "match").Value())

	for _, want := range orEmpty(one.Get(davxml.DAV, "prop")).Children {
		p, err := q.property(s, want.Name)
		if err != nil {
			return false, err
		}

		if p == nil || !slices.ContainsFunc(append([]*node{p}, p.Children...), func(n *node) bool { return strings.Contains(strings.ToLower(n.Text), text) }) {
			return false, nil
		}
	}

	return true, nil
}

func (q *request) searchable() error {
	out := dav("principal-search-property-set")
	add := func(space, local, text string) {
		out.Add(dav("principal-search-property", dav("prop", davxml.New(space, local)), davxml.Text(davxml.DAV, "description", text).With("xml:lang", "en")))
	}

	if add(davxml.DAV, "displayname", "Name"); q.collection == store.Calendar {
		add(davxml.CalDAV, "calendar-user-address-set", "Address")
		add(davxml.CalDAV, "calendar-user-type", "Kind")
	}

	q.xml(http.StatusOK, out)

	return nil
}

// aclPrincipals answers acl-principal-prop-set. Of those who share a
// collection only the owner has a principal that everybody can see.
func (q *request) aclPrincipals() error {
	return q.principal(func(s *resource) (bool, error) {
		_, err := q.open(s.r, q.at)

		return err == nil && s.at.account == s.r.ID, err
	}, q.user.Account)
}
