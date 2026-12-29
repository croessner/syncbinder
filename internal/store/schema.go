// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// SchemaVersion is the version of the schema that this program needs.
const SchemaVersion = 1

// ErrSchema is a database whose schema another version of the program made.
var ErrSchema = errors.New("the database has another schema")

// migrations are the steps from one version of the schema to the next. A step
// that was released never changes.
var migrations = []string{`
CREATE TABLE zone_rules (
	version   text PRIMARY KEY,
	data      bytea NOT NULL,
	loaded_at timestamptz NOT NULL DEFAULT now());
ALTER TABLE zone_rules ALTER COLUMN data SET STORAGE EXTERNAL;

CREATE TABLE zone_active (
	single  boolean PRIMARY KEY DEFAULT true CHECK (single),
	version text NOT NULL REFERENCES zone_rules);

-- subject is the stable identifier from Nauthilus, name the last known name.
-- seq is the number of the last change, floor the last one whose traces are
-- gone, states the number of the last change of each kind of object. All begin
-- at id << 32, so that no account ever repeats a number of another one, not
-- even of an earlier account of the same person.
CREATE TABLE accounts (
	tenant    text NOT NULL,
	id        bigint GENERATED ALWAYS AS IDENTITY,
	subject   text NOT NULL,
	name      text NOT NULL,
	attribute text NOT NULL, -- that the subject comes from
	seq       bigint NOT NULL,
	floor     bigint NOT NULL,
	states    bigint[] NOT NULL,
	zones     text NOT NULL REFERENCES zone_rules,
	time_zone text NOT NULL DEFAULT '',
	created   timestamptz NOT NULL DEFAULT now(),
	seen      timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (tenant, id),
	UNIQUE (tenant, subject));
CREATE INDEX accounts_zones ON accounts (zones);

-- A calendar or an address book. created and changed are numbers of changes,
-- content is that of the last change of something in it.
CREATE TABLE collections (
	tenant   text NOT NULL,
	account  bigint NOT NULL,
	id       text NOT NULL,
	kind     smallint NOT NULL,
	name     text NOT NULL,
	data     jsonb NOT NULL,
	created  bigint NOT NULL,
	changed  bigint NOT NULL,
	content  bigint NOT NULL,
	PRIMARY KEY (tenant, account, id),
	UNIQUE (tenant, account, kind, name),
	FOREIGN KEY (tenant, account) REFERENCES accounts ON DELETE CASCADE);

-- An event or a contact. occurrence is the recurrence id of a single
-- occurrence whose series is not here. starts and ends enclose all
-- occurrences; an empty end means that there is none.
CREATE TABLE objects (
	tenant     text NOT NULL,
	account    bigint NOT NULL,
	id         text NOT NULL,
	kind       smallint NOT NULL,
	uid        text NOT NULL,
	occurrence text NOT NULL DEFAULT '',
	data       jsonb NOT NULL,
	size       integer NOT NULL,
	starts     timestamptz,
	ends       timestamptz,
	created    bigint NOT NULL,
	changed    bigint NOT NULL,
	PRIMARY KEY (tenant, account, id),
	FOREIGN KEY (tenant, account) REFERENCES accounts ON DELETE CASCADE);
CREATE UNIQUE INDEX objects_uid ON objects (tenant, account, kind, md5(uid), occurrence);
CREATE INDEX objects_changed ON objects (tenant, account, kind, changed);

CREATE TABLE memberships (
	tenant     text NOT NULL,
	account    bigint NOT NULL,
	object     text NOT NULL,
	collection text NOT NULL,
	PRIMARY KEY (tenant, account, object, collection),
	FOREIGN KEY (tenant, account, object) REFERENCES objects ON DELETE CASCADE,
	FOREIGN KEY (tenant, account, collection) REFERENCES collections);
CREATE INDEX memberships_collection ON memberships (tenant, account, collection);

-- A resource of CalDAV or CardDAV: all objects with one UID in a collection.
-- changed is its ETag.
CREATE TABLE entries (
	tenant     text NOT NULL,
	account    bigint NOT NULL,
	collection text NOT NULL,
	name       text NOT NULL,
	uid        text NOT NULL,
	changed    bigint NOT NULL,
	PRIMARY KEY (tenant, account, collection, name),
	FOREIGN KEY (tenant, account, collection) REFERENCES collections ON DELETE CASCADE);
CREATE UNIQUE INDEX entries_uid ON entries (tenant, account, collection, md5(uid));
CREATE INDEX entries_changed ON entries (tenant, account, collection, changed);

-- What was deleted: an object or a collection (then collection is empty), or a
-- resource of a collection by its name.
CREATE TABLE gone (
	tenant     text NOT NULL,
	account    bigint NOT NULL,
	kind       smallint NOT NULL,
	collection text NOT NULL DEFAULT '',
	id         text NOT NULL,
	created    bigint NOT NULL,
	changed    bigint NOT NULL,
	at         timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (tenant, account, kind, collection, id),
	FOREIGN KEY (tenant, account) REFERENCES accounts ON DELETE CASCADE);
CREATE INDEX gone_at ON gone (at);

CREATE TABLE files (
	tenant   text NOT NULL,
	account  bigint NOT NULL,
	id       text NOT NULL,
	type     text NOT NULL,
	size     integer NOT NULL,
	data     bytea NOT NULL,
	uploaded timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (tenant, account, id),
	FOREIGN KEY (tenant, account) REFERENCES accounts ON DELETE CASCADE);
ALTER TABLE files ALTER COLUMN data SET STORAGE EXTERNAL;
CREATE INDEX files_uploaded ON files (uploaded);

CREATE TABLE file_uses (
	tenant  text NOT NULL,
	account bigint NOT NULL,
	file    text NOT NULL,
	object  text NOT NULL,
	PRIMARY KEY (tenant, account, file, object),
	FOREIGN KEY (tenant, account, file) REFERENCES files ON DELETE CASCADE,
	FOREIGN KEY (tenant, account, object) REFERENCES objects ON DELETE CASCADE);
CREATE INDEX file_uses_object ON file_uses (tenant, account, object);
`}

