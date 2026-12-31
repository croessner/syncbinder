// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/icalconv"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/vcardconv"
)

// Files reads and writes whole collections as files.
type Files struct {
	Service *groupware.Service
	ProdID  string
}

const maxProperties = 10_000_000

// ErrFile is a file that cannot be read at all.
var ErrFile = errors.New("the file cannot be read")

func (f Files) format(k store.Kind) format {
	if k != store.AddressBook {
		return calendars{f.ProdID}
	}

	return contacts{f.ProdID}
}

// Export writes everything in a collection as one file.
func (f Files) Export(ctx context.Context, r *groupware.Reader, c *store.Collection) (text, mediaType string, err error) {
	items, err := r.ItemsIn(ctx, c.Kind.Of(), store.Range{Collections: []string{c.ID}})
	if err != nil {
		return "", "", err
	}

	if c.Kind != store.AddressBook {
		events, err := embed(ctx, r, items)
		if err != nil {
			return "", "", err
		}

		text, err = calendars{f.ProdID}.converter(r, c).Write(events...)

		return text, calendarType, err
	}

	var b strings.Builder

	for _, i := range items {
		data, err := r.Embed(ctx, i.Data)
		if err != nil {
			return "", "", err
		}

		b.WriteString(contacts{f.ProdID}.converter(ctx, r).Write(data, vcardconv.V4))
	}

	return b.String(), cardType, nil
}

// Report says what became of the objects in a file.
type Report struct {
	Added     int       `json:"added"`
	Replaced  int       `json:"replaced"`
	Unchanged int       `json:"unchanged"` // there already, and not to be replaced
	Refused   []Refused `json:"refused"`
}

// Refused is an object that was not taken.
type Refused struct {
	UID    string `json:"uid"`
	Reason string `json:"reason"`
}

// piece is what a file says about one UID.
type piece struct{ uid, text string }

// pieces takes a file apart. Its size was checked when it was read.
func pieces(k store.Kind, text string) ([]piece, error) {
	all, err := contentline.Parse(strings.TrimPrefix(text, "\ufeff"), contentline.Limits{Bytes: len(text), Properties: maxProperties, Depth: 4})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFile, err)
	}

	var found []piece

	for _, c := range all {
		switch {
		case k == store.AddressBook && c.Name == "VCARD":
			identify(c)

			found = append(found, piece{contentline.Unescape(c.Value("UID")), c.String()})
		case k != store.AddressBook && c.Name == "VCALENDAR":
			found = append(found, events(c)...)
		default:
			return nil, fmt.Errorf("%w: it has a %s", ErrFile, c.Name)
		}
	}

	return found, nil
}

// identify gives an object without a UID one that depends on nothing but its
// text, so that reading the file again finds it. Some programs write none.
func identify(c *contentline.Component) {
	if c.Value("UID") != "" {
		return
	}

	c.Properties = slices.DeleteFunc(c.Properties, func(p contentline.Property) bool { return p.Name == "UID" })
	sum := sha256.Sum256([]byte(c.String()))
	sum[6], sum[8] = sum[6]&0x0f|0x80, sum[8]&0x3f|0x80 // a UUID of version 8
	c.Add("UID", fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16]))
}

func events(cal *contentline.Component) (found []piece) {
	var (
		zones []*contentline.Component
		uids  []string
		byUID = map[string][]*contentline.Component{}
	)

	for _, c := range cal.Components {
		if c.Name == "VEVENT" || c.Name == "VTODO" {
			identify(c)
		}

		uid := c.Value("UID")

		switch {
		case c.Name == "VTIMEZONE":
			zones = append(zones, c)

			continue
		case strings.HasPrefix(c.Name, "X-"):
			continue
		case byUID[uid] == nil:
			uids = append(uids, uid)
		}

		byUID[uid] = append(byUID[uid], c)
	}

	head := slices.DeleteFunc(slices.Clone(cal.Properties), func(p contentline.Property) bool { return p.Name == "METHOD" })

	for _, uid := range uids {
		one := contentline.Component{Name: cal.Name, Properties: head, Components: slices.Concat(zones, byUID[uid])}
		found = append(found, piece{contentline.Unescape(uid), one.String()})
	}

	return found
}

