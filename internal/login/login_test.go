//go:build pgtest

package login

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/config"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/nauthilus"
	"github.com/croessner/syncbinder/internal/storetest"
)

type person struct{ password, account, id string }

type fakePasswords struct {
	people map[string]*person
	down   bool
	asked  []string
}

func (f *fakePasswords) answer(p *person, ok bool, facts nauthilus.Facts) nauthilus.Verdict {
	f.asked = append(f.asked, facts.Protocol)

	switch {
	case f.down:
		return nauthilus.Verdict{Cause: nauthilus.CauseUnavailable}
	case !ok:
		return nauthilus.Verdict{Result: nauthilus.Invalid, Cause: nauthilus.CauseRefused}
	}

	return nauthilus.Verdict{Result: nauthilus.OK, Account: p.account, UniqueID: p.id, Attribute: "uid", Cause: nauthilus.CauseOK}
}

func (f *fakePasswords) Check(_ context.Context, name, password string, facts nauthilus.Facts) nauthilus.Verdict {
	p := f.people[name]

	return f.answer(p, p != nil && p.password == password, facts)
}

func (f *fakePasswords) Lookup(_ context.Context, name string, facts nauthilus.Facts) nauthilus.Verdict {
	return f.answer(f.people[name], f.people[name] != nil, facts)
}

func (f *fakePasswords) Accounts(_ context.Context, facts nauthilus.Facts) (all []string, v nauthilus.Verdict) {
	if v = f.answer(&person{}, true, facts); v.Result != nauthilus.OK {
		return nil, v
	}

	for name := range f.people {
		all = append(all, name)
	}

	return all, v
}

func (f *fakePasswords) Person(ctx context.Context, name string, facts nauthilus.Facts) (nauthilus.Verdict, map[string][]string) {
	v := f.Lookup(ctx, name, facts)
	if v.Result != nauthilus.OK {
		return v, nil
	}

	if v.UniqueID == "" {
		return nauthilus.Verdict{Result: nauthilus.Unavailable, Cause: nauthilus.CauseNoUniqueID}, nil
	}

	return v, map[string][]string{"sn": {"Muster"}, "givenName": {"Max"}, "mail": {" m@example.org ", "nonsense"}, "phone": {"1", "2"}}
}

func (*fakePasswords) Close() error { return nil }

type fakeTokens struct {
	known map[string]nauthilus.Verdict
	asked int
}

func (f *fakeTokens) Check(_ context.Context, token string) nauthilus.Verdict {
	f.asked++

	if v, ok := f.known[token]; ok {
		return v
	}

	return nauthilus.Verdict{Result: nauthilus.Invalid, Cause: nauthilus.CauseInactive}
}

func (*fakeTokens) Close() {}

func request(authorization ...string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header["Authorization"] = authorization

	return r
}

func withPassword(name, password string) *http.Request {
	r := request()
	r.SetBasicAuth(name, password)

	return r
}

func newChecker(t *testing.T) (*Checker, *fakePasswords, *fakeTokens) {
	t.Helper()

	tok := func(account, id string, expires time.Time, scopes ...string) nauthilus.Verdict {
		return nauthilus.Verdict{Result: nauthilus.OK, Account: account, UniqueID: id, Scopes: scopes, Expires: expires, Cause: nauthilus.CauseOK}
	}
	now := time.Now()
	p := &fakePasswords{people: map[string]*person{"max": {"secret", "max@example.org", "u1"}, "max@example.org": {"secret", "max@example.org", "u1"}}}
	o := &fakeTokens{known: map[string]nauthilus.Verdict{
		"both":   tok("max@example.org", "u1", now.Add(time.Hour), "cal", "con"),
		"events": tok("max@example.org", "u1", now.Add(10*time.Second), "cal"),
		"mail":   tok("max@example.org", "u1", now.Add(time.Hour), "mail"),
		"former": tok("max@example.org", "u0", now.Add(time.Hour), "cal"),
		"gone":   tok("eva@example.org", "u2", now.Add(time.Hour), "cal"),
	}}

	k := &Checker{
		Tenant:  &groupware.Tenant{Name: "t", TimeZone: "Etc/UTC", CalendarName: "a", TaskListName: "Tasks", AddressBookName: "b", Limits: groupware.DefaultLimits},
		Count:   func(string, string, string) {},
		service: groupware.New(storetest.Open(t)), log: slog.New(slog.DiscardHandler), password: p, now: func() time.Time { return now },
		token: map[string]tokens{config.JMAP: o, config.CalDAV: o}, known: map[[32]byte]entry{},
		settings: config.Login{Timeout: config.Duration(10 * time.Second), Passwords: config.Protocols, Tokens: config.Tokens{
			CalendarScopes: []string{"cal"}, ContactScopes: []string{"con"}, Cache: config.Duration(30 * time.Second),
		}},
	}

	return k, p, o
}

