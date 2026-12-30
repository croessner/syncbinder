// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/croessner/syncbinder/internal/texts"
)

// Collection is a calendar or an address book.
type Collection struct {
	ID      string
	Kind    Kind
	Name    string // in the address of CalDAV and CardDAV
	Data    Object
	Created int64
	Changed int64
	Content int64 // the last change of something in it
}

// State is the number of the last change of the collection or in it.
func (c *Collection) State() int64 { return max(c.Changed, c.Content) }

const collectionColumns = `id, kind, name, data, created, changed, content`

func scanCollection(row pgx.CollectableRow) (*Collection, error) {
	c := &Collection{}

	return c, row.Scan(&c.ID, &c.Kind, &c.Name, &c.Data, &c.Created, &c.Changed, &c.Content)
}

// Collections returns all collections of a kind in the order of their
// creation.
func (v *View) Collections(ctx context.Context, k Kind) ([]*Collection, error) {
	return all(ctx, v.q, scanCollection, `SELECT `+collectionColumns+` FROM collections WHERE tenant = $1 AND account = $2 AND kind = $3
		AND ($4::text[] IS NULL OR id = ANY($4)) ORDER BY created`, v.Tenant, v.ID, k, v.only)
}

// CollectionNamed returns the collection with a name.
func (v *View) CollectionNamed(ctx context.Context, k Kind, name string) (*Collection, error) {
	return one(ctx, v.q, scanCollection, `SELECT `+collectionColumns+` FROM collections WHERE tenant = $1 AND account = $2 AND kind = $3 AND name = $4
		AND ($5::text[] IS NULL OR id = ANY($5))`, v.Tenant, v.ID, k, name, v.only)
}

// Item is an event or a contact.
type Item struct {
	ID         string
	Kind       Kind
	UID        string
	Occurrence string // the recurrence id, if the series is not here
	Data       Object
	Starts     time.Time // zero for a contact
	Ends       time.Time // zero if there is no end
	Created    int64
	Changed    int64
	In         []string // the collections, sorted
	// Others learn only the times of a private event, and nothing of a secret one.
	Private, Secret bool
	// Whole is the item as it is stored, if this one is as somebody else than
	// the owner sees it.
	Whole *Item
	// Own is what this person set for themselves, if that changes.
	Own Object
}

const itemColumns = `o.id, o.kind, o.uid, o.occurrence, o.data, o.starts, o.ends, o.created, o.changed, o.private, o.secret,
	ARRAY(SELECT collection FROM memberships m WHERE m.tenant = o.tenant AND m.account = o.account AND m.object = o.id ORDER BY collection)`

func scanItem(row pgx.CollectableRow) (*Item, error) {
	i := &Item{}

	var starts, ends *time.Time

	err := row.Scan(&i.ID, &i.Kind, &i.UID, &i.Occurrence, &i.Data, &starts, &ends, &i.Created, &i.Changed, &i.Private, &i.Secret, &i.In)
	if starts != nil {
		i.Starts = *starts
	}

	if ends != nil {
		i.Ends = *ends
	}

	return i, err
}

// seen limits a query for objects to those that the view shows. Its argument is
// the fourth one.
const seen = ` AND ($4::text[] IS NULL OR NOT o.secret AND EXISTS
	(SELECT 1 FROM memberships s WHERE s.tenant = o.tenant AND s.account = o.account AND s.object = o.id AND s.collection = ANY($4)))`

// where are conditions on objects. Only those that count are in the text, so
// that the database can choose an index for them.
type where struct {
	sql  string
	args []any
}

// objects begins with the objects of a kind that the view shows.
func (v *View) objects(k Kind) *where {
	w := &where{sql: ` FROM objects o WHERE o.tenant = $1 AND o.account = $2 AND o.kind = $3`, args: []any{v.Tenant, v.ID, k}}
	if v.only != nil {
		w.and(`NOT o.secret AND `+member, v.only)
	}

	return w
}

// member is the condition that an object lies in one of the collections. The
// database thinks that accounts are about as large as each other. For a large
// one it would therefore read all memberships first, or even once for each
// object, if OFFSET did not keep it from joining the tables.
const member = `EXISTS (SELECT 1 FROM memberships m WHERE m.tenant = o.tenant AND m.account = o.account AND m.object = o.id AND m.collection = ANY(?) OFFSET 0)`

