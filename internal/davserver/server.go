// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package davserver answers CalDAV (RFC 4791) and CardDAV (RFC 6352). Each has
// a tree of addresses of its own, with its own principals.
package davserver

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/croessner/syncbinder/internal/davxml"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
)

type node = davxml.Node

// maxBody bounds a request in XML.
const maxBody = 8 << 20

// Server answers the requests of one of the two protocols.
type Server struct {
	tree

	service *groupware.Service
	log     *slog.Logger
	prodID  string
	origin  string // where clients reach the server
	// scheduling says that the server sends messages about events.
	scheduling bool
}

// tree is what differs between the two protocols.
type tree struct {
	root        string // the first part of the path
	homes       string
	space       string       // the namespace of the protocol
	collection  store.Kind   // the kind that is there without saying so
	kinds       []store.Kind // all kinds of collections in a home
	features    string
	contentType string
	format
}

// format converts between what is stored and the text of a program.
type format interface {
	// read converts the text that a program wrote. here and elsewhere are the
	// items with the same UID in this collection and only in others.
	read(ctx context.Context, w *groupware.Writer, c *store.Collection, text string) (uid string, convert func(here, elsewhere []*store.Item) ([]groupware.Incoming, error), err error)
	// write converts items to the text of a resource. want may ask for a part or
	// a form of it.
	write(ctx context.Context, r *groupware.Reader, c *store.Collection, items []*store.Item, want *node) (text, contentType string, err error)
	// properties are the live properties of the protocol.
	properties() map[davxml.Name]property
	// report answers a report of the protocol.
	report(ctx context.Context, q *request, name string) error
}

// NewCalDAV returns the server for the calendars of a tenant.
func NewCalDAV(s *groupware.Service, t *groupware.Tenant, prodID, origin string, log *slog.Logger) *Server {
	all := &Server{service: s, log: log, prodID: prodID, origin: origin, tree: tree{
		root: "caldav", homes: "calendars", space: davxml.CalDAV, collection: store.Calendar, kinds: []store.Kind{store.Calendar, store.TaskList}, contentType: calendarType,
		features: "1, 3, access-control, extended-mkcol, calendar-access, calendarserver-sharing", format: calendars{prodID},
	}}

	if all.scheduling = t.Mail != nil; all.scheduling {
		all.features += ", calendar-auto-schedule"
	}

	return all
}

// NewCardDAV returns the server for address books.
func NewCardDAV(s *groupware.Service, prodID, origin string, log *slog.Logger) *Server {
	return &Server{service: s, log: log, prodID: prodID, origin: origin, tree: tree{
		root: "carddav", homes: "addressbooks", space: davxml.CardDAV, collection: store.AddressBook, kinds: []store.Kind{store.AddressBook}, contentType: cardType,
		features: "1, 3, access-control, extended-mkcol, addressbook", format: contacts{prodID},
	}}
}

// level is the kind of an address.
type level int

const (
	nowhere level = iota
	atRoot
	atPrincipals // the collection of all principals
	atPrincipal
	atHomes // the collection of all homes
	atHome
	atInbox
	atOutbox
	atCollection
	atObject
)

// address is a place in the tree.
type address struct {
	level            level
	account          int64
	collection, name string
}

// href is the path of an address, encoded.
func (t *tree) href(a address) string {
	id := strconv.FormatInt(a.account, 10)

	switch a.level {
	case atPrincipals:
		return "/" + t.root + "/principals/"
	case atPrincipal:
		return "/" + t.root + "/principals/" + id + "/"
	case atHomes:
		return "/" + t.root + "/" + t.homes + "/"
	case atHome:
		return "/" + t.root + "/" + t.homes + "/" + id + "/"
	case atInbox:
		return "/" + t.root + "/" + mailboxes + "/" + id + "/" + inboxName + "/"
	case atOutbox:
		return "/" + t.root + "/" + mailboxes + "/" + id + "/" + outName + "/"
	case atCollection:
		return "/" + t.root + "/" + t.homes + "/" + id + "/" + url.PathEscape(a.collection) + "/"
	case atObject:
		return "/" + t.root + "/" + t.homes + "/" + id + "/" + url.PathEscape(a.collection) + "/" + url.PathEscape(a.name)
	}

	return "/" + t.root + "/"
}

// place finds the address of an encoded path.
func (t *tree) place(ref string) address {
	u, err := url.Parse(ref)
	if err != nil {
		return address{}
	}

	rest, ok := strings.CutPrefix(u.EscapedPath(), "/"+t.root)
	if !ok || rest != "" && rest[0] != '/' {
		return address{}
	}

	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if parts[0] == "" {
		return address{level: atRoot}
	}

	for i, p := range parts {
		if parts[i], err = url.PathUnescape(p); err != nil || !validName(parts[i]) {
			return address{}
		}
	}

	return t.inside(parts)
}

