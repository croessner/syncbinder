// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package store keeps calendars, address books and what lies in them in
// PostgreSQL. Every change of an account happens in one transaction that holds
// the lock on the account. So the numbers of its changes become visible in
// ascending order, and a client that follows them misses nothing.
//
// The package knows neither the rules of the objects nor who may do what; that
// is the business of the package groupware.
package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/trace"
)

// Object is a JSON object.
type Object = jsobj.Object

// Errors of the package. An error of the database itself never carries data.
var (
	ErrNotFound = errors.New("not found")
	ErrDatabase = errors.New("database")
	// ErrTooOld is a number of a change whose successors are not known any more.
	ErrTooOld = errors.New("the changes since then are not known")
	// ErrAttribute is a subject from another attribute than before, which
	// cannot be compared.
	ErrAttribute = errors.New("the stable identifier comes from another attribute than before")
	// ErrTaken is an address that another room has.
	ErrTaken = errors.New("another room has the address")
)

// Kind is a kind of object that clients follow the changes of.
type Kind int16

// The kinds. Their numbers are in the database.
const (
	Calendar Kind = iota + 1
	Event
	AddressBook
	Contact
	// EventNotice tells that somebody else changed an event, ShareNotice that
	// somebody shared something or does so no longer.
	EventNotice
	ShareNotice
	TaskList
	Task
	// TaskNotice is EventNotice for a task.
	TaskNotice

	kinds = iota
)

// Scheduled reports whether the objects of this kind are events or tasks.
func (k Kind) Scheduled() bool { return k == Event || k == Task }

// Of is the kind of the objects in a collection of this kind.
func (k Kind) Of() Kind { return k + 1 }

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Store is the database.
type Store struct{ pool *pgxpool.Pool }

// Open prepares the connections. It does not connect yet.
func Open(ctx context.Context, c *pgxpool.Config) (*Store, error) {
	c.ConnConfig.Tracer = trace.Queries{}

	pool, err := pgxpool.NewWithConfig(ctx, c)
	if err != nil {
		return nil, wrap(err)
	}

	return &Store{pool: pool}, nil
}

// Close closes all connections.
func (s *Store) Close() { s.pool.Close() }

// Pool returns the state of the connections.
func (s *Store) Pool() *pgxpool.Stat { return s.pool.Stat() }

// Ping reports whether the database answers and has the right schema.
func (s *Store) Ping(ctx context.Context) error {
	v, err := s.Version(ctx)
	if err == nil && v != SchemaVersion {
		err = fmt.Errorf("%w: %d, this program needs %d", ErrSchema, v, SchemaVersion)
	}

	return err
}

// wrap hides what the database says about the data.
func wrap(err error) error {
	var pg *pgconn.PgError

	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case errors.As(err, &pg) && pg.ConstraintName == "accounts_places":
		return ErrTaken
	case errors.As(err, &pg):
		return fmt.Errorf("%w: error %s, constraint %q", ErrDatabase, pg.Code, pg.ConstraintName)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%w: %w", ErrDatabase, err)
	case pgconn.Timeout(err):
		return fmt.Errorf("%w: timeout", ErrDatabase)
	}

	var connect *pgconn.ConnectError
	if errors.As(err, &connect) {
		return fmt.Errorf("%w: no connection", ErrDatabase)
	}

	return err
}

// Person is who logs in.
type Person struct {
	Subject, Name, Display string
	Attribute              string // that the subject comes from at the login server
	Groups                 []string
}

// AccountKind says what an account belongs to.
type AccountKind int16

// The kinds of accounts. Their numbers are in the database.
const (
	Human AccountKind = iota
	Room
	Equipment
	Directory  // of the organization, with an address book for everybody
	Subscribed // a calendar elsewhere that somebody subscribes to
)

// Bookable reports whether it is something that events can take place in or
// with.
func (k AccountKind) Bookable() bool { return k == Room || k == Equipment }

// Account is a person with the calendars and address books that belong to
// them, or a room with its calendar.
type Account struct {
	Person

	Kind          AccountKind
	About         string // a description, of what is no person
	Tenant        string
	ID            int64
	Seq, Floor    int64
	States        []int64
	Zones         string // the version of the time zone rules
	TimeZone      string // the person's own, if known
	Created, Seen time.Time
	// Enter puts invitations that arrive by mail into the calendar, if the tenant
	// does so.
	Enter bool
	// Stored is the number of all events, tasks and contacts, StoredBytes their size
	// with what others set for themselves.
	Stored, StoredBytes int64
}

// State is the number of the last change of a kind, or a later one if the traces
// up to there are gone.
func (a *Account) State(k Kind) int64 {
	if int(k) > len(a.States) { // the account is older than the kind
		return a.Floor
	}

	return max(a.States[k-1], a.Floor)
}

