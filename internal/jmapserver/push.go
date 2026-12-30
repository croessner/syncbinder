// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"maps"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/webpush"
)

const (
	pushName = "PushSubscription"
	capVAPID = "urn:ietf:params:jmap:webpush-vapid" // RFC 9749

	// pushLife is the longest and the usual life of a subscription. Whoever
	// makes it longer has to log in again.
	pushLife = 7 * 24 * time.Hour
	// maxPushes is how many subscriptions a person may have, maxPushesMade how
	// many they may make in an hour. Each one makes this server send a request
	// to an address that it does not know.
	maxPushes     = 64
	maxPushesMade = 100
	maxPushText   = 1024

	pushLease   = 2 * time.Minute
	pushWorkers = 32
	pushLook    = 5 * time.Second
	pushRest    = 5 * time.Second // between two messages to a program
	pushAgain   = 30 * time.Second
	pushMostly  = time.Hour // between attempts
	pushCheck   = time.Hour // that a person may still log in
	pushWaits   = 24 * time.Hour
	alertWaits  = 12 * time.Hour // after it rang
)

// Push is what web push needs.
type Push struct {
	Client *webpush.Client
	// Still reports whether a person may still log in, and notes their groups.
	Still func(context.Context, *groupware.User) (bool, error)
	// Count is told what became of a message; it may be nil.
	Count func(result string)
}

// pusher tells programs that do not run of changes (RFC 8620, section 7.2).
type pusher struct {
	*Push

	srv *Server

	mu       sync.Mutex
	accounts map[int64]struct{} // that changed
	all      bool
	c        chan struct{}
	made     map[int64]int // subscriptions by account since
	since    time.Time
}

func newPusher(s *Server, p *Push) *pusher {
	return &pusher{Push: p, srv: s, accounts: map[int64]struct{}{}, c: make(chan struct{}, 1), made: map[int64]int{}, since: time.Now()}
}

func (p *pusher) changed(account int64) {
	if p == nil {
		return
	}

	p.mu.Lock()

	if account == 0 {
		p.all = true
	} else {
		p.accounts[account] = struct{}{}
	}

	p.mu.Unlock()
	p.look()
}

func (p *pusher) look() {
	select {
	case p.c <- struct{}{}:
	default:
	}
}

// mayMake reports whether a person may make another subscription now.
func (p *pusher) mayMake(account int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	if time.Since(p.since) > time.Hour {
		p.since = time.Now()
		clear(p.made)
	}

	p.made[account]++

	return p.made[account] <= maxPushesMade
}

// RunPush sends messages until ctx ends.
func (s *Server) RunPush(ctx context.Context) error {
	p := s.push
	if p == nil {
		return nil
	}

	var (
		work  sync.WaitGroup
		slots = make(chan struct{}, pushWorkers)
		ended time.Time
	)

	defer work.Wait()

	for {
		if time.Since(ended) > time.Minute {
			ended = time.Now()

			p.noted(ctx, s.service.Store.EndSubscriptions(ctx, p.tenant(), p.Client.Signer.Public))
		}

		p.noted(ctx, p.stir(ctx))

		if free := cap(slots) - len(slots); free > 0 {
			all, err := s.service.Store.TakeSubscriptions(ctx, p.tenant(), pushLease, free)
			p.noted(ctx, err)

			for _, n := range all {
				slots <- struct{}{}

				work.Go(func() {
					defer func() {
						if v := recover(); v != nil {
							s.log.Error("push failed", "subscription", n.ID, "panic", v, "stack", string(debug.Stack()))
						}

						<-slots
						p.look()
					}()

					p.noted(ctx, p.tell(ctx, n))
				})
			}
		}

		select {
		case <-ctx.Done():
			return nil
		case <-p.c:
		case <-time.After(pushLook):
		}
	}
}

func (p *pusher) tenant() string { return p.srv.Tenant.Name }

func (p *pusher) noted(ctx context.Context, err error) {
	if err != nil && ctx.Err() == nil {
		p.srv.log.Warn("push does not work now", "error", err)
	}
}

