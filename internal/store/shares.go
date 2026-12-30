// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The IDs of principals begin with one of these.
const (
	PersonPrefix = "p:" // before the subject
	RoomPrefix   = "r:" // likewise
	GroupPrefix  = "g:" // before the name

	// Everybody is a group of all users of the tenant.
	Everybody = GroupPrefix
)

// PrincipalID is the ID of the principal that an account belongs to.
func (a *Account) PrincipalID() string {
	if a.Kind == Human {
		return PersonPrefix + a.Subject
	}

	return RoomPrefix + a.Subject
}

// Principal is a person or a group that Nauthilus named, or a room.
type Principal struct{ ID, Name, Display string }

func scanPrincipal(row pgx.CollectableRow) (p Principal, err error) {
	return p, row.Scan(&p.ID, &p.Name, &p.Display)
}

// PutPrincipals notes persons and groups.
func (s *Store) PutPrincipals(ctx context.Context, tenant string, all ...Principal) error {
	b := &pgx.Batch{}

	// Always in the same order, or two logins at once could wait for each other.
	sorted := slices.Clone(all)
	slices.SortFunc(sorted, func(a, b Principal) int { return strings.Compare(a.ID, b.ID) })

	for _, p := range sorted {
		// A name belongs to one person. Whoever had it before is known by their subject until they come again.
		if strings.HasPrefix(p.ID, PersonPrefix) {
			b.Queue(`UPDATE principals SET name = substr(id, 3) WHERE tenant = $1 AND lower(name) = lower($2) AND id <> $3 AND starts_with(id, $4)`,
				tenant, p.Name, p.ID, PersonPrefix)
		}

		b.Queue(`INSERT INTO principals (tenant, id, name, display) VALUES ($1, $2, $3, $4)
			ON CONFLICT (tenant, id) DO UPDATE SET name = excluded.name, display = excluded.display, seen = now()`, tenant, p.ID, p.Name, p.Display)
	}

	return wrap(s.pool.SendBatch(ctx, b).Close())
}

// Principals returns those of the principals that are known.
func (s *Store) Principals(ctx context.Context, tenant string, ids []string) ([]Principal, error) {
	return principals(ctx, s.pool, tenant, ids)
}

// Principals returns those of the principals that are known.
func (v *View) Principals(ctx context.Context, ids []string) ([]Principal, error) {
	return principals(ctx, v.q, v.Tenant, ids)
}

func principals(ctx context.Context, q querier, tenant string, ids []string) ([]Principal, error) {
	return all(ctx, q, scanPrincipal, `SELECT id, name, display FROM principals WHERE tenant = $1 AND id = ANY($2) ORDER BY lower(name), id`, tenant, ids)
}

// PrincipalsNamed returns the principals with exactly this name, whatever the
// case of its letters.
func (s *Store) PrincipalsNamed(ctx context.Context, tenant, name string) ([]Principal, error) {
	return all(ctx, s.pool, scanPrincipal, `SELECT id, name, display FROM principals WHERE tenant = $1 AND lower(name) = lower($2) ORDER BY id`, tenant, name)
}

// Near is a principal that somebody has to do with. Chosen are those with whom
// they share something themselves.
type Near struct {
	Principal

	Chosen bool
}

// Around returns the principals that somebody has to do with: those that they
// share something with, and those who share something with them.
func (s *Store) Around(ctx context.Context, tenant string, account int64, grantees []string) ([]Near, error) {
	return all(ctx, s.pool, func(row pgx.CollectableRow) (n Near, err error) {
		return n, row.Scan(&n.ID, &n.Name, &n.Display, &n.Chosen)
	}, `WITH chosen AS (SELECT grantee FROM shares WHERE tenant = $1 AND account = $2 UNION SELECT grantee FROM delegates WHERE tenant = $1 AND account = $2)
		SELECT id, name, display, id IN (SELECT grantee FROM chosen) FROM principals p WHERE tenant = $1 AND (
			id IN (SELECT grantee FROM chosen) OR
			id IN (SELECT CASE a.kind WHEN 0 THEN '`+PersonPrefix+`' ELSE '`+RoomPrefix+`' END || a.subject FROM accounts a WHERE a.tenant = $1 AND a.id IN (
				SELECT account FROM shares WHERE tenant = $1 AND grantee = ANY($3) UNION SELECT account FROM delegates WHERE tenant = $1 AND grantee = ANY($3))))
		ORDER BY lower(name), id LIMIT 1000`, tenant, account, grantees)
}