// and adds a condition with one argument, which it names ?.
func (w *where) and(sql string, arg any) *where {
	w.args = append(w.args, arg)
	w.sql += " AND " + strings.ReplaceAll(sql, "?", "$"+strconv.Itoa(len(w.args)))

	return w
}

// in limits them to those that may lie in the range.
func (w *where) in(r Range) *where {
	if !r.From.IsZero() {
		w.and(`coalesce(o.ends, 'infinity') >= ?`, r.From)
	}

	if !r.To.IsZero() {
		w.and(`(o.starts IS NULL OR o.starts <= ?)`, r.To)
	}

	if r.Collections != nil {
		w.and(member, r.Collections)
	}

	if len(r.Words) > 0 {
		patterns := make([]string, len(r.Words))
		for i, word := range r.Words {
			patterns[i] = "%" + inPattern.Replace(word) + "%"
		}

		w.and(`(o.search = '' OR o.search LIKE ALL(?))`, patterns)
	}

	return w
}

var inPattern = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func (v *View) items(ctx context.Context, w *where) ([]*Item, error) {
	return all(ctx, v.q, scanItem, `SELECT `+itemColumns+w.sql+` ORDER BY o.created`, w.args...)
}

// Items returns the items with these IDs that exist.
func (v *View) Items(ctx context.Context, k Kind, ids []string) ([]*Item, error) {
	return v.items(ctx, v.objects(k).and(`o.id = ANY(?)`, ids))
}

// ItemsWith returns the items with these UIDs.
func (v *View) ItemsWith(ctx context.Context, k Kind, uids ...string) ([]*Item, error) {
	return v.items(ctx, v.objects(k).and(`md5(o.uid) IN (SELECT md5(u) FROM unnest(?::text[]) u) AND o.uid = ANY(?)`, uids))
}

// Range selects items. A zero value leaves a side open, and no collections
// mean all. Words are those, folded, that stand in one of the texts of an item.
type Range struct {
	From, To    time.Time
	Collections []string
	Words       []string
}

// ItemsIn returns the items that may lie in the range.
func (v *View) ItemsIn(ctx context.Context, k Kind, r Range) ([]*Item, error) {
	return v.items(ctx, v.objects(k).in(r))
}

// The items that Each reads at once.
const (
	eachItems = 200
	eachBytes = 8 << 20
)

// Each calls f with the items that may lie in the range, some of them at a time,
// in the order of their creation.
func (v *View) Each(ctx context.Context, k Kind, r Range, f func([]*Item) error) error {
	type size struct {
		id   string
		size int
	}

	w := v.objects(k).in(r)

	found, err := all(ctx, v.q, func(row pgx.CollectableRow) (o size, err error) { return o, row.Scan(&o.id, &o.size) },
		`SELECT o.id, o.size`+w.sql+` ORDER BY o.created`, w.args...)
	if err != nil {
		return err
	}

	for len(found) > 0 {
		var ids []string

		for size := 0; len(found) > 0 && len(ids) < eachItems && size < eachBytes; found = found[1:] {
			ids = append(ids, found[0].id)
			size += found[0].size
		}

		items, err := v.Items(ctx, k, ids)
		if err != nil {
			return err
		}

		if err := errors.Join(wrap(ctx.Err()), f(items)); err != nil {
			return err
		}
	}

	return nil
}

// UIDsIn returns the UIDs of the items that may lie in the range.
func (v *View) UIDsIn(ctx context.Context, k Kind, r Range) ([]string, error) {
	w := v.objects(k).in(r)

	return all(ctx, v.q, pgx.RowTo[string], `SELECT DISTINCT o.uid`+w.sql, w.args...)
}

// Count returns how many items of a kind there are.
func (v *View) Count(ctx context.Context, k Kind) (int, error) {
	w := v.objects(k)

	return one(ctx, v.q, pgx.RowTo[int], `SELECT count(*)`+w.sql, w.args...)
}

// Changes are the IDs of what was created, changed and deleted, in the order
// of the changes, and the number up to which they go.
type Changes struct {
	Created, Updated, Destroyed []string
	To                          int64
	More                        bool
}

// changed is one change: 1 for created, 2 for updated, 3 for destroyed.
type changed struct {
	id string
	op int
	at int64
}

func scanChanged(row pgx.CollectableRow) (c changed, err error) {
	return c, row.Scan(&c.id, &c.op, &c.at)
}

