// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/mail"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/icalconv"
	"github.com/croessner/syncbinder/internal/imip"
	"github.com/croessner/syncbinder/internal/itip"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// Mailing is how a tenant sends messages about events.
type Mailing struct {
	Language string
	ProdID   string
	PerDay   int64 // that one account may send
}

const (
	// maxAttached bounds the files in one mail, allAttached those in all mails
	// of one change. The others are left out.
	maxAttached = 1 << 20
	allAttached = 20 << 20
)

// message is a mail that a draft needs.
type message struct {
	itip.Message

	origin, recipient string // mail addresses
	inside            int64  // the account that gets it without a mail
}

func (w *Writer) side() *itip.Side {
	s := &itip.Side{Rules: w.Rules, Now: w.Now, Own: w.OwnerAddresses()}

	if own := w.User.Addresses(); !w.IsOwner() && len(own) > 0 {
		s.SentBy, _ = imip.AddressOf(own[0])
	}

	return s
}

// prepare finds the messages that a draft needs, before anything is written. It
// refuses the draft if somebody has no address that a message reaches, unless
// the program wants to know that afterwards.
func (b *batch) prepare(ctx context.Context, d *Draft) error {
	if d.Send == nil || b.kind != store.Event || b.w.over(d.Old, d.New) {
		return nil
	}

	wish := *d.Send
	wish.Without = append(slices.Clone(wish.Without), append(managed(d.Old), managed(d.New)...)...)

	all, err := b.w.side().Messages(dataOf(d.Old), dataOf(d.New), wish)
	if err != nil {
		return refused(err)
	}

	// Who loses an event learns the number of this version, so it has to be one.
	if d.Old != nil && d.New != nil && slices.ContainsFunc(all, func(m itip.Message) bool { return m.Method == itip.Cancel }) {
		d.New.Data = jsobj.Clone(d.New.Data)
		d.New.Data["sequence"] = itip.Number(d.Old.Data, d.New.Data)

		if all, err = b.w.side().Messages(d.Old.Data, d.New.Data, wish); err != nil {
			return refused(err)
		}
	}

	// That somebody else answered is no reason for a mail to everybody.
	all = slices.DeleteFunc(all, func(m itip.Message) bool { return m.Quiet })
	if len(all) == 0 {
		return nil
	}

	return b.address(ctx, d, all)
}

func dataOf(i *store.Item) Object {
	if i == nil {
		return nil
	}

	return i.Data
}

// address finds out where the messages of a draft go.
func (b *batch) address(ctx context.Context, d *Draft, all []itip.Message) error {
	mailing, own := b.w.User.Tenant.Mail, ""
	if at := b.w.OwnerAddresses(); len(at) > 0 {
		own, _ = imip.AddressOf(at[0])
	}

	rooms, err := b.rooms(ctx, all)
	if err != nil {
		return err
	}

	outside := int64(0)

	for _, m := range all {
		to, err := imip.AddressOf(m.To)

		switch {
		case err == nil && mailing != nil && own != "":
			one := message{Message: m, origin: own, recipient: to, inside: rooms[strings.ToLower(to)]}
			if d.mails = append(d.mails, one); one.inside == 0 {
				outside++
			}
		case d.SendAll:
			return &Refusal{Kind: ErrNoMessage, Text: m.To}
		}
	}

	if outside > 0 {
		if b.posted += outside; b.posted > mailing.PerDay {
			b.posted -= outside

			return &Refusal{Kind: ErrTooMany, Text: "too many messages to participants in one day"}
		}
	}

	return nil
}

// rooms returns the accounts of the rooms that messages go to, by address.
func (b *batch) rooms(ctx context.Context, all []itip.Message) (map[string]int64, error) {
	var names []string

	for _, m := range all {
		if to, err := imip.AddressOf(m.To); err == nil {
			names = append(names, to)
		}
	}

	return b.w.whole.Bookable(ctx, names)
}

// over reports whether all versions of an event have ended. Nobody is told of
// them any more.
func (w *Writer) over(versions ...*store.Item) bool { return !slices.ContainsFunc(versions, w.lasts) }

// lasts reports whether an event has not ended yet. Its stored end is only near
// the real one.
func (w *Writer) lasts(i *store.Item) bool {
	if i == nil || !i.Ends.IsZero() && !i.Ends.After(w.Now) {
		return false
	}

	s, err := jscal.Open(i.Data, w.Rules, w.Location(nil))
	if err != nil {
		return true
	}

	lasts := false

	err = s.Each(w.Now, time.Time{}, func(o jscal.Occurrence) bool {
		lasts = o.End.After(w.Now) || o.Start.After(w.Now)

		return !lasts
	})

	return lasts || err != nil
}

