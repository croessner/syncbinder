//go:build pgtest

package store_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/croessner/syncbinder/internal/collate"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/storetest"
)

// firstSchema takes back what the second step of the schema did.
const firstSchema = `
	DROP INDEX memberships_collection, objects_time, accounts_people;
	CREATE INDEX memberships_collection ON memberships (tenant, account, collection);
	ALTER TABLE objects DROP search;
	ALTER TABLE accounts DROP items, DROP item_bytes, DROP enter;
	ALTER TABLE delegates DROP private;
	DROP TABLE people_rules, links, feeds;
	UPDATE schema_version SET version = 1`

// kept is what the database keeps in addition for the sake of speed, and what it
// has to be.
func kept(t *testing.T, db *pgxpool.Pool) (all []string) {
	t.Helper()

	rows, err := db.Query(t.Context(), `SELECT id || ' ' || search FROM objects UNION ALL SELECT id || ' ' || items || ' ' || item_bytes FROM accounts ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}

	if all, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}

	var wrong int
	if err := db.QueryRow(t.Context(), `SELECT count(*) FROM accounts a WHERE items <> (SELECT count(*) FROM objects o WHERE o.tenant = a.tenant AND o.account = a.id)
		OR item_bytes <> (SELECT coalesce(sum(size), 0) FROM objects o WHERE o.tenant = a.tenant AND o.account = a.id)
			+ (SELECT coalesce(sum(size), 0) FROM object_settings s WHERE s.tenant = a.tenant AND s.account = a.id)`).Scan(&wrong); err != nil || wrong != 0 {
		t.Errorf("%d accounts with a wrong sum, %v", wrong, err)
	}

	return all
}

func title(s string) *store.Item {
	return &store.Item{Kind: store.Event, UID: s, Data: store.Object{"title": s}}
}

// TestMigrateFilled: a database of version 1 with data ends up as if this
// program had written all of it.
func TestMigrateFilled(t *testing.T) {
	c := storetest.Config(t, false)

	s, err := store.Open(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	db, err := pgxpool.NewWithConfig(t.Context(), c.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	account(t, s, "t", "empty")

	for _, subject := range []string{"max", "eva"} {
		change(t, s, account(t, s, "t", subject), func(ctx context.Context, c *store.Change) error {
			var last *store.Item

			for i := range 700 { // more than one step at a time
				last = title(fmt.Sprintf("Größe %d", i))
				if i%7 == 0 {
					last.Kind, last.Data = store.Contact, store.Object{"name": store.Object{"full": last.UID}}
				}

				if err := c.PutItem(ctx, last, nil); err != nil {
					return err
				}
			}

			return c.SetItem(ctx, last.ID, "tom", store.Object{"color": "red"})
		})
	}

	want := kept(t, db)

	if _, err := db.Exec(t.Context(), firstSchema); err != nil {
		t.Fatal(err)
	}

	if err := s.Ping(t.Context()); !errors.Is(err, store.ErrSchema) {
		t.Errorf("the old schema: %v", err)
	}

	if from, err := s.Migrate(t.Context()); from != 1 || err != nil {
		t.Fatal(from, err)
	}

	// What is prepared for the tables before has to go.
	db.Reset()

	if got := kept(t, db); !slices.Equal(got, want) {
		t.Errorf("%d rows, %d expected, or other content", len(got), len(want))
	}

	if err := s.Ping(t.Context()); err != nil {
		t.Error(err)
	}
}

// TestStored: the sums of an account follow every change.
func TestStored(t *testing.T) {
	c := storetest.Config(t, false)

	s, err := store.Open(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	db, err := pgxpool.NewWithConfig(t.Context(), c.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	a := account(t, s, "t", "max")
	one, two := title("one"), title("two")

	check := func(items int64) {
		t.Helper()
		kept(t, db)

		view(t, s, a, func(ctx context.Context, v *store.View) error {
			if u, err := v.Usage(ctx); err != nil || u.Items != items || u.ItemBytes == 0 != (items == 0) {
				t.Errorf("%+v, %v", u, err)
			}

			return nil
		})
	}

	for _, step := range []struct {
		items int64
		do    func(context.Context, *store.Change) error
	}{
		{2, func(ctx context.Context, c *store.Change) error {
			return errors.Join(c.PutItem(ctx, one, nil), c.PutItem(ctx, two, nil))
		}},
		{2, func(ctx context.Context, c *store.Change) error {
			old := *one
			one.Data = store.Object{"title": strings.Repeat("long ", 50)}

			return errors.Join(c.PutItem(ctx, one, &old), c.SetItem(ctx, one.ID, "eva", store.Object{"color": "red"}), c.SetItem(ctx, two.ID, "tom", store.Object{"color": "red"}))
		}},
		{2, func(ctx context.Context, c *store.Change) error {
			return errors.Join(c.SetItem(ctx, one.ID, "eva", store.Object{}), c.SetItem(ctx, one.ID, "tom", store.Object{"color": "blue"}))
		}},
		{1, func(ctx context.Context, c *store.Change) error { return c.DeleteItem(ctx, one) }},
	} {
		change(t, s, a, step.do)
		check(step.items)
	}

	// An error leaves them as they were.
	stop := errors.New("stop")
	if err := s.Change(t.Context(), a.Tenant, a.ID, func(c *store.Change) error {
		return errors.Join(c.PutItem(t.Context(), title("three"), nil), stop)
	}); !errors.Is(err, stop) {
		t.Error(err)
	}

	check(1)

	// A person set something in an account that shares nothing with them any more.
	if err := s.Forsake(t.Context(), "t", "tom"); err != nil {
		t.Fatal(err)
	}

	check(1)

	var left int
	if err := db.QueryRow(t.Context(), `SELECT count(*) FROM object_settings`).Scan(&left); err != nil || left != 0 {
		t.Error(left, err)
	}

	change(t, s, a, func(ctx context.Context, c *store.Change) error { return c.DeleteItem(ctx, two) })
	check(0)
}

// TestWords: words rule out what has none of them, and nothing that nobody
// looked at.
func TestWords(t *testing.T) {
	s := storetest.Open(t)
	a := account(t, s, "t", "max")

	change(t, s, a, func(ctx context.Context, c *store.Change) error {
		long := title("long")
		long.Data["description"] = strings.Repeat("x", 40<<10)

		return errors.Join(c.PutItem(ctx, title("50 % off"), nil), c.PutItem(ctx, title("50 euros"), nil), c.PutItem(ctx, title(`a_b\c`), nil), c.PutItem(ctx, long, nil))
	})

	view(t, s, a, func(ctx context.Context, v *store.View) error {
		for _, one := range []struct{ words, want []string }{
			{nil, []string{"50 % off", "50 euros", `a_b\c`, "long"}},
			{[]string{"50"}, []string{"50 % off", "50 euros", "long"}},
			{[]string{"50", "euro"}, []string{"50 euros", "long"}},
			{[]string{"0 %"}, []string{"50 % off", "long"}},
			{[]string{"0_"}, []string{"long"}},
			{[]string{"_b"}, []string{`a_b\c`, "long"}},
			{[]string{`b\c`}, []string{`a_b\c`, "long"}},
		} {
			for i, w := range one.words {
				one.words[i] = collate.Fold(w)
			}

			found, err := v.ItemsIn(ctx, store.Event, store.Range{Words: one.words})
			if err != nil {
				return err
			}

			var got []string
			for _, i := range found {
				got = append(got, i.UID)
			}

			if slices.Sort(got); !slices.Equal(got, one.want) {
				t.Errorf("%q: %q", one.words, got)
			}
		}

		return nil
	})
}

// TestClockLease: those that are due come first, then those that somebody left.
func TestClockLease(t *testing.T) {
	s := storetest.Open(t)

	accounts := make([]int64, 3)
	for i := range accounts {
		accounts[i] = account(t, s, "t", fmt.Sprint(i)).ID
	}

	take := func(lease time.Duration, limit, want int) []*store.Clock {
		t.Helper()

		all, err := s.TakeClocks(t.Context(), "t", lease, limit)
		if err != nil || len(all) != want {
			t.Fatalf("%d, %v", len(all), err)
		}

		return all
	}

	if err := s.StirClocks(t.Context(), "t", accounts); err != nil {
		t.Fatal(err)
	}

	take(time.Minute, 3, 0) // others may change more

	time.Sleep(2100 * time.Millisecond)

	take(time.Millisecond, 2, 2)
	time.Sleep(10 * time.Millisecond)

	all := take(time.Minute, 5, 3)
	take(time.Minute, 5, 0)

	for _, k := range all {
		if err := s.PutClock(t.Context(), "t", k, store.Ring{Next: time.Now().Add(time.Hour)}); err != nil {
			t.Error(err)
		}
	}

	take(time.Minute, 5, 0)
}
