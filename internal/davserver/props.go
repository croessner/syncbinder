// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/croessner/syncbinder/internal/davxml"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// resource is something at an address whose properties somebody wants.
type resource struct {
	at    address
	r     *groupware.Reader
	c     *store.Collection // at a collection and in it
	entry *store.Entry      // at an object
	items []*store.Item     // its contents, if known
}

// property returns the contents of a live property, nil if the resource has
// none.
type property func(q *request, s *resource) (*node, error)

func at(levels ...level) func(*resource) bool {
	return func(s *resource) bool { return slices.Contains(levels, s.at.level) }
}

func dav(local string, children ...*node) *node { return davxml.New(davxml.DAV, local, children...) }

func name(space, local string) davxml.Name { return davxml.Name{Space: space, Local: local} }

// only limits a property to some resources.
func only(where func(*resource) bool, p property) property {
	return func(q *request, s *resource) (*node, error) {
		if !where(s) {
			return nil, nil //nolint:nilnil // the resource has no such property
		}

		return p(q, s)
	}
}

// text makes a property of a text; an empty one is not there.
func text(space, local string, f func(q *request, s *resource) string) property {
	return func(q *request, s *resource) (*node, error) {
		if v := f(q, s); v != "" {
			return davxml.Text(space, local, v), nil
		}

		return nil, nil //nolint:nilnil // the resource has no such property
	}
}

func fixed(make func(q *request, s *resource) *node) property {
	return func(q *request, s *resource) (*node, error) { return make(q, s), nil }
}

func own(q *request, l level) string { return q.href(address{level: l, account: q.user.Account}) }

// common are the live properties of both protocols.
var common = map[davxml.Name]property{
	name(davxml.DAV, "resourcetype"): fixed(func(q *request, s *resource) *node {
		n := dav("resourcetype")

		switch s.at.level {
		case atObject:
			return n
		case atPrincipal:
			return n.Add(dav("collection"), dav("principal"))
		case atCollection:
			return n.Add(dav("collection"), davxml.New(q.space, map[store.Kind]string{store.Calendar: "calendar", store.AddressBook: "addressbook"}[q.collection]))
		}

		return n.Add(dav("collection"))
	}),
	name(davxml.DAV, "displayname"): text(davxml.DAV, "displayname", func(q *request, s *resource) string {
		switch s.at.level {
		case atPrincipal, atHome:
			if q.user.DisplayName != "" {
				return q.user.DisplayName
			}

			return q.user.Name
		case atCollection:
			return jsobj.Text(s.c.Data, "name")
		}

		return ""
	}),
	name(davxml.DAV, "getetag"): only(at(atObject), text(davxml.DAV, "getetag", func(q *request, s *resource) string { return etags(q.collection, s.entry)[0] })),
	name(davxml.DAV, "getcontenttype"): only(at(atObject), text(davxml.DAV, "getcontenttype", func(q *request, _ *resource) string {
		return q.contentType
	})),
	name(davxml.DAV, "current-user-principal"): fixed(func(q *request, _ *resource) *node {
		return dav("current-user-principal", davxml.Href(own(q, atPrincipal)))
	}),
	name(davxml.DAV, "principal-URL"): only(at(atPrincipal), fixed(func(q *request, _ *resource) *node {
		return dav("principal-URL", davxml.Href(own(q, atPrincipal)))
	})),
	name(davxml.DAV, "principal-collection-set"): fixed(func(q *request, _ *resource) *node {
		return dav("principal-collection-set", davxml.Href(q.href(address{level: atPrincipals})))
	}),
	name(davxml.DAV, "alternate-URI-set"): only(at(atPrincipal), fixed(func(*request, *resource) *node { return dav("alternate-URI-set") })),
	name(davxml.DAV, "group-membership"):  only(at(atPrincipal), fixed(func(*request, *resource) *node { return dav("group-membership") })),
	name(davxml.DAV, "owner"): only(owned, fixed(func(q *request, _ *resource) *node {
		return dav("owner", davxml.Href(own(q, atPrincipal)))
	})),
	name(davxml.DAV, "current-user-privilege-set"): fixed(func(q *request, s *resource) *node {
		n := dav("current-user-privilege-set")

		names := []string{"read", "read-current-user-privilege-set"}
		if owned(s) {
			names = append(names, "all", "write", "write-properties", "write-content", "bind", "unbind", "read-acl")
		}

		for _, p := range names {
			n.Add(dav("privilege", dav(p)))
		}

		if q.collection == store.Calendar && s.at.level == atCollection {
			n.Add(dav("privilege", davxml.New(davxml.CalDAV, "read-free-busy")))
		}

		return n
	}),
	name(davxml.DAV, "supported-privilege-set"): only(owned, fixed(func(q *request, _ *resource) *node { return supportedPrivileges(q) })),
	name(davxml.DAV, "acl"): only(owned, fixed(func(*request, *resource) *node {
		return dav("acl", dav("ace", dav("principal", dav("property", dav("owner"))), dav("grant", dav("privilege", dav("all"))), dav("protected")))
	})),
	name(davxml.DAV, "acl-restrictions"): only(owned, fixed(func(*request, *resource) *node {
		return dav("acl-restrictions", dav("grant-only"), dav("no-invert"))
	})),
	name(davxml.DAV, "supported-report-set"): fixed(func(q *request, s *resource) *node {
		n := dav("supported-report-set")
		for _, r := range q.reports(s.at.level) {
			n.Add(dav("supported-report", dav("report", davxml.New(r.Space, r.Local))))
		}

		return n
	}),
	name(davxml.DAV, "sync-token"): only(at(atCollection), text(davxml.DAV, "sync-token", func(_ *request, s *resource) string {
		return tokenOf(s).String()
	})),
	name(davxml.Server, "getctag"): only(at(atCollection), text(davxml.Server, "getctag", func(_ *request, s *resource) string {
		return tokenOf(s).String()
	})),
	name(davxml.DAV, "quota-used-bytes"):      only(at(atHome, atCollection), quota("quota-used-bytes", false)),
	name(davxml.DAV, "quota-available-bytes"): only(at(atHome, atCollection), quota("quota-available-bytes", true)),
}