// atOnce is how many objects one transaction takes.
const atOnce = 100

// Import adds what stands in a file to a collection. What is there already
// stays as it is unless replace is set.
func (f Files) Import(ctx context.Context, u *groupware.User, k store.Kind, collection, text string, replace bool) (*Report, error) {
	all, err := pieces(k, text)
	if err != nil {
		return nil, err
	}

	return f.importAll(ctx, u, k, collection, all, replace)
}

func (f Files) importAll(ctx context.Context, u *groupware.User, k store.Kind, collection string, all []piece, replace bool) (*Report, error) {
	total := &Report{Refused: []Refused{}}

	for some := range slices.Chunk(all, atOnce) {
		n, err := f.importSome(ctx, u, k, collection, some, replace)
		if !errors.Is(err, errRefused) {
			if err != nil {
				return total, err
			}

			total.add(n)

			continue
		}

		// One of them was refused, perhaps halfway, so each is tried alone.
		for _, one := range some {
			n, err := f.importSome(ctx, u, k, collection, []piece{one}, replace)

			switch {
			case errors.Is(err, errRefused):
				total.Refused = append(total.Refused, Refused{one.uid, strings.TrimPrefix(err.Error(), errRefused.Error()+": ")})
			case err != nil:
				return total, err
			default:
				total.add(n)
			}
		}
	}

	return total, nil
}

func (r *Report) add(n *Report) {
	r.Added += n.Added
	r.Replaced += n.Replaced
	r.Unchanged += n.Unchanged
}

var errRefused = errors.New("refused")

// concernsObject reports whether an error is about the object alone.
func concernsObject(err error) bool {
	var (
		r    *groupware.Refusal
		zone *icalconv.ZoneError
	)

	return errors.As(err, &r) || errors.As(err, &zone) || slices.ContainsFunc(
		[]error{icalconv.ErrInvalid, icalconv.ErrResource, icalconv.ErrComponent, vcardconv.ErrInvalid, vcardconv.ErrResource, vcardconv.ErrVersion, groupware.ErrOtherContents, contentline.ErrSyntax, contentline.ErrTooLarge},
		func(e error) bool { return errors.Is(err, e) })
}

func (f Files) importSome(ctx context.Context, u *groupware.User, k store.Kind, collection string, some []piece, replace bool) (*Report, error) {
	n := &Report{}

	return n, f.Service.Write(ctx, u, func(w *groupware.Writer) error {
		all, err := w.Collections(ctx, k)
		if err != nil {
			return err
		}

		at := slices.IndexFunc(all, func(c *store.Collection) bool { return c.ID == collection })
		if at < 0 {
			return store.ErrNotFound
		}

		for _, p := range some {
			if err := f.importOne(ctx, w, all[at], p.text, replace, n); err != nil {
				if concernsObject(err) {
					return fmt.Errorf("%w: %w", errRefused, err)
				}

				return err
			}
		}

		return nil
	})
}

func (f Files) importOne(ctx context.Context, w *groupware.Writer, c *store.Collection, text string, replace bool, n *Report) error {
	uid, convert, err := f.format(c.Kind).read(ctx, w, c, text)
	if err != nil {
		return err
	}

	known, err := w.EntriesWith(ctx, c.Kind, uid)
	if err != nil {
		return err
	}

	name, count := "", &n.Added

	if at := slices.IndexFunc(known, func(e *store.Entry) bool { return e.Collection == c.ID }); at >= 0 {
		if !replace {
			n.Unchanged++

			return nil
		}

		name, count = known[at].Name, &n.Replaced
	} else if name, err = w.FreeName(ctx, c, uid); err != nil {
		return err
	}

	if _, err := w.PutResource(ctx, c, name, uid, func(*store.Entry) error { return nil }, convert); err != nil {
		return err
	}

	*count++

	return nil
}
