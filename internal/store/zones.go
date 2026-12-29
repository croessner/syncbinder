// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/croessner/syncbinder/internal/caltime"
)

// AddZones stores a version of the time zone rules. The first one becomes
// active at once.
func (s *Store) AddZones(ctx context.Context, z *caltime.Zones) error {
	raw, err := z.Pack()
	if err != nil {
		return err
	}

	return wrap(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO zone_rules (version, data) VALUES ($1, $2) ON CONFLICT DO NOTHING`, z.Version, raw); err != nil {
			return err
		}

		_, err := tx.Exec(ctx, `INSERT INTO zone_active (version) VALUES ($1) ON CONFLICT DO NOTHING`, z.Version)

		return err
	}))
}

// Zones returns a version of the time zone rules.
func (s *Store) Zones(ctx context.Context, version string) (*caltime.Zones, error) {
	return zones(ctx, s.pool, version)
}

// ZoneRules returns a version of the time zone rules within the transaction.
func (v *View) ZoneRules(ctx context.Context, version string) (*caltime.Zones, error) {
	return zones(ctx, v.q, version)
}

func zones(ctx context.Context, q querier, version string) (*caltime.Zones, error) {
	var raw []byte
	if err := q.QueryRow(ctx, `SELECT data FROM zone_rules WHERE version = $1`, version).Scan(&raw); err != nil {
		return nil, wrap(err)
	}

	return caltime.Unpack(version, raw)
}

// ZoneVersions returns the active version of the rules, all that are stored,
// and how many accounts do not use the active one yet.
func (s *Store) ZoneVersions(ctx context.Context) (active string, known []string, behind int64, err error) {
	known, err = all(ctx, s.pool, pgx.RowTo[string], `SELECT version FROM zone_rules ORDER BY version`)
	if err != nil {
		return "", nil, 0, err
	}

	err = s.pool.QueryRow(ctx, `SELECT version, (SELECT count(*) FROM accounts WHERE zones <> version) FROM zone_active`).Scan(&active, &behind)
	if err = wrap(err); errors.Is(err, ErrNotFound) {
		return "", known, 0, nil
	}

	return active, known, behind, err
}

// ActivateZones makes a stored version the one that new accounts get and the
// others are moved to.
func (s *Store) ActivateZones(ctx context.Context, version string) error {
	t, err := s.pool.Exec(ctx, `UPDATE zone_active SET version = r.version FROM zone_rules r WHERE r.version = $1`, version)
	if err == nil && t.RowsAffected() == 0 {
		return ErrNotFound
	}

	return wrap(err)
}

// Behind returns some accounts that do not use the active rules yet.
func (s *Store) Behind(ctx context.Context, limit int) ([]*Account, error) {
	return all(ctx, s.pool, scanAccount, `SELECT `+accountColumns+` FROM accounts WHERE zones <> (SELECT version FROM zone_active) ORDER BY id LIMIT $1`, limit)
}

// ActiveZones returns the active version within the change.
func (c *Change) ActiveZones(ctx context.Context) (version string, err error) {
	err = c.q.QueryRow(ctx, `SELECT version FROM zone_active`).Scan(&version)

	return version, wrap(err)
}