// Empty reports whether nothing was ever stored in the account.
func (a *Account) Empty() bool { return a.Seq == a.ID<<32 }

const accountColumns = `tenant, id, subject, name, display, kind, about, groups, attribute, seq, floor, states, zones, time_zone, created, seen, items, item_bytes, enter`

// Shown is the name of the person for people.
func (a *Account) Shown() string { return cmp.Or(a.Display, a.Name) }

func scanAccount(row pgx.CollectableRow) (*Account, error) {
	a := &Account{}

	return a, row.Scan(&a.Tenant, &a.ID, &a.Subject, &a.Name, &a.Display, &a.Kind, &a.About, &a.Groups, &a.Attribute, &a.Seq, &a.Floor, &a.States, &a.Zones, &a.TimeZone, &a.Created, &a.Seen, &a.Stored, &a.StoredBytes, &a.Enter)
}

func one[T any](ctx context.Context, q querier, scan pgx.RowToFunc[T], sql string, args ...any) (T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		var zero T

		return zero, wrap(err)
	}

	v, err := pgx.CollectExactlyOneRow(rows, scan)

	return v, wrap(err)
}

func all[T any](ctx context.Context, q querier, scan pgx.RowToFunc[T], sql string, args ...any) ([]T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, wrap(err)
	}

	v, err := pgx.CollectRows(rows, scan)

	return v, wrap(err)
}

// Login returns the account of a person, and creates it at the first login.
// noted reports that it was the first one, or that something about the person
// is new, or that a day has passed. If the person had another name before,
// renamed is asked whether that is in order.
func (s *Store) Login(ctx context.Context, tenant string, p Person, renamed func(before string) error) (a *Account, noted bool, err error) {
	if p.Groups == nil {
		p.Groups = []string{}
	}

	a, err = s.Find(ctx, tenant, p.Subject)

	switch {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return nil, false, err
	case a.Attribute != p.Attribute:
		return nil, false, ErrAttribute
	case a.Name != p.Name:
		if err := renamed(a.Name); err != nil {
			return nil, false, err
		}
	case time.Since(a.Seen) < 24*time.Hour && a.Display == p.Display && slices.Equal(a.Groups, p.Groups):
		return a, false, nil
	}

	a, err = s.put(ctx, tenant, &Account{Person: p})

	return a, err == nil, err
}

// PutPlace creates or changes an account that belongs to no person.
func (s *Store) PutPlace(ctx context.Context, tenant string, a *Account) (*Account, error) {
	a.Groups = []string{}

	return s.put(ctx, tenant, a)
}

// ClaimPlace reports whether it is time to look after a place again, and that
// nobody else will: more than a while passed since the last time, or it does not
// exist yet.
func (s *Store) ClaimPlace(ctx context.Context, tenant, subject string, after time.Duration) (bool, error) {
	t, err := s.pool.Exec(ctx, `UPDATE accounts SET seen = now() WHERE tenant = $1 AND subject = $2 AND kind > 0 AND seen < now() - $3::interval`, tenant, subject, after)
	if err != nil || t.RowsAffected() > 0 {
		return err == nil, wrap(err)
	}

	if _, err = s.Find(ctx, tenant, subject); errors.Is(err, ErrNotFound) {
		return true, nil
	}

	return false, err
}

// Alone does something unless another instance is just doing the same. ran
// reports whether it was done.
func (s *Store) Alone(ctx context.Context, tenant, what string, f func() error) (ran bool, err error) {
	c, err := s.pool.Acquire(ctx)
	if err != nil {
		return false, wrap(err)
	}
	defer c.Release()

	name := "syncbinder\x1f" + tenant + "\x1f" + what
	if err := c.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, name).Scan(&ran); err != nil || !ran {
		return false, wrap(err)
	}

	defer func() {
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockTime)
		defer cancel()

		if _, err := c.Exec(end, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, name); err != nil {
			_ = c.Conn().Close(end) // the lock ends with the connection
		}
	}()

	return true, f()
}

const unlockTime = 5 * time.Second

// ReturnPlace makes it time to look after a place again in a while.
func (s *Store) ReturnPlace(ctx context.Context, tenant, subject string, every, in time.Duration) error {
	_, err := s.pool.Exec(ctx, `UPDATE accounts SET seen = now() - $3::interval WHERE tenant = $1 AND subject = $2 AND kind > 0`, tenant, subject, every-in)

	return wrap(err)
}

// Places returns the accounts of a tenant that belong to no person.
func (s *Store) Places(ctx context.Context, tenant string) ([]*Account, error) {
	return all(ctx, s.pool, scanAccount, `SELECT `+accountColumns+` FROM accounts WHERE tenant = $1 AND kind > 0 ORDER BY lower(name), id`, tenant)
}