// post stores the messages of the drafts that were written.
func (b *batch) post(ctx context.Context, drafts []*Draft) error {
	number := 0

	for _, d := range drafts {
		if d.Err == nil {
			number += len(d.mails)
		}
	}

	if number == 0 {
		return nil
	}

	p := &postman{w: b.w, room: min(maxAttached, allAttached/number)}

	for _, d := range drafts {
		for _, m := range d.mails {
			if d.Err != nil {
				break
			}

			if err := p.post(ctx, m); err != nil {
				return err
			}
		}
	}

	b.w.mailed = true

	return nil
}

// postman writes the mails of one change.
type postman struct {
	w    *Writer
	room int // for the files of one mail
}

func (p *postman) post(ctx context.Context, m message) error {
	w := p.w
	t := w.User.Tenant

	events := make([]Object, 0, len(m.Events))

	left := p.room
	if m.inside != 0 {
		left = 0 // a room reads no files
	}

	for _, e := range m.Events {
		o, err := w.enclose(ctx, e, &left)
		if err != nil {
			return err
		}

		events = append(events, o)
	}

	m.Events = events
	id := rand.Text()
	domain := m.origin[strings.LastIndexByte(m.origin, '@')+1:]

	c := &icalconv.Converter{Zones: w.Rules, Now: func() time.Time { return w.Now }, ProdID: t.Mail.ProdID}

	calendar, err := c.WriteMessage(m.Method, m.Events...)
	if err != nil {
		return err
	}

	if m.inside != 0 {
		return w.c.Post(ctx, &store.Mail{
			ID: id, Sender: w.Name, Origin: m.origin, Recipient: m.recipient, UID: jsobj.Text(m.Events[0], "uid"), Method: m.Method, Content: []byte(calendar), Inside: m.inside,
		})
	}

	content, err := imip.Write(w.Rules, imip.Mail{
		ID: id + "@" + domain, From: mail.Address{Name: w.Display, Address: m.origin}, To: mail.Address{Name: nameOf(m.Events[0], m.To), Address: m.recipient},
		Date: w.Now, Language: t.Mail.Language, Message: m.Message, Calendar: calendar,
	})
	if err != nil {
		return err
	}

	sum := Digest(calendar)

	return w.c.Post(ctx, &store.Mail{
		ID: id, Sender: w.Name, Origin: m.origin, Recipient: m.recipient, UID: jsobj.Text(m.Events[0], "uid"), Method: m.Method, Calendar: sum, Content: content,
	})
}

// Digest is that of the calendar data of a mail. Servers on the way may change
// the ends of the lines, so they do not count.
func Digest(calendar string) []byte {
	sum := sha256.Sum256([]byte(strings.TrimRight(strings.ReplaceAll(calendar, "\r\n", "\n"), "\n")))

	return sum[:]
}

func nameOf(e Object, calendarAddress string) string {
	name := ""

	itip.People(e, func(p Object) {
		if itip.Same(jsobj.Text(p, "calendarAddress"), calendarAddress) && name == "" {
			name = jsobj.Text(p, "name")
		}
	})

	return name
}

// enclose returns an event with its files in it as far as there is room. The
// others are left out.
func (w *Writer) enclose(ctx context.Context, e Object, left *int) (Object, error) {
	if len(Files(e)) == 0 {
		return e, nil
	}

	e = jsobj.Clone(e)

	for _, p := range places(e) {
		id := jsobj.Text(p.at, "blobId")
		if id == "" {
			continue
		}

		delete(p.at, "blobId")

		if p.at[p.uri] != nil {
			continue
		}

		f, err := w.File(ctx, id)
		if err != nil {
			return nil, err
		}

		if len(f.Data) > *left {
			delete(p.in, p.key)

			continue
		}

		*left -= len(f.Data)
		p.at[p.uri] = "data:" + f.Type + ";base64," + base64.StdEncoding.EncodeToString(f.Data)
	}

	return e, nil
}

// Noted makes the programs read an event again, because it became known what
// happened to a message about it.
func (s *Service) Noted(ctx context.Context, tenant string, m *store.Mail) error {
	return s.Store.Change(ctx, tenant, m.Account, func(c *store.Change) error {
		all, err := c.EntriesWith(ctx, store.Calendar, m.UID)
		if err != nil {
			return err
		}

		for _, e := range all {
			e.Minor = true
			if err := c.PutEntry(ctx, store.Event, e, e.Secret()); err != nil {
				return err
			}
		}

		return nil
	})
}