func TestCheck(t *testing.T) {
	k, p, _ := newChecker(t)

	for _, c := range []struct {
		name, protocol      string
		r                   *http.Request
		calendars, contacts bool
		err                 error
	}{
		{"password", config.JMAP, withPassword("max", "secret"), true, true, nil},
		{"password for calendars", config.CalDAV, withPassword("max", "secret"), true, false, nil},
		{"password for contacts", config.CardDAV, withPassword("max", "secret"), false, true, nil},
		{"wrong password", config.JMAP, withPassword("max", "x"), false, false, ErrRefused},
		{"token", config.JMAP, request("Bearer both"), true, true, nil},
		{"token for one", config.JMAP, request("bearer events"), true, false, nil},
		{"token at an entrance", config.CalDAV, request("Bearer both"), true, false, nil},
		{"token for mail", config.JMAP, request("Bearer mail"), false, false, ErrScope},
		{"token where none is accepted", config.CardDAV, request("Bearer both"), false, false, ErrRefused},
		{"token of a former person", config.JMAP, request("Bearer former"), false, false, ErrRefused},
		{"token of nobody", config.JMAP, request("Bearer gone"), false, false, ErrRefused},
		{"unknown token", config.JMAP, request("Bearer x"), false, false, ErrRefused},
		{"nothing", config.JMAP, request(), false, false, ErrRefused},
		{"two", config.JMAP, request("Bearer both", "Bearer both"), false, false, ErrRefused},
		{"no base64", config.JMAP, request("Basic !"), false, false, ErrRefused},
	} {
		u, err := k.Check(c.r, c.protocol)
		if !errors.Is(err, c.err) || (u == nil) != (err != nil) {
			t.Errorf("%s: %v, %v", c.name, u, err)
		} else if u != nil && (u.Calendars != c.calendars || u.Contacts != c.contacts || u.Name != "max@example.org" || u.Account == 0) {
			t.Errorf("%s: %+v", c.name, u)
		}
	}

	if asked := strings.Join(p.asked[:3], " "); asked != "jmap-groupware caldav carddav" {
		t.Errorf("asked for %s", asked)
	}

	p.down = true

	if _, err := k.Check(withPassword("max", "secret"), config.JMAP); !errors.Is(err, ErrUnavailable) {
		t.Errorf("without Nauthilus: %v", err)
	}
}

func TestTokenCache(t *testing.T) {
	k, _, o := newChecker(t)
	now := k.now()

	for _, step := range []struct {
		after time.Duration
		ip    string
		asked int
	}{{0, "192.0.2.1:1", 1}, {5 * time.Second, "192.0.2.1:2", 1}, {5 * time.Second, "192.0.2.2:1", 2}, {11 * time.Second, "192.0.2.1:1", 3}} {
		k.now = func() time.Time { return now.Add(step.after) }

		r := request("Bearer events") // ends after 10 seconds
		r.RemoteAddr = step.ip

		if _, err := k.Check(r, config.JMAP); err != nil || o.asked != step.asked {
			t.Errorf("%v: asked %d times, %v", step, o.asked, err)
		}
	}

	k.now = func() time.Time { return now.Add(time.Hour) }

	if k.Forget(); len(k.known) != 0 {
		t.Errorf("%d left", len(k.known))
	}
}