// Grant is a collection that somebody shares, with the rights in it.
type Grant struct {
	Account    int64
	Collection string
	Kind       Kind
	Rights     int32
	Delegate   bool // who acts for the owner in everything
	Subscribed bool
}

// Grants returns what others share with a person, who is one of the grantees.
func (s *Store) Grants(ctx context.Context, tenant, person string, grantees []string) ([]*Grant, error) {
	return all(ctx, s.pool, func(row pgx.CollectableRow) (*Grant, error) {
		g := &Grant{}

		return g, row.Scan(&g.Account, &g.Collection, &g.Kind, &g.Rights, &g.Delegate, &g.Subscribed)
	}, `WITH given AS (
			SELECT account, collection, bit_or(rights) AS rights, false AS delegate FROM shares WHERE tenant = $1 AND grantee = ANY($3) GROUP BY account, collection
			UNION ALL SELECT d.account, c.id, 0, true FROM delegates d JOIN collections c USING (tenant, account) WHERE d.tenant = $1 AND d.grantee = ANY($3))
		SELECT g.account, g.collection, c.kind, bit_or(g.rights)::integer, bool_or(g.delegate),
			coalesce((SELECT (data->>'isSubscribed')::boolean FROM collection_settings s
				WHERE s.tenant = $1 AND s.account = g.account AND s.collection = g.collection AND s.person = $2), true)
		FROM given g JOIN collections c ON c.tenant = $1 AND c.account = g.account AND c.id = g.collection
		WHERE g.account NOT IN (SELECT id FROM accounts WHERE tenant = $1 AND subject = $2)
		GROUP BY g.account, g.collection, c.kind, c.created ORDER BY g.account, c.created`, tenant, person, grantees)
}

// Right is what somebody may do in a collection, and since when.
type Right struct {
	Rights int32
	Began  int64
}

// Acting is somebody who acts for the owner of an account in everything, and
// since when. With Private they see what stands in private events.
type Acting struct {
	Began   int64
	Private bool
}

// Rights returns what the grantees may do together in the collections of the
// account, and as whom one of them acts for its owner in everything, nil if none
// does. A right counts from the first grant on that has one of reading.
func (v *View) Rights(ctx context.Context, grantees []string, reading int32) (rights map[string]Right, acts *Acting, err error) {
	rights = map[string]Right{}

	acting := Acting{}

	if err := v.q.QueryRow(ctx, `SELECT coalesce(min(began), -1), coalesce(bool_or(private), false) FROM delegates WHERE tenant = $1 AND account = $2 AND grantee = ANY($3)`,
		v.Tenant, v.ID, grantees).Scan(&acting.Began, &acting.Private); err != nil {
		return nil, nil, wrap(err)
	}

	if acting.Began >= 0 {
		acts = &acting
	}

	type right struct {
		Right

		collection string
	}

	found, err := all(ctx, v.q, func(row pgx.CollectableRow) (r right, err error) {
		return r, row.Scan(&r.collection, &r.Rights, &r.Began)
	},
		`SELECT collection, bit_or(rights), coalesce(min(began) FILTER (WHERE rights & $4 <> 0), max(began)) FROM shares
			WHERE tenant = $1 AND account = $2 AND grantee = ANY($3) GROUP BY collection`, v.Tenant, v.ID, grantees, reading)
	for _, r := range found {
		rights[r.collection] = r.Right
	}

	return rights, acts, err
}

// Share is what a principal may do in a collection.
type Share struct {
	Principal

	Collection string
	Rights     int32
}

