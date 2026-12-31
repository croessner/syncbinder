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
	// view is what the texts depend on beside the objects.
	view string
}

func (t token) String() string {
	s := fmt.Sprintf("data:,%s/%d/%d", t.collection, t.at, t.since)
	if t.view != "" {
		s += "/" + t.view
	}

	return s
}

func tokenOf(s *resource) token {
	n := s.r.SyncState(s.c)

	return token{s.c.ID, n, n, view(s.c.Kind, s.r.Access())}
}

func parseToken(text string) (t token, ok bool) {
	parts := strings.Split(strings.TrimPrefix(text, "data:,"), "/")

	switch len(parts) {
	case 3:
	case 4:
		t.view = parts[3]
	default:
		return t, false
	}

	at, err1 := strconv.ParseInt(parts[1], 10, 64)
	since, err2 := strconv.ParseInt(parts[2], 10, 64)
	t.collection, t.at, t.since = parts[0], at, since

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

// known reads the token of the client.
func (q *request) known(s *resource) (token, bool) {
	text := q.body.Get(davxml.DAV, "sync-token").Value()
	if text == "" {
		return token{}, true
	}

	t, ok := parseToken(text)

	return t, ok && t.collection == s.c.ID && t.view == view(s.c.Kind, s.r.Access())
}

// syncLevel checks the form of the request (RFC 6578, section 3.2) and returns
// how deep it goes.
func (q *request) syncLevel() (string, error) {
	depth, levels := q.r.Header.Get("Depth"), q.body.All(davxml.DAV, "sync-level")

	for _, one := range []string{"sync-token", "prop"} {
		if len(q.body.All(davxml.DAV, one)) != 1 {
			return "", refuse(http.StatusBadRequest, "exactly one "+one+" is needed")
		}
	}

	switch {
	case len(levels) == 0 && depth == "1":
		return "1", nil // as older programs say it (appendix A)
	case len(levels) != 1:
		return "", refuse(http.StatusBadRequest, "exactly one sync-level is needed")
	case depth != "" && depth != "0" && (depth != "1" || levels[0].Value() != "1"):
		// The section wants 0 only. The programs of Apple send 1 beside the
		// level 1, which means the same, and show an empty collection when
		// they are refused.
		return "", refuse(http.StatusBadRequest, "the depth has to be 0; sync-level says how deep")
	}

	return levels[0].Value(), nil
}

func (q *request) sync() error {
	level, err := q.syncLevel()
	if err != nil {
		return err
	}

	most := limit(q.body.Get(davxml.DAV, "limit").Get(davxml.DAV, "nresults"), maxResults)
	invalid := condition(http.StatusForbidden, dav("valid-sync-token"), "the changes since then are not known any more")

	if level != "1" && level != "infinite" {
		return refuse(http.StatusBadRequest, "the level has to be 1 or infinite")
	}

	out := dav("multistatus")

	if err := q.read(func(r *groupware.Reader) error {
		s, err := q.open(r, q.at)
		if err != nil {
			return err
		}

		from, ok := q.known(s)
		if !ok {
			return invalid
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

		out.Add(davxml.Text(davxml.DAV, "sync-token", token{s.c.ID, to, max(from.since, to), view(s.c.Kind, r.Access())}.String()))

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