func (p *pusher) stir(ctx context.Context) error {
	p.mu.Lock()
	all, accounts := p.all, slices.Collect(maps.Keys(p.accounts))
	p.all = false
	clear(p.accounts)
	p.mu.Unlock()

	switch {
	case all:
		accounts = nil
	case len(accounts) == 0:
		return nil
	}

	err := p.srv.service.Store.Stir(ctx, p.tenant(), accounts)
	if err != nil { // what is lost here has to be found later
		p.mu.Lock()
		p.all = true
		p.mu.Unlock()
	}

	return err
}

// send returns whether the push service took a message.
func (p *pusher) send(ctx context.Context, n *store.Subscription, body []byte, life time.Duration, urgent bool) webpush.Result {
	r := p.Client.Send(ctx, n.URL, webpush.Keys{Public: n.Public, Auth: n.Auth}, body, min(life, time.Until(n.Expires)), urgent)

	result := "sent"

	switch {
	case r.Gone:
		result = "gone"
	case !r.Sent:
		result = "failed"
	}

	if p.Count != nil {
		p.Count(result)
	}

	if !r.Sent {
		p.srv.log.Info("message to a program not sent", "result", result, "cause", r.Cause, "subscription", n.ID)
	}

	return r
}

func (p *pusher) end(ctx context.Context, n *store.Subscription) error {
	_, err := p.srv.service.Store.RemoveSubscription(ctx, p.tenant(), n.Account, n.ID)

	return err
}

func (p *pusher) tell(ctx context.Context, n *store.Subscription) error {
	st := p.srv.service.Store

	if !n.Verified {
		// An address gets one request, even if this one is interrupted.
		if first, err := st.Ask(ctx, p.tenant(), n); err != nil || !first {
			return errors.Join(err, st.Told(ctx, p.tenant(), n, 0, 0, false))
		}

		r := p.send(ctx, n, asDeterministic(map[string]any{"@type": "PushVerification", "pushSubscriptionId": n.ID, "verificationCode": n.Code}), time.Hour, false)
		if !r.Sent { // there must not be a second attempt
			return p.end(ctx, n)
		}

		return st.Told(ctx, p.tenant(), n, 0, 0, false)
	}

	u, err := p.person(ctx, n)

	switch {
	case errors.Is(err, store.ErrNotFound) || err == nil && u == nil:
		return p.end(ctx, n)
	case err != nil:
		return errors.Join(err, st.Told(ctx, p.tenant(), n, 0, time.Minute, true))
	}

	now, _, err := p.srv.states(ctx, u, typesOf(u))
	if err != nil {
		return errors.Join(err, st.Told(ctx, p.tenant(), n, 0, time.Minute, true))
	}

	return p.tellNews(ctx, n, now)
}

// tellNews sends what is new. The lease holds as long as that takes.
func (p *pusher) tellNews(ctx context.Context, n *store.Subscription, now states) error {
	st := p.srv.service.Store
	told, alerts, began := 0, len(n.Alerts), time.Now()

	// Those that waited too long, for example for the push service, help nobody.
	if late := slices.IndexFunc(n.Alerts, func(a store.Alert) bool { return time.Since(a.At) < alertWaits }); late != 0 {
		if late < 0 {
			late = len(n.Alerts)
		}

		n.Alerts, told = n.Alerts[late:], late
	}

	for _, m := range p.news(n, now) {
		if time.Since(began) > pushLease/4 {
			if err := st.Keep(ctx, p.tenant(), n, told, pushLease); err != nil {
				return err
			}

			alerts -= told
			told, began = 0, time.Now()
		}

		switch r := p.send(ctx, n, m.body, m.life, m.alert); {
		case r.Gone:
			return p.end(ctx, n)
		case !r.Sent:
			n.Failures++
			rest := min(pushAgain<<min(n.Failures-1, 10), pushMostly)

			return st.Told(ctx, p.tenant(), n, told, max(rest, min(r.After, pushWaits)), true)
		}

		n.Failures = 0

		if m.alert {
			told++
		}
	}

	rest := pushRest
	if n.Failures == 0 && len(n.Alerts) == 0 && len(now.since(n.States)) == 0 {
		rest = 0
	}

	n.States = now

	return st.Told(ctx, p.tenant(), n, alerts, rest, false)
}