// Shares returns all shares of the account.
func (v *View) Shares(ctx context.Context) ([]*Share, error) {
	return all(ctx, v.q, func(row pgx.CollectableRow) (*Share, error) {
		s := &Share{}

		return s, row.Scan(&s.ID, &s.Name, &s.Display, &s.Collection, &s.Rights)
	}, `SELECT p.id, p.name, p.display, s.collection, s.rights FROM shares s JOIN principals p ON p.tenant = s.tenant AND p.id = s.grantee
		WHERE s.tenant = $1 AND s.account = $2 ORDER BY s.collection, lower(p.name), p.id`, v.Tenant, v.ID)
}

// PutShare sets the rights of a principal in a collection; without any the
// share goes away. The collection changes by it. A share begins anew unless it
// had one of the rights reading already.
func (c *Change) PutShare(ctx context.Context, n *Collection, grantee string, rights, reading int32) (err error) {
	if rights == 0 {
		_, err = c.q.Exec(ctx, `DELETE FROM shares WHERE tenant = $1 AND account = $2 AND collection = $3 AND grantee = $4`, c.Tenant, c.ID, n.ID, grantee)
	} else {
		_, err = c.q.Exec(ctx, `INSERT INTO shares (tenant, account, collection, grantee, rights, began) VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (tenant, account, collection, grantee) DO UPDATE SET rights = excluded.rights,
				began = CASE WHEN shares.rights & $7 <> 0 THEN shares.began ELSE excluded.began END`, c.Tenant, c.ID, n.ID, grantee, rights, c.Seq, reading)
	}

	if err != nil {
		return wrap(err)
	}

	return c.Touch(ctx, n)
}

// Touch notes a change of a collection that is not in its data.
func (c *Change) Touch(ctx context.Context, n *Collection) error {
	n.Changed = c.next(n.Kind)
	_, err := c.q.Exec(ctx, `UPDATE collections SET changed = $4 WHERE tenant = $1 AND account = $2 AND id = $3`, c.Tenant, c.ID, n.ID, n.Changed)

	return wrap(err)
}

// Delegate is who acts for the owner of an account. With Private they see what
// stands in private events.
type Delegate struct {
	Principal

	Private bool
}

// Delegates returns those who act for the owner of the account.
func (v *View) Delegates(ctx context.Context) ([]*Delegate, error) {
	return all(ctx, v.q, func(row pgx.CollectableRow) (*Delegate, error) {
		d := &Delegate{}

		return d, row.Scan(&d.ID, &d.Name, &d.Display, &d.Private)
	}, `SELECT p.id, p.name, p.display, d.private FROM delegates d JOIN principals p ON p.tenant = d.tenant AND p.id = d.grantee
		WHERE d.tenant = $1 AND d.account = $2 ORDER BY lower(p.name), p.id`, v.Tenant, v.ID)
}

// SetDelegates sets who acts for the owner of the account, and which of them see
// what stands in private events.
func (c *Change) SetDelegates(ctx context.Context, grantees map[string]bool) error {
	names, private := make([]string, 0, len(grantees)), make([]bool, 0, len(grantees))
	for name, sees := range grantees {
		names, private = append(names, name), append(private, sees)
	}

	if _, err := c.q.Exec(ctx, `DELETE FROM delegates WHERE tenant = $1 AND account = $2 AND grantee <> ALL($3)`, c.Tenant, c.ID, names); err != nil {
		return wrap(err)
	}

	_, err := c.q.Exec(ctx, `INSERT INTO delegates (tenant, account, grantee, private, began) SELECT $1, $2, n.grantee, n.private, $5 FROM unnest($3::text[], $4::boolean[]) n (grantee, private)
		ON CONFLICT (tenant, account, grantee) DO UPDATE SET private = excluded.private`, c.Tenant, c.ID, names, private, c.Seq)
	if err == nil {
		c.Seq++ // so that the others hear of it
	}

	return wrap(err)
}

