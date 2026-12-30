// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// PeopleRule says for the people of a domain whether they can find others and
// share with them.
type PeopleRule struct {
	Domain string // of the names of the accounts, empty for all without a rule
	// Sharing lets them find others and share with them, Delegates also appoint
	// them.
	Sharing, Delegates bool
	// Others are the domains besides their own, AllDomains among them for all.
	Others []string
}

// AllDomains stands for every domain in PeopleRule.Others.
const AllDomains = "*"

func peopleRules(ctx context.Context, q querier, tenant string, domains []string) ([]*PeopleRule, error) {
	return all(ctx, q, func(row pgx.CollectableRow) (*PeopleRule, error) {
		r := &PeopleRule{}

		return r, row.Scan(&r.Domain, &r.Sharing, &r.Delegates, &r.Others)
	}, `SELECT domain, sharing, delegates, others FROM people_rules WHERE tenant = $1 AND ($2::text[] IS NULL OR domain = '' OR domain = ANY($2)) ORDER BY domain`, tenant, domains)
}

// PeopleRules returns the rules for some domains with that for all others, or
// all rules if domains is nil.
func (s *Store) PeopleRules(ctx context.Context, tenant string, domains []string) ([]*PeopleRule, error) {
	return peopleRules(ctx, s.pool, tenant, domains)
}

// PeopleRules returns the rules for some domains with that for all others.
func (v *View) PeopleRules(ctx context.Context, domains []string) ([]*PeopleRule, error) {
	return peopleRules(ctx, v.q, v.Tenant, domains)
}

// PutPeopleRule stores the rule for a domain.
func (s *Store) PutPeopleRule(ctx context.Context, tenant string, r *PeopleRule) error {
	return s.changePeople(ctx, tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO people_rules (tenant, domain, sharing, delegates, others) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (tenant, domain) DO UPDATE SET sharing = excluded.sharing, delegates = excluded.delegates, others = excluded.others`,
			tenant, r.Domain, r.Sharing, r.Delegates, append([]string{}, r.Others...))

		return err
	})
}

// DeletePeopleRule removes the rule for a domain. It fails if there is none.
func (s *Store) DeletePeopleRule(ctx context.Context, tenant, domain string) error {
	return s.changePeople(ctx, tenant, func(tx pgx.Tx) error {
		t, err := tx.Exec(ctx, `DELETE FROM people_rules WHERE tenant = $1 AND domain = $2`, tenant, domain)
		if err == nil && t.RowsAffected() == 0 {
			err = ErrNotFound
		}

		return err
	})
}

// changePeople changes the rules, and tells all instances that people see
// something else now.
func (s *Store) changePeople(ctx context.Context, tenant string, f func(pgx.Tx) error) error {
	var giving []int64

	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) (err error) {
		if err := f(tx); err != nil {
			return err
		}

		if giving, err = all(ctx, tx, pgx.RowTo[int64], `SELECT account FROM shares WHERE tenant = $1 UNION SELECT account FROM delegates WHERE tenant = $1`, tenant); err != nil {
			return err
		}

		_, err = tx.Exec(ctx, `SELECT pg_notify($1, $2)`, Channel, fmt.Sprint(0))

		return err
	})
	if err != nil || len(giving) == 0 {
		return wrap(err)
	}

	return s.StirClocks(ctx, tenant, giving)
}
