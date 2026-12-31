// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package admin is the administration of an installation: an HTTP API that
// docs/api/admin-v1.yaml describes, and its reading part as an MCP server.
package admin

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/croessner/syncbinder/internal/buildinfo"
	"github.com/croessner/syncbinder/internal/davserver"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// Admin does what the administration can do.
type Admin struct {
	Service *groupware.Service
	Tenants []*groupware.Tenant
	Files   davserver.Files
	Log     *slog.Logger
	Started time.Time
}

// problem is an error that the caller is told.
type problem struct {
	Status int    `json:"-"`
	Code   string `json:"code"`
	Text   string `json:"message"`
}

func (p *problem) Error() string { return p.Code + ": " + p.Text }

func missing(what string) error { return &problem{404, "not_found", "there is no such " + what} }

func wrong(text string) error { return &problem{400, "invalid", text} }

// Status is the state of the instance that answers and of the database.
type Status struct {
	Version   string    `json:"version"`
	Started   time.Time `json:"started"`
	Schema    int       `json:"schema"`
	Database  Database  `json:"database"`
	TimeZones TimeZones `json:"time_zones"`
}

// Database is the state of the connections of this instance.
type Database struct {
	Connections int `json:"connections"`
	InUse       int `json:"in_use"`
	Most        int `json:"most"`
}

// TimeZones is the state of the time zone rules.
type TimeZones struct {
	Active string   `json:"active"`
	Known  []string `json:"known"`
	Behind int64    `json:"accounts_behind"`
}

// Status returns the state.
func (a *Admin) Status(ctx context.Context) (*Status, error) {
	v, err := a.Service.Store.Version(ctx)
	if err != nil {
		return nil, err
	}

	z, err := a.Zones(ctx)
	if err != nil {
		return nil, err
	}

	p := a.Service.Store.Pool()

	return &Status{
		Version: buildinfo.Effective(), Started: a.Started.UTC().Truncate(time.Second), Schema: v,
		Database:  Database{int(p.TotalConns()), int(p.AcquiredConns()), int(p.MaxConns())},
		TimeZones: *z,
	}, nil
}

// Zones returns the state of the time zone rules.
func (a *Admin) Zones(ctx context.Context) (*TimeZones, error) {
	active, known, behind, err := a.Service.Store.ZoneVersions(ctx)

	return &TimeZones{active, known, behind}, err
}

// Tenant is an organization as the administration shows it.
type Tenant struct {
	Name     string `json:"name"`
	TimeZone string `json:"time_zone"`
	Limits   Limits `json:"limits"`
}

// Limits are those of each account.
type Limits struct {
	ItemBytes   int   `json:"item_bytes"`
	FileBytes   int   `json:"file_bytes"`
	Items       int64 `json:"items"`
	Bytes       int64 `json:"bytes"`
	Collections int   `json:"collections"`
}

// List is a page of a list. Next is where the next page begins.
type List[T any] struct {
	Items []T    `json:"items"`
	Next  string `json:"next,omitzero"`
}

// ListTenants returns all tenants.
func (a *Admin) ListTenants() *List[Tenant] {
	out := &List[Tenant]{Items: []Tenant{}}

	for _, t := range a.Tenants {
		l := t.Limits
		out.Items = append(out.Items, Tenant{t.Name, t.TimeZone, Limits{l.ItemBytes, l.FileBytes, l.Items, l.Bytes, l.Collections}})
	}

	return out
}

func (a *Admin) tenant(name string) (*groupware.Tenant, error) {
	i := slices.IndexFunc(a.Tenants, func(t *groupware.Tenant) bool { return t.Name == name })
	if i < 0 {
		return nil, missing("tenant")
	}

	return a.Tenants[i], nil
}

// Account is a person, or a room or another thing that has an account.
type Account struct {
	Subject     string    `json:"subject"`
	Attribute   string    `json:"attribute"`
	Name        string    `json:"name"`
	Kind        string    `json:"kind"`
	DisplayName string    `json:"display_name,omitzero"`
	Description string    `json:"description,omitzero"`
	TimeZone    string    `json:"time_zone,omitzero"`
	Invitations string    `json:"invitations,omitzero"` // of a person
	Created     time.Time `json:"created"`
	Seen        time.Time `json:"seen"`
}

