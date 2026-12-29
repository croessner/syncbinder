// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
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
	return all(ctx, v.q, scanCollection, `SELECT `+collectionColumns+` FROM collections WHERE tenant = $1 AND account = $2 AND kind = $3 ORDER BY created`,
		v.Tenant, v.ID, k)
}

// CollectionNamed returns the collection with a name.
func (v *View) CollectionNamed(ctx context.Context, k Kind, name string) (*Collection, error) {
	return one(ctx, v.q, scanCollection, `SELECT `+collectionColumns+` FROM collections WHERE tenant = $1 AND account = $2 AND kind = $3 AND name = $4`,
		v.Tenant, v.ID, k, name)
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
}

const itemColumns = `o.id, o.kind, o.uid, o.occurrence, o.data, o.starts, o.ends, o.created, o.changed,
	ARRAY(SELECT collection FROM memberships m WHERE m.tenant = o.tenant AND m.account = o.account AND m.object = o.id ORDER BY collection)`

func scanItem(row pgx.CollectableRow) (*Item, error) {
	i := &Item{}

	var starts, ends *time.Time

	err := row.Scan(&i.ID, &i.Kind, &i.UID, &i.Occurrence, &i.Data, &starts, &ends, &i.Created, &i.Changed, &i.In)
	if starts != nil {
		i.Starts = *starts
	}

	if ends != nil {
		i.Ends = *ends
	}

	return i, err
}

func (v *View) items(ctx context.Context, k Kind, where string, args ...any) ([]*Item, error) {
	return all(ctx, v.q, scanItem, `SELECT `+itemColumns+` FROM objects o WHERE o.tenant = $1 AND o.account = $2 AND o.kind = $3`+where+` ORDER BY o.created`,
		append([]any{v.Tenant, v.ID, k}, args...)...)
}

// Items returns the items with these IDs that exist.
func (v *View) Items(ctx context.Context, k Kind, ids []string) ([]*Item, error) {
	return v.items(ctx, k, ` AND o.id = ANY($4)`, ids)
}

// ItemsWith returns the items with these UIDs.
func (v *View) ItemsWith(ctx context.Context, k Kind, uids ...string) ([]*Item, error) {
	return v.items(ctx, k, ` AND md5(o.uid) IN (SELECT md5(u) FROM unnest($4::text[]) u) AND o.uid = ANY($4)`, uids)
}

// Range selects items. A zero value leaves a side open, and no collections
// mean all.
type Range struct {
	From, To    time.Time
	Collections []string
}

func (r Range) times() (from, to *time.Time) {
	if !r.From.IsZero() {
		from = &r.From
	}

	if !r.To.IsZero() {
		to = &r.To
	}

	return from, to
}

const inRange = ` AND ($4::timestamptz IS NULL OR o.ends IS NULL OR o.ends >= $4) AND ($5::timestamptz IS NULL OR o.starts IS NULL OR o.starts <= $5)
	AND ($6::text[] IS NULL OR EXISTS (SELECT 1 FROM memberships m WHERE m.tenant = o.tenant AND m.account = o.account AND m.object = o.id AND m.collection = ANY($6)))`

// ItemsIn returns the items that may lie in the range.
func (v *View) ItemsIn(ctx context.Context, k Kind, r Range) ([]*Item, error) {
	from, to := r.times()

	return v.items(ctx, k, inRange, from, to, r.Collections)
}

// The items that Each reads at once.
const (
	eachItems = 200
	eachBytes = 8 << 20
)

// Each calls f with the items that may lie in the range, in the order of their
// creation. It holds only some of them at a time.
func (v *View) Each(ctx context.Context, k Kind, r Range, f func(*Item) error) error {
	type size struct {
		id   string
		size int
	}

	from, to := r.times()

	found, err := all(ctx, v.q, func(row pgx.CollectableRow) (o size, err error) { return o, row.Scan(&o.id, &o.size) },
		`SELECT o.id, o.size FROM objects o WHERE o.tenant = $1 AND o.account = $2 AND o.kind = $3`+inRange+` ORDER BY o.created`,
		v.Tenant, v.ID, k, from, to, r.Collections)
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

		for _, i := range items {
			if err := ctx.Err(); err != nil {
				return wrap(err)
			}

			if err := f(i); err != nil {
				return err
			}
		}
	}

	return nil
}

// UIDsIn returns the UIDs of the items that may lie in the range.
func (v *View) UIDsIn(ctx context.Context, k Kind, r Range) ([]string, error) {
	from, to := r.times()

	return all(ctx, v.q, pgx.RowTo[string], `SELECT DISTINCT o.uid FROM objects o WHERE o.tenant = $1 AND o.account = $2 AND o.kind = $3`+inRange,
		v.Tenant, v.ID, k, from, to, r.Collections)
}

