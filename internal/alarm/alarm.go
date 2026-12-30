// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package alarm rings the alerts of events when they are due: it tells the
// programs of a person, and writes a mail for the alerts that want one.
package alarm

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"net/mail"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/imip"
	"github.com/croessner/syncbinder/internal/itip"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/webpush"
)

const (
	workers   = 8
	pollEvery = time.Second
	// lease is how long the work for one person may take. After a failure they
	// wait for its end.
	lease = time.Minute
	// ahead is how far the next alert is looked for.
	ahead = 24 * time.Hour
	// late is how old an alert may be that still rings, if nothing ran for a
	// while.
	late = 12 * time.Hour
	// perHour is how many alerts a person gets in an hour.
	perHour = 60
)

// Clock rings the alerts of one tenant.
type Clock struct {
	Service *groupware.Service
	Tenant  *groupware.Tenant
	// Still reports whether a person may still log in, and notes their groups.
	Still func(context.Context, *groupware.User) (bool, error)
	// Count counts what became of the alerts.
	Count func(result string)
	Log   *slog.Logger

	once     sync.Once
	wake     chan struct{}
	mu       sync.Mutex
	all      bool
	accounts map[int64]struct{} // that changed
}

func (c *Clock) bell() chan struct{} {
	c.once.Do(func() { c.wake = make(chan struct{}, 1) })

	return c.wake
}

func (c *Clock) look() {
	select {
	case c.bell() <- struct{}{}:
	default:
	}
}

// Changed says that something changed in an account, or anywhere if it is 0.
func (c *Clock) Changed(account int64) {
	c.mu.Lock()

	if c.accounts == nil {
		c.accounts = map[int64]struct{}{}
	}

	if account == 0 {
		c.all = true
	} else {
		c.accounts[account] = struct{}{}
	}

	c.mu.Unlock()
	c.look()
}

func (c *Clock) stir(ctx context.Context) error {
	c.mu.Lock()

	all, accounts := c.all, make([]int64, 0, len(c.accounts))
	for id := range c.accounts {
		accounts = append(accounts, id)
	}

	c.all = false
	clear(c.accounts)
	c.mu.Unlock()

	switch {
	case all:
		accounts = nil
	case len(accounts) == 0:
		return nil
	}

	err := c.Service.Store.StirClocks(ctx, c.Tenant.Name, accounts)
	if err != nil { // what is lost here has to be found later
		c.mu.Lock()
		c.all = true
		c.mu.Unlock()
	}

	return err
}

// Run rings alerts until ctx ends.
func (c *Clock) Run(ctx context.Context) error {
	var work sync.WaitGroup
	defer work.Wait()

	slots := make(chan struct{}, workers)

	for {
		c.noted(ctx, c.stir(ctx))

		var (
			due  []*store.Clock
			room = workers - len(slots)
		)

		if room > 0 {
			var err error

			due, err = c.Service.Store.TakeClocks(ctx, c.Tenant.Name, lease, room)
			c.noted(ctx, err)
		}

		for _, k := range due {
			slots <- struct{}{}

			work.Go(func() {
				defer func() {
					if v := recover(); v != nil {
						c.Log.Error("alerts failed", "account", k.Account, "panic", v, "stack", string(debug.Stack()))
					}

					<-slots
					c.look()
				}()

				ctx, cancel := context.WithTimeout(ctx, lease)
				defer cancel()

				c.noted(ctx, c.ring(ctx, k))
			})
		}

		select {
		case <-ctx.Done():
			return nil
		case <-c.bell():
		case <-time.After(pollEvery):
		}
	}
}

func (c *Clock) noted(ctx context.Context, err error) {
	if err != nil && ctx.Err() == nil {
		c.Log.Warn("alerts do not ring now", "error", err)
	}
}