// message is one that a program gets.
type message struct {
	body  []byte
	life  time.Duration
	alert bool
}

// news are the messages for a program: the alerts first, because they are in a
// hurry.
func (p *pusher) news(n *store.Subscription, now states) (all []message) {
	for _, a := range n.Alerts {
		if n.Types == nil || slices.Contains(n.Types, store.AlertType(a.Body)) {
			all = append(all, message{[]byte(a.Body), alertWaits - time.Since(a.At), true})
		}
	}

	for _, body := range messages(now.since(n.States).only(n.Types)) {
		all = append(all, message{body, pushWaits, false})
	}

	return all
}

// person returns whom a subscription belongs to, nil if they may not log in any
// more.
func (p *pusher) person(ctx context.Context, n *store.Subscription) (*groupware.User, error) {
	m, err := p.srv.service.Store.Member(ctx, p.tenant(), n.Account)
	if err != nil {
		return nil, err
	}

	u := &groupware.User{
		Tenant: p.srv.Tenant, Subject: m.Subject, Attribute: m.Attribute, Name: m.Name, DisplayName: m.Display, Groups: m.Groups, Account: n.Account,
		Calendars: n.Calendars, Tasks: n.Calendars, Contacts: n.Contacts,
	}

	if time.Since(n.Checked) < pushCheck {
		return u, nil
	}

	if ok, err := p.Still(ctx, u); err != nil || !ok {
		return nil, err
	}

	n.Checked = time.Now()

	return u, nil
}

// only returns the states of some types, or of all if types is nil.
func (s states) only(types []string) states {
	if types == nil {
		return s
	}

	out := states{}

	for account, all := range s {
		all = maps.Clone(all)
		maps.DeleteFunc(all, func(name, _ string) bool { return !slices.Contains(types, name) })

		if len(all) > 0 {
			out[account] = all
		}
	}

	return out
}

// messages are the StateChange objects for changes, each as large as a message
// may be.
func messages(all states) (out [][]byte) {
	part := states{}
	whole := func() []byte { return asDeterministic(map[string]any{"@type": "StateChange", "changed": part}) }

	for _, account := range slices.Sorted(maps.Keys(all)) {
		part[account] = all[account]

		if len(whole()) > webpush.MaxMessage && len(part) > 1 {
			delete(part, account)

			out = append(out, whole())
			part = states{account: all[account]}
		}
	}

	if len(part) > 0 {
		out = append(out, whole())
	}

	return out
}

var pushProperties = []string{"id", "deviceClientId", "verificationCode", "expires", "types"}

// pushGet answers PushSubscription/get, which belongs to no account.
func pushGet(ctx context.Context, t *turn, args object) (any, *methodError) {
	q, merr := t.readGet(args, append([]string{"url", "keys"}, pushProperties...), nil)
	if merr != nil {
		return nil, merr
	}

	if slices.Contains(q.properties, "url") || slices.Contains(q.properties, "keys") {
		return nil, &methodError{Type: "forbidden", Description: "url and keys are not told"}
	}

	all, err := t.pushes(ctx)
	if err != nil {
		return nil, t.explain(err)
	}

	list, missing := []groupware.Object{}, []string{}

	for _, n := range all {
		if q.ids == nil || slices.Contains(q.ids, n.ID) {
			list = append(list, q.pick(pushObject(n)))
		}
	}

	for _, id := range q.ids {
		if pushOf(all, id) == nil {
			missing = append(missing, id)
		}
	}

	return map[string]any{"list": list, "notFound": missing}, nil
}

func (t *turn) pushes(ctx context.Context) ([]*store.Subscription, error) {
	return t.srv.service.Store.Subscriptions(ctx, t.login.Tenant.Name, t.login.Account, t.login.Credential)
}

func pushOf(all []*store.Subscription, id string) *store.Subscription {
	if i := slices.IndexFunc(all, func(n *store.Subscription) bool { return n.ID == id }); i >= 0 {
		return all[i]
	}

	return nil
}

