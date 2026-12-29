// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"errors"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/croessner/syncbinder/internal/davxml"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/icalconv"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// etags are those of all forms of an object: a contact has one for each version
// of vCard, because the texts differ. The first is that of what a program gets
// that asks for nothing special. access is that of the user in the account.
func etags(k store.Kind, access string, e *store.Entry) []string {
	n := strconv.FormatInt(e.Changed, 36)
	if access != "" { // what others see also depends on their rights
		n += "." + access
	}

	if k == store.AddressBook {
		return []string{`"` + n + `"`, `"` + n + `-4"`}
	}

	return []string{`"` + n + `"`}
}

// matches checks the headers If-Match and If-None-Match for a change of an
// object, nil if there is none.
func (q *request) matches(e *store.Entry) error {
	if err := q.unchanged(e); err != nil {
		return err
	}

	if e == nil {
		return q.fits(false)
	}

	return q.fits(true, etags(q.collection, q.access, e)...)
}

// fits checks both headers against the ETags of a resource. If-None-Match
// compares weakly (RFC 9110, section 13.1.2).
func (q *request) fits(exists bool, tags ...string) error {
	has := func(header, weak string) (there, found bool) {
		lines := q.r.Header.Values(header)
		for _, t := range strings.Split(strings.Join(lines, ","), ",") {
			t = strings.TrimSpace(t)
			found = found || exists && t == "*" || slices.Contains(tags, strings.TrimPrefix(t, weak))
		}

		return len(lines) > 0, found
	}

	if there, found := has("If-Match", ""); there && !found {
		return groupware.ErrPrecondition
	}

	if _, found := has("If-None-Match", "W/"); found {
		return groupware.ErrPrecondition
	}

	return nil
}

func (q *request) get() error {
	var text, contentType string

	if err := q.read(func(r *groupware.Reader) error {
		s, err := q.open(r, q.at)
		if err != nil {
			return err
		}

		want, tags := accepted(q.r), etags(q.collection, r.Access(), s.entry)

		tag := tags[0]
		if want != nil {
			tag = tags[len(tags)-1]
		}

		q.w.Header().Set("ETag", tag)
		q.tagged(s.entry, r.Access())
		q.w.Header().Set("Vary", "Accept, Authorization")

		if err := q.fits(true, tag); err != nil {
			return err
		}

		if err := q.load(s); err != nil {
			return err
		}

		text, contentType, err = q.tree.write(q.ctx, r, s.c, s.items, want)

		return err
	}); err != nil {
		if errors.Is(err, groupware.ErrPrecondition) && q.r.Header.Get("If-Match") == "" {
			q.w.WriteHeader(http.StatusNotModified)

			return nil
		}

		q.w.Header().Del("ETag")
		q.w.Header().Del("Schedule-Tag")

		return err
	}

	q.w.Header().Set("Content-Type", contentType)
	q.w.Header().Set("Content-Length", strconv.Itoa(len(text)))
	q.w.WriteHeader(http.StatusOK)

	if q.r.Method != http.MethodHead {
		_, _ = q.w.Write([]byte(text))
	}

	return nil
}

// accepted turns the header Accept into what a report would ask for: the
// version of a vCard.
func accepted(r *http.Request) *node {
	for _, a := range strings.Split(strings.Join(r.Header.Values("Accept"), ","), ",") {
		if t, p, err := mime.ParseMediaType(a); err == nil && t == cardType && p["version"] == "4.0" {
			return davxml.New(davxml.CardDAV, "address-data").With("version", "4.0")
		}
	}

	return nil
}

func (q *request) put() error {
	if t := q.r.Header.Get("Content-Type"); t != "" {
		t, _, _ = mime.ParseMediaType(t)
		if t != q.contentType && (q.collection != store.AddressBook || t != "text/x-vcard" && t != "text/directory") {
			local := map[store.Kind]string{store.Calendar: "supported-calendar-data", store.AddressBook: "supported-address-data"}[q.collection]

			return condition(http.StatusForbidden, davxml.New(q.space, local), "the type has to be "+q.contentType)
		}
	}

	// A part of a file is not a file.
	if q.r.Header.Get("Content-Range") != "" {
		return refuse(http.StatusBadRequest, "the whole object is needed")
	}

	// Files in the text take a third more room than their contents.
	text, err := q.readBody(int64(2*q.user.Tenant.Limits.ItemBytes + q.user.Tenant.Limits.FileBytes*3/2))
	if err != nil {
		return err
	}

	created := false

	if err := q.write(func(w *groupware.Writer) error {
		if created, err = q.store(w, q.at, text, q.matches); err == nil {
			err = q.tagAt(w, q.at)
		}

		return err
	}); err != nil {
		return err
	}

	// The object is not stored as it was sent. So there is no ETag here (RFC
	// 4791, section 5.3.4), and the program reads it again.
	q.w.WriteHeader(map[bool]int{true: http.StatusCreated, false: http.StatusNoContent}[created])

	return nil
}

// store writes the text of an object to an address.
func (q *request) store(w *groupware.Writer, to address, text string, match func(*store.Entry) error) (created bool, err error) {
	c, err := q.collectionNamed(&w.Reader, to.collection)
	if errors.Is(err, store.ErrNotFound) {
		return false, refuse(http.StatusConflict, "the collection does not exist")
	} else if err != nil {
		return false, err
	}

	uid, convert, err := q.tree.read(q.ctx, w, c, text)
	if err != nil {
		return false, err
	}

	return w.PutResource(q.ctx, c, to.name, uid, match, convert)
}

