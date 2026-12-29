// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

const (
	// streamTime ends a stream, so that the credentials of its client are
	// checked again.
	streamTime = time.Hour
	// lookAgain finds a change whose message got lost.
	lookAgain = time.Minute
	// maxAccountStreams bounds what one account takes of all streams.
	maxAccountStreams = 16
	minPing           = 5 * time.Second
	maxPing           = 5 * time.Minute
	eventWrite        = 10 * time.Second
)

// events tells the open event streams (RFC 8620, section 7.3) of changes.
type events struct {
	srv *Server

	mu      sync.Mutex
	count   int
	streams map[int64]map[chan struct{}]struct{} // by account
}

func (e *events) open() int {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.count
}

func poke(all map[chan struct{}]struct{}) {
	for c := range all {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

func (e *events) wake(account int64) {
	e.mu.Lock()
	defer e.mu.Unlock()

	poke(e.streams[account])
}

func (e *events) wakeAll() {
	e.mu.Lock()
	defer e.mu.Unlock()

	for _, all := range e.streams {
		poke(all)
	}
}

func (e *events) join(account int64) (<-chan struct{}, func(), bool) {
	e.mu.Lock()
	defer e.mu.Unlock()

	all := e.streams[account]
	if e.count >= e.srv.Streams || len(all) >= maxAccountStreams {
		return nil, nil, false
	}

	if all == nil {
		all = map[chan struct{}]struct{}{}
		e.streams[account] = all
	}

	c := make(chan struct{}, 1)
	all[c] = struct{}{}
	e.count++

	return c, func() {
		e.mu.Lock()
		defer e.mu.Unlock()

		if delete(all, c); len(all) == 0 {
			delete(e.streams, account)
		}

		e.count--
	}, true
}

// typesOf are the types whose changes a user may hear of.
func typesOf(u *groupware.User) map[string]store.Kind {
	all := map[string]store.Kind{}

	for _, d := range []*dataType{calendarType, eventType, addressBookType, cardType} {
		if u.May(d.kind) {
			all[d.name] = d.kind
		}
	}

	return all
}

func pingOf(v string) (time.Duration, bool) {
	n, err := strconv.ParseUint(v, 10, 31)

	switch {
	case v == "" || err == nil && n == 0:
		return 0, true
	case err != nil:
		return 0, false
	}

	return min(max(time.Duration(n)*time.Second, minPing), maxPing), true
}

// subscription is what a client asks of the event source.
type subscription struct {
	types   map[string]store.Kind
	ping    time.Duration
	closing bool // after the first change
}

func subscriptionOf(r *http.Request, u *groupware.User) (subscription, bool) {
	q := r.URL.Query()
	ping, ok := pingOf(q.Get("ping"))
	after, types := q.Get("closeafter"), typesOf(u)

	if q.Get("types") != "*" {
		wanted := strings.Split(q.Get("types"), ",")

		for name := range types {
			if !slices.Contains(wanted, name) {
				delete(types, name)
			}
		}
	}

	return subscription{types: types, ping: ping, closing: after == "state"},
		ok && q.Get("types") != "" && (after == "" || after == "no" || after == "state")
}

// serve answers the event source.
func (e *events) serve(w http.ResponseWriter, r *http.Request, u *groupware.User) {
	sub, ok := subscriptionOf(r, u)
	if !ok || r.ContentLength != 0 {
		fail(w, &problem{Status: http.StatusBadRequest, Detail: "types, closeafter (state or no) and ping (seconds) are needed, and no body"})

		return
	}

	changed, leave, ok := e.join(u.Account)
	if !ok {
		unavailableNow(w, "too many event streams")

		return
	}
	defer leave()

	s := &stream{srv: e.srv, subscription: sub, user: u, w: w, c: http.NewResponseController(w)}

	var err error
	if s.states, err = s.read(r.Context()); err != nil {
		e.srv.failed(w, u, err)

		return
	}

	_ = s.c.SetReadDeadline(time.Time{}) // the request is complete; its deadline would end the stream

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")

	if s.write(": open\n\n") != nil {
		return
	}

	// A client that comes back learns at once what it missed.
	if id := r.Header.Get("Last-Event-ID"); id != "" && id != s.id() {
		if s.change(s.states) != nil || s.closing {
			return
		}
	}

	s.follow(r.Context(), changed)
}

// stream is one open event stream with the states its client knows.
type stream struct {
	subscription

	srv    *Server
	user   *groupware.User
	w      http.ResponseWriter
	c      *http.ResponseController
	states map[string]string
}

func (s *stream) read(ctx context.Context) (map[string]string, error) {
	states := map[string]string{}

	return states, s.srv.service.Read(ctx, s.user, func(r *groupware.Reader) error {
		for name, k := range s.types {
			states[name] = stateOf(r.State(k))
		}

		return nil
	})
}

func (s *stream) id() string {
	parts := []string{}
	for _, name := range jsobj.SortedKeys(s.states) {
		parts = append(parts, s.states[name])
	}

	return strings.Join(parts, ".")
}

func (s *stream) follow(ctx context.Context, changed <-chan struct{}) {
	var pings <-chan time.Time

	if s.ping > 0 {
		t := time.NewTicker(s.ping)
		defer t.Stop()

		pings = t.C
	}

	again := time.NewTicker(lookAgain)
	defer again.Stop()

	end := time.NewTimer(streamTime)
	defer end.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-end.C:
			return
		case <-pings:
			if s.write(fmt.Sprintf("event: ping\ndata: {\"interval\":%d}\n\n", s.ping/time.Second)) != nil {
				return
			}

			continue
		case <-changed:
		case <-again.C:
		}

		// After an error the client connects again.
		if sent, err := s.update(ctx); err != nil || sent && s.closing {
			return
		}
	}
}

// update announces the types whose state changed.
func (s *stream) update(ctx context.Context) (sent bool, _ error) {
	next, err := s.read(ctx)
	if err != nil {
		return false, err
	}

	fresh := map[string]string{}

	for name, state := range next {
		if state != s.states[name] {
			fresh[name] = state
		}
	}

	if s.states = next; len(fresh) == 0 {
		return false, nil
	}

	return true, s.change(fresh)
}

func (s *stream) write(text string) error {
	_ = s.c.SetWriteDeadline(time.Now().Add(eventWrite))

	if _, err := strings.NewReader(text).WriteTo(s.w); err != nil {
		return err
	}

	return s.c.Flush()
}

func (s *stream) change(states map[string]string) error {
	raw := asDeterministic(map[string]any{"@type": "StateChange", "changed": map[string]any{s.user.Subject: states}})

	return s.write("event: state\nid: " + s.id() + "\ndata: " + string(raw) + "\n\n")
}