func owned(s *resource) bool { return s.at.level >= atHome || s.at.level == atPrincipal }

func quota(local string, left bool) property {
	return func(q *request, s *resource) (*node, error) {
		if q.quota == nil {
			u, err := s.r.Usage(q.ctx)
			if err != nil {
				return nil, err
			}

			q.quota = &u
		}

		n := q.quota.ItemBytes + q.quota.FileBytes
		if left {
			n = max(0, q.user.Tenant.Limits.Bytes-n)
		}

		return davxml.Text(davxml.DAV, local, strconv.FormatInt(n, 10)), nil
	}
}

func supportedPrivileges(q *request) *node {
	one := func(name, text string, more ...*node) *node {
		return dav("supported-privilege", append([]*node{dav("privilege", dav(name)), davxml.Text(davxml.DAV, "description", text)}, more...)...)
	}

	read := one("read", "Read")
	if q.collection == store.Calendar {
		read.Add(dav("supported-privilege", dav("privilege", davxml.New(davxml.CalDAV, "read-free-busy")), davxml.Text(davxml.DAV, "description", "Read free and busy times")))
	}

	return dav("supported-privilege-set", one("all", "Everything", read, one("write", "Write", one("write-properties", "Change properties"),
		one("write-content", "Change contents"), one("bind", "Add"), one("unbind", "Remove")), one("read-acl", "Read the rights"),
		one("read-current-user-privilege-set", "Read the own rights")))
}

// live finds a live property.
func (s *Server) live(n davxml.Name) property {
	if p := common[n]; p != nil {
		return p
	}

	return s.properties()[n]
}

