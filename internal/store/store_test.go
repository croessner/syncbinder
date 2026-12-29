//go:build pgtest

package store_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/storetest"
)

func account(t *testing.T, s *store.Store, tenant, subject string) *store.Account {
	t.Helper()

	a, fresh, err := s.Login(t.Context(), tenant, store.Person{Subject: subject, Attribute: "uid", Name: "name of " + subject}, nil)
	if err != nil || !fresh {
		t.Fatalf("%v, new %v", err, fresh)
	}

	return a
}

func change(t *testing.T, s *store.Store, a *store.Account, f func(context.Context, *store.Change) error) {
	t.Helper()

	if err := s.Change(t.Context(), a.Tenant, a.ID, func(c *store.Change) error { return f(t.Context(), c) }); err != nil {
		t.Fatal(err)
	}
}

func view(t *testing.T, s *store.Store, a *store.Account, f func(context.Context, *store.View) error) {
	t.Helper()

	if err := s.View(t.Context(), a.Tenant, a.ID, func(v *store.View) error { return f(t.Context(), v) }); err != nil {
		t.Fatal(err)
	}
}

func TestMigrate(t *testing.T) {
	c := storetest.Config(t, true)

	s, err := store.Open(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.Ping(t.Context()); !errors.Is(err, store.ErrSchema) {
		t.Errorf("an empty database: %v", err)
	}

	// Several instances may start at once.
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, err := s.Migrate(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}

	wg.Wait()

	if err := s.Ping(t.Context()); err != nil {
		t.Error(err)
	}

	if _, _, err := s.Login(t.Context(), "a", store.Person{Subject: "b", Attribute: "uid", Name: "c"}, nil); err == nil {
		t.Error("an account without zone rules")
	}
}

func TestLogin(t *testing.T) {
	s := storetest.Open(t)
	a := account(t, s, "one", "x")

	if b := account(t, s, "two", "x"); b.ID == a.ID {
		t.Error("two tenants share an account")
	}

	if _, _, err := s.Login(t.Context(), "one", store.Person{Subject: "x", Attribute: "mail", Name: "new name"}, nil); !errors.Is(err, store.ErrAttribute) {
		t.Errorf("another attribute: %v", err)
	}

	no := errors.New("no")
	if _, _, err := s.Login(t.Context(), "one", store.Person{Subject: "x", Attribute: "uid", Name: "new name"}, func(before string) error {
		if before != "name of x" {
			t.Errorf("before: %s", before)
		}

		return no
	}); !errors.Is(err, no) {
		t.Errorf("a new name that is not in order: %v", err)
	}

	b, fresh, err := s.Login(t.Context(), "one", store.Person{Subject: "x", Attribute: "uid", Name: "new name"}, func(string) error { return nil })
	if err != nil || b.ID != a.ID || b.Name != "new name" || !fresh {
		t.Errorf("%+v, %v, %v", b, fresh, err)
	}

	if err := s.View(t.Context(), "two", a.ID, func(*store.View) error { return nil }); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("another tenant's account: %v", err)
	}
}

// Somebody who is deleted and comes back must not see old numbers again.
func TestNewAccountNewNumbers(t *testing.T) {
	s := storetest.Open(t)
	add := func(a *store.Account) (id string, state int64) {
		change(t, s, a, func(ctx context.Context, c *store.Change) error {
			n := &store.Collection{Kind: store.Calendar, Name: "a", Data: store.Object{}}
			defer func() { id, state = n.ID, c.State(store.Calendar) }()

			return c.AddCollection(ctx, n)
		})

		return id, state
	}

	a := account(t, s, "t", "x")
	if !a.Empty() {
		t.Error("a new account is not empty")
	}

	id, state := add(a)

	if err := s.DeleteAccount(t.Context(), a); err != nil {
		t.Fatal(err)
	}

	b := account(t, s, "t", "x")
	if again, _ := add(b); again == id {
		t.Errorf("%s is used again", id)
	}

	view(t, s, b, func(ctx context.Context, v *store.View) error {
		if _, err := v.Since(ctx, store.Calendar, state, 0); !errors.Is(err, store.ErrTooOld) || v.Empty() {
			t.Errorf("the old state: %v", err)
		}

		return nil
	})
}

