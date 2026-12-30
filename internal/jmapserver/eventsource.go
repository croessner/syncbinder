// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
)

const (
	// streamTime ends a stream, so that the credentials of its client are
	// checked again.
	streamTime = time.Hour
	// lookAgain finds a change whose message got lost.
	lookAgain  = time.Minute
	minPing    = 5 * time.Second
	maxPing    = 5 * time.Minute
	eventWrite = 10 * time.Second
	// maxAlerts are those that may wait for a slow client.
	maxAlerts = 100
)

// events tells the open event streams (RFC 8620, section 7.3) of changes.
type events struct {
	srv *Server

	mu      sync.Mutex
	count   int
	each    map[int64]map[*listener]struct{}     // open streams by person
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

// ring passes an alert on to the streams of a person.
func (e *events) ring(account int64, alert string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	for l := range e.each[account] {
		select {
		case l.alerts <- alert:
		default:
		}
	}
}

// join opens a stream of a person. It hears of their own account first.
func (e *events) join(account int64) (*listener, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.count >= e.srv.Streams || len(e.each[account]) >= e.srv.StreamsEach {
		return nil, false
	}

	l := &listener{events: e, own: account, c: make(chan struct{}, 1), alerts: make(chan string, maxAlerts)}
	e.count++

	if e.each[account] == nil {
		e.each[account] = map[*listener]struct{}{}
	}

	e.each[account][l] = struct{}{}
	l.set([]int64{account})

	return l, true
}

// listener is one stream and the accounts that it hears of.
type listener struct {
	events *events
	own    int64
	in     []int64
	c      chan struct{}
	alerts chan string
}

func (l *listener) set(accounts []int64) {
	for _, a := range l.in {
		if all := l.events.streams[a]; all != nil {
			if delete(all, l.c); len(all) == 0 {
				delete(l.events.streams, a)
			}
		}
	}

	l.in = accounts

	for _, a := range accounts {
		if l.events.streams[a] == nil {
			l.events.streams[a] = map[chan struct{}]struct{}{}
		}

		l.events.streams[a][l.c] = struct{}{}
	}
}

// listen changes the accounts to hear of.
func (l *listener) listen(accounts []int64) {
	if slices.Equal(accounts, l.in) {
		return
	}

	l.events.mu.Lock()
	defer l.events.mu.Unlock()

	l.set(accounts)

	// Something may have changed since the states were read.
	poke(map[chan struct{}]struct{}{l.c: {}})
}

func (l *listener) leave() {
	l.events.mu.Lock()
	defer l.events.mu.Unlock()

	l.set(nil)
	l.events.count--

	if delete(l.events.each[l.own], l); len(l.events.each[l.own]) == 0 {
		delete(l.events.each, l.own)
	}
}

// typesOf are the types whose changes a user may hear of.
func typesOf(u *groupware.User) map[string]store.Kind {
	all := map[string]store.Kind{}

	for _, d := range []*dataType{
		calendarType, eventType, addressBookType, cardType, taskListType, taskType, eventNoticeType.dataType, taskNoticeType.dataType, shareNoticeType.dataType,
	} {
		if may(u, d.capability) {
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
	closing bool     // after the first change
	alerts  []string // their types
}

func subscriptionOf(r *http.Request, u *groupware.User) (subscription, bool) {
	q := r.URL.Query()
	ping, ok := pingOf(q.Get("ping"))
	after, types := q.Get("closeafter"), typesOf(u)

	var alerts []string

	if u.Calendars {
		alerts = append(alerts, store.CalendarAlert)
	}

	if may(u, capTasks) {
		alerts = append(alerts, store.TaskAlert)
	}

	if q.Get("types") != "*" {
		wanted := strings.Split(q.Get("types"), ",")
		alerts = slices.DeleteFunc(alerts, func(name string) bool { return !slices.Contains(wanted, name) })

		for name := range types {
			if !slices.Contains(wanted, name) {
				delete(types, name)
			}
		}
	}

	return subscription{types: types, ping: ping, closing: after == "state", alerts: alerts},
		ok && q.Get("types") != "" && (after == "" || after == "no" || after == "state")
}

// serve answers the event source.
func (e *events) serve(w http.ResponseWriter, r *http.Request, u *groupware.User) {
	sub, ok := subscriptionOf(r, u)
	if !ok || r.ContentLength != 0 {
		fail(w, &problem{Status: http.StatusBadRequest, Detail: "types, closeafter (state or no) and ping (seconds) are needed, and no body"})

		return
	}

	l, ok := e.join(u.Account)
	if !ok {
		unavailableNow(w, "too many event streams")

		return
	}
	defer l.leave()

	s := &stream{srv: e.srv, listener: l, subscription: sub, user: u, w: w, control: http.NewResponseController(w)}

	var err error
	if s.states, err = s.read(r.Context()); err != nil {
		e.srv.failed(w, u, err)

		return
	}

	_ = s.control.SetReadDeadline(time.Time{}) // the request is complete; its deadline would end the stream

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

	s.follow(r.Context())
}

// stream is one open event stream with the states its client knows.
type stream struct {
	subscription

	*listener

	srv     *Server
	user    *groupware.User
	w       http.ResponseWriter
	control *http.ResponseController
	states  states
	pings   *time.Timer // nil without
}

// due is when the client has heard nothing for as long as it wants.
func (s *stream) due() <-chan time.Time {
	if s.pings == nil {
		return nil
	}

	return s.pings.C
}

// states are those of the types by account.
type states map[string]map[string]string

// since returns what differs from states that a client knows.
func (s states) since(known states) states {
	fresh := states{}

	for account, types := range s {
		for name, state := range types {
			if state == known[account][name] {
				continue
			}

			if fresh[account] == nil {
				fresh[account] = map[string]string{}
			}

			fresh[account][name] = state
		}
	}

	return fresh
}

// states reads the states of the types in the account of a person and in those
// where they subscribe to something. It also returns the numbers of the
// accounts.
func (s *Server) states(ctx context.Context, u *groupware.User, types map[string]store.Kind) (states, []int64, error) {
	hosts, err := s.hosts(ctx, u)
	if err != nil {
		return nil, nil, err
	}

	all, accounts := states{}, []int64{}

	read := func(u *groupware.User, subject string) error {
		found := map[string]string{}

		err := s.service.Read(ctx, u, func(r *groupware.Reader) error {
			for name, k := range types {
				if u.Host == nil || k != store.ShareNotice && mayHear(u, k) {
					found[name] = stateIn(r, k)
				}
			}

			return nil
		})
		if err == nil {
			all[subject], accounts = found, append(accounts, u.Account)
		}

		return err
	}

	if err := read(u, u.Subject); err != nil {
		return nil, nil, err
	}

	for _, h := range hosts {
		if !h.Subscribed {
			continue
		}

		there := u.In(h.Account)
		there.Calendars, there.Tasks, there.Contacts = h.Calendars, h.TaskLists, h.Contacts

		// The share may have ended in the meantime.
		if err := read(there, h.Subject); err != nil && !errors.Is(err, groupware.ErrNotFound) && !errors.Is(err, store.ErrNotFound) {
			return nil, nil, err
		}
	}

	return all, accounts, nil
}

func mayHear(u *groupware.User, k store.Kind) bool {
	if k == store.EventNotice {
		return u.Calendars
	}

	return u.May(k)
}

func (s *stream) read(ctx context.Context) (states, error) {
	all, accounts, err := s.srv.states(ctx, s.user, s.types)
	if err == nil {
		s.listen(accounts)
	}

	return all, err
}

func (s *stream) id() string { return short(string(asDeterministic(s.states))) }

func (s *stream) follow(ctx context.Context) {
	if s.ping > 0 {
		s.pings = time.NewTimer(s.ping)
		defer s.pings.Stop()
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
		case <-s.due():
			if s.write(fmt.Sprintf("event: ping\ndata: {\"interval\":%d}\n\n", s.ping/time.Second)) != nil {
				return
			}

			continue
		case a := <-s.listener.alerts:
			name := store.AlertType(a)
			if slices.Contains(s.subscription.alerts, name) && s.write("event: "+strings.ToLower(name[:1])+name[1:]+"\ndata: "+a+"\n\n") != nil {
				return
			}

			continue
		case <-s.c:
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

	fresh := next.since(s.states)
	if s.states = next; len(fresh) == 0 {
		return false, nil
	}

	return true, s.change(fresh)
}

func (s *stream) write(text string) error {
	_ = s.control.SetWriteDeadline(time.Now().Add(eventWrite))

	if _, err := strings.NewReader(text).WriteTo(s.w); err != nil {
		return err
	}

	if s.pings != nil {
		s.pings.Reset(s.ping)
	}

	return s.control.Flush()
}

func (s *stream) change(all states) error {
	raw := asDeterministic(map[string]any{"@type": "StateChange", "changed": all})

	return s.write("event: state\nid: " + s.id() + "\ndata: " + string(raw) + "\n\n")
}
