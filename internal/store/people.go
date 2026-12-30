// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package store

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
	"golang.org/x/net/idna"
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
	return s.changePeople(ctx, tenant, r.Domain, func(tx pgx.Tx) (bool, error) {
		t, err := tx.Exec(ctx, `INSERT INTO people_rules AS o (tenant, domain, sharing, delegates, others) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (tenant, domain) DO UPDATE SET sharing = excluded.sharing, delegates = excluded.delegates, others = excluded.others
			WHERE (o.sharing, o.delegates, o.others) IS DISTINCT FROM (excluded.sharing, excluded.delegates, excluded.others)`,
			tenant, r.Domain, r.Sharing, r.Delegates, append([]string{}, r.Others...))

		return t.RowsAffected() > 0, err
	})
}

// DeletePeopleRule removes the rule for a domain. It fails if there is none.
func (s *Store) DeletePeopleRule(ctx context.Context, tenant, domain string) error {
	return s.changePeople(ctx, tenant, domain, func(tx pgx.Tx) (bool, error) {
		t, err := tx.Exec(ctx, `DELETE FROM people_rules WHERE tenant = $1 AND domain = $2`, tenant, domain)
		if err == nil && t.RowsAffected() == 0 {
			err = ErrNotFound
		}

		return true, err
	})
}

// giving are the accounts of the tenant $1 with shares or delegates for which a
// rule counts: that of the domain $2, or any if it is empty. Those with a group
// may have somebody of the domain in it.
const giving = `SELECT DISTINCT g.account FROM (SELECT account, grantee FROM shares WHERE tenant = $1 UNION SELECT account, grantee FROM delegates WHERE tenant = $1) g
	JOIN accounts a ON a.id = g.account LEFT JOIN principals p ON p.tenant = $1 AND p.id = g.grantee
	WHERE $2 = '' OR g.grantee NOT LIKE '` + PersonPrefix + `%' OR lower(a.name) LIKE ANY($3) OR lower(p.name) LIKE ANY($3)`

// changePeople changes a rule, and tells all instances who sees something else
// now. All of it happens, or nothing.
func (s *Store) changePeople(ctx context.Context, tenant, domain string, f func(pgx.Tx) (bool, error)) error {
	return wrap(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if changed, err := f(tx); err != nil || !changed {
			return err
		}

		// Who stands in the address book of the organization follows the rules.
		if _, err := tx.Exec(ctx, `UPDATE accounts SET seen = now() - interval '10 years' WHERE tenant = $1 AND kind = $2`, tenant, Directory); err != nil {
			return err
		}

		var ends []string

		names := []string{domain}
		if u, err := idna.ToUnicode(domain); err == nil && u != domain {
			names = append(names, u)
		}

		for _, d := range names {
			d = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(d)
			ends = append(ends, "%@"+d, "%@"+d+".")
		}

		from, err := all(ctx, tx, pgx.RowTo[int64], giving, tenant, domain, ends)
		if err != nil || len(from) == 0 {
			return err
		}

		if err := stirClocks(ctx, tx, tenant, from); err != nil {
			return err
		}

		_, err = tx.Exec(ctx, seeing+`SELECT pg_notify($3, id::text) FROM seeing`, tenant, from, Channel)

		return err
	}))
}