// Since returns the changes of a kind after a number, at most limit of them. A
// limit of 0 means all. For a collection, only changes of its own count.
func (v *View) Since(ctx context.Context, k Kind, since int64, limit int) (*Changes, error) {
	return v.since(k, since, limit, func(most *int) ([]changed, error) {
		sql, args := v.sinceSQL(k), []any{v.Tenant, v.ID, k, since, most}
		if v.only != nil {
			args = append(args, v.only)
		}

		return all(ctx, v.q, scanChanged, sql, args...)
	})
}

// since sorts what find returns. most is one more than the limit, nil for none.
func (v *View) since(k Kind, since int64, limit int, find func(most *int) ([]changed, error)) (*Changes, error) {
	if since < v.from() || since > v.Seq {
		return nil, ErrTooOld
	}

	var most *int
	if limit > 0 {
		most = new(limit + 1)
	}

	found, err := find(most)
	if err != nil {
		return nil, err
	}

	r := &Changes{To: max(v.State(k), since)}

	if limit > 0 && len(found) > limit {
		// Changes with one number stay together, or the next call would miss
		// the rest of them.
		end := limit
		for end > 0 && found[end-1].at == found[limit].at {
			end--
		}

		if end == 0 {
			return nil, ErrTooOld
		}

		found = found[:end]
		r.More, r.To = true, found[end-1].at
	}

	for _, c := range found {
		switch c.op {
		case 1:
			r.Created = append(r.Created, c.id)
		case 2:
			r.Updated = append(r.Updated, c.id)
		default:
			r.Destroyed = append(r.Destroyed, c.id)
		}
	}

	return r, nil
}

// sinceSQL selects the changes: the ID, 1 for created, 2 for updated or 3 for
// destroyed, and the number.
func (v *View) sinceSQL(k Kind) string {
	table := "objects"
	if k == Calendar || k == TaskList || k == AddressBook {
		table = "collections"
	}

	switch {
	case v.only == nil:
		return `SELECT id, 1, created FROM ` + table + ` WHERE tenant = $1 AND account = $2 AND kind = $3 AND changed > $4 AND created > $4
			UNION ALL SELECT id, 2, changed FROM ` + table + ` WHERE tenant = $1 AND account = $2 AND kind = $3 AND changed > $4 AND created <= $4
			UNION ALL SELECT id, 3, changed FROM gone WHERE tenant = $1 AND account = $2 AND kind = $3 AND collection = '' AND changed > $4 AND created <= $4
			ORDER BY 3 LIMIT $5`
	case table == "collections":
		// Which collections somebody sees is a part of their state, so none goes
		// away unnoticed.
		return `SELECT id, CASE WHEN created > $4 THEN 1 ELSE 2 END, changed FROM collections
			WHERE tenant = $1 AND account = $2 AND kind = $3 AND changed > $4 AND id = ANY($6) ORDER BY 3 LIMIT $5`
	}

	// For others an object begins when it enters a collection that they see, and
	// ends when it left the last one.
	return `WITH here AS (SELECT id, changed, entered FROM (SELECT o.id, o.changed, (SELECT min(m.entered) FROM memberships m
					WHERE m.tenant = o.tenant AND m.account = o.account AND m.object = o.id AND m.collection = ANY($6)) AS entered
				FROM objects o WHERE o.tenant = $1 AND o.account = $2 AND o.kind = $3 AND o.changed > $4 AND NOT o.secret) o WHERE entered IS NOT NULL),
			was AS (SELECT object AS id, max(changed) AS changed FROM departures
				WHERE tenant = $1 AND account = $2 AND kind = $3 AND collection = ANY($6) AND changed > $4 AND entered <= $4 GROUP BY object)
		SELECT id, 1, entered FROM here WHERE entered > $4 AND id NOT IN (SELECT id FROM was)
		UNION ALL SELECT id, 2, changed FROM here WHERE entered <= $4 OR id IN (SELECT id FROM was)
		UNION ALL SELECT id, 3, changed FROM was WHERE NOT EXISTS (SELECT 1 FROM objects o WHERE o.tenant = $1 AND o.account = $2 AND o.id = was.id AND NOT o.secret
			AND ` + strings.ReplaceAll(member, "?", "$6") + `)
		ORDER BY 3 LIMIT $5`
}

// Entry is a resource of CalDAV or CardDAV.
type Entry struct {
	Collection, Name, UID string
	Changed               int64 // its ETag
	Tag                   int64 // the number of the last change that Minor does not name
	Minor                 bool  // the change is only what others answer
	Gone                  bool
	// secret is the change since which others do not see it, 0 if they do.
	secret int64
}