// quiet are the properties that allprop leaves out because it may (RFC 3744,
// section 5, RFC 4791, section 5.2).
var quiet = []string{
	"acl", "acl-restrictions", "supported-privilege-set", "current-user-privilege-set", "principal-collection-set", "alternate-URI-set", "group-membership",
	"supported-report-set", "quota-used-bytes", "quota-available-bytes", "sync-token", "owner", "current-user-principal", "principal-URL",
}

// get returns a property of a resource, nil if it has none of this name.
func (q *request) property(s *resource, n davxml.Name) (*node, error) {
	if p := q.live(n); p != nil {
		return p(q, s)
	}

	if s.at.level != atCollection {
		return nil, nil //nolint:nilnil // only collections have others
	}

	raw, ok := jsobj.Inner(s.c.Data, groupware.DAVProperties)[deadName(n)].(string)
	if !ok {
		return nil, nil //nolint:nilnil // the resource has no such property
	}

	return davxml.Parse(strings.NewReader(raw))
}

func deadName(n davxml.Name) string { return "{" + n.Space + "}" + n.Local }

func nameOf(dead string) davxml.Name {
	space, local, _ := strings.Cut(strings.TrimPrefix(dead, "{"), "}")

	return name(space, local)
}

func (q *request) names(s *resource, all bool) (names []davxml.Name) {
	for _, m := range []map[davxml.Name]property{common, q.properties()} {
		for n := range maps.Keys(m) {
			if all || n.Space == davxml.DAV && !slices.Contains(quiet, n.Local) {
				names = append(names, n)
			}
		}
	}

	if s.at.level == atCollection {
		for _, dead := range jsobj.Keys(s.c.Data[groupware.DAVProperties]) {
			names = append(names, nameOf(dead))
		}
	}

	slices.SortFunc(names, func(a, b davxml.Name) int { return strings.Compare(a.Space+" "+a.Local, b.Space+" "+b.Local) })

	return names
}

func statusLine(status int) *node {
	return davxml.Text(davxml.DAV, "status", "HTTP/1.1 "+strconv.Itoa(status)+" "+http.StatusText(status))
}

func propstat(status int, props []*node, more ...*node) *node {
	return dav("propstat", append([]*node{dav("prop", props...), statusLine(status)}, more...)...)
}

// describe answers what a request wants to know about a resource. want is an
// element with prop, allprop or propname in it.
func (q *request) describe(s *resource, want *node) (*node, error) {
	var (
		found, missing []*node
		asked          = want.Get(davxml.DAV, "prop")
	)

	if asked == nil {
		var err error
		if found, err = q.all(s, want.Get(davxml.DAV, "propname") != nil); err != nil {
			return nil, err
		}

		asked = orEmpty(want.Get(davxml.DAV, "include"))
	}

	for _, n := range asked.Children {
		p, err := q.part(s, n)
		if errors.Is(err, groupware.ErrCalculate) {
			// One object must not hide the others.
			q.log.Warn("object cannot be written", "protocol", q.root, "account", q.user.Name, "name", s.at.name, "error", err)

			return dav("response", davxml.Href(q.href(s.at)), statusLine(http.StatusInternalServerError)), nil
		}

		if err != nil {
			return nil, err
		}

		if p == nil {
			missing = append(missing, davxml.New(n.Name.Space, n.Name.Local))
		} else {
			found = append(found, p)
		}
	}

	if strings.Contains(q.r.Header.Get("Prefer"), "return=minimal") || q.r.Header.Get("Brief") == "t" {
		missing = nil
	}

	return response(q.href(s.at), found, missing), nil
}

// response says which properties a resource has and which not.
func response(href string, found, missing []*node) *node {
	out := dav("response", davxml.Href(href))

	if len(found) > 0 || len(missing) == 0 {
		out.Add(propstat(http.StatusOK, found))
	}

	if len(missing) > 0 {
		out.Add(propstat(http.StatusNotFound, missing))
	}

	return out
}

func orEmpty(prop *node) *node {
	if prop == nil {
		return dav("prop")
	}

	return prop
}