// Count returns how many items of a kind there are.
func (v *View) Count(ctx context.Context, k Kind) (int, error) {
	return one(ctx, v.q, pgx.RowTo[int], `SELECT count(*) FROM objects WHERE tenant = $1 AND account = $2 AND kind = $3`, v.Tenant, v.ID, k)
}

// Changes are the IDs of what was created, changed and deleted, in the order
// of the changes, and the number up to which they go.
type Changes struct {
	Created, Updated, Destroyed []string
	To                          int64
	More                        bool
}

// Since returns the changes of a kind after a number, at most limit of them. A
// limit of 0 means all. For a collection, only changes of its own count.
func (v *View) Since(ctx context.Context, k Kind, since int64, limit int) (*Changes, error) {
	if since < v.Floor || since > v.Seq {
		return nil, ErrTooOld
	}

	table := "objects"
	if k == Calendar || k == AddressBook {
		table = "collections"
	}

	type change struct {
		id string
		op int
		at int64
	}

	var most *int

	if limit > 0 {
		n := limit + 1
		most = &n
	}

	found, err := all(ctx, v.q, func(row pgx.CollectableRow) (c change, err error) { return c, row.Scan(&c.id, &c.op, &c.at) },
		`SELECT id, 1, created FROM `+table+` WHERE tenant = $1 AND account = $2 AND kind = $3 AND created > $4
		UNION ALL SELECT id, 2, changed FROM `+table+` WHERE tenant = $1 AND account = $2 AND kind = $3 AND changed > $4 AND created <= $4
		UNION ALL SELECT id, 3, changed FROM gone WHERE tenant = $1 AND account = $2 AND kind = $3 AND collection = '' AND changed > $4 AND created <= $4
		ORDER BY 3 LIMIT $5`, v.Tenant, v.ID, k, since, most)
	if err != nil {
		return nil, err
	}

	r := &Changes{To: max(v.State(k), since)}

	if limit > 0 && len(found) > limit {
		found = found[:limit]
		r.More, r.To = true, found[limit-1].at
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

// Entry is a resource of CalDAV or CardDAV.
type Entry struct {
	Collection, Name, UID string
	Changed               int64 // its ETag
	Gone                  bool
}

const entryColumns = `collection, name, uid, changed`

func scanEntry(row pgx.CollectableRow) (*Entry, error) {
	e := &Entry{}

	return e, row.Scan(&e.Collection, &e.Name, &e.UID, &e.Changed)
}

// Entry returns the resource with a name.
func (v *View) Entry(ctx context.Context, collection, name string) (*Entry, error) {
	return one(ctx, v.q, scanEntry, `SELECT `+entryColumns+` FROM entries WHERE tenant = $1 AND account = $2 AND collection = $3 AND name = $4`,
		v.Tenant, v.ID, collection, name)
}

// Entries returns the resources of a collection, or only those with the given
// names.
func (v *View) Entries(ctx context.Context, collection string, names []string) ([]*Entry, error) {
	return all(ctx, v.q, scanEntry, `SELECT `+entryColumns+` FROM entries WHERE tenant = $1 AND account = $2 AND collection = $3
		AND ($4::text[] IS NULL OR name = ANY($4)) ORDER BY name`, v.Tenant, v.ID, collection, names)
}

// EntriesWith returns the resources with a UID in all collections.
func (v *View) EntriesWith(ctx context.Context, k Kind, uid string) ([]*Entry, error) {
	return all(ctx, v.q, scanEntry, `SELECT e.collection, e.name, e.uid, e.changed FROM entries e JOIN collections c USING (tenant, account)
		WHERE e.tenant = $1 AND e.account = $2 AND c.id = e.collection AND c.kind = $3 AND md5(e.uid) = md5($4) AND e.uid = $4`, v.Tenant, v.ID, k, uid)
}

// SyncState is the number that follows the changes in a collection. The numbers
// before the floor are of no use to anybody.
func (v *View) SyncState(c *Collection) int64 { return max(c.State(), v.Floor) }

// EntriesSince returns the resources of a collection that changed or went away
// after a number, at most limit of them, and the number up to which they go.
// known is the state of the collection when the client began, 0 at its first
// request: only what went away after it matters to the client.
func (v *View) EntriesSince(ctx context.Context, c *Collection, since, known int64, limit int) (found []*Entry, to int64, more bool, err error) {
	if known != 0 && known < v.Floor || known == 0 && since != 0 || since > v.Seq || known > v.Seq {
		return nil, 0, false, ErrTooOld
	}

	found, err = all(ctx, v.q, func(row pgx.CollectableRow) (*Entry, error) {
		e := &Entry{Collection: c.ID}

		return e, row.Scan(&e.Name, &e.UID, &e.Changed, &e.Gone)
	}, `SELECT name, uid, changed, false FROM entries WHERE tenant = $1 AND account = $2 AND collection = $3 AND changed > $4
		UNION ALL SELECT id, '', changed, true FROM gone WHERE tenant = $1 AND account = $2 AND kind = $5 AND collection = $3 AND changed > $4 AND $4 > 0
		ORDER BY 3 LIMIT $6`, v.Tenant, v.ID, c.ID, since, c.Kind.Of(), limit+1)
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
	return string("?ceak"[k]) + strconv.FormatInt(seq, 36)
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

	return c.bury(ctx, n.Kind, "", n.ID, n.Created, c.next(n.Kind))
}

func (c *Change) bury(ctx context.Context, k Kind, collection, id string, created, changed int64) error {
	_, err := c.q.Exec(ctx, `INSERT INTO gone (tenant, account, kind, collection, id, created, changed) VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (tenant, account, kind, collection, id) DO UPDATE SET changed = excluded.changed, at = now()`,
		c.Tenant, c.ID, k, collection, id, created, changed)

	return wrap(err)
}

func moment(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}

	return &t
}

// PutItem creates an item without an ID and stores one with an ID. It sets
// what the item has from the database.
func (c *Change) PutItem(ctx context.Context, i *Item) error {
	raw, err := json.Marshal(i.Data)
	if err != nil {
		return err
	}

	i.Changed = c.next(i.Kind)

	if i.ID == "" {
		i.Created, i.ID = i.Changed, i.Kind.id(i.Changed)
	}

	if _, err := c.q.Exec(ctx, `INSERT INTO objects (tenant, account, id, kind, uid, occurrence, data, size, starts, ends, created, changed)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) ON CONFLICT (tenant, account, id) DO UPDATE
		SET uid = excluded.uid, occurrence = excluded.occurrence, data = excluded.data, size = excluded.size, starts = excluded.starts, ends = excluded.ends, changed = excluded.changed`,
		c.Tenant, c.ID, i.ID, i.Kind, i.UID, i.Occurrence, raw, len(raw), moment(i.Starts), moment(i.Ends), i.Created, i.Changed); err != nil {
		return wrap(err)
	}

	if _, err := c.q.Exec(ctx, `DELETE FROM memberships WHERE tenant = $1 AND account = $2 AND object = $3 AND collection <> ALL($4)`, c.Tenant, c.ID, i.ID, i.In); err != nil {
		return wrap(err)
	}

	_, err = c.q.Exec(ctx, `INSERT INTO memberships (tenant, account, object, collection) SELECT $1, $2, $3, unnest($4::text[]) ON CONFLICT DO NOTHING`,
		c.Tenant, c.ID, i.ID, i.In)

	return wrap(err)
}

// DeleteItem deletes an item.
func (c *Change) DeleteItem(ctx context.Context, i *Item) error {
	if _, err := c.q.Exec(ctx, `DELETE FROM objects WHERE tenant = $1 AND account = $2 AND id = $3`, c.Tenant, c.ID, i.ID); err != nil {
		return wrap(err)
	}

	return c.bury(ctx, i.Kind, "", i.ID, i.Created, c.next(i.Kind))
}

// PutEntry stores a resource with a new ETag. For JMAP nothing changes by it.
func (c *Change) PutEntry(ctx context.Context, k Kind, e *Entry) error {
	c.Seq++
	e.Changed = c.Seq

	if _, err := c.q.Exec(ctx, `INSERT INTO entries (tenant, account, collection, name, uid, changed) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (tenant, account, collection, name) DO UPDATE SET uid = excluded.uid, changed = excluded.changed`,
		c.Tenant, c.ID, e.Collection, e.Name, e.UID, e.Changed); err != nil {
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

	if err := c.bury(ctx, k, e.Collection, e.Name, 0, e.Changed); err != nil {
		return err
	}

	return c.touch(ctx, e)
}

func (c *Change) touch(ctx context.Context, e *Entry) error {
	_, err := c.q.Exec(ctx, `UPDATE collections SET content = $4 WHERE tenant = $1 AND account = $2 AND id = $3`, c.Tenant, c.ID, e.Collection, e.Changed)

	return wrap(err)
}
