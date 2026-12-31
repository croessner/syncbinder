// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/croessner/syncbinder/internal/texts"
)

// SchemaVersion is the version of the schema that this program needs.
const SchemaVersion = 4

// ErrSchema is a database whose schema another version of the program made.
var ErrSchema = errors.New("the database has another schema")

// step brings the schema from one version to the next: by statements, and by a
// function for what they cannot do.
type step struct {
	sql  string
	then func(context.Context, pgx.Tx) error
}

// migrations are the steps. One that was released never changes.
var migrations = []step{{sql: `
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
	display   text NOT NULL DEFAULT '',
	kind      smallint NOT NULL DEFAULT 0, -- 0 is a person, 1 a room, 2 equipment, 3 the directory of the organization
	about     text NOT NULL DEFAULT '', -- a description, of what is no person
	groups    text[] NOT NULL DEFAULT '{}', -- at the last login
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
CREATE UNIQUE INDEX accounts_places ON accounts (tenant, lower(name)) WHERE kind IN (1, 2); -- events name them by it
CREATE INDEX accounts_zones ON accounts (zones);
CREATE INDEX accounts_groups ON accounts USING gin (groups);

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
-- occurrences; an empty end means that there is none. Nobody but the owner of the
-- account sees that a secret event exists, or more of a private one than its time.
CREATE TABLE objects (
	tenant     text NOT NULL,
	account    bigint NOT NULL,
	id         text NOT NULL,
	kind       smallint NOT NULL,
	uid        text NOT NULL,
	occurrence text NOT NULL DEFAULT '',
	data       jsonb NOT NULL,
	size       integer NOT NULL,
	secret     boolean NOT NULL DEFAULT false,
	private    boolean NOT NULL DEFAULT false,
	starts     timestamptz,
	ends       timestamptz,
	created    bigint NOT NULL,
	changed    bigint NOT NULL,
	PRIMARY KEY (tenant, account, id),
	FOREIGN KEY (tenant, account) REFERENCES accounts ON DELETE CASCADE);
CREATE UNIQUE INDEX objects_uid ON objects (tenant, account, kind, md5(uid), occurrence);
CREATE INDEX objects_changed ON objects (tenant, account, kind, changed);

-- entered is the number of the change since which others can see the object in
-- the collection.
CREATE TABLE memberships (
	tenant     text NOT NULL,
	account    bigint NOT NULL,
	object     text NOT NULL,
	collection text NOT NULL,
	entered    bigint NOT NULL,
	PRIMARY KEY (tenant, account, object, collection),
	FOREIGN KEY (tenant, account, object) REFERENCES objects ON DELETE CASCADE,
	FOREIGN KEY (tenant, account, collection) REFERENCES collections);
CREATE INDEX memberships_collection ON memberships (tenant, account, collection);

-- What left a collection, for those who see only some of them. entered is the
-- first time that it was there.
CREATE TABLE departures (
	tenant     text NOT NULL,
	account    bigint NOT NULL,
	kind       smallint NOT NULL,
	collection text NOT NULL,
	object     text NOT NULL,
	entered    bigint NOT NULL,
	changed    bigint NOT NULL,
	at         timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (tenant, account, collection, object),
	FOREIGN KEY (tenant, account, collection) REFERENCES collections ON DELETE CASCADE);
CREATE INDEX departures_at ON departures (at);

-- A resource of CalDAV or CardDAV: all objects with one UID in a collection.
-- changed is its ETag. secret is the number of the change that hid it from
-- others, 0 if they see it. tag is the number of the last change that was more
-- than an answer of somebody else.
CREATE TABLE entries (
	tenant     text NOT NULL,
	account    bigint NOT NULL,
	collection text NOT NULL,
	name       text NOT NULL,
	uid        text NOT NULL,
	changed    bigint NOT NULL,
	secret     bigint NOT NULL DEFAULT 0,
	tag        bigint NOT NULL,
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
	secret     boolean NOT NULL DEFAULT false, -- others never knew it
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
	by       text[] NOT NULL, -- the subjects of those who uploaded it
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

-- The persons and groups that Nauthilus named, and the rooms. An id begins with
-- p: and the subject of a person, with r: and that of a room, or with g: and the
-- name of a group. The group without a name is everybody.
CREATE TABLE principals (
	tenant  text NOT NULL,
	id      text NOT NULL,
	name    text NOT NULL, -- of the account or the group
	display text NOT NULL DEFAULT '',
	seen    timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (tenant, id));
CREATE INDEX principals_name ON principals (tenant, lower(name));

-- Who may do what in a collection of somebody else. began is the number of the
-- last change before they could read in it: what was earlier is not for them.
CREATE TABLE shares (
	tenant     text NOT NULL,
	account    bigint NOT NULL,
	collection text NOT NULL,
	grantee    text NOT NULL,
	rights     integer NOT NULL,
	began      bigint NOT NULL,
	PRIMARY KEY (tenant, account, collection, grantee),
	FOREIGN KEY (tenant, grantee) REFERENCES principals,
	FOREIGN KEY (tenant, account, collection) REFERENCES collections ON DELETE CASCADE);
CREATE INDEX shares_grantee ON shares (tenant, grantee);

-- Who acts for somebody else in everything.
CREATE TABLE delegates (
	tenant  text NOT NULL,
	account bigint NOT NULL,
	grantee text NOT NULL,
	began   bigint NOT NULL, -- likewise
	PRIMARY KEY (tenant, account, grantee),
	FOREIGN KEY (tenant, grantee) REFERENCES principals,
	FOREIGN KEY (tenant, account) REFERENCES accounts ON DELETE CASCADE);
CREATE INDEX delegates_grantee ON delegates (tenant, grantee);

-- What a person set for a collection or an object of somebody else.
CREATE TABLE collection_settings (
	tenant     text NOT NULL,
	account    bigint NOT NULL,
	collection text NOT NULL,
	person     text NOT NULL,
	data       jsonb NOT NULL,
	PRIMARY KEY (tenant, account, collection, person),
	FOREIGN KEY (tenant, account, collection) REFERENCES collections ON DELETE CASCADE);
CREATE TABLE object_settings (
	tenant  text NOT NULL,
	account bigint NOT NULL,
	object  text NOT NULL,
	person  text NOT NULL,
	data    jsonb NOT NULL,
	size    integer NOT NULL,
	PRIMARY KEY (tenant, account, object, person),
	FOREIGN KEY (tenant, account, object) REFERENCES objects ON DELETE CASCADE);

-- News that a person can dismiss: that somebody changed an event, for all who
-- see its calendars, or that somebody shared something, for the account.
-- expired is the number of the change that took it away from everybody.
CREATE TABLE notices (
	tenant      text NOT NULL,
	account     bigint NOT NULL,
	id          text NOT NULL,
	kind        smallint NOT NULL,
	about       text NOT NULL,
	by          text NOT NULL, -- the principal who did it
	collections text[] NOT NULL,
	data        jsonb NOT NULL,
	created     bigint NOT NULL,
	expired     bigint NOT NULL DEFAULT 0,
	at          timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (tenant, account, id),
	FOREIGN KEY (tenant, account) REFERENCES accounts ON DELETE CASCADE);
CREATE INDEX notices_created ON notices (tenant, account, kind, created);
CREATE INDEX notices_at ON notices (at);
CREATE TABLE dismissals (
	tenant  text NOT NULL,
	account bigint NOT NULL,
	notice  text NOT NULL,
	person  text NOT NULL,
	changed bigint NOT NULL,
	PRIMARY KEY (tenant, account, notice, person),
	FOREIGN KEY (tenant, account, notice) REFERENCES notices ON DELETE CASCADE);

-- News about shares on their way to the account of the person. A change locks
-- one account only, so they get there by another one.
CREATE TABLE outgoing (
	id     bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	tenant text NOT NULL,
	person text NOT NULL,
	about  text NOT NULL,
	data   jsonb NOT NULL,
	at     timestamptz NOT NULL DEFAULT now());

-- Mails about events on their way to SwitchPost, and for a while what became of
-- them. The same change writes the event and its mails. sender is the account
-- name that sends, calendar the digest of the calendar data, by which a message
-- that comes back is known. status is the one of iCalendar for the recipient.
-- content goes when SwitchPost has it. What is for a room or comes from one does
-- not leave the house: inside is the account that gets it, and content only the
-- calendar data.
CREATE TABLE mails (
	tenant     text NOT NULL,
	id         text NOT NULL,
	account    bigint NOT NULL,
	inside     bigint NOT NULL DEFAULT 0,
	sender     text NOT NULL,
	origin     text NOT NULL, -- the address in the envelope
	recipient  text NOT NULL,
	uid        text NOT NULL,
	method     text NOT NULL,
	calendar   bytea NOT NULL,
	content    bytea,
	created    timestamptz NOT NULL DEFAULT now(),
	dispatched timestamptz,
	phase      smallint NOT NULL DEFAULT 0, -- 0 waits, 1 is with SwitchPost, 2 has ended
	attempts   integer NOT NULL DEFAULT 0,
	seen       bigint NOT NULL DEFAULT 0, -- the last outcome that SwitchPost told
	queue_id   text NOT NULL DEFAULT '',
	status     text NOT NULL DEFAULT '1.0',
	reply      text NOT NULL DEFAULT '',
	due        timestamptz NOT NULL DEFAULT now(),
	lease      timestamptz,
	PRIMARY KEY (tenant, id),
	FOREIGN KEY (tenant, account) REFERENCES accounts ON DELETE CASCADE);
CREATE INDEX mails_due ON mails (tenant, due) WHERE phase < 2;
CREATE INDEX mails_uid ON mails (tenant, account, uid, created);
CREATE INDEX mails_created ON mails (created);

-- Where programs want to be told of changes while they do not run. login says
-- with which credentials the program came, vapid with which key it expects to
-- be told. due is when somebody has to look, rest until when nobody may, and
-- lease until when an instance is at work.
CREATE TABLE subscriptions (
	tenant    text NOT NULL,
	account   bigint NOT NULL,
	id        text NOT NULL,
	login     text NOT NULL,
	calendars boolean NOT NULL,
	contacts  boolean NOT NULL,
	device    text NOT NULL,
	url       text NOT NULL,
	public    bytea NOT NULL,
	auth      bytea NOT NULL,
	vapid     text NOT NULL,
	types     text[],
	code      text NOT NULL,
	asked     boolean NOT NULL DEFAULT false, -- the address was asked to confirm
	verified  boolean NOT NULL DEFAULT false,
	expires   timestamptz NOT NULL,
	states    jsonb NOT NULL,
	checked   timestamptz NOT NULL DEFAULT now(), -- that the person may still log in
	failures  integer NOT NULL DEFAULT 0,
	alerts    text[] NOT NULL DEFAULT '{}', -- that the program has to hear of
	alerts_at timestamptz[] NOT NULL DEFAULT '{}', -- when each of them rang
	due       timestamptz,
	rest      timestamptz NOT NULL DEFAULT now(),
	lease     timestamptz,
	PRIMARY KEY (tenant, account, id),
	FOREIGN KEY (tenant, account) REFERENCES accounts ON DELETE CASCADE);
CREATE INDEX subscriptions_due ON subscriptions (tenant, due) WHERE due IS NOT NULL;
CREATE INDEX subscriptions_lease ON subscriptions (tenant, lease) WHERE lease IS NOT NULL;

-- When the next alert of a person is. All alerts before since have rung. next is
-- the time up to which there was none when somebody looked last, stale that
-- something changed after that. due is when somebody has to look, and lease
-- until when an instance is at work. rung counts the alerts since hour.
CREATE TABLE clocks (
	tenant  text NOT NULL,
	account bigint NOT NULL,
	since   timestamptz NOT NULL DEFAULT now(),
	next    timestamptz,
	stale   boolean NOT NULL DEFAULT true,
	due     timestamptz,
	lease   timestamptz,
	rung    integer NOT NULL DEFAULT 0,
	hour    timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (tenant, account),
	FOREIGN KEY (tenant, account) REFERENCES accounts ON DELETE CASCADE);
CREATE INDEX clocks_due ON clocks (tenant, due) WHERE due IS NOT NULL;
CREATE INDEX clocks_lease ON clocks (tenant, lease) WHERE lease IS NOT NULL;
`}, {then: fillSearch, sql: `
-- With the object in it, the index finds one membership at once. Without, the
-- server reads the whole collection for each object when it takes this index.
DROP INDEX memberships_collection;
CREATE INDEX memberships_collection ON memberships (tenant, account, collection, object);

-- What may lie in a period. An event without an end is there for ever.
CREATE INDEX objects_time ON objects (tenant, account, kind, (coalesce(ends, 'infinity')), starts);

-- People by their name: mails and rooms come with it.
CREATE INDEX accounts_people ON accounts (tenant, lower(name)) WHERE kind = 0;

-- The folded texts that a search looks at, see the package texts.
-- A program of the version before cannot store objects without them.
ALTER TABLE objects ADD search text NOT NULL DEFAULT '';
ALTER TABLE objects ALTER search DROP DEFAULT;

-- How much is in an account, so that a change does not have to add it up: the
-- number of the objects, and their size with that of object_settings.
ALTER TABLE accounts ADD items bigint NOT NULL DEFAULT 0, ADD item_bytes bigint NOT NULL DEFAULT 0;
UPDATE accounts a SET items = o.n, item_bytes = o.size + coalesce((SELECT sum(s.size) FROM object_settings s WHERE s.tenant = a.tenant AND s.account = a.id), 0)
	FROM (SELECT tenant, account, count(*) AS n, sum(size) AS size FROM objects GROUP BY tenant, account) o WHERE o.tenant = a.tenant AND o.account = a.id;

ANALYZE accounts, memberships, objects;
`}, {sql: `
-- Whether invitations that arrive by mail are entered, as the person wants it.
ALTER TABLE accounts ADD enter boolean NOT NULL DEFAULT true;

-- Whether somebody who acts for the owner sees what stands in private events.
ALTER TABLE delegates ADD private boolean NOT NULL DEFAULT false;

-- Calendars that people without an account read under an address that nobody can
-- guess. The secret is part of the address, and opens nothing that is not in
-- this database too. used is the day on which somebody read there last.
CREATE TABLE links (
	tenant     text NOT NULL,
	id         text NOT NULL,
	account    bigint NOT NULL,
	collection text NOT NULL,
	secret     text NOT NULL,
	name       text NOT NULL,
	details    boolean NOT NULL,
	expires    timestamptz,
	created    timestamptz NOT NULL,
	used       date,
	PRIMARY KEY (tenant, id),
	FOREIGN KEY (tenant, account, collection) REFERENCES collections ON DELETE CASCADE);
CREATE INDEX links_collection ON links (tenant, account, collection);

-- Who can find whom and share with them, by the domain in the names of their
-- accounts. The domain without a name stands for all without a rule, and * among
-- others for all domains. Without a rule nobody finds anybody.
CREATE TABLE people_rules (
	tenant    text NOT NULL,
	domain    text NOT NULL,
	sharing   boolean NOT NULL,
	delegates boolean NOT NULL,
	others    text[] NOT NULL,
	PRIMARY KEY (tenant, domain));
`}, {sql: `
-- Calendars elsewhere that a person subscribes to. Each has an account of its
-- own (kind 4), which nobody logs in to, so that its events never meet those of
-- the person. The address may be a secret. etag and modified are what its server
-- said about the file, items has a fingerprint of each event by its UID. failure
-- says why the last attempt failed, and due when the next one is.
CREATE TABLE feeds (
	tenant   text NOT NULL,
	account  bigint NOT NULL,
	owner    bigint NOT NULL,
	url      text NOT NULL,
	etag     text NOT NULL DEFAULT '',
	modified text NOT NULL DEFAULT '',
	items    jsonb NOT NULL DEFAULT '{}',
	created  timestamptz NOT NULL,
	fetched  timestamptz,
	failure  text NOT NULL DEFAULT '',
	failures integer NOT NULL DEFAULT 0,
	due      timestamptz NOT NULL,
	PRIMARY KEY (tenant, account),
	FOREIGN KEY (tenant, account) REFERENCES accounts ON DELETE CASCADE,
	FOREIGN KEY (tenant, owner) REFERENCES accounts ON DELETE CASCADE);
CREATE INDEX feeds_owner ON feeds (tenant, owner);
CREATE INDEX feeds_due ON feeds (tenant, due);
`}}