func pushObject(n *store.Subscription) groupware.Object {
	o := groupware.Object{"id": n.ID, "deviceClientId": n.Device, "verificationCode": nil, "expires": utc(n.Expires), "types": nil}

	// Only the program at the address knows the code before it is confirmed.
	if n.Verified {
		o["verificationCode"] = n.Code
	}

	if n.Types != nil {
		o["types"] = n.Types
	}

	return o
}

// pushSet answers PushSubscription/set.
func pushSet(ctx context.Context, t *turn, args object) (any, *methodError) {
	q, merr := t.readSet(args, nil)
	if merr != nil {
		return nil, merr
	}

	if q.ifInState != nil {
		return nil, invalidArguments("there is no state")
	}

	out := t.newSet()

	if err := t.setPushes(ctx, q, out); err != nil {
		merr := t.explain(err)
		if len(out.Created)+len(out.Updated)+len(out.Destroyed) > 0 {
			merr = &methodError{Type: errPartialFail, Description: "read the subscriptions again"}
		}

		return nil, merr
	}

	return map[string]any{
		"created": out.Created, "updated": out.Updated, "destroyed": out.Destroyed,
		"notCreated": out.NotCreated, "notUpdated": out.NotUpdated, "notDestroyed": out.NotDestroyed,
	}, nil
}

// setPushes makes the changes one by one. An error concerns more than one.
func (t *turn) setPushes(ctx context.Context, q *setRequest, out *setResponse) error {
	for _, name := range slices.Sorted(maps.Keys(q.create)) {
		n, err := t.makePush(ctx, q.create[name])
		if err != nil {
			if err := noted(err, out.NotCreated, name); err != nil {
				return err
			}

			continue
		}

		t.created[name] = n.ID
		out.Created[name] = groupware.Object{"id": n.ID, "expires": utc(n.Expires)}
	}

	all, err := t.pushes(ctx)
	if err != nil {
		return err
	}

	for _, id := range slices.Sorted(maps.Keys(q.update)) {
		news, err := t.changePush(ctx, pushOf(all, id), q.update[id])
		if err != nil {
			if err := noted(err, out.NotUpdated, id); err != nil {
				return err
			}

			continue
		}

		out.Updated[id] = news
	}

	for _, id := range q.destroy {
		// Whoever knows the ID may end it with another login too: the one that made
		// it may be gone, and the news would go on.
		there, err := t.srv.service.Store.RemoveSubscription(ctx, t.login.Tenant.Name, t.login.Account, id)
		if err != nil {
			return err
		}

		if there {
			out.Destroyed = append(out.Destroyed, id)
		} else {
			out.NotDestroyed[id] = &setError{Type: "notFound"}
		}
	}

	return nil
}

// member decodes a property and removes it from o. It reports whether it was
// there.
func member(o groupware.Object, name string, into any) (bool, error) {
	v, ok := o[name]
	if !ok {
		return false, nil
	}

	delete(o, name)

	raw, err := json.Marshal(v)
	if err == nil {
		err = json.Unmarshal(raw, into, json.RejectUnknownMembers(true))
	}

	if err != nil {
		return true, wrongProperty(name, "has the wrong type")
	}

	return true, nil
}

func rest(o groupware.Object) error {
	for name := range o {
		return wrongProperty(name, "cannot be set")
	}

	return nil
}

// makePush makes a subscription and has it verified.
func (t *turn) makePush(ctx context.Context, o groupware.Object) (*store.Subscription, error) {
	p := t.srv.push
	if p == nil {
		return nil, &setError{Type: "forbidden", Description: "push is not set up here"}
	}

	n, err := t.readPush(jsobj.Clone(o))
	if err != nil {
		return nil, err
	}

	if !p.mayMake(t.login.Account) {
		return nil, &setError{Type: "rateLimit", Description: "too many subscriptions within an hour"}
	}

	now, _, err := t.srv.states(ctx, t.login, typesOf(t.login))
	if err != nil {
		return nil, err
	}

	n.VAPID, n.States = p.Client.Signer.Public, now

	switch added, err := t.srv.service.Store.AddSubscription(ctx, t.login.Tenant.Name, n, maxPushes); {
	case err != nil:
		return nil, err
	case !added:
		return nil, &setError{Type: "overQuota", Description: "too many subscriptions, or one with this ID"}
	}

	p.look()

	return n, nil
}

