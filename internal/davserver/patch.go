// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"cmp"
	"errors"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/croessner/syncbinder/internal/davxml"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// setter puts the value of a property into the data of a collection. A nil node
// removes it.
type setter func(q *request, r *groupware.Reader, data groupware.Object, n *node) error

func plain(property string) setter {
	return func(_ *request, _ *groupware.Reader, data groupware.Object, n *node) error {
		data[property] = nil
		if n != nil && n.Text != "" {
			data[property] = n.Text
		}

		return nil
	}
}

func setOrder(_ *request, _ *groupware.Reader, data groupware.Object, n *node) error {
	if data["sortOrder"] = nil; n == nil {
		return nil
	}

	v, err := strconv.ParseFloat(n.Value(), 64)
	if err != nil || math.IsNaN(v) {
		return refuse(http.StatusConflict, "the order is no number")
	}

	data["sortOrder"] = math.Trunc(min(max(v, 0), math.MaxInt32))

	return nil
}

// setters are the live properties that can be changed.
func (t *tree) setters() map[davxml.Name]setter {
	all := map[davxml.Name]setter{
		name(davxml.DAV, "displayname"): func(q *request, r *groupware.Reader, data groupware.Object, n *node) error {
			if n == nil || n.Value() == "" {
				if !r.IsOwner() {
					return nil // it stays as it is
				}

				n = davxml.Text(davxml.DAV, "displayname", q.at.collection)
			}

			return plain("name")(q, r, data, n)
		},
	}

	if t.collection == store.AddressBook {
		all[name(davxml.CardDAV, "addressbook-description")] = plain("description")

		return all
	}

	all[name(davxml.CalDAV, "calendar-description")] = plain("description")
	all[name(davxml.CalDAV, "calendar-timezone")] = setZone
	all[transparency] = setTransparency
	all[name(davxml.Apple, "calendar-color")] = setColor
	all[name(davxml.Apple, "calendar-order")] = setOrder

	return all
}

// change is a property that a request sets or removes.
type change struct {
	name  davxml.Name
	value *node // nil removes it
}

func changes(body *node) (all []change) {
	if body == nil {
		return nil
	}

	for _, part := range body.Children {
		for _, p := range part.All(davxml.DAV, "prop") {
			for _, n := range p.Children {
				switch {
				case part.Is(davxml.DAV, "set"):
					// The language belongs to the value (RFC 4918, section 4.3).
					if l := cmp.Or(p.Language(), part.Language(), body.Language()); l != "" && n.Language() == "" {
						n.With("xml:lang", l)
					}

					all = append(all, change{n.Name, n})
				case part.Is(davxml.DAV, "remove"):
					all = append(all, change{n.Name, nil})
				}
			}
		}
	}

	return all
}

// texts are the properties of a collection for people to read.
var texts = map[davxml.Name]bool{
	name(davxml.DAV, "displayname"): true, name(davxml.CalDAV, "calendar-description"): true, name(davxml.CardDAV, "addressbook-description"): true,
}

// keepText notes the language of a text, and what somebody else than the owner
// writes. It reports whether that is all to do: each person has their own
// description of a calendar (caldav-sharing, section 5.5.3).
func keepText(r *groupware.Reader, dead groupware.Object, c change) bool {
	if delete(dead, deadName(c.name)); c.value != nil && (c.value.Language() != "" || !r.IsOwner()) {
		dead[deadName(c.name)] = c.value.String()
	}

	return !r.IsOwner() && c.name.Local == "calendar-description"
}

// amend applies the changes to the data of a collection. It returns why single
// ones are not possible.
func (q *request) amend(r *groupware.Reader, k store.Kind, data groupware.Object, all []change) map[davxml.Name]*failure {
	bad := map[davxml.Name]*failure{}
	dead := jsobj.Clone(jsobj.Inner(data, groupware.DAVProperties))

	if dead == nil {
		dead = groupware.Object{}
	}

	setters := q.setters()

	for _, c := range all {
		if k == store.TaskList && c.name == transparency {
			continue // tasks never take time
		}

		if texts[c.name] && keepText(r, dead, c) {
			continue
		}

		if set := setters[c.name]; set != nil {
			if err := set(q, r, data, c.value); err != nil {
				bad[c.name] = q.explain(err)
			}

			continue
		}

		if q.live(c.name) != nil {
			bad[c.name] = condition(http.StatusForbidden, dav("cannot-modify-protected-property"), "the property cannot be changed")

			continue
		}

		if delete(dead, deadName(c.name)); c.value != nil {
			dead[deadName(c.name)] = c.value.String()
		}
	}

	if delete(data, groupware.DAVProperties); len(dead) > 0 {
		data[groupware.DAVProperties] = dead
	}

	return bad
}

