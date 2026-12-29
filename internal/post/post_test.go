//go:build pgtest

// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package post_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/post"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/storetest"
	"github.com/croessner/syncbinder/internal/submission"
)

type mailer struct {
	mu       sync.Mutex
	jobs     []submission.Job
	answers  map[string][]submission.Answer // by recipient
	progress submission.Progress
	err      error
}

func (m *mailer) Submit(_ context.Context, j submission.Job) (submission.Answer, string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.jobs = append(m.jobs, j)
	a := m.answers[j.To][0]
	m.answers[j.To] = m.answers[j.To][1:]

	return a, "text"
}

func (m *mailer) Follow(context.Context, string, string, int64) (submission.Progress, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.progress, m.err
}

func TestOffice(t *testing.T) {
	db := storetest.Config(t, false)

	st, err := store.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(st.Close)

	a, _, err := st.Login(t.Context(), "t", store.Person{Subject: "max", Name: "max@example.org", Attribute: "uid"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	write := func(ids ...string) {
		t.Helper()

		if err := st.Change(t.Context(), "t", a.ID, func(c *store.Change) error {
			for _, id := range ids {
				if err := c.Post(t.Context(), &store.Mail{
					ID: id, Sender: "max@example.org", Origin: "max@example.org", Recipient: id + "@example.net", UID: "u", Method: "request", Calendar: []byte{1}, Content: []byte("text of " + id),
				}); err != nil {
					return err
				}
			}

			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	m := &mailer{
		answers: map[string][]submission.Answer{
			"good@example.net": {submission.Accepted}, "bad@example.net": {submission.Refused}, "lost@example.net": {submission.Lost},
			"open@example.net": {submission.Open, submission.Postponed, submission.Accepted},
		},
		progress: submission.Progress{State: submission.Delivered, Ended: true, Seen: 3, Text: "250"},
	}

	var mu sync.Mutex

	changed := map[string]string{}

	run := func(until func() bool) {
		t.Helper()

		o := &post.Office{
			Store: st, Tenant: "t", Mailer: m, Timeout: time.Second, Count: func(string) {}, Log: slog.New(slog.NewTextHandler(t.Output(), nil)),
			Changed: func(_ context.Context, m *store.Mail) error {
				mu.Lock()
				defer mu.Unlock()

				changed[m.ID] += m.Status + " "

				return nil
			},
		}

		ctx, cancel := context.WithCancel(t.Context())
		end := make(chan error)

		go func() { end <- o.Run(ctx) }()

		for deadline := time.Now().Add(5 * time.Second); !until(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("it takes too long")
			}
		}

		cancel()

		if err := <-end; err != nil {
			t.Error(err)
		}
	}

	state := func(id string) *store.Mail {
		t.Helper()

		got, err := st.MailWith(t.Context(), "t", id)
		if err != nil {
			t.Fatal(err)
		}

		return got
	}

	due := func() { // now, without the pauses
		storetest.Exec(t, db, `UPDATE mails SET due = now()`)
	}

	write("good", "bad", "lost", "open")
	run(func() bool {
		return state("good").Phase == store.Handed && state("bad").Phase == store.Ended && state("lost").Phase == store.Ended && state("open").Attempts == 1
	})

	if g := state("good"); g.Content != nil || g.QueueID != "text" || g.Status != post.Sent {
		t.Errorf("%+v", g)
	}

	if b := state("bad"); b.Status != post.Failed || b.Reply != "text" {
		t.Errorf("%+v", b)
	}

	if l := state("lost"); l.Status != post.Failed {
		t.Errorf("%+v", l)
	}

	first := *state("open").Dispatched

	for range 2 {
		n := state("open").Attempts

		due()
		run(func() bool { s := state("open"); return s.Attempts > n || s.Phase == store.Handed })
	}

	if o := state("open"); o.Phase != store.Handed || !o.Dispatched.Equal(first) {
		t.Errorf("%+v", o)
	}

	// A repetition is the same job.
	var same []submission.Job

	for _, j := range m.jobs {
		if j.To == "open@example.net" {
			same = append(same, j)
		}
	}

	if len(same) != 3 || string(same[0].Content) != "text of open" || string(same[2].Content) != "text of open" || !same[0].First.Equal(same[2].First) || same[0].First.Nanosecond()%1e6 != 0 {
		t.Errorf("%+v", same)
	}

	due()
	run(func() bool { return state("good").Phase == store.Ended && state("open").Phase == store.Ended })

	m.answers["gone@example.net"], m.err = []submission.Answer{submission.Accepted}, submission.ErrForgotten

	write("gone")
	run(func() bool { return state("gone").Phase == store.Handed })
	due()
	run(func() bool { return state("gone").Phase == store.Ended })

	// What cannot be handed over for days ends.
	m.answers["never@example.net"] = []submission.Answer{submission.Postponed, submission.Postponed}

	write("never")
	run(func() bool { return state("never").Attempts == 1 })
	storetest.Exec(t, db, `UPDATE mails SET due = now(), created = now() - interval '9 days' WHERE id = 'never'`)
	run(func() bool { return state("never").Phase == store.Ended })

	if want := map[string]string{"lost": "5.1 ", "never": "5.1 ", "good": "1.1 1.2 ", "open": "1.1 1.2 ", "bad": "5.1 ", "gone": "1.1 "}; len(changed) != len(want) || changed["good"] != want["good"] ||
		changed["open"] != want["open"] || changed["bad"] != want["bad"] || changed["gone"] != want["gone"] || changed["lost"] != want["lost"] || changed["never"] != want["never"] {
		t.Error(changed)
	}

	if _, err := st.MailWith(t.Context(), "t", "none"); !errors.Is(err, store.ErrNotFound) {
		t.Error(err)
	}
}