func TestChanges(t *testing.T) {
	s := storetest.Open(t)
	a := account(t, s, "t", "x")

	var (
		book, second *store.Collection
		items        []*store.Item
	)

	change(t, s, a, func(ctx context.Context, c *store.Change) error {
		book = &store.Collection{Kind: store.AddressBook, Name: "a", Data: store.Object{"name": "A"}}
		second = &store.Collection{Kind: store.AddressBook, Name: "b", Data: store.Object{}}

		if err := errors.Join(c.AddCollection(ctx, book), c.AddCollection(ctx, second)); err != nil {
			return err
		}

		for i := range 5 {
			n := &store.Item{Kind: store.Contact, UID: fmt.Sprint(i), Data: store.Object{"uid": fmt.Sprint(i)}, In: []string{book.ID}}
			if err := errors.Join(c.PutItem(ctx, n, nil), c.PutEntry(ctx, store.Contact, &store.Entry{Collection: book.ID, Name: n.UID + ".vcf", UID: n.UID}, false)); err != nil {
				return err
			}

			items = append(items, n)
		}

		return nil
	})

	var state, token int64

	view(t, s, a, func(ctx context.Context, v *store.View) error {
		all, err := v.Since(ctx, store.Contact, a.Floor, 0)
		if err != nil || len(all.Created) != 5 || all.More {
			t.Errorf("%+v, %v", all, err)
		}

		state = all.To

		c, err := v.CollectionNamed(ctx, store.AddressBook, "a")
		if err != nil {
			return err
		}

		found, to, more, err := v.EntriesSince(ctx, c, 0, 0, 10)
		if err != nil || len(found) != 5 || more {
			t.Errorf("%v, %v, %v", found, more, err)
		}

		token = to

		return nil
	})

	change(t, s, a, func(ctx context.Context, c *store.Change) error {
		old1, old2 := *items[1], *items[2]
		items[1].Data = store.Object{"x": 1.0}
		items[2].In = []string{second.ID}

		return errors.Join(
			c.PutItem(ctx, items[1], &old1), c.PutEntry(ctx, store.Contact, &store.Entry{Collection: book.ID, Name: "1.vcf", UID: "1"}, false),
			c.PutItem(ctx, items[2], &old2), c.DeleteEntry(ctx, store.Contact, &store.Entry{Collection: book.ID, Name: "2.vcf"}),
			c.DeleteItem(ctx, items[3]), c.DeleteEntry(ctx, store.Contact, &store.Entry{Collection: book.ID, Name: "3.vcf"}),
		)
	})

	view(t, s, a, func(ctx context.Context, v *store.View) error {
		// Page by page the same as at once.
		var created, updated, destroyed []string

		for at, more := state, true; more; {
			r, err := v.Since(ctx, store.Contact, at, 1)
			if err != nil {
				return err
			}

			created, updated, destroyed = append(created, r.Created...), append(updated, r.Updated...), append(destroyed, r.Destroyed...)
			at, more = r.To, r.More

			if !more && at != v.State(store.Contact) {
				t.Errorf("ends at %d, state %d", at, v.State(store.Contact))
			}
		}

		if len(created) != 0 || !slices.Equal(updated, []string{items[1].ID, items[2].ID}) || !slices.Equal(destroyed, []string{items[3].ID}) {
			t.Errorf("%v, %v, %v", created, updated, destroyed)
		}

		c, _ := v.CollectionNamed(ctx, store.AddressBook, "a")

		found, _, _, err := v.EntriesSince(ctx, c, token, token, 10)
		if err != nil || len(found) != 3 || found[0].Name != "1.vcf" || found[0].Gone || !found[1].Gone || !found[2].Gone {
			t.Errorf("%v, %v", found, err)
		}

		if in, err := v.ItemsIn(ctx, store.Contact, store.Range{Collections: []string{second.ID}}); err != nil || len(in) != 1 || in[0].ID != items[2].ID {
			t.Errorf("%v, %v", in, err)
		}

		if _, err := v.Since(ctx, store.Contact, v.Seq+1, 0); !errors.Is(err, store.ErrTooOld) {
			t.Errorf("a state of the future: %v", err)
		}

		return nil
	})

	// An error keeps nothing.
	before := errors.New("stop")
	if err := s.Change(t.Context(), a.Tenant, a.ID, func(c *store.Change) error {
		return errors.Join(c.DeleteItem(t.Context(), items[0]), before)
	}); !errors.Is(err, before) {
		t.Error(err)
	}

	// Without the traces nobody can follow from there.
	if _, traces, err := s.Clean(t.Context(), time.Hour, 0); err != nil || traces != 1 {
		t.Errorf("%d, %v", traces, err)
	}

	view(t, s, a, func(ctx context.Context, v *store.View) error {
		if _, err := v.Since(ctx, store.Contact, state, 0); !errors.Is(err, store.ErrTooOld) {
			t.Error(err)
		}

		for _, k := range []store.Kind{store.Contact, store.Event} {
			if r, err := v.Since(ctx, k, v.State(k), 0); err != nil || r.To != v.State(k) {
				t.Errorf("%v, %v", r, err)
			}
		}

		if got, err := v.ItemsWith(ctx, store.Contact, "0", "1"); err != nil || len(got) != 2 {
			t.Errorf("%v, %v", got, err)
		}

		return nil
	})
}