// all returns the properties of a resource, or only the names of all it has.
func (q *request) all(s *resource, namesOnly bool) (found []*node, err error) {
	for _, n := range q.names(s, namesOnly) {
		p, err := q.property(s, n)
		if err != nil {
			return nil, err
		}

		if p != nil && namesOnly {
			p = davxml.New(n.Space, n.Local)
		}

		if p != nil {
			found = append(found, p)
		}
	}

	return found, nil
}

// part returns a property, or the contents of an object in a report.
func (q *request) part(s *resource, n *node) (*node, error) {
	data := map[store.Kind]string{store.Calendar: "calendar-data", store.AddressBook: "address-data"}[q.collection]
	if !n.Is(q.space, data) {
		return q.property(s, n.Name)
	}

	if s.at.level != atObject || q.r.Method != "REPORT" {
		return nil, nil //nolint:nilnil // it is no property
	}

	if err := q.load(s); err != nil {
		return nil, err
	}

	text, _, err := q.tree.write(q.ctx, s.r, s.c, s.items, n)
	q.size += len(text)

	if err != nil {
		return nil, err
	}

	out := davxml.Text(q.space, data, text)
	out.Attrs = n.Attrs

	return out, nil
}

func (q *request) load(s *resource) (err error) {
	if s.items == nil {
		s.items, err = s.r.Resource(q.ctx, s.c, s.entry)
	}

	return err
}

// open finds what is at an address.
func (q *request) open(r *groupware.Reader, a address) (*resource, error) {
	s := &resource{at: a, r: r}

	if a.level == nowhere || (a.level == atPrincipal || a.level >= atHome) && a.account != q.user.Account {
		return nil, store.ErrNotFound
	}

	var err error

	if a.level >= atCollection {
		if s.c, err = r.CollectionNamed(q.ctx, q.collection, a.collection); err != nil {
			return nil, err
		}
	}

	if a.level == atObject {
		s.entry, err = r.Entry(q.ctx, s.c.ID, a.name)
	}

	return s, err
}

// members returns what lies directly in a resource.
func (q *request) members(s *resource) (all []*resource, err error) {
	add := func(a address) { all = append(all, &resource{at: a, r: s.r}) }

	switch s.at.level {
	case atRoot:
		add(address{level: atPrincipals})
		add(address{level: atHomes})
	case atPrincipals:
		add(address{level: atPrincipal, account: q.user.Account})
	case atHomes:
		add(address{level: atHome, account: q.user.Account})
	case atHome:
		found, err := s.r.Collections(q.ctx, q.collection)
		if err != nil {
			return nil, err
		}

		for _, c := range found {
			all = append(all, &resource{at: address{atCollection, q.user.Account, c.Name, ""}, r: s.r, c: c})
		}
	case atCollection:
		found, err := s.r.Entries(q.ctx, s.c.ID, nil)
		if err != nil {
			return nil, err
		}

		for _, e := range found {
			all = append(all, q.object(s, e))
		}
	}

	return all, nil
}

func (q *request) object(in *resource, e *store.Entry) *resource {
	return &resource{at: address{atObject, q.user.Account, in.c.Name, e.Name}, r: in.r, c: in.c, entry: e}
}

func (q *request) propfind() error {
	depth := q.r.Header.Get("Depth")
	if depth != "0" && depth != "1" {
		return condition(http.StatusForbidden, dav("propfind-finite-depth"), "the depth has to be 0 or 1")
	}

	want := q.body
	if want == nil {
		want = dav("propfind", dav("allprop"))
	} else if !want.Is(davxml.DAV, "propfind") {
		return refuse(http.StatusBadRequest, "the body is no propfind")
	}

	out := dav("multistatus")

	if err := q.read(func(r *groupware.Reader) error {
		s, err := q.open(r, q.at)
		if err != nil {
			return err
		}

		all := []*resource{s}

		if depth == "1" {
			in, err := q.members(s)
			if err != nil {
				return err
			}

			all = append(all, in...)
		}

		for _, s := range all {
			n, err := q.describe(s, want)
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