func (q *request) remove() error {
	if err := q.write(func(w *groupware.Writer) error {
		s, err := q.open(&w.Reader, q.at)
		if err != nil {
			return err
		}

		if s.at.level == atObject {
			if err := q.matches(s.entry); err != nil {
				return err
			}

			return w.DeleteResource(q.ctx, s.c, s.entry)
		}

		if err := q.fits(true); err != nil { // a collection has no ETag
			return err
		}

		if !w.IsOwner() { // the user does not want to see it any more
			data := jsobj.Clone(s.c.Data)
			data["isSubscribed"] = false
			_, err := w.UpdateCollection(q.ctx, s.c, data)

			return err
		}

		return w.DeleteCollection(q.ctx, s.c, true)
	}); err != nil {
		return err
	}

	q.w.WriteHeader(http.StatusNoContent)

	return nil
}

// transfer answers COPY and MOVE. The path of the destination counts; its host
// may be a name that only a proxy before this server knows.
func (q *request) transfer() error {
	to := q.destination()

	switch {
	case to.level == nowhere:
		return refuse(http.StatusBadGateway, "the destination is not on this server")
	case to.level != atObject:
		return refuse(http.StatusForbidden, "the destination has to be an object in a collection")
	case to.account != q.person.Account:
		return condition(http.StatusForbidden, dav("need-privileges"), "the destination belongs to somebody else")
	case to == q.at:
		return refuse(http.StatusForbidden, "source and destination are the same")
	}

	there := q.visitor(to)
	if there == nil {
		return refuse(http.StatusConflict, "the collection of the destination does not exist")
	}

	created := false

	if there.Account != q.user.Account {
		var err error
		if created, err = q.across(there, to); err != nil {
			return err
		}
	} else if err := q.write(func(w *groupware.Writer) error {
		s, err := q.open(&w.Reader, q.at)
		if err != nil {
			return err
		}

		if err := q.matches(s.entry); err != nil {
			return err
		}

		c, err := q.collectionNamed(&w.Reader, to.collection)
		if errors.Is(err, store.ErrNotFound) {
			return refuse(http.StatusConflict, "the collection of the destination does not exist")
		} else if err != nil {
			return err
		}

		if c.Kind != s.c.Kind {
			return icalconv.ErrComponent
		}

		if created, err = w.Transfer(q.ctx, s.c, s.entry, c, to.name, q.r.Method == "MOVE", q.overwrite); err == nil {
			err = q.tagAt(w, to)
		}

		return err
	}); err != nil {
		return err
	}

	q.w.WriteHeader(map[bool]int{true: http.StatusCreated, false: http.StatusNoContent}[created])

	return nil
}

// destination is where COPY and MOVE go to.
func (q *request) destination() address {
	ref := q.r.Header.Get("Destination")
	if ref == "" {
		return address{}
	}

	return q.place(ref)
}

// overwrite refuses to replace an object if the client does not want that.
func (q *request) overwrite(there *store.Entry) error {
	if there != nil && q.r.Header.Get("Overwrite") == "F" {
		return groupware.ErrPrecondition
	}

	return nil
}

// condition checks the header If (RFC 4918, section 10.4): one of its lists has
// to hold. There are no locks, so the only state tokens are those of
// synchronization.
func (q *request) condition(r *groupware.Reader) error {
	rest := strings.TrimSpace(q.r.Header.Get("If"))
	if rest == "" {
		return nil
	}

	at := q.at

	for rest != "" {
		if rest[0] == '<' {
			ref, more, ok := strings.Cut(rest[1:], ">")
			if !ok {
				return errIf
			}

			at, rest = q.place(ref), strings.TrimSpace(more)
		}

		holds, more, err := q.list(r, at, rest)
		if holds || err != nil {
			return err
		}

		rest = strings.TrimSpace(more)
	}

	return groupware.ErrPrecondition
}

var errIf = refuse(http.StatusBadRequest, "the header If is malformed")

// list checks the first list of conditions in text.
func (q *request) list(r *groupware.Reader, at address, text string) (holds bool, rest string, err error) {
	rest, ok := strings.CutPrefix(text, "(")
	if !ok {
		return false, "", errIf
	}

	states, err := q.states(r, at)
	if err != nil {
		return false, "", err
	}

	holds = true

	for {
		if rest = strings.TrimSpace(rest); rest == "" {
			return false, "", errIf
		}

		if rest[0] == ')' {
			return holds, rest[1:], nil
		}

		not := false
		if len(rest) > 3 && strings.EqualFold(rest[:3], "Not") {
			not, rest = true, strings.TrimSpace(rest[3:])
		}

		end := map[byte]string{'<': ">", '[': "]"}[(rest + " ")[0]]
		if end == "" {
			return false, "", errIf
		}

		state, more, ok := strings.Cut(rest[1:], end)
		if !ok {
			return false, "", errIf
		}

		holds, rest = holds && slices.Contains(states, state) != not, more
	}
}

// states are the ETag and the state token of what is at an address.
func (q *request) states(r *groupware.Reader, at address) ([]string, error) {
	if at.level < atCollection {
		return nil, nil
	}

	s, err := q.open(r, at)

	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, err
	case s.entry != nil:
		return etags(q.collection, r.Access(), s.entry), nil
	}

	return []string{tokenOf(s).String()}, nil
}