func (t *turn) readPush(o groupware.Object) (*store.Subscription, error) {
	n := &store.Subscription{
		ID: rand.Text(), Code: rand.Text(), Login: t.login.Credential, Account: t.login.Account, Calendars: t.login.Calendars, Contacts: t.login.Contacts,
		Expires: time.Now().Add(pushLife),
	}

	var (
		code *string
		keys *struct {
			P256DH string `json:"p256dh"`
			Auth   string `json:"auth"`
		}
	)

	_, err1 := member(o, "deviceClientId", &n.Device)
	_, err2 := member(o, "url", &n.URL)
	_, err3 := member(o, "keys", &keys)
	_, err4 := member(o, "verificationCode", &code)

	var err5 error
	if slices.Contains(t.using, capJoined) {
		_, err5 = member(o, "id", &n.ID)
	}

	if err := errors.Join(err1, err2, err3, err4, err5, pushTerms(o, n), rest(o)); err != nil {
		return nil, err
	}

	switch {
	case !groupware.ValidID(n.ID):
		return nil, wrongProperty("id", "is no ID")
	case n.Device == "" || len(n.Device) > maxPushText:
		return nil, wrongProperty("deviceClientId", "is needed, and not too long")
	case webpush.CheckURL(n.URL) != nil:
		return nil, wrongProperty("url", webpush.ErrURL.Error())
	case code != nil:
		return nil, wrongProperty("verificationCode", "comes with the first message")
	case keys == nil:
		return n, nil
	}

	k, err := webpush.ReadKeys(keys.P256DH, keys.Auth)
	if err != nil {
		return nil, wrongProperty("keys", err.Error())
	}

	n.Public, n.Auth = k.Public, k.Auth

	return n, nil
}

// pushTerms reads the end and the types, which can change later.
func pushTerms(o groupware.Object, n *store.Subscription) error {
	var expires *string

	if given, err := member(o, "expires", &expires); err != nil {
		return err
	} else if given {
		n.Expires = time.Now().Add(pushLife)
	}

	if expires != nil {
		at, merr := utcTime(expires)
		if merr != nil || !at.After(time.Now()) {
			return wrongProperty("expires", "has to be a time in UTC that is still to come")
		}

		if at.Before(n.Expires) {
			n.Expires = at
		}
	}

	var types *[]string

	given, err := member(o, "types", &types)

	switch {
	case err != nil || !given:
		return err
	case types == nil:
		n.Types = nil
	case len(asDeterministic(*types)) > maxPushText:
		return wrongProperty("types", "are too many")
	default:
		n.Types = append([]string{}, *types...)
	}

	return nil
}

// changePush changes a subscription. It returns what differs from what the
// program asked for.
func (t *turn) changePush(ctx context.Context, n *store.Subscription, patch groupware.Object) (any, error) {
	if n == nil {
		return nil, &setError{Type: "notFound"}
	}

	var (
		code   *string
		o      = jsobj.Clone(patch)
		wanted = jsobj.Text(o, "expires")
	)

	if id, ok := o["id"]; ok && id == n.ID {
		delete(o, "id")
	}

	given, err := member(o, "verificationCode", &code)
	if err := errors.Join(err, pushTerms(o, n), rest(o)); err != nil {
		return nil, err
	}

	if given {
		if code == nil || subtle.ConstantTimeCompare([]byte(*code), []byte(n.Code)) != 1 {
			return nil, wrongProperty("verificationCode", "is not the one that was sent")
		}

		n.Verified = true
	}

	_, types := patch["types"]
	_, asked := patch["expires"]

	if err := t.srv.service.Store.ChangeSubscription(ctx, t.login.Tenant.Name, n, types, asked); err != nil {
		return nil, err
	}

	if t.srv.push != nil {
		t.srv.push.look()
	}

	if asked && wanted != utc(n.Expires) {
		return groupware.Object{"expires": utc(n.Expires)}, nil
	}

	return jsontext.Value("null"), nil
}