// Bookable returns the accounts of the rooms and the equipment with one of the
// names, by the name in lower case.
func (v *View) Bookable(ctx context.Context, names []string) (map[string]int64, error) {
	for i := range names {
		names[i] = strings.ToLower(names[i])
	}

	found, err := all(ctx, v.q, scanAccount, `SELECT `+accountColumns+` FROM accounts WHERE tenant = $1 AND kind IN (1, 2) AND lower(name) = ANY($2)`, v.Tenant, names)
	ids := map[string]int64{}

	for _, a := range found {
		ids[strings.ToLower(a.Name)] = a.ID
	}

	return ids, err
}

// put creates or changes an account. With several logins at once, one of them
// creates it. What it belongs to never changes.
func (s *Store) put(ctx context.Context, tenant string, a *Account) (*Account, error) {
	a, err := one(ctx, s.pool, scanAccount, `INSERT INTO accounts AS a (id, seq, floor, states, tenant, subject, name, display, groups, attribute, kind, about, zones) OVERRIDING SYSTEM VALUE
		SELECT n.id, n.id << 32, n.id << 32, array_fill(n.id << 32, ARRAY[$9::integer]), $1, $2, $3, $4, $5, $6, $7, $8, version
		FROM (SELECT nextval(pg_get_serial_sequence('accounts', 'id')) AS id) n, zone_active
		ON CONFLICT (tenant, subject) DO UPDATE SET name = excluded.name, display = excluded.display, groups = excluded.groups, about = excluded.about, seen = now()
			WHERE a.kind = excluded.kind AND a.attribute = excluded.attribute
		RETURNING `+accountColumns, tenant, a.Subject, a.Name, a.Display, a.Groups, a.Attribute, a.Kind, a.About, kinds)
	if errors.Is(err, ErrNotFound) {
		if active, _, _, err := s.ZoneVersions(ctx); err != nil {
			return nil, err
		} else if active == "" {
			return nil, fmt.Errorf("%w: no version of the time zone rules is active", ErrDatabase)
		}

		return nil, ErrAttribute
	}

	return a, err
}

// ByIDs returns the accounts with these numbers.
func (s *Store) ByIDs(ctx context.Context, tenant string, ids []int64) (map[int64]*Account, error) {
	found, err := all(ctx, s.pool, scanAccount, `SELECT `+accountColumns+` FROM accounts WHERE tenant = $1 AND id = ANY($2)`, tenant, ids)

	byID := make(map[int64]*Account, len(found))
	for _, a := range found {
		byID[a.ID] = a
	}

	return byID, err
}

// Accounts returns the accounts of a tenant after the given subject.
func (s *Store) Accounts(ctx context.Context, tenant, after string, limit int) ([]*Account, error) {
	return all(ctx, s.pool, scanAccount, `SELECT `+accountColumns+` FROM accounts WHERE tenant = $1 AND subject > $2 ORDER BY subject LIMIT $3`, tenant, after, limit)
}

// Find returns the account with a subject.
func (s *Store) Find(ctx context.Context, tenant, subject string) (*Account, error) {
	return one(ctx, s.pool, scanAccount, `SELECT `+accountColumns+` FROM accounts WHERE tenant = $1 AND subject = $2`, tenant, subject)
}

// AccountNamed returns the account of the person who has an account name. If a
// name passed on to somebody else, it is the one who logged in last.
func (s *Store) AccountNamed(ctx context.Context, tenant, name string) (*Account, error) {
	return one(ctx, s.pool, scanAccount, `SELECT `+accountColumns+` FROM (SELECT * FROM accounts WHERE tenant = $1 AND kind = 0 AND lower(name) = lower($2) ORDER BY seen DESC LIMIT 1) a`, tenant, name)
}