// refer finds the address that a reference in a request means. One to another
// server leads nowhere here.
func (q *request) refer(ref string) address {
	u, err := url.Parse(strings.TrimSpace(ref))
	if err != nil || u.Scheme != "" && u.Scheme != "https" && u.Scheme != "http" {
		return address{}
	}

	if u.Host != "" && !sameHost(u.Host, q.r.Host) {
		if o, err := url.Parse(q.origin); err != nil || !sameHost(u.Host, o.Host) {
			return address{}
		}
	}

	return q.place(u.EscapedPath())
}

// sameHost compares two hosts of http and https. A proxy may speak another one
// of the two, so the default ports say nothing.
func sameHost(a, b string) bool {
	plain := func(s string) string { return strings.TrimSuffix(strings.TrimSuffix(s, ":443"), ":80") }

	return strings.EqualFold(plain(a), plain(b))
}

// inside finds the address of a path below the root.
func (t *tree) inside(parts []string) address {
	if box := map[string]level{inboxName: atInbox, outName: atOutbox}; parts[0] == mailboxes {
		if n := len(parts); t.collection != store.Calendar || n != 3 || box[parts[2]] == nowhere {
			return address{}
		}

		return numbered(address{level: box[parts[2]]}, parts[1])
	}

	below := map[string][]level{"principals": {atPrincipals, atPrincipal}, t.homes: {atHomes, atHome, atCollection, atObject}}[parts[0]]
	if len(parts) > len(below) {
		return address{}
	}

	a := address{level: below[len(parts)-1]}

	if len(parts) > 1 {
		if a = numbered(a, parts[1]); a.level == nowhere {
			return a
		}
	}

	if len(parts) > 2 {
		a.collection = parts[2]
	}

	if len(parts) > 3 {
		a.name = parts[3]
	}

	return a
}

// numbered adds the account to an address.
func numbered(a address, account string) address {
	n, err := strconv.ParseInt(account, 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != account {
		return address{}
	}

	a.account = n

	return a
}

// validName reports whether a part of an address can be the name of something.
func validName(s string) bool {
	return s != "" && s != "." && s != ".." && len(s) <= 255 && utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '/' })
}

// failure is an answer that says what is wrong.
type failure struct {
	status int
	cond   *node // the precondition that failed
	text   string
}

func (f *failure) Error() string { return strconv.Itoa(f.status) + " " + f.text }

func refuse(status int, text string) *failure { return &failure{status: status, text: text} }

func condition(status int, cond *node, text string) *failure { return &failure{status, cond, text} }

// request is a request while it is answered.
type request struct {
	*Server

	ctx context.Context //nolint:containedctx // it lives as long as the request
	w   http.ResponseWriter
	r   *http.Request
	// person is who asks, user the same in the account that the address means.
	person, user *groupware.User
	hosts        []*groupware.Host
	shared       map[*groupware.Reader]map[string]map[string]groupware.Rights
	// access is that of the account that the request changes.
	access string
	at     address
	body   *node
	// quota is what the account holds, once somebody asked.
	quota *store.Usage
	// size counts the contents of objects in the answer.
	size int
}

var methods = map[string]func(*request) error{
	http.MethodPost: (*request).post,
	"PROPFIND":      (*request).propfind, "PROPPATCH": (*request).proppatch, "REPORT": (*request).report,
	"MKCOL": (*request).makeCollection, "MKCALENDAR": (*request).makeCollection,
	http.MethodGet: (*request).get, http.MethodHead: (*request).get, http.MethodPut: (*request).put, http.MethodDelete: (*request).remove,
	"COPY": (*request).transfer, "MOVE": (*request).transfer, "ACL": (*request).setACL,
}

func (t *tree) allow(l level) string {
	all := "OPTIONS, PROPFIND, PROPPATCH, REPORT"

	switch l {
	case nowhere:
		return "OPTIONS"
	case atOutbox:
		all += ", POST"
	case atCollection:
		if all += ", DELETE, COPY, MOVE, ACL, MKCOL"; t.collection == store.Calendar {
			all += ", MKCALENDAR, POST"
		}
	case atObject:
		all += ", GET, HEAD, PUT, DELETE, COPY, MOVE"
	}

	return all
}

// Options answers the method OPTIONS, which needs no login.
func (s *Server) Options(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("DAV", s.features)
	w.Header().Set("Allow", s.allow(s.place(r.URL.EscapedPath()).level))
	w.WriteHeader(http.StatusNoContent)
}

// Serve answers a request of a user.
func (s *Server) Serve(w http.ResponseWriter, r *http.Request, u *groupware.User) {
	ctx, cancel := context.WithTimeout(r.Context(), groupware.RequestTime)
	defer cancel()

	q := &request{Server: s, ctx: ctx, w: w, r: r, person: u, user: u, at: s.place(r.URL.EscapedPath())}

	w.Header().Set("DAV", s.features)

	if err := q.answer(); err != nil {
		q.fail(err)
	}
}