// Given returns the accounts that share anything with a principal.
func (s *Store) Given(ctx context.Context, tenant, grantee string) ([]int64, error) {
	return all(ctx, s.pool, pgx.RowTo[int64], `SELECT account FROM shares WHERE tenant = $1 AND grantee = $2
		UNION SELECT account FROM delegates WHERE tenant = $1 AND grantee = $2`, tenant, grantee)
}

type setting struct {
	id   string
	data Object
}

func scanSetting(row pgx.CollectableRow) (s setting, err error) { return s, row.Scan(&s.id, &s.data) }

func settings(found []setting, err error) (map[string]Object, error) {
	byID := make(map[string]Object, len(found))
	for _, s := range found {
		byID[s.id] = s.data
	}

	return byID, err
}

// CollectionSettings returns what a person set for collections of somebody else.
func (v *View) CollectionSettings(ctx context.Context, person string) (map[string]Object, error) {
	return settings(all(ctx, v.q, scanSetting, `SELECT collection, data FROM collection_settings WHERE tenant = $1 AND account = $2 AND person = $3`, v.Tenant, v.ID, person))
}

// SetCollection stores what a person set for a collection of somebody else.
func (c *Change) SetCollection(ctx context.Context, n *Collection, person string, data Object) error {
	if _, err := c.q.Exec(ctx, `INSERT INTO collection_settings (tenant, account, collection, person, data) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (tenant, account, collection, person) DO UPDATE SET data = excluded.data`, c.Tenant, c.ID, n.ID, person, data); err != nil {
		return wrap(err)
	}

	return c.Touch(ctx, n)
}

// ItemSettings returns what a person set for items of somebody else.
func (v *View) ItemSettings(ctx context.Context, person string, ids []string) (map[string]Object, error) {
	return settings(all(ctx, v.q, scanSetting, `SELECT object, data FROM object_settings WHERE tenant = $1 AND account = $2 AND person = $3 AND object = ANY($4)`,
		v.Tenant, v.ID, person, ids))
}

// SetItem stores what a person set for an item of somebody else.
func (c *Change) SetItem(ctx context.Context, id, person string, data Object) error {
	var bytes int64

	err := c.q.QueryRow(ctx, `INSERT INTO object_settings (tenant, account, object, person, data, size) VALUES ($1, $2, $3, $4, $5, length($5::jsonb::text))
		ON CONFLICT (tenant, account, object, person) DO UPDATE SET data = excluded.data, size = excluded.size RETURNING new.size - coalesce(old.size, 0)`,
		c.Tenant, c.ID, id, person, data).Scan(&bytes)
	c.StoredBytes += bytes

	return wrap(err)
}

// Notice is news that a person can dismiss.
type Notice struct {
	ID   string
	Kind Kind
	// About is what the news is about. By is the principal who did it; they do
	// not see it.
	About, By string
	// Collections are those of others who see it too, besides the owner.
	Collections []string
	Data        Object
	Created     int64
	At          time.Time
}

const noticeColumns = `id, kind, about, by, collections, data, created, at`

func scanNotice(row pgx.CollectableRow) (*Notice, error) {
	n := &Notice{}

	return n, row.Scan(&n.ID, &n.Kind, &n.About, &n.By, &n.Collections, &n.Data, &n.Created, &n.At)
}

// seenNotice limits a query for news to what a person sees. The arguments from
// the fourth on are the collections, the person and since when they see each of
// the collections.
const seenNotice = ` AND ($4::text[] IS NULL OR EXISTS (SELECT 1 FROM unnest($4::text[], $6::bigint[]) s (id, began) WHERE s.id = ANY(collections) AND created > s.began)) AND by <> '` + PersonPrefix + `' || $5`

const dismissed = `(SELECT changed FROM dismissals d WHERE d.tenant = n.tenant AND d.account = n.account AND d.notice = n.id AND d.person = $5)`