// Secret reports whether nobody but the owner sees the resource.
func (e *Entry) Secret() bool { return e.secret > 0 }

const entryColumns = `collection, name, uid, changed, secret, tag`

func scanEntry(row pgx.CollectableRow) (*Entry, error) {
	e := &Entry{}

	return e, row.Scan(&e.Collection, &e.Name, &e.UID, &e.Changed, &e.secret, &e.Tag)
}

// seenEntry limits a query for resources to those that the view shows.
const seenEntry = ` AND ($5::text[] IS NULL OR secret = 0 AND collection = ANY($5))`

// Entry returns the resource with a name.
func (v *View) Entry(ctx context.Context, collection, name string) (*Entry, error) {
	return one(ctx, v.q, scanEntry, `SELECT `+entryColumns+` FROM entries WHERE tenant = $1 AND account = $2 AND collection = $3 AND name = $4`+seenEntry,
		v.Tenant, v.ID, collection, name, v.only)
}

// Entries returns the resources of a collection, or only those with the given
// names.
func (v *View) Entries(ctx context.Context, collection string, names []string) ([]*Entry, error) {
	return all(ctx, v.q, scanEntry, `SELECT `+entryColumns+` FROM entries WHERE tenant = $1 AND account = $2 AND collection = $3
		AND ($4::text[] IS NULL OR name = ANY($4))`+seenEntry+` ORDER BY name`, v.Tenant, v.ID, collection, names, v.only)
}

// EntriesOf returns the resources of a collection with these UIDs, looking each
// of them up: the planner takes that for more work than going through all.
func (v *View) EntriesOf(ctx context.Context, collection string, uids []string) ([]*Entry, error) {
	return all(ctx, v.q, scanEntry, `SELECT e.* FROM (SELECT DISTINCT unnest($4::text[]) AS uid) u CROSS JOIN LATERAL (
		SELECT `+entryColumns+` FROM entries WHERE tenant = $1 AND account = $2 AND collection = $3 AND md5(uid) = md5(u.uid) AND uid = u.uid`+seenEntry+` OFFSET 0) e
		ORDER BY e.name`, v.Tenant, v.ID, collection, uids, v.only)
}

// EntriesWith returns the resources with a UID in all collections.
func (v *View) EntriesWith(ctx context.Context, k Kind, uid string) ([]*Entry, error) {
	return all(ctx, v.q, scanEntry, `SELECT `+entryColumns+` FROM entries e WHERE tenant = $1 AND account = $2 AND md5(uid) = md5($4) AND uid = $4
		AND EXISTS (SELECT 1 FROM collections c WHERE c.tenant = e.tenant AND c.account = e.account AND c.id = e.collection AND c.kind = $3)`+seenEntry,
		v.Tenant, v.ID, k, uid, v.only)
}

// SyncState is the number that follows the changes in a collection. The numbers
// before the floor are of no use to anybody.
func (v *View) SyncState(c *Collection) int64 { return max(c.State(), v.from()) }

// EntriesSince returns the resources of a collection that changed or went away
// after a number, at most limit of them, and the number up to which they go.
// known is the state of the collection when the client began, 0 at its first
// request: only what went away after it matters to the client.
func (v *View) EntriesSince(ctx context.Context, c *Collection, since, known int64, limit int) (found []*Entry, to int64, more bool, err error) {
	if known != 0 && known < v.from() || known == 0 && since != 0 || since > v.Seq || known > v.Seq {
		return nil, 0, false, ErrTooOld
	}

	found, err = all(ctx, v.q, func(row pgx.CollectableRow) (*Entry, error) {
		e := &Entry{Collection: c.ID}

		return e, row.Scan(&e.Name, &e.UID, &e.Changed, &e.Gone, &e.Tag)
	}, `SELECT name, uid, changed, $7 AND secret > 0, tag FROM entries WHERE tenant = $1 AND account = $2 AND collection = $3 AND changed > $4
			AND (NOT $7 OR secret = 0 OR secret > $4 AND $4 > 0)
		UNION ALL SELECT id, '', changed, true, 0 FROM gone WHERE tenant = $1 AND account = $2 AND kind = $5 AND collection = $3 AND changed > $4 AND $4 > 0
			AND NOT ($7 AND secret)
		ORDER BY 3 LIMIT $6`, v.Tenant, v.ID, c.ID, since, c.Kind.Of(), limit+1, v.only != nil)
	if err != nil {
		return nil, 0, false, err
	}

	if len(found) > limit {
		return found[:limit], found[limit-1].Changed, true, nil
	}

	return found, max(v.SyncState(c), since), false, nil
}