func (q *request) answer() error {
	run := methods[q.r.Method]

	switch {
	case q.at.level == nowhere || q.at.level >= atHome && q.at.account != q.person.Account || !q.scheduling && (q.at.level == atInbox || q.at.level == atOutbox):
		return refuse(http.StatusNotFound, "there is nothing at this address")
	case run == nil || !strings.Contains(", "+q.allow(q.at.level)+",", ", "+q.r.Method+","):
		return refuse(http.StatusMethodNotAllowed, "the method is not possible here")
	}

	if err := q.takeBody(); err != nil {
		return err
	}

	if err := q.meet(q.destination()); err != nil {
		return err
	}

	return run(q)
}

// takeBody reads the XML of a request. Methods that take other text read it on
// their own.
func (q *request) takeBody() error {
	if slices.Contains([]string{http.MethodGet, http.MethodHead, http.MethodDelete, "COPY", "MOVE"}, q.r.Method) {
		// RFC 4918, section 8.4.
		if n, _ := io.ReadFull(q.r.Body, make([]byte, 1)); n > 0 {
			return refuse(http.StatusUnsupportedMediaType, "the method has no body")
		}
	} else if q.r.Method != http.MethodPut && (q.r.Method != http.MethodPost || q.at.level != atOutbox) {
		body, err := davxml.Parse(http.MaxBytesReader(q.w, q.r.Body, maxBody))

		var large *http.MaxBytesError

		switch {
		case errors.As(err, &large):
			return refuse(http.StatusRequestEntityTooLarge, "the request is too large")
		case err != nil:
			return refuse(http.StatusBadRequest, "the body is not the XML that is expected")
		}

		q.body = body
	}

	return nil
}

func (q *request) fail(err error) {
	f := q.explain(err)

	if f.status >= http.StatusInternalServerError && f.status != http.StatusInsufficientStorage {
		q.log.Error("request failed", "protocol", q.root, "method", q.r.Method, "account", q.person.Name, "error", err)
	} else {
		level := slog.LevelDebug
		if f.status == http.StatusBadRequest {
			// A program that asks in a form of its own shows nothing of that.
			level = slog.LevelInfo
		}

		q.log.Log(q.ctx, level, "request refused", "protocol", q.root, "method", q.r.Method, "account", q.person.Name, "status", f.status, "reason", f.text)
	}

	if f.status == http.StatusMethodNotAllowed {
		q.w.Header().Set("Allow", q.allow(q.at.level))
	}

	if f.status == http.StatusServiceUnavailable {
		q.w.Header().Set("Retry-After", "10")
	}

	e := davxml.New(davxml.DAV, "error")
	if f.cond != nil {
		e.Add(f.cond)
	}

	if f.text != "" {
		e.Add(davxml.Text(davxml.SyncBinder, "reason", f.text))
	}

	q.xml(f.status, e)
}

func (q *request) xml(status int, n *node) {
	q.w.Header().Set("Content-Type", `application/xml; charset="utf-8"`)
	q.w.WriteHeader(status)

	if q.r.Method != http.MethodHead {
		_, _ = q.w.Write(n.Document())
	}
}

// read calls f with the account as it is, if the conditions in the headers
// hold.
func (q *request) read(f func(*groupware.Reader) error) error {
	return q.service.Read(q.ctx, q.user, func(r *groupware.Reader) error {
		if err := q.condition(r); err != nil {
			return err
		}

		if q.r.Method == "PROPFIND" || q.r.Method == "REPORT" {
			s, err := q.open(r, q.at)
			if err != nil {
				return err
			}

			var tags []string
			if s.entry != nil {
				tags = etags(q.collection, r.Access(), s.entry)
			}

			if err := q.fits(true, tags...); err != nil {
				return err
			}
		}

		return f(r)
	})
}

// write calls f if the header If holds.
func (q *request) write(f func(*groupware.Writer) error) error {
	return q.service.Write(q.ctx, q.user, func(w *groupware.Writer) error {
		if err := q.condition(&w.Reader); err != nil {
			return err
		}

		q.access = w.Access()
		q.organize(w)

		return f(w)
	})
}

func (q *request) readBody(limit int64) (string, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(q.w, q.r.Body, limit))

	var large *http.MaxBytesError

	switch {
	case errors.As(err, &large):
		return "", &groupware.Refusal{Kind: groupware.ErrTooLarge}
	case err != nil:
		return "", refuse(http.StatusBadRequest, "the request is incomplete")
	case !utf8.Valid(raw):
		return "", condition(http.StatusForbidden, q.valid(), "the text is not UTF-8")
	}

	return string(raw), nil
}

// valid is the precondition that data has to be valid.
func (t *tree) valid() *node {
	return davxml.New(t.space, map[store.Kind]string{store.Calendar: "valid-calendar-data", store.AddressBook: "valid-address-data"}[t.collection])
}