// Notices returns the news that a person has not dismissed yet, the oldest
// first.
func (v *View) Notices(ctx context.Context, k Kind, person string) ([]*Notice, error) {
	return all(ctx, v.q, scanNotice, `SELECT `+noticeColumns+` FROM notices n WHERE tenant = $1 AND account = $2 AND kind = $3 AND expired = 0`+seenNotice+`
		AND NOT EXISTS `+dismissed+` ORDER BY created`, v.Tenant, v.ID, k, v.only, person, v.began)
}

// NoticesSince returns the news after a number.
func (v *View) NoticesSince(ctx context.Context, k Kind, person string, since int64, limit int) (*Changes, error) {
	return v.since(k, since, limit, func(most *int) ([]changed, error) {
		return all(ctx, v.q, scanChanged, `SELECT id, op, at FROM (
				SELECT id, 1 AS op, created AS at, coalesce(`+dismissed+`, nullif(expired, 0)) AS ended FROM notices n
					WHERE tenant = $1 AND account = $2 AND kind = $3 AND created > $7`+seenNotice+`
				UNION ALL SELECT id, 3, ended, NULL FROM (SELECT id, coalesce(`+dismissed+`, nullif(expired, 0)) AS ended FROM notices n
					WHERE tenant = $1 AND account = $2 AND kind = $3 AND created <= $7`+seenNotice+`) o WHERE ended > $7) a
			WHERE op = 3 OR ended IS NULL ORDER BY at LIMIT $8`, v.Tenant, v.ID, k, v.only, person, v.began, since, most)
	})
}

// The news that an account keeps.
const (
	mostNotices     = 500
	mostNoticeBytes = 8 << 20
	noticeAge       = "90 days"
)