// id is the ID of what the change with this number created.
func (k Kind) id(seq int64) string {
	return string("?ceaknhltm"[k]) + strconv.FormatInt(seq, 36)
}

// AddCollection creates a collection and sets its ID and numbers.
func (c *Change) AddCollection(ctx context.Context, n *Collection) error {
	n.Created = c.next(n.Kind)
	n.Changed, n.Content, n.ID = n.Created, n.Created, n.Kind.id(n.Created)

	_, err := c.q.Exec(ctx, `INSERT INTO collections (tenant, account, id, kind, name, data, created, changed, content) VALUES ($1, $2, $3, $4, $5, $6, $7, $7, $7)`,
		c.Tenant, c.ID, n.ID, n.Kind, n.Name, n.Data, n.Created)

	return wrap(err)
}

// UpdateCollection stores the name and the data of a collection.
func (c *Change) UpdateCollection(ctx context.Context, n *Collection) error {
	n.Changed = c.next(n.Kind)
	_, err := c.q.Exec(ctx, `UPDATE collections SET name = $4, data = $5, changed = $6 WHERE tenant = $1 AND account = $2 AND id = $3`,
		c.Tenant, c.ID, n.ID, n.Name, n.Data, n.Changed)

	return wrap(err)
}

// DeleteCollection deletes an empty collection.
func (c *Change) DeleteCollection(ctx context.Context, n *Collection) error {
	if _, err := c.q.Exec(ctx, `DELETE FROM collections WHERE tenant = $1 AND account = $2 AND id = $3`, c.Tenant, c.ID, n.ID); err != nil {
		return wrap(err)
	}

	// Nobody can ask for the changes in it any more.
	if _, err := c.q.Exec(ctx, `DELETE FROM gone WHERE tenant = $1 AND account = $2 AND collection = $3`, c.Tenant, c.ID, n.ID); err != nil {
		return wrap(err)
	}

	return c.bury(ctx, n.Kind, "", n.ID, n.Created, c.next(n.Kind), false)
}

func (c *Change) bury(ctx context.Context, k Kind, collection, id string, created, changed int64, secret bool) error {
	_, err := c.q.Exec(ctx, `INSERT INTO gone (tenant, account, kind, collection, id, created, changed, secret) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (tenant, account, kind, collection, id) DO UPDATE SET changed = excluded.changed, secret = excluded.secret, at = now()`,
		c.Tenant, c.ID, k, collection, id, created, changed, secret)

	return wrap(err)
}

func moment(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}

	return &t
}

// PutItem creates an item without an ID and stores one with an ID. old is what
// it was before. It sets what the item has from the database.
func (c *Change) PutItem(ctx context.Context, i, old *Item) error {
	raw, err := json.Marshal(i.Data)
	if err != nil {
		return err
	}

	i.Changed = c.next(i.Kind)

	if i.ID == "" {
		i.Created, i.ID = i.Changed, i.Kind.id(i.Changed)
	}

	var more, bytes int64

	if err := c.q.QueryRow(ctx, `INSERT INTO objects (tenant, account, id, kind, uid, occurrence, data, size, starts, ends, created, changed, private, secret, search)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15) ON CONFLICT (tenant, account, id) DO UPDATE
		SET uid = excluded.uid, occurrence = excluded.occurrence, data = excluded.data, size = excluded.size, starts = excluded.starts, ends = excluded.ends, changed = excluded.changed,
			private = excluded.private, secret = excluded.secret, search = excluded.search
		RETURNING (old.id IS NULL)::integer, new.size - coalesce(old.size, 0)`,
		c.Tenant, c.ID, i.ID, i.Kind, i.UID, i.Occurrence, raw, len(raw), moment(i.Starts), moment(i.Ends), i.Created, i.Changed, i.Private, i.Secret,
		texts.Index(i.Data, i.Kind == Contact)).Scan(&more, &bytes); err != nil {
		return wrap(err)
	}

	c.Stored += more
	c.StoredBytes += bytes

	// What becomes secret leaves all collections in the eyes of others, and what
	// is no longer so enters them.
	if old != nil && !old.Secret {
		stay := i.In
		if i.Secret {
			stay = []string{}
		}

		if err := c.depart(ctx, i, stay); err != nil {
			return err
		}
	}

	if _, err := c.q.Exec(ctx, `DELETE FROM memberships WHERE tenant = $1 AND account = $2 AND object = $3 AND collection <> ALL($4)`, c.Tenant, c.ID, i.ID, i.In); err != nil {
		return wrap(err)
	}

	_, err = c.q.Exec(ctx, `INSERT INTO memberships (tenant, account, object, collection, entered) SELECT $1, $2, $3, unnest($4::text[]), $5
		ON CONFLICT (tenant, account, object, collection) DO UPDATE SET entered = excluded.entered WHERE $6`,
		c.Tenant, c.ID, i.ID, i.In, i.Changed, old != nil && old.Secret && !i.Secret)

	return wrap(err)
}

