// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// The address book of the organization lies in an account that belongs to
// nobody. Its contacts are the people whom the login server knows, everybody
// can read it, and only the server writes it.

// directorySubject is the subject of that account.
const directorySubject = orgID + "contacts"

// directoryStep is how many contacts one transaction writes.
const directoryStep = 200

// Contact is what the login server says about a person.
type Contact struct {
	Subject, Account, Name          string
	Given, Surname                  string
	Mails, Phones, Mobiles          []string
	Organization, Department, Title string
}

// card is the contact as a JSContact object. Its uid stays as long as the person
// has the same stable identifier, and does not tell it.
func (p *Contact) card(tenant string) Object {
	sum := sha256.Sum256([]byte("directory\x00" + tenant + "\x00" + p.Subject))
	sum[6], sum[8] = sum[6]&0x0f|0x80, sum[8]&0x3f|0x80 // a UUID of version 8 (RFC 9562)

	name := Object{"full": p.Name}
	if p.Name == "" {
		name["full"] = p.Account
	}

	if p.Given != "" && p.Surname != "" {
		name["isOrdered"] = true
		name["components"] = []any{Object{"kind": "given", "value": p.Given}, Object{"kind": "separator", "value": " "}, Object{"kind": "surname", "value": p.Surname}}
	}

	o := Object{"@type": "Card", "version": "1.0", "kind": "individual", "uid": fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16]), "name": name}

	several := func(property, letter string, values []string, make func(v string) Object) {
		all, _ := o[property].(Object)
		if all == nil {
			all = Object{}
		}

		for i, v := range values {
			one := make(v)
			one["contexts"] = Object{"work": true}
			all[fmt.Sprint(letter, i+1)] = one
		}

		if len(all) > 0 {
			o[property] = all
		}
	}

	several("emails", "m", p.Mails, func(v string) Object { return Object{"address": v} })
	several("phones", "p", p.Phones, func(v string) Object { return Object{"number": v, "features": Object{"voice": true}} })
	several("phones", "c", p.Mobiles, func(v string) Object { return Object{"number": v, "features": Object{"mobile": true}} })

	if p.Organization != "" || p.Department != "" {
		organization := Object{}
		if p.Organization != "" {
			organization["name"] = p.Organization
		}

		if p.Department != "" {
			organization["units"] = []any{Object{"name": p.Department}}
		}

		o["organizations"] = Object{"o": organization}
	}

	if p.Title != "" {
		o["titles"] = Object{"t": Object{"name": p.Title}}
	}

	return o
}

// Changed counts what became different in an address book.
type Changed struct{ Written, Removed, Refused int }

// PutDirectory makes the address book of the organization have these people and
// no others.
func (s *Service) PutDirectory(ctx context.Context, t *Tenant, name string, people []Contact) (n Changed, err error) {
	if len(people) == 0 {
		return n, errors.New("an organization without anybody") // more likely an error elsewhere
	}

	a, err := s.Store.PutPlace(ctx, t.Name, &store.Account{Person: store.Person{Subject: directorySubject, Name: name, Display: name}, Kind: store.Directory})
	if err != nil {
		return n, err
	}

	if err := s.Store.PutPrincipals(ctx, t.Name, Everybody, store.Principal{ID: a.PrincipalID(), Name: a.Name, Display: a.Display}); err != nil {
		return n, err
	}

	u := ownerOf(t, a)
	book := ""

	if err := s.Write(ctx, u, func(w *Writer) (err error) {
		book, err = w.directoryBook(ctx, name)

		return err
	}); err != nil {
		return n, err
	}

	names := make([]string, len(people))
	for i := range people {
		names[i] = people[i].Account
	}

	p, err := s.reach(ctx, t, names...)
	if err != nil {
		return n, err
	}

	cards := map[string]Object{}

	for i := range people {
		if !p.whole(people[i].Account) {
			continue // the rules do not show them to everybody
		}

		c := people[i].card(t.Name)
		cards[jsobj.Text(c, "uid")] = c
	}

	for uids := range slices.Chunk(jsobj.SortedKeys(cards), directoryStep) {
		if err := s.Write(ctx, u, func(w *Writer) error { return w.putCards(ctx, uids, cards, book, &n) }); err != nil {
			return n, err
		}
	}

	var gone []string

	if err := s.Read(ctx, u, func(r *Reader) error {
		return r.Each(ctx, store.Contact, store.Range{}, func(i *store.Item) error {
			if cards[i.UID] == nil {
				gone = append(gone, i.UID)
			}

			return nil
		})
	}); err != nil {
		return n, err
	}

	for uids := range slices.Chunk(gone, directoryStep) {
		if err := s.Write(ctx, u, func(w *Writer) error { return w.dropCards(ctx, uids, &n) }); err != nil {
			return n, err
		}
	}

	return n, nil
}

