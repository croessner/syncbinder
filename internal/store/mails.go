// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Phase is how far a mail has come.
type Phase int16

// The phases. Their numbers are in the database.
const (
	Waiting Phase = iota
	Handed        // SwitchPost has it
	Ended
)

// Mail is a message about an event to one recipient.
type Mail struct {
	ID         string // also of the message, before the @
	Account    int64
	Inside     int64 // the account that gets it without SwitchPost, 0 for a mail
	Sender     string
	Origin     string
	Recipient  string
	UID        string
	Method     string
	Calendar   []byte // the digest of the calendar data
	Content    []byte // nil once SwitchPost has it
	Created    time.Time
	Dispatched *time.Time
	Phase      Phase
	Attempts   int
	Seen       int64
	QueueID    string
	Status     string
	Reply      string
}

const mailColumns = `m.id, m.account, m.inside, m.sender, m.origin, m.recipient, m.uid, m.method, m.calendar, m.content, m.created, m.dispatched, m.phase, m.attempts, m.seen,
	m.queue_id, m.status, m.reply`

func scanMail(row pgx.CollectableRow) (*Mail, error) {
	m := &Mail{}

	return m, row.Scan(&m.ID, &m.Account, &m.Inside, &m.Sender, &m.Origin, &m.Recipient, &m.UID, &m.Method, &m.Calendar, &m.Content, &m.Created, &m.Dispatched, &m.Phase, &m.Attempts,
		&m.Seen, &m.QueueID, &m.Status, &m.Reply)
}

// Post stores a mail that is to be sent if the change is kept.
func (c *Change) Post(ctx context.Context, m *Mail) error {
	return wrap(post(ctx, c.q, c.Tenant, c.ID, m))
}

func post(ctx context.Context, q querier, tenant string, account int64, m *Mail) error {
	_, err := q.Exec(ctx, `INSERT INTO mails (tenant, id, account, sender, origin, recipient, uid, method, calendar, content, inside) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		tenant, m.ID, account, m.Sender, m.Origin, m.Recipient, m.UID, m.Method, bytesOf(m.Calendar), m.Content, m.Inside)

	return err
}

// Posted counts the mails that the account wrote in the last time.
func (v *View) Posted(ctx context.Context, last time.Duration) (n int64, err error) {
	err = v.q.QueryRow(ctx, `SELECT count(*) FROM mails WHERE tenant = $1 AND account = $2 AND inside = 0 AND created > now() - $3::interval`, v.Tenant, v.ID, last).Scan(&n)

	return n, wrap(err)
}

// TakeMails hands out some that are due. Nobody else gets them for the time of
// the lease. Those that go out for the first time get the time of that.
func (s *Store) TakeMails(ctx context.Context, tenant string, lease time.Duration, limit int) ([]*Mail, error) {
	return all(ctx, s.pool, scanMail, `UPDATE mails m SET lease = now() + $2::interval, dispatched = coalesce(m.dispatched, date_trunc('milliseconds', now()))
		FROM (SELECT tenant, id FROM mails WHERE tenant = $1 AND phase < 2 AND due <= now() AND (lease IS NULL OR lease <= now()) ORDER BY due LIMIT $3 FOR UPDATE SKIP LOCKED) t
		WHERE m.tenant = t.tenant AND m.id = t.id RETURNING `+mailColumns, tenant, lease, limit)
}

// PutMail ends the work on a mail for now. It is due again after the pause.
func (s *Store) PutMail(ctx context.Context, tenant string, m *Mail, pause time.Duration) error {
	_, err := s.pool.Exec(ctx, `UPDATE mails SET lease = NULL, due = now() + $3::interval, phase = $4::smallint, attempts = $5, seen = $6, queue_id = $7, status = $8, reply = $9,
		content = CASE WHEN $4::smallint = 0 THEN content END WHERE tenant = $1 AND id = $2`,
		tenant, m.ID, pause, m.Phase, m.Attempts, m.Seen, m.QueueID, m.Status, m.Reply)

	return wrap(err)
}

// MailWith returns the mail with an ID.
func (s *Store) MailWith(ctx context.Context, tenant, id string) (*Mail, error) {
	return one(ctx, s.pool, scanMail, `SELECT `+mailColumns+` FROM mails m WHERE m.tenant = $1 AND m.id = $2`, tenant, id)
}

// Delivery is what became of the last message to somebody.
type Delivery struct{ UID, Recipient, Status string }

// Deliveries returns what became of the last messages about events, for each
// recipient.
func (v *View) Deliveries(ctx context.Context, uids []string) ([]Delivery, error) {
	return all(ctx, v.q, func(row pgx.CollectableRow) (t Delivery, err error) {
		return t, row.Scan(&t.UID, &t.Recipient, &t.Status)
	},
		`SELECT DISTINCT ON (uid, lower(recipient)) uid, recipient, status FROM mails WHERE tenant = $1 AND account = $2 AND uid = ANY($3)
			ORDER BY uid, lower(recipient), created DESC, id`, v.Tenant, v.ID, uids)
}

// MailCounts tells how many mails wait, and since when the oldest does.
func (s *Store) MailCounts(ctx context.Context, tenant string) (waiting int64, oldest time.Duration, err error) {
	var since float64

	err = s.pool.QueryRow(ctx, `SELECT count(*), coalesce(extract(epoch FROM now() - min(created)), 0)::float8 FROM mails WHERE tenant = $1 AND phase = 0`, tenant).Scan(&waiting, &since)

	return waiting, time.Duration(since * float64(time.Second)), wrap(err)
}
