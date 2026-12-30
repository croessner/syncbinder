// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Subscription is where a program wants to be told of changes.
type Subscription struct {
	ID, Login           string
	Account             int64
	Calendars, Contacts bool
	Device, URL         string
	Public, Auth        []byte
	VAPID               string
	Types               []string // nil: all
	Code                string
	Verified            bool
	Expires             time.Time
	// States are those that the program knows, by account and type.
	States   map[string]map[string]string
	Checked  time.Time
	Failures int
	// Alerts are those that the program has to hear of.
	Alerts []Alert
	// Lease is when somebody else may take it, and names whose turn it is.
	Lease *time.Time
}

// Alert is a CalendarAlert object, and when it rang.
type Alert struct {
	Body string
	At   time.Time
}

const subscriptionColumns = `s.id, s.login, s.account, s.calendars, s.contacts, s.device, s.url, s.public, s.auth, s.vapid, s.types, s.code, s.verified, s.expires, s.states, s.checked, s.failures, s.alerts, s.alerts_at, s.lease`

func scanSubscription(row pgx.CollectableRow) (*Subscription, error) {
	s := &Subscription{}

	var (
		bodies []string
		at     []time.Time
	)

	if err := row.Scan(&s.ID, &s.Login, &s.Account, &s.Calendars, &s.Contacts, &s.Device, &s.URL, &s.Public, &s.Auth, &s.VAPID, &s.Types, &s.Code, &s.Verified,
		&s.Expires, &s.States, &s.Checked, &s.Failures, &bodies, &at, &s.Lease); err != nil {
		return nil, err
	}

	for i, body := range bodies {
		s.Alerts = append(s.Alerts, Alert{body, at[i]})
	}

	return s, nil
}

// Subscriptions returns those that a person made with the same login.
func (s *Store) Subscriptions(ctx context.Context, tenant string, account int64, login string) ([]*Subscription, error) {
	return all(ctx, s.pool, scanSubscription, `SELECT `+subscriptionColumns+` FROM subscriptions s
		WHERE s.tenant = $1 AND s.account = $2 AND s.login = $3 AND s.expires > now() ORDER BY s.id`, tenant, account, login)
}

// AddSubscription stores a new one, whose verification is due at once. It
// reports false if the account has as many as it may, or one with this ID.
func (s *Store) AddSubscription(ctx context.Context, tenant string, n *Subscription, most int) (added bool, err error) {
	if n.States == nil {
		n.States = map[string]map[string]string{}
	}

	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM accounts WHERE tenant = $1 AND id = $2 FOR UPDATE`, tenant, n.Account); err != nil {
			return err
		}

		t, err := tx.Exec(ctx, `INSERT INTO subscriptions (tenant, account, id, login, calendars, contacts, device, url, public, auth, vapid, types, code, expires, states, due)
			SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, now()
			WHERE (SELECT count(*) FROM subscriptions WHERE tenant = $1 AND account = $2 AND expires > now()) < $16 ON CONFLICT DO NOTHING`,
			tenant, n.Account, n.ID, n.Login, n.Calendars, n.Contacts, n.Device, n.URL, bytesOf(n.Public), bytesOf(n.Auth), n.VAPID, n.Types, n.Code, n.Expires, n.States, most)
		added = t.RowsAffected() > 0

		return err
	})

	return added, wrap(err)
}

func bytesOf(b []byte) []byte {
	if b == nil {
		return []byte{}
	}

	return b
}

// ChangeSubscription stores that it is verified and, if they changed, the types
// and the end. What did not change may have been changed by somebody else. Nobody
// is told anything before it is verified.
func (s *Store) ChangeSubscription(ctx context.Context, tenant string, n *Subscription, types, expires bool) error {
	t, err := s.pool.Exec(ctx, `UPDATE subscriptions SET types = CASE WHEN $7 THEN $4 ELSE types END, expires = CASE WHEN $8 THEN $5 ELSE expires END,
		verified = verified OR $6, due = CASE WHEN verified OR $6 THEN now() ELSE due END WHERE tenant = $1 AND account = $2 AND id = $3`,
		tenant, n.Account, n.ID, n.Types, n.Expires, n.Verified, types, expires)
	if err == nil && t.RowsAffected() == 0 {
		return ErrNotFound
	}

	return wrap(err)
}

// RemoveSubscription forgets one with its address and its keys, whatever login
// made it. It reports whether it was there.
func (s *Store) RemoveSubscription(ctx context.Context, tenant string, account int64, id string) (bool, error) {
	t, err := s.pool.Exec(ctx, `DELETE FROM subscriptions WHERE tenant = $1 AND account = $2 AND id = $3`, tenant, account, id)

	return t.RowsAffected() > 0, wrap(err)
}

// EndSubscriptions removes those that ended, and those for another key.
func (s *Store) EndSubscriptions(ctx context.Context, tenant, vapid string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM subscriptions WHERE tenant = $1 AND (expires <= now() OR vapid <> $2)`, tenant, vapid)

	return wrap(err)
}

