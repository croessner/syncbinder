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
	Used     bool     // an object refers to it
	By       []string // the subjects of those who uploaded it
}

// Name sets the ID and the size of a file.
func (f *File) Name() {
	sum := sha256.Sum256(f.Data)
	f.ID, f.Size = FilePrefix+base64.RawURLEncoding.EncodeToString(sum[:]), len(f.Data)
}

// AddFile stores a file that somebody uploaded and sets its ID. The same content
// has the same ID.
func (c *Change) AddFile(ctx context.Context, f *File, by string) error {
	f.Name()

	_, err := c.q.Exec(ctx, `INSERT INTO files (tenant, account, id, type, size, data, by) VALUES ($1, $2, $3, $4, $5, $6, ARRAY[$7::text])
		ON CONFLICT (tenant, account, id) DO UPDATE SET uploaded = now(), by = array_remove(files.by, $7::text) || excluded.by`,
		c.Tenant, c.ID, f.ID, f.Type, f.Size, f.Data, by)

	return wrap(err)
}

// MakeRoom deletes files that nothing refers to, the oldest first, until those
// that a person uploaded take at most so many bytes. One of them stays.
func (c *Change) MakeRoom(ctx context.Context, by, but string, most int64) error {
	const old = `SELECT id FROM (SELECT f.id, sum(f.size) OVER (ORDER BY f.uploaded DESC, f.id) AS total FROM files f
		WHERE f.tenant = $1 AND f.account = $2 AND $3 = ANY(f.by) AND f.id <> $4
		AND NOT EXISTS (SELECT 1 FROM file_uses u WHERE u.tenant = f.tenant AND u.account = f.account AND u.file = f.id)) waiting WHERE total > $5`

	_, err := c.q.Exec(ctx, `WITH old AS (`+old+`), others AS (UPDATE files SET by = array_remove(by, $3) WHERE tenant = $1 AND account = $2 AND id IN (SELECT id FROM old) AND by <> ARRAY[$3])
		DELETE FROM files WHERE tenant = $1 AND account = $2 AND id IN (SELECT id FROM old) AND by = ARRAY[$3]`, c.Tenant, c.ID, by, but, most)

	return wrap(err)
}

// File returns a file.
func (v *View) File(ctx context.Context, id string) (*File, error) {
	return one(ctx, v.q, func(row pgx.CollectableRow) (*File, error) {
		f := &File{ID: id}

		return f, row.Scan(&f.Type, &f.Size, &f.Data, &f.By, &f.Used)
	}, `SELECT type, size, data, by, EXISTS (SELECT 1 FROM file_uses u WHERE u.tenant = f.tenant AND u.account = f.account AND u.file = f.id)
		FROM files f WHERE tenant = $1 AND account = $2 AND id = $3`, v.Tenant, v.ID, id)
}

// FileKinds returns the kinds of the objects that refer to a file. Others learn
// nothing of the files of private events.
func (v *View) FileKinds(ctx context.Context, id string) ([]Kind, error) {
	return all(ctx, v.q, pgx.RowTo[Kind], `SELECT DISTINCT o.kind FROM file_uses u JOIN objects o ON o.tenant = u.tenant AND o.account = u.account AND o.id = u.object
		WHERE u.tenant = $1 AND u.account = $2 AND u.file = $3`+seen+` AND ($4::text[] IS NULL OR NOT o.private)`, v.Tenant, v.ID, id, v.only)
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

// Usage is what an account holds, without files that nothing refers to.
type Usage struct {
	Items, ItemBytes, Files, FileBytes int64
}

// Usage counts what the account holds.
func (v *View) Usage(ctx context.Context) (u Usage, err error) {
	err = v.q.QueryRow(ctx, `SELECT o.n, o.size + s.size, f.n, f.size FROM
		(SELECT count(*) n, coalesce(sum(size), 0) size FROM objects WHERE tenant = $1 AND account = $2) o,
		(SELECT coalesce(sum(size), 0) size FROM object_settings WHERE tenant = $1 AND account = $2) s,
		(SELECT count(*) n, coalesce(sum(size), 0) size FROM files f WHERE tenant = $1 AND account = $2
			AND EXISTS (SELECT 1 FROM file_uses u WHERE u.tenant = f.tenant AND u.account = f.account AND u.file = f.id)) f`, v.Tenant, v.ID).
		Scan(&u.Items, &u.ItemBytes, &u.Files, &u.FileBytes)

	return u, wrap(err)
}

// mailsKept is how long a mail is known at least after it was written, so that
// it is recognized when it comes back.
const mailsKept = 30 * 24 * time.Hour

// Clean deletes files that no object has referred to for the time unused, and
// the traces of deletions that are older than history.
func (s *Store) Clean(ctx context.Context, unused, history time.Duration) (files, traces int64, err error) {
	const old = ` AND f.uploaded < now() - $1::interval
		AND NOT EXISTS (SELECT 1 FROM file_uses u WHERE u.tenant = f.tenant AND u.account = f.account AND u.file = f.id)`

	// News for people who never came.
	if _, err := s.pool.Exec(ctx, `DELETE FROM outgoing WHERE at < now() - $1::interval`, history); err != nil {
		return 0, 0, wrap(err)
	}

	// Nobody answers a message that is older.
	if _, err := s.pool.Exec(ctx, `DELETE FROM mails WHERE phase = 2 AND created < now() - $1::interval`, max(history, mailsKept)); err != nil {
		return 0, 0, wrap(err)
	}

	accounts, err := all(ctx, s.pool, scanAccount, `SELECT `+accountColumns+` FROM accounts a WHERE
		EXISTS (SELECT 1 FROM files f WHERE f.tenant = a.tenant AND f.account = a.id`+old+`) OR
		EXISTS (SELECT 1 FROM gone g WHERE g.tenant = a.tenant AND g.account = a.id AND g.at < now() - $2::interval) OR
		EXISTS (SELECT 1 FROM departures g WHERE g.tenant = a.tenant AND g.account = a.id AND g.at < now() - $2::interval) OR
		EXISTS (SELECT 1 FROM notices n WHERE n.tenant = a.tenant AND n.account = a.id AND n.expired > 0 AND n.at < now() - $2::interval)`, unused, history)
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

			t, err = tx.Exec(ctx, `WITH old AS (DELETE FROM gone WHERE tenant = $1 AND account = $2 AND at < now() - $3::interval RETURNING changed),
					parted AS (DELETE FROM departures WHERE tenant = $1 AND account = $2 AND at < now() - $3::interval RETURNING changed),
					news AS (DELETE FROM notices WHERE tenant = $1 AND account = $2 AND expired > 0 AND at < now() - $3::interval RETURNING expired)
				UPDATE accounts SET floor = greatest(floor, (SELECT max(changed) FROM old), (SELECT max(changed) FROM parted), (SELECT max(expired) FROM news))
				WHERE tenant = $1 AND id = $2 AND (EXISTS (SELECT 1 FROM old) OR EXISTS (SELECT 1 FROM parted) OR EXISTS (SELECT 1 FROM news))`, a.Tenant, a.ID, history)
			traces += t.RowsAffected()

			return err
		}))
		if err != nil {
			return files, traces, err
		}
	}

	return files, traces, nil
}
