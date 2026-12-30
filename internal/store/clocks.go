// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// CalendarAlert is the name of alerts among the types that a program hears of
// (draft-ietf-jmap-calendars, section 6.4).
const CalendarAlert = "CalendarAlert"

// TaskAlert is CalendarAlert for the alerts of tasks.
const TaskAlert = "TaskAlert"

// AlertType tells which of both an object is. In a text its quotes would be
// escaped.
func AlertType(body string) string {
	if strings.Contains(body, `"@type":"`+TaskAlert+`"`) {
		return TaskAlert
	}

	return CalendarAlert
}

const (
	// clockRest lets changes gather before somebody calculates again.
	clockRest = 2 * time.Second
	// clocksSpread is the least time over which the work for all accounts is
	// spread, and clockEach the time that each of them adds to it. Those whose next
	// alert comes earlier have their turn then: with a longer queue than the
	// instances can manage, they would have to wait too.
	clocksSpread = time.Minute
	clockEach    = 50 * time.Millisecond
	// maxAlertsKept bounds those that wait for one program.
	maxAlertsKept = 100
)

// Clock says which alerts of a person are due: all from Since on and before
// Until.
type Clock struct {
	Account      int64
	Since, Until time.Time
	// Rung is the number of alerts in the hour that began at Hour.
	Rung int
	Hour time.Time

	lease time.Time
}

// seeing are the accounts of the persons who see something in the accounts $2 of
// the tenant $1.
const seeing = `WITH given AS (
		SELECT grantee FROM shares WHERE tenant = $1 AND account = ANY($2) UNION SELECT grantee FROM delegates WHERE tenant = $1 AND account = ANY($2)
	), seeing AS (
		SELECT unnest($2::bigint[]) AS id
		UNION SELECT a.id FROM accounts a JOIN given g ON a.subject = substr(g.grantee, 3) AND g.grantee LIKE '` + PersonPrefix + `%' WHERE a.tenant = $1
		UNION SELECT a.id FROM accounts a WHERE a.tenant = $1 AND a.groups && ARRAY(SELECT substr(grantee, 3) FROM given WHERE grantee LIKE '` + GroupPrefix + `%')
	) `

// StirClocks has the alerts of all persons calculated again who see something
// in one of the accounts, or of all persons of a tenant if there are none. An
// alert that begins to exist after its time does not ring: up to the moment of
// the change, only those count that were known before.
func (s *Store) StirClocks(ctx context.Context, tenant string, accounts []int64) error {
	return stirClocks(ctx, s.pool, tenant, accounts)
}

func stirClocks(ctx context.Context, q querier, tenant string, accounts []int64) error {
	const put = ` ORDER BY a.id ON CONFLICT (tenant, account) DO UPDATE SET stale = true, due = least(k.due, excluded.due),
		since = CASE WHEN k.stale THEN k.since ELSE greatest(k.since, least(k.next, now())) END`

	if len(accounts) == 0 {
		_, err := q.Exec(ctx, `INSERT INTO clocks AS k (tenant, account, due) SELECT a.tenant, a.id, now() + random() * greatest($2::interval, $3::interval * (SELECT count(*) FROM accounts WHERE tenant = $1))
			FROM accounts a WHERE a.tenant = $1`+put, tenant, clocksSpread, clockEach)

		return wrap(err)
	}

	_, err := q.Exec(ctx, seeing+`INSERT INTO clocks AS k (tenant, account, due) SELECT a.tenant, a.id, now() + $3::interval
		FROM accounts a JOIN seeing USING (id) WHERE a.tenant = $1`+put, tenant, accounts, clockRest)

	return wrap(err)
}

// TakeClocks hands out some that are due. Nobody else gets them for the time of
// the lease.
func (s *Store) TakeClocks(ctx context.Context, tenant string, lease time.Duration, limit int) ([]*Clock, error) {
	scan := func(row pgx.CollectableRow) (*Clock, error) {
		k := &Clock{}

		return k, row.Scan(&k.Account, &k.Since, &k.Until, &k.Rung, &k.Hour, &k.lease)
	}

	return all(ctx, s.pool, scan, `WITH waiting AS (SELECT tenant, account FROM clocks WHERE tenant = $1 AND due <= now() AND (lease IS NULL OR lease <= now())
			ORDER BY due LIMIT $3 FOR UPDATE SKIP LOCKED),
		lost AS (SELECT tenant, account FROM clocks WHERE tenant = $1 AND lease <= now() AND (due IS NULL OR due > now())
			LIMIT $3 - (SELECT count(*) FROM waiting) FOR UPDATE SKIP LOCKED)
		UPDATE clocks k SET due = NULL, lease = now() + $2::interval FROM (SELECT * FROM waiting UNION ALL SELECT * FROM lost) t
		WHERE k.tenant = t.tenant AND k.account = t.account RETURNING k.account, k.since, now(), k.rung, k.hour, k.lease`, tenant, lease, limit)
}

// Ring is what becomes of the alerts that are due.
type Ring struct {
	Shown []string // CalendarAlert and TaskAlert objects for the programs of the person
	Mails []*Mail
	// Next is when somebody has to look again.
	Next time.Time
}

// PutClock ends the work on a clock: the programs are told, and the mails are
// stored, all of it once or not at all. It fails with ErrNotFound if the lease
// has gone to somebody else.
func (s *Store) PutClock(ctx context.Context, tenant string, k *Clock, r Ring) error {
	return wrap(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		t, err := tx.Exec(ctx, `UPDATE clocks SET since = $4, next = $5, due = least(due, $5), stale = due IS NOT NULL, lease = NULL, rung = $6, hour = $7
			WHERE tenant = $1 AND account = $2 AND lease = $3`, tenant, k.Account, k.lease, k.Until, r.Next, k.Rung, k.Hour)
		if err != nil {
			return err
		}

		if t.RowsAffected() == 0 {
			return ErrNotFound
		}

		for _, m := range r.Mails {
			if err := post(ctx, tx, tenant, k.Account, m); err != nil {
				return err
			}
		}

		for _, name := range []string{CalendarAlert, TaskAlert} {
			some := slices.DeleteFunc(slices.Clone(r.Shown), func(a string) bool { return AlertType(a) != name })
			if len(some) == 0 {
				continue
			}

			if _, err := tx.Exec(ctx, `UPDATE subscriptions SET alerts = alerts || $3::text[], alerts_at = alerts_at || array_fill(now(), ARRAY[cardinality($3::text[])]), due = now() WHERE tenant = $1 AND account = $2 AND verified AND calendars
			AND expires > now() AND (types IS NULL OR $4 = ANY(types)) AND cardinality(alerts) < $5`, tenant, k.Account, some, name, maxAlertsKept); err != nil {
				return err
			}
		}

		for _, a := range r.Shown {
			if _, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, Channel, fmt.Sprintf("%d %s", k.Account, a)); err != nil {
				return err
			}
		}

		return nil
	}))
}