// TestOrder: whoever follows the changes while others write misses none.
func TestOrder(t *testing.T) {
	s := storetest.Open(t)
	a := account(t, s, "t", "x")

	change(t, s, a, func(ctx context.Context, c *store.Change) error {
		return c.AddCollection(ctx, &store.Collection{Kind: store.Calendar, Name: "a", Data: store.Object{}})
	})

	const writers, each = 4, 25

	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			for i := range each {
				if err := s.Change(t.Context(), a.Tenant, a.ID, func(c *store.Change) error {
					return c.PutItem(t.Context(), &store.Item{Kind: store.Event, UID: fmt.Sprintf("%d-%d", w, i), Data: store.Object{}, In: nil}, nil)
				}); err != nil {
					t.Error(err)
				}
			}
		})
	}

	seen, state := map[string]bool{}, a.Floor

	for end := time.Now().Add(30 * time.Second); len(seen) < writers*each && time.Now().Before(end); {
		view(t, s, a, func(ctx context.Context, v *store.View) error {
			r, err := v.Since(ctx, store.Event, state, 7)
			if err != nil {
				return err
			}

			state = r.To
			for _, id := range r.Created {
				if seen[id] {
					t.Errorf("%s twice", id)
				}

				seen[id] = true
			}

			return nil
		})
	}

	wg.Wait()

	if len(seen) != writers*each {
		t.Errorf("%d seen", len(seen))
	}
}

func TestFiles(t *testing.T) {
	s := storetest.Open(t)
	a, b := account(t, s, "t", "x"), account(t, s, "t", "y")
	f := &store.File{Type: "image/png", Data: []byte("png")}

	change(t, s, a, func(ctx context.Context, c *store.Change) error {
		return errors.Join(c.AddFile(ctx, f, "x"), c.AddFile(ctx, f, "z"), c.AddFile(ctx, f, "x"), c.AddFile(ctx, &store.File{Data: []byte{}}, "x"))
	})

	change(t, s, a, func(ctx context.Context, c *store.Change) error {
		n := &store.Item{Kind: store.Contact, UID: "u", Data: store.Object{}}

		return errors.Join(c.PutItem(ctx, n, nil), c.UseFiles(ctx, n.ID, []string{f.ID, f.ID}))
	})

	view(t, s, b, func(ctx context.Context, v *store.View) error {
		if _, err := v.File(ctx, f.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("a file of another account: %v", err)
		}

		return nil
	})

	if files, _, err := s.Clean(t.Context(), 0, time.Hour); err != nil || files != 1 {
		t.Errorf("%d, %v", files, err)
	}

	view(t, s, a, func(ctx context.Context, v *store.View) error {
		if got, err := v.File(ctx, f.ID); err != nil || string(got.Data) != "png" || !got.Used || !slices.Equal(got.By, []string{"z", "x"}) {
			t.Errorf("%v, %v", got, err)
		}

		if k, err := v.FileKinds(ctx, f.ID); err != nil || !slices.Equal(k, []store.Kind{store.Contact}) {
			t.Errorf("%v, %v", k, err)
		}

		if m, err := v.Missing(ctx, []string{f.ID, "x"}); err != nil || !slices.Equal(m, []string{"x"}) {
			t.Errorf("%v, %v", m, err)
		}

		if u, err := v.Usage(ctx); err != nil || u.Items != 1 || u.Files != 1 || u.FileBytes != 3 {
			t.Errorf("%+v, %v", u, err)
		}

		return nil
	})

	if err := s.DeleteAccount(t.Context(), a); err != nil {
		t.Error(err)
	}
}

