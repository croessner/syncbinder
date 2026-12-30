// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/croessner/syncbinder/internal/store"
)

// Links show a calendar to people without an account: who has the address of
// one can read there, and nothing else. Only the owner makes them.

const (
	// MaxLinks bounds the links to one calendar.
	MaxLinks = 50
	// maxLinkName bounds the octets of a name.
	maxLinkName = 255

	// LinkPath begins the path of all links.
	LinkPath = "/calendar-links/"
	linkEnd  = ".ics"
)

// LinkAddress is where a link is found.
func (t *Tenant) LinkAddress(l *store.Link) string {
	return t.Links + LinkPath + l.ID + "/" + l.Secret + linkEnd
}

// Expired reports whether the time of a link is over.
func Expired(l *store.Link, now time.Time) bool {
	return !l.Expires.IsZero() && !now.Before(l.Expires)
}

// Links returns the links to the calendars of the user.
func (r *Reader) Links(ctx context.Context) ([]*store.Link, error) {
	if !r.IsOwner() {
		return nil, errRights
	}

	return r.View.Links(ctx)
}

// PutLink makes a link if it has no ID, and changes it otherwise.
func (w *Writer) PutLink(ctx context.Context, l *store.Link) error {
	switch {
	case !w.IsOwner() || w.Kind != store.Human || w.User.Tenant.Links == "":
		return errRights
	case len(l.Name) > maxLinkName || !utf8.ValidString(l.Name) || strings.ContainsFunc(l.Name, func(c rune) bool { return c < ' ' }):
		return invalid("name", "is one line of at most %d octets", maxLinkName)
	}

	if l.ID == "" {
		if err := w.newLink(ctx, l); err != nil {
			return err
		}
	}

	return w.c.PutLink(ctx, l)
}

func (w *Writer) newLink(ctx context.Context, l *store.Link) error {
	calendars, err := w.View.Collections(ctx, store.Calendar)
	if err != nil {
		return err
	}

	if !slices.ContainsFunc(calendars, func(c *store.Collection) bool { return c.ID == l.Collection }) {
		return invalid("calendarId", "does not exist")
	}

	all, err := w.Links(ctx)
	if err != nil {
		return err
	}

	if len(slices.DeleteFunc(all, func(o *store.Link) bool { return o.Collection != l.Collection })) >= MaxLinks {
		return &Refusal{Kind: ErrTooMany, Property: "calendarId"}
	}

	// Each has 130 random bits. The first one names the link where the address
	// must not appear, the second one opens it.
	l.ID, l.Secret, l.Created = rand.Text(), rand.Text(), w.Now.Truncate(time.Second)

	return nil
}

// DeleteLink ends a link.
func (w *Writer) DeleteLink(ctx context.Context, id string) error {
	all, err := w.Links(ctx)
	if err != nil {
		return err
	}

	if !slices.ContainsFunc(all, func(l *store.Link) bool { return l.ID == id }) {
		return ErrNotFound
	}

	return w.c.DeleteLink(ctx, id)
}

// Shown finds what the path of a link shows, and its owner. Whatever is wrong
// with the path, the answer is ErrNotFound.
func (s *Service) Shown(ctx context.Context, t *Tenant, path string) (*store.Link, *User, error) {
	rest, ok := strings.CutPrefix(path, LinkPath)
	id, secret, ok2 := strings.Cut(rest, "/")
	secret, ok3 := strings.CutSuffix(secret, linkEnd)

	if !ok || !ok2 || !ok3 || len(id) > longID || !ValidID(id) {
		return nil, nil, ErrNotFound
	}

	l, account, err := s.Store.Link(ctx, t.Name, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, ErrNotFound
	} else if err != nil {
		return nil, nil, err
	}

	if subtle.ConstantTimeCompare([]byte(l.Secret), []byte(secret)) != 1 || Expired(l, s.Now()) {
		return nil, nil, ErrNotFound
	}

	found, err := s.Store.ByIDs(ctx, t.Name, []int64{account})
	if err != nil {
		return nil, nil, err
	}

	a := found[account]
	if a == nil {
		return nil, nil, ErrNotFound
	}

	return l, &User{Tenant: t, Subject: a.Subject, Attribute: a.Attribute, Name: a.Name, DisplayName: a.Display, Groups: a.Groups, Account: a.ID, Calendars: true}, nil
}

// What of an event stands in a calendar that is shown by a link. People and
// files are left out: they belong to others, and addresses of conferences let
// people in.
var (
	linkedTimes = []string{
		"@type", "version", "start", "timeZone", "endTimeZone", "duration", "showWithoutTime", "status",
		"recurrenceId", "recurrenceIdTimeZone", "recurrenceRule", overrides, "excluded",
	}
	linkedDetails = append(slices.Clone(linkedTimes), "updated", "sequence", "status", "title", "description", "descriptionContentType", "locations", "mainLocationId", "freeBusyStatus", "created")
	placeDetails  = []string{"@type", "name", "locationTypes", "coordinates"}
)