const person = "person"

// What happens to invitations of a person that arrive by mail.
const (
	enter  = "enter"
	ignore = "ignore"
)

var accountKinds = map[store.AccountKind]string{store.Human: person, store.Room: "room", store.Equipment: "equipment", store.Directory: "directory", store.Subscribed: "subscription"}

func showAccount(a *store.Account) Account {
	invitations := ""
	if a.Kind == store.Human {
		invitations = map[bool]string{true: enter, false: ignore}[a.Enter]
	}

	return Account{a.Subject, a.Attribute, a.Name, accountKinds[a.Kind], a.Display, a.About, a.TimeZone, invitations, a.Created.UTC().Truncate(time.Second), a.Seen.UTC().Truncate(time.Second)}
}

const mostAccounts = 1000

// ListAccounts returns the accounts of a tenant that follow after, by subject.
func (a *Admin) ListAccounts(ctx context.Context, tenant, after string, limit int) (*List[Account], error) {
	t, err := a.tenant(tenant)
	if err != nil {
		return nil, err
	}

	if limit < 1 || limit > mostAccounts {
		return nil, wrong("limit is a number from 1 to 1000")
	}

	found, err := a.Service.Store.Accounts(ctx, t.Name, after, limit+1)
	if err != nil {
		return nil, err
	}

	out := &List[Account]{Items: []Account{}}

	if len(found) > limit {
		found = found[:limit]
		out.Next = found[limit-1].Subject
	}

	for _, one := range found {
		out.Items = append(out.Items, showAccount(one))
	}

	return out, nil
}

// user acts for a person.
func (a *Admin) user(ctx context.Context, tenant, subject string) (*groupware.User, *store.Account, error) {
	t, err := a.tenant(tenant)
	if err != nil {
		return nil, nil, err
	}

	found, err := a.Service.Store.Find(ctx, t.Name, subject)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, missing("account")
	} else if err != nil {
		return nil, nil, err
	}

	return &groupware.User{
		Tenant: t, Subject: found.Subject, Attribute: found.Attribute, Name: found.Name, Account: found.ID, Calendars: true, Tasks: true, Contacts: true,
	}, found, nil
}

// AccountDetails is a person with what they hold.
type AccountDetails struct {
	Account

	Usage       Usage        `json:"usage"`
	Collections []Collection `json:"collections"`
}

// Usage is what an account holds.
type Usage struct {
	Items     int64 `json:"items"`
	ItemBytes int64 `json:"item_bytes"`
	Files     int64 `json:"files"`
	FileBytes int64 `json:"file_bytes"`
}

// Collection is a calendar, a task list or an address book.
type Collection struct {
	ID        string           `json:"id"`
	Kind      string           `json:"kind"`
	Path      string           `json:"path"` // the last part of its address for CalDAV or CardDAV
	Default   bool             `json:"default"`
	Resources int              `json:"resources"`
	Settings  groupware.Object `json:"settings"`
}

var kinds = map[string]store.Kind{"calendar": store.Calendar, "tasklist": store.TaskList, "addressbook": store.AddressBook}

func kindName(k store.Kind) string {
	for name, is := range kinds {
		if is == k {
			return name
		}
	}

	return ""
}

func showCollection(ctx context.Context, r *groupware.Reader, c *store.Collection) (Collection, error) {
	entries, err := r.Entries(ctx, c.ID, nil)

	settings := jsobj.Clone(c.Data)
	delete(settings, "isDefault")
	delete(settings, groupware.DAVProperties)

	return Collection{c.ID, kindName(c.Kind), c.Name, groupware.IsDefault(c), len(entries), settings}, err
}