// Stir makes the subscriptions of all persons due who see something in one of
// the accounts, or all of a tenant if there are none.
func (s *Store) Stir(ctx context.Context, tenant string, accounts []int64) error {
	if len(accounts) == 0 {
		_, err := s.pool.Exec(ctx, `UPDATE subscriptions SET due = now() WHERE tenant = $1 AND verified`, tenant)

		return wrap(err)
	}

	_, err := s.pool.Exec(ctx, seeing+`UPDATE subscriptions s SET due = now() FROM seeing WHERE s.tenant = $1 AND s.account = seeing.id AND s.verified`, tenant, accounts)

	return wrap(err)
}

// TakeSubscriptions hands out some that are due. Nobody else gets them for the
// time of the lease.
func (s *Store) TakeSubscriptions(ctx context.Context, tenant string, lease time.Duration, limit int) ([]*Subscription, error) {
	return all(ctx, s.pool, scanSubscription, `WITH waiting AS (SELECT tenant, account, id FROM subscriptions WHERE tenant = $1 AND due <= now() AND rest <= now() AND (lease IS NULL OR lease <= now())
			AND expires > now() ORDER BY due LIMIT $3 FOR UPDATE SKIP LOCKED),
		lost AS (SELECT tenant, account, id FROM subscriptions WHERE tenant = $1 AND lease <= now() AND (due IS NULL OR due > now()) AND rest <= now()
			AND expires > now() LIMIT $3 - (SELECT count(*) FROM waiting) FOR UPDATE SKIP LOCKED)
		UPDATE subscriptions s SET due = NULL, lease = now() + $2::interval FROM (SELECT * FROM waiting UNION ALL SELECT * FROM lost) t
		WHERE s.tenant = t.tenant AND s.account = t.account AND s.id = t.id RETURNING `+subscriptionColumns, tenant, lease, limit)
}

// Ask notes that the address of a new subscription is about to be asked for its
// confirmation. It reports false if that was tried before.
func (s *Store) Ask(ctx context.Context, tenant string, n *Subscription) (bool, error) {
	t, err := s.pool.Exec(ctx, `UPDATE subscriptions SET asked = true WHERE tenant = $1 AND account = $2 AND id = $3 AND lease = $4 AND NOT asked`,
		tenant, n.Account, n.ID, n.Lease)

	return t.RowsAffected() > 0, wrap(err)
}

// Keep prolongs the lease of a subscription and notes that the first alerts were
// told. Without the lease it is ErrNotFound.
func (s *Store) Keep(ctx context.Context, tenant string, n *Subscription, alerts int, lease time.Duration) error {
	err := s.pool.QueryRow(ctx, `UPDATE subscriptions SET lease = now() + $5::interval, alerts = alerts[$6 + 1:], alerts_at = alerts_at[$6 + 1:]
		WHERE tenant = $1 AND account = $2 AND id = $3 AND lease = $4 RETURNING lease`, tenant, n.Account, n.ID, n.Lease, lease, alerts).Scan(&n.Lease)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}

	return wrap(err)
}

// Told ends the work on a subscription, if the lease still holds. Nobody is told for the time of the
// rest; if something is left to tell, again is true. alerts is how many of the
// alerts were told.
func (s *Store) Told(ctx context.Context, tenant string, n *Subscription, alerts int, rest time.Duration, again bool) error {
	_, err := s.pool.Exec(ctx, `UPDATE subscriptions SET lease = NULL, states = $4, failures = $5, checked = $6, rest = now() + $7::interval,
		due = CASE WHEN $8 THEN now() ELSE due END, alerts = alerts[$9 + 1:], alerts_at = alerts_at[$9 + 1:] WHERE tenant = $1 AND account = $2 AND id = $3 AND lease = $10`,
		tenant, n.Account, n.ID, n.States, n.Failures, n.Checked, rest, again, alerts, n.Lease)

	return wrap(err)
}

// Member returns a person as the last login left them, with their groups.
func (s *Store) Member(ctx context.Context, tenant string, account int64) (*Person, error) {
	p := &Person{}

	err := s.pool.QueryRow(ctx, `SELECT subject, name, display, attribute, groups FROM accounts WHERE tenant = $1 AND id = $2`, tenant, account).
		Scan(&p.Subject, &p.Name, &p.Display, &p.Attribute, &p.Groups)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}

	return p, wrap(err)
}