// AddNotice stores news. What is too old goes away by it.
func (c *Change) AddNotice(ctx context.Context, n *Notice) error {
	n.Created = c.next(n.Kind)
	n.ID = n.Kind.id(n.Created)

	if n.Collections == nil {
		n.Collections = []string{}
	}

	if _, err := c.q.Exec(ctx, `INSERT INTO notices (tenant, account, id, kind, about, by, collections, data, created) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		c.Tenant, c.ID, n.ID, n.Kind, n.About, n.By, n.Collections, n.Data, n.Created); err != nil {
		return wrap(err)
	}

	_, err := c.q.Exec(ctx, `UPDATE notices n SET expired = $4, data = '{}', at = now() FROM (
			SELECT id, row_number() OVER w AS n, sum(pg_column_size(data)) OVER w AS size, at FROM notices
			WHERE tenant = $1 AND account = $2 AND kind = $3 AND expired = 0 WINDOW w AS (ORDER BY created DESC)) o
		WHERE n.tenant = $1 AND n.account = $2 AND n.id = o.id AND o.n > 1 AND (o.n > $5 OR o.size > $6 OR o.at < now() - $7::interval)`,
		c.Tenant, c.ID, n.Kind, n.Created, mostNotices, mostNoticeBytes, noticeAge)

	return wrap(err)
}

// Expire takes news away from everybody.
func (c *Change) Expire(ctx context.Context, n *Notice) error {
	_, err := c.q.Exec(ctx, `UPDATE notices SET expired = $4, data = '{}', at = now() WHERE tenant = $1 AND account = $2 AND id = $3`, c.Tenant, c.ID, n.ID, c.next(n.Kind))

	return wrap(err)
}

// Dismiss takes news away from a person.
func (c *Change) Dismiss(ctx context.Context, n *Notice, person string) error {
	_, err := c.q.Exec(ctx, `INSERT INTO dismissals (tenant, account, notice, person, changed) VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`,
		c.Tenant, c.ID, n.ID, person, c.next(n.Kind))

	return wrap(err)
}

// Outgoing is news for the account of another person.
type Outgoing struct {
	ID                    int64
	Tenant, Person, About string
	Data                  Object
}

// Send queues news for a person, or for all persons of a group who were here.
func (c *Change) Send(ctx context.Context, grantee, about string, data Object) (err error) {
	const into = `INSERT INTO outgoing (tenant, person, about, data) `

	if group, ok := strings.CutPrefix(grantee, GroupPrefix); ok {
		_, err = c.q.Exec(ctx, into+`SELECT tenant, subject, $3, $4 FROM accounts WHERE tenant = $1 AND groups @> ARRAY[$2::text] AND id <> $5 ORDER BY seen DESC LIMIT 1000`,
			c.Tenant, group, about, data, c.ID)
	} else {
		person, _ := strings.CutPrefix(grantee, PersonPrefix)
		_, err = c.q.Exec(ctx, into+`VALUES ($1, $2, $3, $4)`, c.Tenant, person, about, data)
	}

	return wrap(err)
}

// Outgoing returns some of the news that is on its way to people with an
// account.
func (s *Store) Outgoing(ctx context.Context, limit int) ([]*Outgoing, error) {
	return all(ctx, s.pool, func(row pgx.CollectableRow) (*Outgoing, error) {
		o := &Outgoing{}

		return o, row.Scan(&o.ID, &o.Tenant, &o.Person, &o.About, &o.Data)
	}, `SELECT o.id, o.tenant, o.person, o.about, o.data FROM outgoing o JOIN accounts a ON a.tenant = o.tenant AND a.subject = o.person ORDER BY o.id LIMIT $1`, limit)
}

// Take takes news off its way. It reports false if another instance did.
func (c *Change) Take(ctx context.Context, o *Outgoing) (bool, error) {
	err := c.q.QueryRow(ctx, `DELETE FROM outgoing WHERE id = $1 RETURNING id`, o.ID).Scan(new(int64))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}

	return err == nil, wrap(err)
}

// Forsake takes away what a person was given in all accounts, and what they
// set there for themselves.
func (s *Store) Forsake(ctx context.Context, tenant, person string) error {
	grantee := PersonPrefix + person

	given, err := all(ctx, s.pool, pgx.RowTo[int64], `SELECT account FROM shares WHERE tenant = $1 AND grantee = $2
		UNION SELECT account FROM delegates WHERE tenant = $1 AND grantee = $2 UNION SELECT account FROM object_settings WHERE tenant = $1 AND person = $3`, tenant, grantee, person)
	if err != nil {
		return err
	}

	for _, id := range given {
		err := s.Change(ctx, tenant, id, func(c *Change) error { return c.forsake(ctx, grantee) })
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}

	for _, table := range []string{"collection_settings", "dismissals", "outgoing"} {
		if _, err := s.pool.Exec(ctx, `DELETE FROM `+table+` WHERE tenant = $1 AND person = $2`, tenant, person); err != nil {
			return wrap(err)
		}
	}

	return nil
}

func (c *Change) forsake(ctx context.Context, grantee string) error {
	var bytes int64
	if err := c.q.QueryRow(ctx, `WITH own AS (DELETE FROM object_settings WHERE tenant = $1 AND account = $2 AND person = $3 RETURNING size) SELECT coalesce(sum(size), 0) FROM own`,
		c.Tenant, c.ID, strings.TrimPrefix(grantee, PersonPrefix)).Scan(&bytes); err != nil {
		return wrap(err)
	}

	c.StoredBytes -= bytes

	shares, err := c.Shares(ctx)
	if err != nil {
		return err
	}

	for _, k := range []Kind{Calendar, TaskList, AddressBook} {
		all, err := c.Collections(ctx, k)
		if err != nil {
			return err
		}

		for _, n := range all {
			if slices.ContainsFunc(shares, func(s *Share) bool { return s.Collection == n.ID && s.ID == grantee }) {
				if err := c.PutShare(ctx, n, grantee, 0, 0); err != nil {
					return err
				}
			}
		}
	}

	t, err := c.q.Exec(ctx, `DELETE FROM delegates WHERE tenant = $1 AND account = $2 AND grantee = $3`, c.Tenant, c.ID, grantee)
	if t.RowsAffected() > 0 {
		c.Seq++ // so that the others hear of it
	}

	return wrap(err)
}