// Account returns an account.
func (a *Admin) Account(ctx context.Context, tenant, subject string) (*AccountDetails, error) {
	u, found, err := a.user(ctx, tenant, subject)
	if err != nil {
		return nil, err
	}

	out := &AccountDetails{Account: showAccount(found), Collections: []Collection{}}

	return out, a.Service.Read(ctx, u, func(r *groupware.Reader) error {
		n, err := r.Usage(ctx)
		if err != nil {
			return err
		}

		out.Usage = Usage{n.Items, n.ItemBytes, n.Files, n.FileBytes}

		for _, k := range groupware.Collections {
			all, err := r.Collections(ctx, k)
			if err != nil {
				return err
			}

			for _, c := range all {
				one, err := showCollection(ctx, r, c)
				if err != nil {
					return err
				}

				out.Collections = append(out.Collections, one)
			}
		}

		return nil
	})
}

// NewAccount is what an account is created or changed with.
type NewAccount struct {
	Attribute   string  `json:"attribute"`
	Name        string  `json:"name"`
	TimeZone    *string `json:"time_zone"`
	Invitations string  `json:"invitations"`
}

// PutAccount creates an account before its first login, or changes its
// zone and what happens to its invitations.
func (a *Admin) PutAccount(ctx context.Context, tenant, subject string, n NewAccount) (*AccountDetails, error) {
	t, err := a.tenant(tenant)
	if err != nil {
		return nil, err
	}

	if n.Invitations != "" && n.Invitations != enter && n.Invitations != ignore {
		return nil, wrong("invitations is enter or ignore")
	}

	found, err := a.personFor(ctx, tenant, subject, n)
	if err != nil {
		return nil, err
	}

	u := &groupware.User{Tenant: t, Subject: subject, Attribute: found.Attribute, Name: found.Name, Calendars: true, Tasks: true, Contacts: true}
	if err := a.Service.Open(ctx, u, func(string) error { return nil }); err != nil {
		return nil, err
	}

	if n.TimeZone != nil {
		if err := a.setZone(ctx, u, *n.TimeZone); err != nil {
			return nil, err
		}
	}

	if n.Invitations != "" {
		if err := a.Service.EnterInvitations(ctx, u, n.Invitations == enter); err != nil {
			return nil, err
		}
	}

	return a.Account(ctx, tenant, subject)
}

// personFor returns the account that is there, or what a new one begins with.
func (a *Admin) personFor(ctx context.Context, tenant, subject string, n NewAccount) (*store.Account, error) {
	_, found, err := a.user(ctx, tenant, subject)

	var p *problem
	if errors.As(err, &p) {
		if n.Attribute == "" || n.Name == "" {
			return nil, wrong("a new account needs attribute and name")
		}

		found = &store.Account{Attribute: n.Attribute, Name: n.Name}
	} else if err != nil {
		return nil, err
	}

	if found.Kind != store.Human {
		return nil, wrong("the account belongs to no person; a room changes by its address")
	}

	if n.Attribute != "" && n.Attribute != found.Attribute || n.Name != "" && n.Name != found.Name {
		return nil, wrong("attribute and name of an account change by a login only")
	}

	return found, nil
}

func (a *Admin) setZone(ctx context.Context, u *groupware.User, name string) error {
	return a.Service.Write(ctx, u, func(w *groupware.Writer) error {
		if _, ok := w.Rules.Get(name); !ok && name != "" {
			return wrong("the time zone is not known")
		}

		w.TimeZone = name

		return nil
	})
}

// DeleteAccount deletes an account with everything in it, and what others gave
// to its person.
func (a *Admin) DeleteAccount(ctx context.Context, tenant, subject string) error {
	_, found, err := a.user(ctx, tenant, subject)
	if err != nil {
		return err
	}

	if err := a.Service.Store.Forsake(ctx, tenant, subject); err != nil {
		return err
	}

	return a.Service.Store.DeleteAccount(ctx, found)
}

// collection calls f with a collection within a change.
func (a *Admin) collection(ctx context.Context, tenant, subject, id string, f func(w *groupware.Writer, c *store.Collection) error) error {
	u, _, err := a.user(ctx, tenant, subject)
	if err != nil {
		return err
	}

	return a.Service.Write(ctx, u, func(w *groupware.Writer) error {
		c, err := find(ctx, &w.Reader, id)
		if err != nil {
			return err
		}

		return f(w, c)
	})
}