// outcome says what happened to each property. Either all changes count or
// none.
func outcome(all []change, bad map[davxml.Name]*failure) []*node {
	var (
		out  []*node
		done []*node
	)

	for _, c := range all {
		n := davxml.New(c.name.Space, c.name.Local)

		f := bad[c.name]
		if f == nil {
			done = append(done, n)

			continue
		}

		var more []*node
		if f.cond != nil {
			more = append(more, dav("error", f.cond))
		}

		if f.text != "" {
			more = append(more, davxml.Text(davxml.DAV, "responsedescription", f.text))
		}

		out = append(out, propstat(f.status, []*node{n}, more...))
	}

	status := http.StatusOK
	if len(bad) > 0 {
		status = http.StatusFailedDependency
	}

	if len(done) > 0 {
		out = append(out, propstat(status, done))
	}

	return out
}

func (q *request) proppatch() error {
	if !q.body.Is(davxml.DAV, "propertyupdate") {
		return refuse(http.StatusBadRequest, "the body is no propertyupdate")
	}

	all := changes(q.body)
	bad := map[davxml.Name]*failure{}

	err := q.write(func(w *groupware.Writer) error {
		s, err := q.open(&w.Reader, q.at)
		if err != nil {
			return err
		}

		if s.at.level == atInbox {
			return q.setDefault(w, all, bad)
		}

		if s.at.level != atCollection {
			for _, c := range all {
				bad[c.name] = condition(http.StatusForbidden, dav("cannot-modify-protected-property"), "properties can be set on collections only")
			}

			return errNothing
		}

		if err := q.fits(true); err != nil {
			return err
		}

		data := jsobj.Clone(s.c.Data)
		if bad = q.amend(&w.Reader, s.c.Kind, data, all); len(bad) > 0 {
			return errNothing
		}

		_, err = w.UpdateCollection(q.ctx, s.c, data)

		return blame(err, all, bad)
	})
	if err != nil && !errors.Is(err, errNothing) {
		return err
	}

	q.xml(http.StatusMultiStatus, dav("multistatus", dav("response", append([]*node{davxml.Href(q.href(q.at))}, outcome(all, bad)...)...)))

	return nil
}

// setDefault changes the calendar that invitations arrive in (RFC 6638, section
// 9.2).
func (q *request) setDefault(w *groupware.Writer, all []change, bad map[davxml.Name]*failure) error {
	id := ""

	for _, c := range all {
		if c.name != name(davxml.CalDAV, "schedule-default-calendar-URL") {
			bad[c.name] = condition(http.StatusForbidden, dav("cannot-modify-protected-property"), "the property cannot be changed")

			continue
		}

		ref := c.value.Get(davxml.DAV, "href")
		if ref == nil {
			bad[c.name] = condition(http.StatusForbidden, davxml.New(davxml.CalDAV, "default-calendar-needed"), "invitations need a calendar")

			continue
		}

		to := q.refer(ref.Value())

		found, err := q.collectionNamed(&w.Reader, to.collection)
		if to.level != atCollection || to.account != q.person.Account || err != nil || found.Kind != store.Calendar {
			bad[c.name] = condition(http.StatusForbidden, davxml.New(davxml.CalDAV, "valid-schedule-default-calendar-URL"), "one of the own calendars is needed")

			continue
		}

		id = found.ID
	}

	if len(bad) > 0 || id == "" {
		return errNothing
	}

	_, err := w.SetDefault(q.ctx, store.Calendar, id)

	return err
}

// errNothing ends a change that changes nothing.
var errNothing = errors.New("nothing changed")

