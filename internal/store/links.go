// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Link shows a calendar to who knows its secret.
type Link struct {
	ID, Collection, Secret string
	Name                   string // for the owner
	Details                bool   // more than when the owner is busy
	Expires                time.Time
	Created                time.Time
	Used                   time.Time // the day, zero if nobody did
}

const linkColumns = `id, collection, secret, name, details, expires, created, used`

func (l *Link) scan(row pgx.CollectableRow, more ...any) error {
	var expires, used *time.Time

	err := row.Scan(append([]any{&l.ID, &l.Collection, &l.Secret, &l.Name, &l.Details, &expires, &l.Created, &used}, more...)...)
	if expires != nil {
		l.Expires = *expires
	}

	if used != nil {
		l.Used = *used
	}

	return err
}

// Links returns the links to the calendars of the account.
func (v *View) Links(ctx context.Context) ([]*Link, error) {
	return all(ctx, v.q, func(row pgx.CollectableRow) (*Link, error) {
		l := &Link{}

		return l, l.scan(row)
	}, `SELECT `+linkColumns+` FROM links WHERE tenant = $1 AND account = $2 ORDER BY created, id`, v.Tenant, v.ID)
}

// PutLink stores a link, new or changed.
func (c *Change) PutLink(ctx context.Context, l *Link) error {
	_, err := c.q.Exec(ctx, `INSERT INTO links (tenant, account, id, collection, secret, name, details, expires, created) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (tenant, id) DO UPDATE SET name = excluded.name, details = excluded.details, expires = excluded.expires`,
		c.Tenant, c.ID, l.ID, l.Collection, l.Secret, l.Name, l.Details, moment(l.Expires), l.Created)

	return wrap(err)
}

// DeleteLink ends a link.
func (c *Change) DeleteLink(ctx context.Context, id string) error {
	_, err := c.q.Exec(ctx, `DELETE FROM links WHERE tenant = $1 AND account = $2 AND id = $3`, c.Tenant, c.ID, id)

	return wrap(err)
}

// Link finds a link and the account that it belongs to.
func (s *Store) Link(ctx context.Context, tenant, id string) (*Link, int64, error) {
	var account int64

	l, err := one(ctx, s.pool, func(row pgx.CollectableRow) (*Link, error) {
		l := &Link{}

		return l, l.scan(row, &account)
	}, `SELECT `+linkColumns+`, account FROM links WHERE tenant = $1 AND id = $2`, tenant, id)

	return l, account, err
}

// LinkUsed notes the day on which somebody read there, once.
func (s *Store) LinkUsed(ctx context.Context, tenant, id string, now time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE links SET used = $3::date WHERE tenant = $1 AND id = $2 AND (used IS NULL OR used < $3::date)`, tenant, id, now.UTC())

	return wrap(err)
}