func TestRename(t *testing.T) {
	k, p, _ := newChecker(t)
	check := func() error {
		_, err := k.Check(withPassword("max", "secret"), config.JMAP)

		return err
	}

	if err := check(); err != nil {
		t.Fatal(err)
	}

	// The former name still leads to an account of its own.
	p.people["max"] = &person{"secret", "moritz@example.org", "u1"}

	if err := check(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("two people with one identifier: %v", err)
	}

	// Now it is a second name of the same account.
	p.people["max@example.org"].account = "moritz@example.org"

	if err := check(); err != nil {
		t.Errorf("a new name: %v", err)
	}
}

// TestStill asks again for a person who has a subscription, and for one whose name somebody typed.
func TestStill(t *testing.T) {
	k, p, _ := newChecker(t)

	u, err := k.Check(withPassword("max", "secret"), config.JMAP)
	if err != nil {
		t.Fatal(err)
	}

	still := func(want, fails bool) {
		t.Helper()

		if ok, err := k.Still(t.Context(), u); ok != want || (err != nil) != fails {
			t.Errorf("still there: %v, %v", ok, err)
		}
	}

	still(true, false)

	if who, err := k.find(t.Context(), u, "max"); err != nil || who == nil || who.Subject != "u1" || who.Name != "max@example.org" {
		t.Errorf("found %+v, %v", who, err)
	}

	if who, err := k.find(t.Context(), u, "nobody"); err != nil || who != nil {
		t.Errorf("found %+v, %v", who, err)
	}

	// A failure is no absence.
	p.down = true

	still(false, true)

	if _, err := k.find(t.Context(), u, "max"); err == nil {
		t.Error("nobody instead of a failure")
	}

	// The name belongs to somebody else now.
	p.down = false
	p.people["max@example.org"].id = "u2"

	still(false, false)
	delete(p.people, "max@example.org")
	still(false, false)
}

// TestMark tells passwords and programs apart without naming them.
func TestMark(t *testing.T) {
	k, _, _ := newChecker(t)
	k.Key = []byte("key")

	first := k.mark("max", "one")
	if first != k.mark("max", "one") || first == k.mark("max", "two") || first == k.mark("eva", "one") || strings.Contains(first, "one") {
		t.Errorf("mark %s", first)
	}

	k.Key = []byte("other")
	if first == k.mark("max", "one") {
		t.Error("the mark does not depend on the key")
	}
}

func TestPeople(t *testing.T) {
	k, p, _ := newChecker(t)

	// Two names of one person, and one that disappears before it is asked for.
	p.people["gone"] = nil

	got, err := k.People(t.Context(), config.DirectoryAttributes{Surname: "sn", GivenName: "givenName", Mail: "mail", Phone: "phone", Title: "title"})
	if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], groupware.Contact{Subject: "u1", Account: "max@example.org", Name: "Max Muster", Given: "Max", Surname: "Muster", Mails: []string{"m@example.org"}, Phones: []string{"1", "2"}}) {
		t.Errorf("%+v %v", got, err)
	}

	if got, err = k.People(t.Context(), config.DirectoryAttributes{}); err != nil || !slices.Equal(got[0].Mails, []string{"max@example.org"}) {
		t.Errorf("%+v %v", got, err)
	}

	// A service is listed too, and is no person.
	p.people["service"] = &person{}

	if got, err = k.People(t.Context(), config.DirectoryAttributes{}); err != nil || len(got) != 1 {
		t.Errorf("%+v %v", got, err)
	}

	for i := range 10 {
		p.people[strconv.Itoa(i)] = nil
	}

	if _, err := k.People(t.Context(), config.DirectoryAttributes{}); err == nil {
		t.Error("a list of unknown people counts")
	}

	p.people = nil

	if _, err := k.People(t.Context(), config.DirectoryAttributes{}); err == nil {
		t.Error("an empty list counts")
	}

	p.down = true

	if _, err := k.People(t.Context(), config.DirectoryAttributes{}); err == nil {
		t.Error("an outage counts")
	}
}