func TestZones(t *testing.T) {
	s := storetest.Open(t)
	a := account(t, s, "t", "x")

	z, err := s.Zones(t.Context(), a.Zones)
	if err != nil || z.Version != caltime.ShippedVersion {
		t.Fatal(z, err)
	}

	z.Version = "2099a"
	if err := errors.Join(s.AddZones(t.Context(), z), s.ActivateZones(t.Context(), "2099a")); err != nil {
		t.Fatal(err)
	}

	if err := s.ActivateZones(t.Context(), "x"); !errors.Is(err, store.ErrNotFound) {
		t.Error(err)
	}

	active, known, behind, err := s.ZoneVersions(t.Context())
	if err != nil || active != "2099a" || len(known) != 2 || behind != 1 {
		t.Errorf("%s, %v, %d, %v", active, known, behind, err)
	}

	if list, err := s.Behind(t.Context(), 5); err != nil || len(list) != 1 {
		t.Errorf("%v, %v", list, err)
	}
}

// TestErrors: an error of the database says nothing about the data.
func TestErrors(t *testing.T) {
	s := storetest.Open(t)
	a := account(t, s, "t", "x")

	err := s.Change(t.Context(), a.Tenant, a.ID, func(c *store.Change) error {
		for range 2 {
			if err := c.PutItem(t.Context(), &store.Item{Kind: store.Event, UID: "secret", Data: store.Object{}}, nil); err != nil {
				return err
			}
		}

		return nil
	})
	if !errors.Is(err, store.ErrDatabase) || strings.Contains(err.Error(), "secret") {
		t.Error(err)
	}
}

func TestEach(t *testing.T) {
	s := storetest.Open(t)
	a := account(t, s, "t", "x")

	const n = 450

	change(t, s, a, func(ctx context.Context, c *store.Change) error {
		for i := range n {
			if err := c.PutItem(ctx, &store.Item{Kind: store.Contact, UID: strconv.Itoa(i), Data: store.Object{}}, nil); err != nil {
				return err
			}
		}

		return nil
	})

	view(t, s, a, func(ctx context.Context, v *store.View) error {
		next := 0
		if err := v.Each(ctx, store.Contact, store.Range{}, func(some []*store.Item) error {
			for _, i := range some {
				if i.UID != strconv.Itoa(next) {
					t.Fatalf("%s instead of %d", i.UID, next)
				}

				next++
			}

			return nil
		}); err != nil || next != n {
			t.Errorf("%d, %v", next, err)
		}

		stop := errors.New("stop")
		if err := v.Each(ctx, store.Contact, store.Range{}, func([]*store.Item) error { return stop }); !errors.Is(err, stop) {
			t.Error(err)
		}

		count, err := v.Count(ctx, store.Contact)
		uids, err2 := v.UIDsIn(ctx, store.Contact, store.Range{Collections: []string{"none"}})

		if err := errors.Join(err, err2); err != nil || count != n || len(uids) != 0 {
			t.Errorf("%d, %v, %v", count, uids, err)
		}

		return nil
	})
}