// fillSearch writes what a search looks at for all objects that are there.
func fillSearch(ctx context.Context, tx pgx.Tx) error {
	type row struct {
		tenant, id string
		account    int64
		kind       Kind
		data       Object
	}

	const most = 1000

	for last := (row{}); ; {
		found, err := all(ctx, tx, func(r pgx.CollectableRow) (o row, err error) {
			return o, r.Scan(&o.tenant, &o.account, &o.id, &o.kind, &o.data)
		},
			`SELECT tenant, account, id, kind, data FROM objects WHERE (tenant, account, id) > ($1, $2, $3) ORDER BY tenant, account, id LIMIT $4`,
			last.tenant, last.account, last.id, most)
		if err != nil || len(found) == 0 {
			return err
		}

		var (
			tenants, ids, folded []string
			accounts             []int64
		)

		for _, o := range found {
			tenants, accounts, ids = append(tenants, o.tenant), append(accounts, o.account), append(ids, o.id)
			folded = append(folded, texts.Index(o.data, o.kind == Contact))
		}

		if _, err := tx.Exec(ctx, `UPDATE objects o SET search = n.search FROM unnest($1::text[], $2::bigint[], $3::text[], $4::text[]) n (tenant, account, id, search)
			WHERE o.tenant = n.tenant AND o.account = n.account AND o.id = n.id`, tenants, accounts, ids, folded); err != nil {
			return err
		}

		last = found[len(found)-1]
	}
}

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
			if _, err := tx.Exec(ctx, step.sql); err != nil {
				return err
			}

			if step.then != nil {
				if err := step.then(ctx, tx); err != nil {
					return err
				}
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