// DeleteAccount deletes an account with everything in it.
func (s *Store) DeleteAccount(ctx context.Context, a *Account) error {
	return wrap(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Memberships hold their collection, so they go first.
		for _, table := range []string{"memberships", "file_uses"} {
			if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE tenant = $1 AND account = $2`, a.Tenant, a.ID); err != nil {
				return err
			}
		}

		if _, err := tx.Exec(ctx, `DELETE FROM accounts WHERE tenant = $1 AND id = $2`, a.Tenant, a.ID); err != nil || a.Kind == Human {
			return err
		}

		_, err := tx.Exec(ctx, `DELETE FROM principals WHERE tenant = $1 AND id = $2`, a.Tenant, a.PrincipalID())

		return err
	}))
}

// Channel is the channel on which instances tell each other about changes.
const Channel = "syncbinder"

// View reads an account. Everything it returns belongs to one moment.
type View struct {
	*Account

	q querier
	// only are the collections that somebody else may see, nil for the owner.
	only []string
	// began says since when, for each of them.
	began []int64
}

// from is the first number of a change that this view can start from.
func (v *View) from() int64 {
	if len(v.began) == 0 {
		return v.Floor
	}

	return max(v.Floor, slices.Max(v.began))
}

// State returns the number of the last change of a kind.
func (v *View) State(k Kind) int64 { return max(v.Account.State(k), v.from()) }

// Only is the view of somebody who sees only these collections, each since a
// number, and no secret events.
func (v *View) Only(collections map[string]int64) *View {
	n := &View{Account: v.Account, q: v.q, only: []string{}}
	for id, began := range collections {
		n.only, n.began = append(n.only, id), append(n.began, began)
	}

	return n
}

// Beside reads another account of the tenant within the same transaction. It
// takes no lock.
func (v *View) Beside(ctx context.Context, id int64) (*View, error) {
	a, err := one(ctx, v.q, scanAccount, `SELECT `+accountColumns+` FROM accounts WHERE tenant = $1 AND id = $2`, v.Tenant, id)
	if err != nil {
		return nil, err
	}

	return &View{Account: a, q: v.q}, nil
}

// View calls f with an account as it is now.
func (s *Store) View(ctx context.Context, tenant string, id int64, f func(*View) error) error {
	return wrap(pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		a, err := one(ctx, tx, scanAccount, `SELECT `+accountColumns+` FROM accounts WHERE tenant = $1 AND id = $2`, tenant, id)
		if err != nil {
			return err
		}

		return f(&View{Account: a, q: tx})
	}))
}

// Change is a transaction that changes an account.
type Change struct {
	View

	before int64
}

// Change calls f with the locked account and keeps the changes unless f
// returns an error.
func (s *Store) Change(ctx context.Context, tenant string, id int64, f func(*Change) error) error {
	return s.ChangeAll(ctx, tenant, []int64{id}, func(all []*Change) error { return f(all[0]) })
}

// ChangeAll is Change for several accounts at once. Their changes count
// together or not at all.
func (s *Store) ChangeAll(ctx context.Context, tenant string, ids []int64, f func([]*Change) error) error {
	return wrap(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		all := make([]*Change, len(ids))

		// Always in the same order, so that nobody waits for each other.
		for _, id := range slices.Sorted(slices.Values(ids)) {
			a, err := one(ctx, tx, scanAccount, `SELECT `+accountColumns+` FROM accounts WHERE tenant = $1 AND id = $2 FOR UPDATE`, tenant, id)
			if err != nil {
				return err
			}

			all[slices.Index(ids, id)] = &Change{View{Account: a, q: tx}, a.Seq}
		}

		if err := f(all); err != nil {
			return err
		}

		for _, c := range all {
			if err := c.finish(ctx, tx); err != nil {
				return err
			}
		}

		return nil
	}))
}

// finish stores the counters of the account and tells the other instances.
func (c *Change) finish(ctx context.Context, tx pgx.Tx) error {
	a := c.Account

	if _, err := tx.Exec(ctx, `UPDATE accounts SET seq = $3, states = $4, zones = $5, time_zone = $6, items = $7, item_bytes = $8, enter = $9 WHERE tenant = $1 AND id = $2`,
		a.Tenant, a.ID, a.Seq, a.States, a.Zones, a.TimeZone, a.Stored, a.StoredBytes, a.Enter); err != nil || a.Seq == c.before {
		return err
	}

	_, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, Channel, fmt.Sprint(a.ID))

	return err
}

// next is the number of a new change of a kind.
func (c *Change) next(k Kind) int64 {
	for len(c.States) < int(k) {
		c.States = append(c.States, 0)
	}

	c.Seq++
	c.States[k-1] = c.Seq

	return c.Seq
}

// Listen calls changed with the ID of each account that any instance changes,
// and rung with each alert that a person has to hear of, until ctx ends. ready is called at every new connection: what happened before
// went unnoticed.
func (s *Store) Listen(ctx context.Context, ready func(), changed func(account int64), rung func(account int64, alert string)) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return wrap(err)
	}

	// The connection is of no use to anybody else.
	own := conn.Hijack()

	defer func() {
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()

		_ = own.Close(end)
	}()

	if _, err := own.Exec(ctx, `LISTEN `+Channel); err != nil {
		return wrap(err)
	}

	ready()

	for {
		n, err := own.WaitForNotification(ctx)
		if err != nil {
			return wrap(err)
		}

		account, alert, rings := strings.Cut(n.Payload, " ")

		switch id, err := strconv.ParseInt(account, 10, 64); {
		case err != nil:
		case rings:
			rung(id, alert)
		default:
			changed(id)
		}
	}
}
