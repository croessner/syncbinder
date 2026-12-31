// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package groupware holds the rules for calendars, address books and what lies
// in them. JMAP, CalDAV and CardDAV read and write through it, so that every
// rule and every right counts for all of them.
package groupware

import (
	"github.com/croessner/syncbinder/internal/itip"

	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// Object is a JSON object.
type Object = jsobj.Object

// The kinds of refusals.
var (
	ErrInvalid     = errors.New("not valid")
	ErrExists      = errors.New("exists already")
	ErrNotFound    = errors.New("not found")
	ErrForbidden   = errors.New("not allowed")
	ErrTooLarge    = errors.New("too large")
	ErrOverQuota   = errors.New("over the quota")
	ErrHasContents = errors.New("not empty")
	ErrTooMany     = errors.New("too many")
	// ErrOtherContents is an object that lies in another collection with other
	// contents.
	ErrOtherContents = errors.New("another collection has other contents with the same UID")
	// ErrPrecondition is a state that is not the expected one.
	ErrPrecondition = errors.New("changed in the meantime")
	// ErrNoMessage is somebody who gets no message, but should.
	ErrNoMessage = errors.New("no message can be sent")
)

// Refusal says why something was not done.
type Refusal struct {
	Kind     error
	Property string      // what is wrong, for ErrInvalid
	Text     string      // more about it
	Item     *store.Item // what is in the way, for ErrExists
	Entry    *store.Entry
}

func (r *Refusal) Error() string {
	parts := slices.DeleteFunc([]string{r.Kind.Error(), r.Property, r.Text}, func(s string) bool { return s == "" })

	return strings.Join(parts, ": ")
}

func (r *Refusal) Unwrap() error { return r.Kind }

func invalid(property, format string, a ...any) *Refusal {
	return &Refusal{Kind: ErrInvalid, Property: property, Text: fmt.Sprintf(format, a...)}
}

// RequestTime bounds how long one request may calculate.
const RequestTime = 2 * time.Minute

// Limits bound what an account can hold.
type Limits struct {
	ItemBytes        int
	FileBytes        int
	Items            int64
	Bytes            int64 // of all items and files
	Collections      int
	CollectionsEach  int // that one item can lie in
	Participants     int
	Occurrences      int // that one search calculates
	SearchedDuration time.Duration
}

// DefaultLimits are those of an installation that sets none.
var DefaultLimits = Limits{
	ItemBytes: 1 << 20, FileBytes: 25 << 20, Items: 100_000, Bytes: 1 << 30, Collections: 250, CollectionsEach: 50,
	Participants: 1000, Occurrences: 10_000, SearchedDuration: 3 * 366 * 24 * time.Hour,
}

// Tenant is an organization.
type Tenant struct {
	Name string
	// TimeZone counts for events without a zone, if neither the calendar nor
	// its owner has one.
	TimeZone string
	// CalendarName, TaskListName and AddressBookName are the names of what a new
	// account starts with.
	CalendarName, TaskListName, AddressBookName string
	Limits                                      Limits
	// Directory finds persons who were never here; it may be nil.
	Directory Directory
	// Mail is how messages about events are sent, nil if they are not.
	Mail *Mailing
	// Enter puts invitations that arrive by mail into the calendar.
	Enter bool
	// Tasks offers the task lists over JMAP too, whose draft may still change.
	Tasks bool
	// Links is where people outside find the calendars that somebody shows them,
	// empty if nobody can.
	Links string
	// Feeds lets people subscribe to calendars elsewhere.
	Feeds bool
	// People is how far they can find each other and share, if the
	// administration allows it.
	People People
}

// Service is the entrance of the package.
type Service struct {
	Store *store.Store
	Now   func() time.Time
	// Sent is called when news waits for Deliver; it may be nil.
	Sent func()
	// Mailed is called when mails wait to be sent; it may be nil.
	Mailed func(tenant string)

	mu     sync.Mutex
	zones  map[string]*caltime.Zones
	missed map[string]*misses
}

// New returns the service on a database.
func New(s *store.Store) *Service {
	return &Service{Store: s, Now: time.Now, zones: map[string]*caltime.Zones{}, missed: map[string]*misses{}}
}

// Zones returns a version of the time zone rules.
func (s *Service) Zones(ctx context.Context, version string) (*caltime.Zones, error) {
	return s.zonesFrom(ctx, s.Store.Zones, version)
}

// zonesFrom reads the rules from the transaction that needs them: one that
// waits for a second connection can wait for ever.
func (s *Service) zonesFrom(ctx context.Context, from func(context.Context, string) (*caltime.Zones, error), version string) (*caltime.Zones, error) {
	s.mu.Lock()
	z := s.zones[version]
	s.mu.Unlock()

	if z != nil {
		return z, nil
	}

	z, err := from(ctx, version)
	if err != nil {
		return nil, fmt.Errorf("time zones %s: %w", version, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if known := s.zones[version]; known != nil {
		return known, nil
	}

	s.zones[version] = z

	return z, nil
}

// User is a person who is logged in.
type User struct {
	Tenant *Tenant
	// Subject is the stable identifier, Attribute where it comes from.
	Subject, Attribute string
	Name, DisplayName  string
	Groups             []string
	// Account is the one that is read or changed. Host is the person that it
	// belongs to, nil if it is the user.
	Account int64
	Host    *store.Account
	home    int64 // the account of the user, if there is a host
	// Credential tells the logins of a person apart. It is no secret.
	Credential string
	// ClientIP is where the request came from.
	ClientIP string
	// Calendars, Tasks and Contacts say what the login is good for.
	Calendars, Tasks, Contacts bool
	// Standard says that the program knows only what the drafts say: that others
	// never see more of a private event than its time.
	Standard bool
}

// May reports whether the login is good for a kind.
func (u *User) May(k store.Kind) bool {
	switch k {
	case store.AddressBook, store.Contact:
		return u.Contacts
	case store.TaskList, store.Task, store.TaskNotice:
		return u.Tasks
	}

	return u.Calendars
}

// Collections are the kinds of collections.
var Collections = []store.Kind{store.Calendar, store.TaskList, store.AddressBook}

// Addresses are the calendar addresses of the user.
func (u *User) Addresses() []string { return AddressesOf(u.Name) }

// AddressesOf returns the calendar addresses that follow from the name of an
// account.
func AddressesOf(name string) []string {
	if at := strings.IndexByte(name, '@'); at > 0 && at < len(name)-1 {
		return []string{"mailto:" + name}
	}

	return nil
}

// Open finds the account of a user, and creates it at the first login. If the
// user had another name before, renamed is asked whether that is in order.
func (s *Service) Open(ctx context.Context, u *User, renamed func(before string) error) error {
	a, noted, err := s.Store.Login(ctx, u.Tenant.Name, store.Person{Subject: u.Subject, Name: u.Name, Display: u.DisplayName, Attribute: u.Attribute, Groups: u.Groups}, renamed)
	if err == nil && noted {
		err = s.Know(ctx, u)
	}

	if err != nil {
		return err
	}

	u.Account = a.ID
	if !a.Empty() {
		return nil
	}

	return s.Write(ctx, u, func(w *Writer) error {
		if !w.Empty() {
			return nil // another request was first
		}

		_, err1 := w.AddCollection(ctx, store.Calendar, "default", Object{"name": u.Tenant.CalendarName})
		_, err2 := w.AddCollection(ctx, store.TaskList, "tasks", Object{"name": u.Tenant.TaskListName})
		_, err3 := w.AddCollection(ctx, store.AddressBook, "default", Object{"name": u.Tenant.AddressBookName})

		return errors.Join(err1, err2, err3)
	})
}

// Everybody has no name, so that no group of the directory can have the same.
var Everybody = store.Principal{ID: store.Everybody, Display: "Everybody"}

// Know notes a person and their groups as principals.
func (s *Service) Know(ctx context.Context, u *User) error {
	all := []store.Principal{u.principal(), Everybody}
	for _, g := range u.Groups {
		all = append(all, store.Principal{ID: store.GroupPrefix + g, Name: g})
	}

	return s.Store.PutPrincipals(ctx, u.Tenant.Name, all...)
}

// Reader reads an account for a user. Everything it returns belongs to one
// moment.
type Reader struct {
	// View shows what the user may see. Items and collections are read by the
	// methods of Reader, which also show them as the user sees them.
	*store.View

	User  *User
	Rules *caltime.Zones
	Now   time.Time

	whole    *store.View       // as the owner sees it
	rights   map[string]Rights // by collection, nil for the owner
	began    map[string]int64  // since when they have the right to read, by the number of a change
	access   string            // names the rights, empty for the owner
	delegate bool
	settings map[string]Object // of the user, by collection
}

func (s *Service) reader(ctx context.Context, u *User, v *store.View) (Reader, error) {
	z, err := s.zonesFrom(ctx, v.ZoneRules, v.Zones)

	r := Reader{View: v, whole: v, User: u, Rules: z, Now: s.Now().UTC()}
	if err == nil {
		err = r.admit(ctx)
	}

	return r, err
}

// Read calls f with the account of the user.
func (s *Service) Read(ctx context.Context, u *User, f func(*Reader) error) error {
	return s.Store.View(ctx, u.Tenant.Name, u.Account, func(v *store.View) error {
		r, err := s.reader(ctx, u, v)
		if err != nil {
			return err
		}

		return f(&r)
	})
}

// Writer changes an account for a user.
type Writer struct {
	Reader

	c      *store.Change
	stored int64 // bytes of files that came with items
	// files came with items that are not stored yet.
	files map[string]*store.File
	// taken are files that were waiting until now.
	taken  []string
	sent   bool    // news for other accounts
	mailed bool    // mails to be sent
	quiet  bool    // no news about events and shares
	from   *sender // whose mail makes the change, nil for the user

	// General lets the user share with everybody.
	General bool
	// Sending says that the server sends the messages that changes of events
	// need, and does the other work of an organizer, for programs that expect
	// that (RFC 6638).
	Sending *itip.Wish
	// Unaware says that a program may not know the last answers of others, so
	// that they stay.
	Unaware bool
}

// Write calls f with the account of the user and keeps the changes unless f
// returns an error.
func (s *Service) Write(ctx context.Context, u *User, f func(*Writer) error) error {
	return s.write(ctx, []*User{u}, func(all []*Writer) error { return f(all[0]) })
}

// WriteBoth is Write for a user in two accounts. The changes count together or
// not at all.
func (s *Service) WriteBoth(ctx context.Context, a, b *User, f func(a, b *Writer) error) error {
	return s.write(ctx, []*User{a, b}, func(all []*Writer) error { return f(all[0], all[1]) })
}

func (s *Service) write(ctx context.Context, users []*User, f func([]*Writer) error) error {
	var (
		ids = make([]int64, len(users))
		all = make([]*Writer, len(users))
	)

	for i, u := range users {
		ids[i] = u.Account
	}

	err := s.Store.ChangeAll(ctx, users[0].Tenant.Name, ids, func(changes []*store.Change) error {
		for i, c := range changes {
			r, err := s.reader(ctx, users[i], &c.View)
			if err != nil {
				return err
			}

			// Nobody hears of each change in a calendar that lies elsewhere.
			all[i] = &Writer{Reader: r, c: c, files: map[string]*store.File{}, quiet: c.Kind == store.Subscribed}
		}

		return f(all)
	})
	if err != nil {
		return err
	}

	if s.Sent != nil && slices.ContainsFunc(all, func(w *Writer) bool { return w.sent }) {
		s.Sent()
	}

	if s.Mailed != nil && slices.ContainsFunc(all, func(w *Writer) bool { return w.mailed }) {
		s.Mailed(users[0].Tenant.Name)
	}

	return nil
}

// Location returns the time zone for events without one: that of the calendars
// they lie in if all have the same, that of the owner, or that of the tenant.
func (r *Reader) Location(in []*store.Collection) *time.Location {
	name := ""

	for i, c := range in {
		own := jsobj.Text(c.Data, "timeZone")
		if i > 0 && own != name {
			name = ""

			break
		}

		name = own
	}

	for _, n := range []string{name, r.TimeZone, r.User.Tenant.TimeZone} {
		if loc, ok := r.Rules.Get(n); ok && n != "" {
			return loc
		}
	}

	return time.UTC
}

// Prefer lists the zones to prefer for foreign rules in a calendar.
func (r *Reader) Prefer(c *store.Collection) []string {
	var all []string

	for _, n := range []string{jsobj.Text(c.Data, "timeZone"), r.TimeZone, r.User.Tenant.TimeZone} {
		if n != "" {
			all = append(all, n)
		}
	}

	return all
}
