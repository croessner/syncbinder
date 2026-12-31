// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Feed is a calendar elsewhere that somebody subscribes to. Its events lie in an
// account of its own.
type Feed struct {
	Account        int64
	ID             string // the subject of the account
	Owner          int64
	Calendar       string // empty if it is not there yet
	URL            string
	ETag, Modified string
	Created        time.Time
	Fetched        time.Time // zero if it never was
	Failure        string    // why the last attempt failed
	Failures       int       // in a row
}

const feedColumns = `f.account, a.subject, f.owner, coalesce((SELECT c.id FROM collections c WHERE c.tenant = f.tenant AND c.account = f.account AND c.kind = 1 LIMIT 1), ''),
	f.url, f.etag, f.modified, f.created, f.fetched, f.failure, f.failures`

const feedTables = ` FROM feeds f JOIN accounts a ON a.tenant = f.tenant AND a.id = f.account `

func scanFeed(row pgx.CollectableRow) (*Feed, error) {
	var fetched *time.Time

	f := &Feed{}

	err := row.Scan(&f.Account, &f.ID, &f.Owner, &f.Calendar, &f.URL, &f.ETag, &f.Modified, &f.Created, &fetched, &f.Failure, &f.Failures)
	if fetched != nil {
		f.Fetched = *fetched
	}

	return f, err
}

// Feeds returns what somebody subscribes to.
func (s *Store) Feeds(ctx context.Context, tenant string, owner int64) ([]*Feed, error) {
	return all(ctx, s.pool, scanFeed, `SELECT `+feedColumns+feedTables+`WHERE f.tenant = $1 AND f.owner = $2 ORDER BY f.created, f.account`, tenant, owner)
}

// Feed returns one with the fingerprints of its events.
func (s *Store) Feed(ctx context.Context, tenant string, account int64) (f *Feed, items map[string]string, err error) {
	if f, err = one(ctx, s.pool, scanFeed, `SELECT `+feedColumns+feedTables+`WHERE f.tenant = $1 AND f.account = $2`, tenant, account); err != nil {
		return nil, nil, err
	}

	err = s.pool.QueryRow(ctx, `SELECT items FROM feeds WHERE tenant = $1 AND account = $2`, tenant, account).Scan(&items)

	return f, items, wrap(err)
}

// AddFeed notes what the owner of the account subscribes to, if they have less
// than most. It reports whether they did.
func (c *Change) AddFeed(ctx context.Context, account int64, url string, created time.Time, most int) (bool, error) {
	t, err := c.q.Exec(ctx, `INSERT INTO feeds (tenant, account, owner, url, created, due) SELECT $1, $2, $3, $4, $5, now()
		WHERE (SELECT count(*) FROM feeds WHERE tenant = $1 AND owner = $3) < $6`, c.Tenant, account, c.ID, url, created, most)

	return t.RowsAffected() > 0, wrap(err)
}

// MoveFeed gives a feed another address, which is read anew.
func (s *Store) MoveFeed(ctx context.Context, tenant string, account int64, url string) error {
	_, err := s.pool.Exec(ctx, `UPDATE feeds SET url = $3, etag = '', modified = '', failure = '', failures = 0, due = now() WHERE tenant = $1 AND account = $2`, tenant, account, url)

	return wrap(err)
}

// ClaimFeed returns a feed that is due, nil if none is. Nobody else gets it for a
// while.
func (s *Store) ClaimFeed(ctx context.Context, tenant string, lease time.Duration) (*Feed, error) {
	found, err := all(ctx, s.pool, scanFeed, `WITH f AS (UPDATE feeds SET due = now() + $2::interval WHERE tenant = $1 AND account = (
			SELECT account FROM feeds WHERE tenant = $1 AND due <= now() ORDER BY due LIMIT 1 FOR UPDATE SKIP LOCKED) RETURNING *)
		SELECT `+feedColumns+` FROM f JOIN accounts a ON a.tenant = f.tenant AND a.id = f.account`, tenant, lease)
	if err != nil || len(found) == 0 {
		return nil, err
	}

	return found[0], nil
}

// FeedRead notes that a feed was read, and when it is due again. Without items
// they are as before.
func (s *Store) FeedRead(ctx context.Context, tenant string, f *Feed, items map[string]string, now time.Time, next time.Duration) error {
	var changed any // a nil map would be a null of JSON
	if items != nil {
		changed = items
	}

	_, err := s.pool.Exec(ctx, `UPDATE feeds SET etag = $3, modified = $4, items = coalesce($5::jsonb, items), fetched = $6, failure = '', failures = 0, due = now() + $7::interval
		WHERE tenant = $1 AND account = $2 AND url = $8`, tenant, f.Account, f.ETag, f.Modified, changed, now, next, f.URL)

	return wrap(err)
}

// FeedFailed notes why a feed was not read, and when it is due again.
func (s *Store) FeedFailed(ctx context.Context, tenant string, f *Feed, failure string, next time.Duration) error {
	_, err := s.pool.Exec(ctx, `UPDATE feeds SET failure = $3, failures = failures + 1, due = now() + $4::interval WHERE tenant = $1 AND account = $2 AND url = $5`,
		tenant, f.Account, failure, next, f.URL)

	return wrap(err)
}

// HurryFeed makes the feed of an account due.
func (c *Change) HurryFeed(ctx context.Context) error {
	_, err := c.q.Exec(ctx, `UPDATE feeds SET due = now() WHERE tenant = $1 AND account = $2`, c.Tenant, c.ID)

	return wrap(err)
}

// Unwanted reports whether the owner of a feed does not want to see it any more.
func (s *Store) Unwanted(ctx context.Context, tenant string, f *Feed) (gone bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM collection_settings s JOIN accounts a ON a.tenant = s.tenant AND a.subject = s.person
		WHERE s.tenant = $1 AND s.account = $2 AND a.id = $3 AND s.data->'isSubscribed' = 'false')`, tenant, f.Account, f.Owner).Scan(&gone)

	return gone, wrap(err)
}

// LostFeeds returns the accounts of feeds to which nobody subscribes: the person
// is gone, or something failed halfway.
func (s *Store) LostFeeds(ctx context.Context, tenant string, age time.Duration) ([]*Account, error) {
	return all(ctx, s.pool, scanAccount, `SELECT `+accountColumns+` FROM accounts a WHERE tenant = $1 AND kind = $2 AND created < now() - $3::interval
		AND NOT EXISTS (SELECT FROM feeds f WHERE f.tenant = a.tenant AND f.account = a.id) ORDER BY id LIMIT 100`, tenant, Subscribed, age)
}

// Tell says that something about calendars of the account changed that is in
// none of its own, so that programs look again.
func (c *Change) Tell() { c.next(Calendar) }
