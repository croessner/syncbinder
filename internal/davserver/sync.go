// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/croessner/syncbinder/internal/davxml"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
)

// token is a sync token (RFC 6578): a client has everything of a collection up
// to the change with the number at. since is the state of the collection when
// it began; both differ only while it reads the contents for the first time in
// several parts.
type token struct {
	collection string
	at, since  int64
}

func (t token) String() string {
	return fmt.Sprintf("data:,%s/%d/%d", t.collection, t.at, t.since)
}

func tokenOf(s *resource) token {
	n := s.r.SyncState(s.c)

	return token{s.c.ID, n, n}
}

func parseToken(text string) (t token, ok bool) {
	parts := strings.Split(strings.TrimPrefix(text, "data:,"), "/")
	if len(parts) != 3 {
		return t, false
	}

	at, err1 := strconv.ParseInt(parts[1], 10, 64)
	since, err2 := strconv.ParseInt(parts[2], 10, 64)
	t = token{parts[0], at, since}

	return t, err1 == nil && err2 == nil && at > 0 && since > 0 && t.String() == text
}

// maxResults bounds the resources in one answer to sync-collection.
const maxResults = 5000

// limit reads how many results the client wants.
func limit(n *node, most int) int {
	if v, err := strconv.Atoi(n.Value()); err == nil && v > 0 && v < most {
		return v
	}

	return most
}

func (q *request) sync() error {
	most := limit(q.body.Get(davxml.DAV, "limit").Get(davxml.DAV, "nresults"), maxResults)
	invalid := condition(http.StatusForbidden, dav("valid-sync-token"), "the changes since then are not known any more")

	if level := q.body.Get(davxml.DAV, "sync-level"); level != nil && level.Value() != "1" && level.Value() != "infinite" {
		return refuse(http.StatusBadRequest, "the level has to be 1 or infinite")
	}

	out := dav("multistatus")

	if err := q.read(func(r *groupware.Reader) error {
		s, err := q.open(r, q.at)
		if err != nil {
			return err
		}

		from := token{collection: s.c.ID}

		if text := q.body.Get(davxml.DAV, "sync-token").Value(); text != "" {
			var ok bool
			if from, ok = parseToken(text); !ok || from.collection != s.c.ID {
				return invalid
			}
		}

		entries, to, more, err := r.EntriesSince(q.ctx, s.c, from.at, from.since, most)
		if errors.Is(err, store.ErrTooOld) {
			return invalid
		} else if err != nil {
			return err
		}

		if from.since == 0 {
			from.since = r.SyncState(s.c)
		}

		done, err := q.changed(s, entries, out)
		if err != nil {
			return err
		}

		if done < len(entries) {
			more, to = true, entries[done-1].Changed
		}

		if more {
			out.Add(q.cut())
		}

		out.Add(davxml.Text(davxml.DAV, "sync-token", token{s.c.ID, to, max(from.since, to)}.String()))

		return nil
	}); err != nil {
		return err
	}

	q.xml(http.StatusMultiStatus, out)

	return nil
}

// changed describes entries until the answer is full. It returns how many.
func (q *request) changed(in *resource, entries []*store.Entry, out *node) (int, error) {
	all := make([]*resource, len(entries))
	for i, e := range entries {
		all[i] = q.object(in, e)
	}

	n := 0
	err := q.each(all, q.wantsData(), func(s *resource) (bool, error) {
		n++

		if s.entry.Gone {
			out.Add(dav("response", davxml.Href(q.href(s.at)), statusLine(http.StatusNotFound)))

			return true, nil
		}

		one, err := q.describe(s, q.body)
		out.Add(one)

		return q.size < maxAnswer, err
	})

	return n, err
}

// cut says that the answer does not hold everything.
func (q *request) cut() *node {
	return dav("response", davxml.Href(q.href(q.at)), statusLine(http.StatusInsufficientStorage), dav("error", dav("number-of-matches-within-limits")))
}