// TestNoticesTogether never splits changes with one number, as the next call
// would miss the rest of them.
func TestNoticesTogether(t *testing.T) {
	s := storetest.Open(t)
	a := account(t, s, "t", "max")

	add := func(size int) {
		change(t, s, a, func(ctx context.Context, c *store.Change) error {
			return c.AddNotice(ctx, &store.Notice{Kind: store.ShareNotice, Data: store.Object{"text": randomText(size)}})
		})
	}

	add(1 << 20)
	add(1 << 20)

	var known int64

	view(t, s, a, func(_ context.Context, v *store.View) error {
		known = v.State(store.ShareNotice)

		return nil
	})

	add(1)
	add(8 << 20) // the others go

	view(t, s, a, func(ctx context.Context, v *store.View) error {
		if _, err := v.NoticesSince(ctx, store.ShareNotice, "max", known, 1); !errors.Is(err, store.ErrTooOld) {
			t.Errorf("got %v", err)
		}

		c, err := v.NoticesSince(ctx, store.ShareNotice, "max", known, 3)
		if err != nil || c.More || len(c.Created) != 1 || len(c.Destroyed) != 2 {
			t.Errorf("got %+v, %v", c, err)
		}

		return nil
	})
}

func randomText(size int) string {
	raw := make([]byte, size/2)
	_, _ = rand.Read(raw)

	return hex.EncodeToString(raw)
}

// TestSubscriptionChanges keeps what others changed in the meantime.
func TestSubscriptionChanges(t *testing.T) {
	s := storetest.Open(t)
	a := account(t, s, "t", "max")
	day := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	n := &store.Subscription{ID: "P1", Login: "l", Account: a.ID, Device: "d", URL: "https://push.example.org/1", Code: "c", Expires: day}

	if ok, err := s.AddSubscription(t.Context(), "t", n, 5); !ok || err != nil {
		t.Fatal(ok, err)
	}

	types, expires, code := *n, *n, *n
	types.Types, expires.Expires, code.Verified = []string{"Calendar"}, day.Add(time.Hour), true

	for _, err := range []error{s.ChangeSubscription(t.Context(), "t", &code, false, false), s.ChangeSubscription(t.Context(), "t", &types, true, false),
		s.ChangeSubscription(t.Context(), "t", &expires, false, true)} {
		if err != nil {
			t.Fatal(err)
		}
	}

	all, err := s.Subscriptions(t.Context(), "t", a.ID, "l")
	if err != nil || len(all) != 1 || !all[0].Verified || !all[0].Expires.Equal(expires.Expires) || !slices.Equal(all[0].Types, types.Types) {
		t.Errorf("got %+v, %v", all, err)
	}
}

// TestSubscriptionLease: whoever lost the lease changes nothing any more.
func TestSubscriptionLease(t *testing.T) {
	s := storetest.Open(t)
	a := account(t, s, "t", "max")
	n := &store.Subscription{ID: "P1", Login: "l", Account: a.ID, Device: "d", URL: "https://push.example.org/1", Code: "c", Expires: time.Now().Add(time.Hour)}

	if ok, err := s.AddSubscription(t.Context(), "t", n, 5); !ok || err != nil {
		t.Fatal(ok, err)
	}

	take := func(lease time.Duration) *store.Subscription {
		t.Helper()

		all, err := s.TakeSubscriptions(t.Context(), "t", lease, 5)
		if err != nil || len(all) != 1 {
			t.Fatal(all, err)
		}

		return all[0]
	}

	late := take(time.Millisecond)

	time.Sleep(10 * time.Millisecond)

	next := take(time.Minute)

	if err := s.Keep(t.Context(), "t", late, 0, time.Minute); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}

	for i, want := range []bool{false, true, false} {
		if first, err := s.Ask(t.Context(), "t", []*store.Subscription{late, next, next}[i]); err != nil || first != want {
			t.Fatal(i, first, err)
		}
	}

	late.Failures = 7
	if err := s.Told(t.Context(), "t", late, 0, 0, true); err != nil {
		t.Fatal(err)
	}

	if err := s.Keep(t.Context(), "t", next, 0, time.Minute); err != nil {
		t.Fatal(err)
	}

	if all, err := s.TakeSubscriptions(t.Context(), "t", time.Minute, 5); err != nil || len(all) != 0 {
		t.Fatal(all, err)
	}

	if err := s.Told(t.Context(), "t", next, 0, 0, true); err != nil {
		t.Fatal(err)
	}

	if n := take(time.Minute); n.Failures != 0 {
		t.Error(n.Failures)
	}
}