// migrationLock is the advisory lock that lets one instance change the schema
// at a time.
const migrationLock = 0x53426d31

// Version returns the version of the schema, 0 for an empty database.
func (s *Store) Version(ctx context.Context) (int, error) { return version(ctx, s.pool) }

func version(ctx context.Context, q querier) (v int, err error) {
	var there bool
	if err := q.QueryRow(ctx, `SELECT to_regclass('schema_version') IS NOT NULL`).Scan(&there); err != nil || !there {
		return 0, wrap(err)
	}

	err = q.QueryRow(ctx, `SELECT version FROM schema_version`).Scan(&v)

	return v, wrap(err)
}

// Migrate brings the schema to the version this program needs.
func (s *Store) Migrate(ctx context.Context) (from int, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// A step may take longer than a statement usually may.
		if _, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', '0', true), pg_advisory_xact_lock($1)`, int64(migrationLock)); err != nil {
			return err
		}

		if from, err = version(ctx, tx); err != nil || from >= SchemaVersion {
			return err
		}

		for _, step := range migrations[from:] {
			if _, err := tx.Exec(ctx, step); err != nil {
				return err
			}
		}

		if from == 0 {
			_, err = tx.Exec(ctx, `CREATE TABLE schema_version (version integer NOT NULL)`)
			if err == nil {
				_, err = tx.Exec(ctx, `INSERT INTO schema_version VALUES ($1)`, SchemaVersion)
			}
		} else {
			_, err = tx.Exec(ctx, `UPDATE schema_version SET version = $1`, SchemaVersion)
		}

		return err
	})

	if err == nil && from > SchemaVersion {
		err = fmt.Errorf("%w: %d, this program knows %d", ErrSchema, from, SchemaVersion)
	}

	return from, wrap(err)
}
