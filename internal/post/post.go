// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package post brings the mails of a tenant from the database to SwitchPost and
// notes what became of them.
package post

import (
	"context"
	"errors"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/submission"
	"github.com/croessner/syncbinder/internal/trace"
)

const (
	workers = 8
	// pollEvery finds what is due, and what another instance left behind.
	pollEvery = 2 * time.Second
	margin    = 30 * time.Second
	// followed is how long the delivery of a mail is watched. SwitchPost gives
	// up before.
	followed = 8 * 24 * time.Hour
)

// The status of a message for its recipient (RFC 5545, section 3.8.8.3, and RFC
// 6638, section 3.2.9).
const (
	Pending   = "1.0"
	Sent      = "1.1"
	Delivered = "1.2"
	Failed    = "5.1"
	NoAddress = "3.7"
	Forbidden = "5.3"
)

// Mailer is SwitchPost.
type Mailer interface {
	Submit(ctx context.Context, j submission.Job) (submission.Answer, string)
	Follow(ctx context.Context, account, id string, seen int64) (submission.Progress, error)
}

// Office sends the mails of one tenant.
type Office struct {
	Store   *store.Store
	Tenant  string
	Mailer  Mailer
	Timeout time.Duration // of one call
	// Inside gives a message to an account of this server and reports whether it
	// arrived. An error means that it has to be tried again.
	Inside func(ctx context.Context, m *store.Mail) (bool, error)
	// Changed is called when the status of a mail is another one.
	Changed func(ctx context.Context, m *store.Mail) error
	// Count counts the results.
	Count func(result string)
	Log   *slog.Logger

	once sync.Once
	wake chan struct{}
	// Tracer follows the work; nil follows none.
	Tracer *trace.Tracer
}

func (o *Office) bell() chan struct{} {
	o.once.Do(func() { o.wake = make(chan struct{}, 1) })

	return o.wake
}

// Look says that a mail may be due.
func (o *Office) Look() {
	select {
	case o.bell() <- struct{}{}:
	default:
	}
}

// Run sends mails until ctx ends.
func (o *Office) Run(ctx context.Context) error {
	var work sync.WaitGroup
	defer work.Wait()

	slots := make(chan struct{}, workers)
	lease := o.Timeout + 2*margin

	for {
		until := time.Now().Add(lease - margin)
		room := workers - len(slots)

		var due []*store.Mail

		if room > 0 {
			var err error
			if due, err = o.Store.TakeMails(ctx, o.Tenant, lease, room); err != nil && ctx.Err() == nil {
				o.Log.Warn("mails to be sent not read", "error", err)
			}
		}

		for _, m := range due {
			slots <- struct{}{}

			work.Go(func() {
				defer func() {
					if v := recover(); v != nil {
						o.Log.Error("mail failed", "id", m.ID, "panic", v, "stack", string(debug.Stack()))
					}

					<-slots
					o.Look()
				}()

				// A stop lets the step end.
				ctx, cancel := context.WithDeadline(context.WithoutCancel(ctx), until)
				defer cancel()

				o.step(ctx, m)
			})
		}

		if len(due) > 0 && len(due) == room {
			continue
		}

		select {
		case <-ctx.Done():
			return nil
		case <-o.bell():
		case <-time.After(pollEvery):
		}
	}
}

// pause doubles with every attempt.
func pause(attempt int, first, most time.Duration) time.Duration {
	for ; attempt > 1 && first < most; attempt-- {
		first *= 2
	}

	return min(first, most)
}

func (o *Office) step(ctx context.Context, m *store.Mail) {
	ctx, span := o.Tracer.Root(ctx, "", "mail "+m.Method, trace.Internal, trace.Attr{Key: "syncbinder.tenant", Value: o.Tenant}, trace.Attr{Key: "syncbinder.mail", Value: m.ID})
	defer func() { span.End(m.Status == Failed) }()

	before, again := m.Status, time.Duration(0)

	switch {
	case m.Inside != 0:
		again = o.hand(ctx, m)
	case m.Phase == store.Waiting:
		again = o.send(ctx, m)
	default:
		again = o.follow(ctx, m)
	}

	if err := o.Store.PutMail(ctx, o.Tenant, m, again); err != nil {
		// The lease ends, and SwitchPost knows the mail by its ID.
		o.Log.Warn("result of a mail not stored", "id", m.ID, "error", err)

		return
	}

	if m.Status != before && o.Changed != nil {
		if err := o.Changed(ctx, m); err != nil {
			o.Log.Warn("status of a mail not shown", "id", m.ID, "error", err)
		}
	}
}

// hand gives a message to a room, or the answer of one to the organizer.
func (o *Office) hand(ctx context.Context, m *store.Mail) time.Duration {
	arrived, err := o.Inside(ctx, m)
	m.Attempts++

	switch {
	case err != nil && time.Since(m.Created) <= followed:
		o.Log.Warn("message not handed on", "id", m.ID, "method", m.Method, "attempt", m.Attempts, "error", err)

		return pause(m.Attempts, 5*time.Second, 15*time.Minute)
	case arrived:
		m.Status = Delivered
	default:
		m.Status = Failed
	}

	m.Phase = store.Ended

	return 0
}

func (o *Office) send(ctx context.Context, m *store.Mail) time.Duration {
	a, text := o.Mailer.Submit(ctx, submission.Job{ID: m.ID, Account: m.Sender, First: *m.Dispatched, From: m.Origin, To: m.Recipient, Content: m.Content})
	o.Count(a.String())

	m.Attempts++
	m.Reply = text

	level := slog.LevelInfo
	if a != submission.Accepted {
		level = slog.LevelWarn
	}

	o.Log.Log(ctx, level, "mail handed over", "id", m.ID, "method", m.Method, "result", a.String(), "attempt", m.Attempts, "answer", text)

	switch a {
	case submission.Accepted:
		m.Phase, m.QueueID, m.Reply, m.Status, m.Attempts = store.Handed, text, "", Sent, 0

		return pollEvery
	case submission.Refused:
		m.Phase, m.Status = store.Ended, Failed
	case submission.Lost:
		// It may have been sent, so it is not sent again. Whoever wrote it has to
		// ask the recipient.
		m.Phase, m.Status = store.Ended, Failed
	default:
		if time.Since(m.Created) > followed {
			m.Phase, m.Status = store.Ended, Failed

			return 0
		}

		return pause(m.Attempts, 5*time.Second, 15*time.Minute)
	}

	return 0
}

func (o *Office) follow(ctx context.Context, m *store.Mail) time.Duration {
	p, err := o.Mailer.Follow(ctx, m.Sender, m.ID, m.Seen)
	m.Attempts++

	switch {
	case errors.Is(err, submission.ErrForgotten), err == nil && p.Ended, time.Since(m.Created) > followed:
		m.Phase = store.Ended
	case err != nil:
		return pause(m.Attempts, 5*time.Second, 15*time.Minute)
	}

	if err == nil {
		if p.Seen != m.Seen {
			m.Attempts = 1
		}

		m.Seen, m.Reply = p.Seen, p.Text
		m.Status = map[submission.State]string{submission.Delivered: Delivered, submission.Failed: Failed}[p.State]

		if m.Status == "" {
			m.Status = Sent
		}
	}

	return pause(m.Attempts, 5*time.Second, 15*time.Minute)
}