// blame turns a refused collection into one of its first property, because the
// answer has to name one.
func blame(err error, all []change, bad map[davxml.Name]*failure) error {
	var r *groupware.Refusal
	if len(all) == 0 || !errors.As(err, &r) || !errors.Is(r.Kind, groupware.ErrInvalid) {
		return err
	}

	bad[all[0].name] = refuse(http.StatusConflict, r.Error())

	return errNothing
}

// makeCollection answers MKCALENDAR (RFC 4791) and MKCOL (RFC 5689).
func (q *request) makeCollection() error {
	extended := q.r.Method == "MKCOL"
	if root := map[bool]davxml.Name{true: name(davxml.DAV, "mkcol"), false: name(davxml.CalDAV, "mkcalendar")}[extended]; q.body != nil && q.body.Name != root {
		return refuse(map[bool]int{true: http.StatusUnsupportedMediaType, false: http.StatusBadRequest}[extended], "the body has to be "+root.Local)
	}

	all := changes(q.body)
	bad := map[davxml.Name]*failure{}
	k, rest := q.typed(all, extended, bad)

	if extended && !slices.ContainsFunc(all, func(c change) bool { return c.name.Local == "resourcetype" }) {
		return condition(http.StatusForbidden, dav("valid-resourcetype"), "only a collection of the kind of this address is possible here")
	}

	err := q.write(func(w *groupware.Writer) error {
		_, err := q.collectionNamed(&w.Reader, q.at.collection)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}

		exists := err == nil
		if err := q.fits(exists); err != nil {
			return err
		}

		if exists {
			return condition(http.StatusMethodNotAllowed, dav("resource-must-be-null"), "exists already")
		}

		data := groupware.Object{"name": q.at.collection}
		maps.Copy(bad, q.amend(&w.Reader, k, data, rest))

		if len(bad) > 0 {
			return errNothing
		}

		_, err = w.AddCollection(q.ctx, k, q.at.collection, data)

		return blame(err, rest, bad)
	})

	switch {
	case errors.Is(err, errNothing) && extended:
		q.xml(http.StatusForbidden, dav("mkcol-response", outcome(all, bad)...))
	case errors.Is(err, errNothing):
		q.xml(http.StatusForbidden, davxml.New(davxml.CalDAV, "mkcalendar-response", outcome(all, bad)...))
	case err != nil:
		return err
	default:
		q.w.Header().Set("Cache-Control", "no-cache")
		q.w.WriteHeader(http.StatusCreated)
	}

	return nil
}

// typed reads which kind of collection the changes want, and returns the others.
func (q *request) typed(all []change, extended bool, bad map[davxml.Name]*failure) (k store.Kind, rest []change) {
	k = q.collection

	for _, c := range all {
		switch {
		case c.name == name(davxml.DAV, "resourcetype") && extended:
			want := davxml.New(q.space, map[store.Kind]string{store.Calendar: "calendar", store.AddressBook: "addressbook"}[q.collection])
			if c.value == nil || c.value.Get(davxml.DAV, "collection") == nil || c.value.Get(want.Name.Space, want.Name.Local) == nil || len(c.value.Children) != 2 {
				bad[c.name] = condition(http.StatusForbidden, dav("valid-resourcetype"), "only a collection of the kind of this address is possible here")
			}
		case c.name == name(davxml.CalDAV, "supported-calendar-component-set") && c.value != nil:
			var f *failure
			if k, f = kindOf(c.value); f != nil {
				bad[c.name] = f
			}
		default:
			rest = append(rest, c)
		}
	}

	return k, rest
}

// kindOf is the kind of the collection for these components. One for events
// and tasks is not possible, and nothing else than what was asked for may
// become of a request (RFC 4791, section 5.3.1).
func kindOf(set *node) (store.Kind, *failure) {
	if comps := set.All(davxml.CalDAV, "comp"); len(comps) == 1 {
		for _, k := range []store.Kind{store.Calendar, store.TaskList} {
			if v, _ := comps[0].Attr("name"); strings.EqualFold(v, componentOf(k)) {
				return k, nil
			}
		}
	}

	return store.Calendar, condition(http.StatusForbidden, davxml.New(davxml.CalDAV, "supported-calendar-component"), "a calendar is either for VEVENT or for VTODO")
}