// depart notes that an item leaves all collections but some.
func (c *Change) depart(ctx context.Context, i *Item, stay []string) error {
	_, err := c.q.Exec(ctx, `INSERT INTO departures (tenant, account, kind, collection, object, entered, changed)
		SELECT tenant, account, $4, collection, object, entered, $5 FROM memberships WHERE tenant = $1 AND account = $2 AND object = $3 AND collection <> ALL($6)
		ON CONFLICT (tenant, account, collection, object) DO UPDATE SET entered = least(departures.entered, excluded.entered), changed = excluded.changed, at = now()`,
		c.Tenant, c.ID, i.ID, i.Kind, c.Seq, stay)

	return wrap(err)
}

// DeleteItem deletes an item.
func (c *Change) DeleteItem(ctx context.Context, i *Item) error {
	at := c.next(i.Kind)

	if !i.Secret {
		if err := c.depart(ctx, i, []string{}); err != nil {
			return err
		}
	}

	// What others set for themselves goes with it.
	var bytes int64
	if err := c.q.QueryRow(ctx, `DELETE FROM objects o WHERE tenant = $1 AND account = $2 AND id = $3
		RETURNING size + (SELECT coalesce(sum(s.size), 0) FROM object_settings s WHERE s.tenant = o.tenant AND s.account = o.account AND s.object = o.id)`,
		c.Tenant, c.ID, i.ID).Scan(&bytes); err != nil {
		return wrap(err)
	}

	c.Stored--
	c.StoredBytes -= bytes

	return c.bury(ctx, i.Kind, "", i.ID, i.Created, at, i.Secret)
}

// PutEntry stores a resource with a new ETag. For JMAP nothing changes by it.
func (c *Change) PutEntry(ctx context.Context, k Kind, e *Entry, secret bool) error {
	c.Seq++

	switch {
	case !secret:
		e.secret = 0
	case e.Changed == 0: // others never saw it
		e.secret = 1
	case e.secret == 0:
		e.secret = c.Seq
	}

	if e.Changed = c.Seq; !e.Minor || e.Tag == 0 {
		e.Tag = c.Seq
	}

	if _, err := c.q.Exec(ctx, `INSERT INTO entries (tenant, account, collection, name, uid, changed, secret, tag) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (tenant, account, collection, name) DO UPDATE SET uid = excluded.uid, changed = excluded.changed, secret = excluded.secret, tag = excluded.tag`,
		c.Tenant, c.ID, e.Collection, e.Name, e.UID, e.Changed, e.secret, e.Tag); err != nil {
		return wrap(err)
	}

	if _, err := c.q.Exec(ctx, `DELETE FROM gone WHERE tenant = $1 AND account = $2 AND kind = $3 AND collection = $4 AND id = $5`,
		c.Tenant, c.ID, k, e.Collection, e.Name); err != nil {
		return wrap(err)
	}

	return c.touch(ctx, e)
}

// DeleteEntry deletes a resource.
func (c *Change) DeleteEntry(ctx context.Context, k Kind, e *Entry) error {
	c.Seq++
	e.Changed = c.Seq

	if _, err := c.q.Exec(ctx, `DELETE FROM entries WHERE tenant = $1 AND account = $2 AND collection = $3 AND name = $4`, c.Tenant, c.ID, e.Collection, e.Name); err != nil {
		return wrap(err)
	}

	if err := c.bury(ctx, k, e.Collection, e.Name, 0, e.Changed, e.secret == 1); err != nil {
		return err
	}

	return c.touch(ctx, e)
}

func (c *Change) touch(ctx context.Context, e *Entry) error {
	_, err := c.q.Exec(ctx, `UPDATE collections SET content = $4 WHERE tenant = $1 AND account = $2 AND id = $3`, c.Tenant, c.ID, e.Collection, e.Changed)

	return wrap(err)
}