// ring rings the alerts of a person that are due.
func (c *Clock) ring(ctx context.Context, k *store.Clock) error {
	m, err := c.Service.Store.Member(ctx, c.Tenant.Name, k.Account)
	if errors.Is(err, store.ErrNotFound) {
		return nil // the clock went with the account
	} else if err != nil {
		return err
	}

	u := &groupware.User{
		Tenant: c.Tenant, Subject: m.Subject, Attribute: m.Attribute, Name: m.Name, DisplayName: m.Display, Groups: m.Groups, Account: k.Account, Calendars: true, Tasks: true,
	}

	from := k.Since
	if oldest := k.Until.Add(-late); from.Before(oldest) {
		from = oldest
	}

	due, next, err := c.Service.Alerts(ctx, u, from, k.Until, k.Until.Add(ahead))
	if err != nil {
		return err
	}

	r := store.Ring{Next: next}

	if len(due) > 0 {
		ok, err := c.Still(ctx, u)
		if err != nil {
			return err
		}

		if !ok {
			c.count("no_login", len(due))
			due = nil
		}
	}

	due = c.bound(k, due)

	mails, err := c.write(ctx, u, due, &r)
	if err != nil {
		return err
	}

	if err := c.Service.Store.PutClock(ctx, c.Tenant.Name, k, r); err != nil {
		return err
	}

	c.count("shown", len(r.Shown))
	c.count("mail", len(mails))

	if len(mails) == 0 {
		return nil
	}

	if c.Service.Mailed != nil {
		c.Service.Mailed(c.Tenant.Name)
	}

	for _, a := range mails {
		// The mail is on its way. That others do not learn of it is no reason
		// to write it again.
		if err := c.Service.Acknowledge(ctx, a); err != nil {
			c.Log.Info("alert not marked as seen", "account", k.Account, "error", err)
		}
	}

	return nil
}

func (c *Clock) count(result string, n int) {
	for range n {
		c.Count(result)
	}
}

// bound leaves out the oldest alerts if there are too many in an hour.
func (c *Clock) bound(k *store.Clock, due []*groupware.Alert) []*groupware.Alert {
	if k.Until.Sub(k.Hour) >= time.Hour {
		k.Hour, k.Rung = k.Until, 0
	}

	if over := len(due) - max(0, perHour-k.Rung); over > 0 {
		c.count("too_many", over)
		due = due[over:]
	}

	k.Rung += len(due)

	return due
}

// write prepares what programs and the person get. It returns the alerts that
// a mail tells of.
func (c *Clock) write(ctx context.Context, u *groupware.User, due []*groupware.Alert, r *store.Ring) (mails []*groupware.Alert, _ error) {
	left := int64(0)

	for _, a := range due {
		if a.Email && c.Tenant.Mail != nil {
			err := c.Service.Read(ctx, u, func(v *groupware.Reader) error {
				n, err := v.Posted(ctx, ahead)
				left = c.Tenant.Mail.PerDay - n

				return err
			})
			if err != nil {
				return nil, err
			}

			break
		}
	}

	for _, a := range due {
		if !a.Email {
			if raw := object(a); len(raw) <= webpush.MaxMessage {
				r.Shown = append(r.Shown, raw)
			}

			continue
		}

		m, err := c.mail(ctx, u, a)
		if err != nil {
			return nil, err
		}

		if m == nil || left <= 0 {
			c.count("no_mail", 1)

			continue
		}

		left--

		r.Mails, mails = append(r.Mails, m), append(mails, a)
	}

	return mails, nil
}

// object is the CalendarAlert object (draft-ietf-jmap-calendars, section 6.4) or
// the TaskAlert object (draft-ietf-jmap-tasks, section 5.4).
func object(a *groupware.Alert) string {
	o := map[string]any{"accountId": a.Subject(), "uid": a.Item.UID, "recurrenceId": nil, "alertId": a.ID}
	if a.Item.Kind == store.Task {
		o["@type"], o["taskId"] = store.TaskAlert, a.Item.ID
	} else {
		o["@type"], o["calendarEventId"] = store.CalendarAlert, a.Item.ID
	}

	if a.Recurrence != "" {
		o["recurrenceId"] = a.Recurrence
	}

	raw, err := json.Marshal(o, json.Deterministic(true))
	if err != nil { // it consists of texts
		panic(err)
	}

	return string(raw)
}

// mail writes the mail for an alert, nil if the person has no address. It goes
// to nobody but them.
func (c *Clock) mail(ctx context.Context, u *groupware.User, a *groupware.Alert) (*store.Mail, error) {
	own := u.Addresses()
	if len(own) == 0 || c.Tenant.Mail == nil {
		return nil, nil //nolint:nilnil // there is none
	}

	to, err := imip.AddressOf(own[0])
	if err != nil {
		return nil, nil //nolint:nilerr,nilnil // likewise
	}

	var content []byte

	id := rand.Text()
	person := mail.Address{Name: u.DisplayName, Address: to}

	if err := c.Service.Read(ctx, u, func(r *groupware.Reader) (err error) {
		content, err = imip.WriteReminder(r.Rules, imip.Mail{
			ID: id + to[strings.LastIndexByte(to, '@'):], From: person, To: person, Date: r.Now, Language: c.Tenant.Mail.Language,
			Message: itip.Message{Events: []groupware.Object{a.Occurrence.Event}},
		})

		return err
	}); err != nil {
		return nil, err
	}

	return &store.Mail{ID: id, Sender: u.Name, Origin: to, Recipient: to, Content: content}, nil
}