// directoryBook finds or creates the only address book of the account.
func (w *Writer) directoryBook(ctx context.Context, name string) (string, error) {
	all, err := w.Collections(ctx, store.AddressBook)
	if err != nil {
		return "", err
	}

	if len(all) == 0 {
		c, err := w.AddCollection(ctx, store.AddressBook, "default", Object{"name": name})
		if err != nil {
			return "", err
		}

		w.General = true

		return c.ID, w.Share(ctx, c, map[string]Rights{store.Everybody: MayReadItems})
	}

	c := all[0]
	if c.Data["name"] == name {
		return c.ID, nil
	}

	data := jsobj.Clone(c.Data)
	data["name"] = name
	_, err = w.UpdateCollection(ctx, c, data)

	return c.ID, err
}

func (w *Writer) putCards(ctx context.Context, uids []string, cards map[string]Object, book string, n *Changed) error {
	have, err := w.whole.ItemsWith(ctx, store.Contact, uids...)
	if err != nil {
		return err
	}

	var drafts []*Draft

	for _, uid := range uids {
		d := &Draft{New: &store.Item{In: []string{book}, Data: cards[uid]}}

		if i := slices.IndexFunc(have, func(o *store.Item) bool { return o.UID == uid }); i >= 0 {
			if jsobj.Equal(have[i].Data, cards[uid]) {
				continue
			}

			next := *have[i]
			next.Data = cards[uid]
			d = &Draft{Old: have[i], New: &next}
		}

		drafts = append(drafts, d)
	}

	return w.applyCards(ctx, drafts, &n.Written, &n.Refused)
}

func (w *Writer) dropCards(ctx context.Context, uids []string, n *Changed) error {
	have, err := w.whole.ItemsWith(ctx, store.Contact, uids...)
	if err != nil {
		return err
	}

	drafts := make([]*Draft, len(have))
	for i, o := range have {
		drafts[i] = &Draft{Old: o}
	}

	return w.applyCards(ctx, drafts, &n.Removed, &n.Refused)
}

func (w *Writer) applyCards(ctx context.Context, drafts []*Draft, done, refused *int) error {
	if len(drafts) == 0 {
		return nil
	}

	if err := w.Apply(ctx, store.Contact, drafts); err != nil {
		return err
	}

	for _, d := range drafts {
		if d.Err != nil {
			*refused++
		} else {
			*done++
		}
	}

	return nil
}

// DirectoryAlone does something with the address book of the organization that
// only one instance may do at a time.
func (s *Service) DirectoryAlone(ctx context.Context, t *Tenant, f func() error) error {
	_, err := s.Store.Alone(ctx, t.Name, directorySubject, f)

	return err
}

// DirectoryDue reports whether this server has to renew the address book of the
// organization now. Several servers take turns.
func (s *Service) DirectoryDue(ctx context.Context, t *Tenant, every time.Duration) (bool, error) {
	return s.Store.ClaimPlace(ctx, t.Name, directorySubject, every)
}

// DirectoryFailed lets a server try again in a while.
func (s *Service) DirectoryFailed(ctx context.Context, t *Tenant, every, in time.Duration) error {
	return s.Store.ReturnPlace(ctx, t.Name, directorySubject, every, min(every, in))
}

// RemoveDirectory deletes the address book of the organization if there is one.
func (s *Service) RemoveDirectory(ctx context.Context, t *Tenant) error {
	a, err := s.Store.Find(ctx, t.Name, directorySubject)
	if errors.Is(err, store.ErrNotFound) || err == nil && a.Kind != store.Directory {
		return nil
	} else if err != nil {
		return err
	}

	return s.Store.DeleteAccount(ctx, a)
}
