// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package store

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"time"

	"github.com/jackc/pgx/v5"
)

// FilePrefix begins the ID of every file. The Director knows by it where a
// file lies.
const FilePrefix = "sb-"

// File is a file that events or contacts refer to, or may refer to soon.
type File struct {
	ID, Type string
	Size     int
	Data     []byte
	Used     bool // an object refers to it
}

// AddFile stores a file and sets its ID. The same content has the same ID.
func (s *Store) AddFile(ctx context.Context, a *Account, f *File) error {
	return addFile(ctx, s.pool, a, f)
}

// AddFile stores a file as a part of the change.
func (c *Change) AddFile(ctx context.Context, f *File) error { return addFile(ctx, c.q, c.Account, f) }

// Name sets the ID and the size of a file.
func (f *File) Name() {
	sum := sha256.Sum256(f.Data)
	f.ID, f.Size = FilePrefix+base64.RawURLEncoding.EncodeToString(sum[:]), len(f.Data)
}

func addFile(ctx context.Context, q querier, a *Account, f *File) error {
	f.Name()

	_, err := q.Exec(ctx, `INSERT INTO files (tenant, account, id, type, size, data) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (tenant, account, id) DO UPDATE SET uploaded = now()`, a.Tenant, a.ID, f.ID, f.Type, f.Size, f.Data)

	return wrap(err)
}

// File returns a file.
func (v *View) File(ctx context.Context, id string) (*File, error) {
	return one(ctx, v.q, func(row pgx.CollectableRow) (*File, error) {
		f := &File{ID: id}

		return f, row.Scan(&f.Type, &f.Size, &f.Data, &f.Used)
	}, `SELECT type, size, data, EXISTS (SELECT 1 FROM file_uses u WHERE u.tenant = f.tenant AND u.account = f.account AND u.file = f.id)
		FROM files f WHERE tenant = $1 AND account = $2 AND id = $3`, v.Tenant, v.ID, id)
}

// FileKinds returns the kinds of the objects that refer to a file.
func (v *View) FileKinds(ctx context.Context, id string) ([]Kind, error) {
	return all(ctx, v.q, pgx.RowTo[Kind], `SELECT DISTINCT o.kind FROM file_uses u JOIN objects o ON o.tenant = u.tenant AND o.account = u.account AND o.id = u.object
		WHERE u.tenant = $1 AND u.account = $2 AND u.file = $3`, v.Tenant, v.ID, id)
}

// Missing returns those of the files that do not exist.
func (v *View) Missing(ctx context.Context, ids []string) ([]string, error) {
	return all(ctx, v.q, pgx.RowTo[string], `SELECT i FROM unnest($3::text[]) i WHERE NOT EXISTS (SELECT 1 FROM files WHERE tenant = $1 AND account = $2 AND id = i)`,
		v.Tenant, v.ID, ids)
}

// UseFiles notes the files that an item refers to.
func (c *Change) UseFiles(ctx context.Context, item string, ids []string) error {
	if _, err := c.q.Exec(ctx, `DELETE FROM file_uses WHERE tenant = $1 AND account = $2 AND object = $3 AND file <> ALL($4)`, c.Tenant, c.ID, item, ids); err != nil {
		return wrap(err)
	}

	_, err := c.q.Exec(ctx, `INSERT INTO file_uses (tenant, account, file, object) SELECT DISTINCT $1::text, $2::bigint, i, $3::text FROM unnest($4::text[]) i ON CONFLICT DO NOTHING`,
		c.Tenant, c.ID, item, ids)

	return wrap(err)
}

// Usage is what an account holds.
type Usage struct {
	Items, ItemBytes, Files, FileBytes int64
}

// Usage counts what the account holds.
func (v *View) Usage(ctx context.Context) (u Usage, err error) {
	err = v.q.QueryRow(ctx, `SELECT o.n, o.size, f.n, f.size FROM
		(SELECT count(*) n, coalesce(sum(size), 0) size FROM objects WHERE tenant = $1 AND account = $2) o,
		(SELECT count(*) n, coalesce(sum(size), 0) size FROM files WHERE tenant = $1 AND account = $2) f`, v.Tenant, v.ID).
		Scan(&u.Items, &u.ItemBytes, &u.Files, &u.FileBytes)

	return u, wrap(err)
}

// Clean deletes files that no object has referred to for the time unused, and
// the traces of deletions that are older than history.
func (s *Store) Clean(ctx context.Context, unused, history time.Duration) (files, traces int64, err error) {
	const old = ` AND f.uploaded < now() - $1::interval
		AND NOT EXISTS (SELECT 1 FROM file_uses u WHERE u.tenant = f.tenant AND u.account = f.account AND u.file = f.id)`

	accounts, err := all(ctx, s.pool, scanAccount, `SELECT `+accountColumns+` FROM accounts a WHERE
		EXISTS (SELECT 1 FROM files f WHERE f.tenant = a.tenant AND f.account = a.id`+old+`) OR
		EXISTS (SELECT 1 FROM gone g WHERE g.tenant = a.tenant AND g.account = a.id AND g.at < now() - $2::interval)`, unused, history)
	if err != nil {
		return 0, 0, err
	}

	// The account is locked like for every change, so that floor and traces fit and
	// nobody is about to refer to a file.

	for _, a := range accounts {
		err = wrap(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT 1 FROM accounts WHERE tenant = $1 AND id = $2 FOR UPDATE`, a.Tenant, a.ID); err != nil {
				return err
			}

			t, err := tx.Exec(ctx, `DELETE FROM files f WHERE f.tenant = $2 AND f.account = $3`+old, unused, a.Tenant, a.ID)
			if err != nil {
				return err
			}

			files += t.RowsAffected()

			t, err = tx.Exec(ctx, `WITH old AS (DELETE FROM gone WHERE tenant = $1 AND account = $2 AND at < now() - $3::interval RETURNING changed)
				UPDATE accounts SET floor = greatest(floor, (SELECT max(changed) FROM old)) WHERE tenant = $1 AND id = $2 AND EXISTS (SELECT 1 FROM old)`, a.Tenant, a.ID, history)
			traces += t.RowsAffected()

			return err
		}))
		if err != nil {
			return files, traces, err
		}
	}

	return files, traces, nil
}