func find(ctx context.Context, r *groupware.Reader, id string) (*store.Collection, error) {
	for _, k := range kinds {
		all, err := r.Collections(ctx, k)
		if err != nil {
			return nil, err
		}

		for _, c := range all {
			if c.ID == id {
				return c, nil
			}
		}
	}

	return nil, missing("collection")
}

// NewCollection is what a collection is created or changed with. Settings are
// the properties of a Calendar or AddressBook in JMAP. A task list has some of
// those of a calendar.
type NewCollection struct {
	Kind     string           `json:"kind"`
	Path     string           `json:"path"`
	Default  bool             `json:"default"`
	Settings groupware.Object `json:"settings"`
}

// AddCollection creates a collection.
func (a *Admin) AddCollection(ctx context.Context, tenant, subject string, n NewCollection) (out Collection, err error) {
	k, ok := kinds[n.Kind]
	if !ok {
		return out, wrong("kind is calendar, tasklist or addressbook")
	}

	u, _, err := a.user(ctx, tenant, subject)
	if err != nil {
		return out, err
	}

	return out, a.Service.Write(ctx, u, func(w *groupware.Writer) error {
		if n.Settings == nil {
			n.Settings = groupware.Object{}
		}

		c, err := w.AddCollection(ctx, k, n.Path, n.Settings)
		if err != nil {
			return err
		}

		out, err = finish(ctx, w, c, n.Default)

		return err
	})
}

func finish(ctx context.Context, w *groupware.Writer, c *store.Collection, standard bool) (Collection, error) {
	if standard {
		if _, err := w.SetDefault(ctx, c.Kind, c.ID); err != nil {
			return Collection{}, err
		}

		c.Data["isDefault"] = true
	}

	return showCollection(ctx, &w.Reader, c)
}

// PatchCollection changes settings of a collection. A setting of null goes away.
func (a *Admin) PatchCollection(ctx context.Context, tenant, subject, id string, n NewCollection) (out Collection, err error) {
	if n.Kind != "" || n.Path != "" {
		return out, wrong("kind and path of a collection cannot change")
	}

	return out, a.collection(ctx, tenant, subject, id, func(w *groupware.Writer, c *store.Collection) error {
		data := jsobj.Clone(c.Data)

		for name, v := range n.Settings {
			if data[name] = v; v == nil {
				delete(data, name)
			}
		}

		if _, err := w.UpdateCollection(ctx, c, data); err != nil {
			return err
		}

		out, err = finish(ctx, w, c, n.Default)

		return err
	})
}

// DeleteCollection deletes a collection, with what is in it if contents is set.
func (a *Admin) DeleteCollection(ctx context.Context, tenant, subject, id string, contents bool) error {
	return a.collection(ctx, tenant, subject, id, func(w *groupware.Writer, c *store.Collection) error { return w.DeleteCollection(ctx, c, contents) })
}

// Export writes a collection as a file.
func (a *Admin) Export(ctx context.Context, tenant, subject, id string) (text, mediaType string, err error) {
	u, _, err := a.user(ctx, tenant, subject)
	if err != nil {
		return "", "", err
	}

	return text, mediaType, a.Service.Read(ctx, u, func(r *groupware.Reader) error {
		c, err := find(ctx, r, id)
		if err != nil {
			return err
		}

		text, mediaType, err = a.Files.Export(ctx, r, c)

		return err
	})
}

// Import adds the objects of a file to a collection.
func (a *Admin) Import(ctx context.Context, tenant, subject, id, text string, replace bool) (*davserver.Report, error) {
	u, _, err := a.user(ctx, tenant, subject)
	if err != nil {
		return nil, err
	}

	var k store.Kind

	if err := a.Service.Read(ctx, u, func(r *groupware.Reader) error {
		c, err := find(ctx, r, id)
		if err == nil {
			k = c.Kind
		}

		return err
	}); err != nil {
		return nil, err
	}

	return a.Files.Import(ctx, u, k, id, text, replace)
}
