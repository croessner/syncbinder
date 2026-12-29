// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/itip"
	"github.com/croessner/syncbinder/internal/jscal"
	"github.com/croessner/syncbinder/internal/jscard"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/jsschema"
	"github.com/croessner/syncbinder/internal/store"
)

// Draft is a change of an item that is wanted: its creation if Old is nil, its
// deletion if New is nil.
type Draft struct {
	Old, New *store.Item
	// Names are the names that new resources of DAV get, by collection.
	Names map[string]string
	// Send says what the program wants of the messages that the change of an
	// event needs. Without it there are none. With SendAll the change is refused
	// if somebody cannot get one.
	Send    *itip.Wish
	SendAll bool
	// Err says why the change was refused.
	Err error

	mails []message
}

// Leave is the draft that takes an item out of a collection.
func Leave(i *store.Item, collection string) *Draft {
	n := *i
	n.In = slices.DeleteFunc(slices.Clone(i.In), func(id string) bool { return id == collection })

	if len(n.In) == 0 {
		return &Draft{Old: i}
	}

	return &Draft{Old: i, New: &n}
}

func (d *Draft) changes() bool {
	return d.Old == nil || d.New == nil || d.New.Own != nil || !slices.Equal(d.Old.In, d.New.In) || !jsobj.Equal(d.Old.Data, d.New.Data)
}

// Apply does what the drafts want. A draft that breaks a rule gets an error and
// is left out; the others count. What drafts do to each other counts only
// after all of them. An error that is returned concerns all.
func (w *Writer) Apply(ctx context.Context, k store.Kind, drafts []*Draft) error {
	b := &batch{w: w, kind: k}

	if !w.IsOwner() {
		if err := b.permitted(ctx, drafts); err != nil {
			return err
		}
	}

	if err := b.apply(ctx, drafts); err != nil {
		return err
	}

	if err := b.notify(ctx, drafts); err != nil || w.IsOwner() {
		return err
	}

	for _, d := range drafts {
		if d.Err == nil && d.New != nil {
			own := d.New.Own
			if own == nil {
				own = b.own[d.New.ID]
			}

			d.New = w.asSeen(d.New, own)
		}
	}

	return nil
}

// apply does what the drafts of whole items want.
func (b *batch) apply(ctx context.Context, drafts []*Draft) error {
	w := b.w
	b.known, b.final, b.before = map[string]*store.Collection{}, map[string][]*store.Item{}, map[string][]*store.Item{}

	all, err := w.whole.Collections(ctx, b.kind-1)
	if err != nil {
		return err
	}

	for _, c := range all {
		b.known[c.ID] = c
	}

	if b.usage, err = w.Usage(ctx); err != nil {
		return err
	}

	if b.w.Sending != nil || slices.ContainsFunc(drafts, func(d *Draft) bool { return d.Send != nil }) {
		if b.posted, err = w.whole.Posted(ctx, 24*time.Hour); err != nil {
			return err
		}
	}

	for _, d := range drafts {
		if d.Err == nil {
			d.Err = b.organize(d)
		}

		if d.Err == nil {
			d.Err = b.check(ctx, d)
		}

		if d.Err == nil {
			d.Err = b.prepare(ctx, d)
		}

		if d.Err != nil && !isRefusal(d.Err) {
			return d.Err
		}
	}

	if err := b.arrange(ctx, drafts); err != nil {
		return err
	}

	if err := b.write(ctx, drafts); err != nil {
		return err
	}

	return b.post(ctx, drafts)
}

func isRefusal(err error) bool {
	var r *Refusal

	return errors.As(err, &r)
}

type batch struct {
	w      *Writer
	kind   store.Kind
	known  map[string]*store.Collection
	usage  store.Usage
	before map[string][]*store.Item // by UID
	final  map[string][]*store.Item
	own    map[string]Object // what the user set for themselves, by ID
	posted int64             // mails of the account in one day
}

// check completes the new item and checks it by itself.
func (b *batch) check(ctx context.Context, d *Draft) error {
	n := d.New
	if n == nil {
		return nil
	}

	n.Kind = b.kind
	n.Private, n.Secret = b.kind.Scheduled() && privacy(n.Data) == "private", b.kind.Scheduled() && privacy(n.Data) == "secret"

	if err := b.checkPlaces(n); err != nil {
		return err
	}

	if n.Own != nil {
		if err := b.checkOwn(d); err != nil {
			return err
		}
	}

	if d.Old != nil && jsobj.Equal(d.Old.Data, n.Data) {
		return nil // stored before, and by today's rules or not, it stays
	}

	return b.checkData(ctx, d)
}

// checkData checks what everybody sees of an item.
func (b *batch) checkData(ctx context.Context, d *Draft) error {
	n := d.New

	stored := b.w.stored
	if err := b.w.absorb(ctx, n); err != nil {
		return err
	}

	raw, err := json.Marshal(n.Data)
	if err != nil {
		return invalid("", "%v", err)
	}

	limits := b.w.User.Tenant.Limits
	if len(raw) > limits.ItemBytes {
		return &Refusal{Kind: ErrTooLarge}
	}

	if err := errors.Join(jsschema.ValidText(n.Data, ""), b.w.examine(n)); err != nil {
		return refused(err)
	}

	if d.Old != nil && (d.Old.UID != n.UID || d.Old.Occurrence != n.Occurrence) {
		return invalid("uid", "an existing object keeps its uid and recurrenceId")
	}

	return b.count(d, int64(len(raw)), b.w.stored-stored)
}

// count refuses what grows beyond the quota. Changes that make the account
// smaller always pass.
func (b *batch) count(d *Draft, items, files int64) error {
	next, grows := b.usage, items+files

	if d.Old == nil {
		next.Items++
	} else if raw, err := json.Marshal(d.Old.Data); err == nil {
		items -= int64(len(raw))
		grows = items + files
	}

	next.ItemBytes += items
	next.FileBytes += files

	if limits := b.w.User.Tenant.Limits; next.Items > max(limits.Items, b.usage.Items) || grows > 0 && next.ItemBytes+next.FileBytes > limits.Bytes {
		return &Refusal{Kind: ErrOverQuota}
	}

	b.usage = next

	return nil
}

// placesOf are the properties in JMAP that name the collections of an item.
var placesOf = map[store.Kind]string{store.Event: "calendarIds", store.Task: "taskListIds", store.Contact: "addressBookIds"}

func errNowhere(k store.Kind) error { return invalid(placesOf[k], "at least one is needed") }

// checkOwn checks what somebody who is not the owner has set for themselves.
func (b *batch) checkOwn(d *Draft) error {
	n := d.New

	raw, err := json.Marshal(n.Own)
	if err != nil {
		return invalid("", "%v", err)
	}

	if len(raw) > b.w.User.Tenant.Limits.ItemBytes {
		return &Refusal{Kind: ErrTooLarge}
	}

	shared, _ := split(n.Data)
	if o := b.w.join(shared, n.Own); jsschema.ValidText(n.Own, "") != nil || jscal.Validate(o, b.w.Rules) != nil {
		return refused(errors.Join(jsschema.ValidText(n.Own, ""), jscal.Validate(o, b.w.Rules)))
	}

	more := int64(len(raw))

	if d.Old != nil {
		if raw, err := json.Marshal(b.own[d.Old.ID]); err == nil {
			more -= int64(len(raw))
		}
	}

	if more > 0 && b.usage.ItemBytes+b.usage.FileBytes+more > b.w.User.Tenant.Limits.Bytes {
		return &Refusal{Kind: ErrOverQuota}
	}

	b.usage.ItemBytes += more

	return nil
}

// checkPlaces checks the collections that an item lies in.
func (b *batch) checkPlaces(n *store.Item) error {
	property := placesOf[b.kind]

	slices.Sort(n.In)

	switch n.In = slices.Compact(n.In); {
	case len(n.In) == 0:
		return errNowhere(b.kind)
	case len(n.In) > b.w.User.Tenant.Limits.CollectionsEach:
		return invalid(property, "too many")
	}

	for _, id := range n.In {
		if b.known[id] == nil {
			return invalid(property+"/"+id, "does not exist")
		}
	}

	return nil
}

// examine checks the data of an item and sets what follows from it.
func (w *Writer) examine(n *store.Item) error {
	n.UID = jsobj.Text(n.Data, "uid")

	if n.Kind == store.Contact {
		if n.UID == "" {
			return invalid("uid", "missing")
		}

		return jscard.Validate(n.Data, w.Rules)
	}

	if jscal.IsTask(n.Data) != (n.Kind == store.Task) {
		return invalid("@type", "of another kind than the collection is for")
	}

	if err := jscal.Validate(n.Data, w.Rules); err != nil {
		return err
	}

	if n.Data["method"] != nil {
		return invalid("method", "a stored event has none")
	}

	if len(jsobj.Keys(n.Data["participants"])) > w.User.Tenant.Limits.Participants {
		return invalid("participants", "too many")
	}

	n.Occurrence = jsobj.Text(n.Data, "recurrenceId")

	s, err := jscal.Open(n.Data, w.Rules, time.UTC)
	if err == nil {
		err = s.Check()
	}

	if err == nil {
		n.Starts, n.Ends, err = s.Span()
	}

	if err != nil {
		return invalid("recurrenceRule", "%v", err)
	}

	if !n.Starts.IsZero() && n.Starts.Before(caltime.Min.In(time.UTC).AddDate(0, 0, -3)) {
		return invalid("start", "too early")
	}

	return nil
}

// arrange finds out what each UID has in the end, and refuses what must not
// stand side by side.
func (b *batch) arrange(ctx context.Context, drafts []*Draft) error {
	if err := b.untouched(ctx, drafts); err != nil {
		return err
	}

	// What exists goes first, so that a new item gives way.
	for _, created := range []bool{false, true} {
		for _, d := range drafts {
			if d.Err != nil || d.New == nil || (d.Old == nil) != created {
				continue
			}

			if other := b.conflict(d.New); other != nil {
				d.Err = b.exists(other)

				continue
			}

			b.final[d.New.UID] = append(b.final[d.New.UID], d.New)
		}
	}

	b.privacy(drafts)

	return nil
}

// exists refuses an item because of another one, which the user may not know.
func (b *batch) exists(other *store.Item) error {
	if r := &b.w.Reader; !r.IsOwner() && (other.Secret || !slices.ContainsFunc(other.In, func(id string) bool { return r.rights[id]&MayReadItems != 0 })) {
		return &Refusal{Kind: ErrForbidden, Text: "this uid cannot be used here"}
	}

	return &Refusal{Kind: ErrExists, Property: "uid", Item: other}
}

// untouched collects what exists with the UIDs, and what of it no draft
// concerns.
func (b *batch) untouched(ctx context.Context, drafts []*Draft) error {
	var uids []string

	touched := map[string]bool{} // IDs

	for _, d := range drafts {
		for _, i := range []*store.Item{d.Old, d.New} {
			if i != nil && d.Err == nil && !slices.Contains(uids, i.UID) {
				uids = append(uids, i.UID)
			}
		}

		if d.Old != nil && d.Err == nil {
			touched[d.Old.ID] = true
		}
	}

	found, err := b.w.whole.ItemsWith(ctx, b.kind, uids...)
	if err != nil {
		return err
	}

	for _, i := range found {
		b.before[i.UID] = append(b.before[i.UID], i)
		if !touched[i.ID] {
			b.final[i.UID] = append(b.final[i.UID], i)
		}
	}

	return nil
}

func (b *batch) conflict(n *store.Item) *store.Item {
	for _, other := range b.final[n.UID] {
		if b.kind == store.Contact || n.Occurrence == "" || other.Occurrence == "" || n.Occurrence == other.Occurrence {
			return other
		}
	}

	return nil
}

func privacy(o Object) string {
	if p := jsobj.Text(o, "privacy"); p != "" {
		return p
	}

	return "public"
}

// privacy refuses all changes of a UID whose events would differ in it.
func (b *batch) privacy(drafts []*Draft) {
	for uid, items := range b.final {
		if !b.kind.Scheduled() || !slices.ContainsFunc(items, func(i *store.Item) bool { return privacy(i.Data) != privacy(items[0].Data) }) {
			continue
		}

		b.final[uid] = slices.DeleteFunc(items, func(i *store.Item) bool {
			return slices.ContainsFunc(drafts, func(d *Draft) bool { return d.New == i })
		})

		for _, d := range drafts {
			if d.New == nil || d.New.UID != uid || d.Err != nil {
				continue
			}

			d.Err = invalid("privacy", "all events with one uid have the same")

			if d.Old != nil {
				b.final[uid] = append(b.final[uid], d.Old)
			}
		}
	}
}

func (b *batch) write(ctx context.Context, drafts []*Draft) error {
	names, changed := map[string]map[string]string{}, map[string]bool{}

	for _, d := range drafts {
		if d.Err == nil && d.New == nil {
			if err := b.w.c.DeleteItem(ctx, d.Old); err != nil {
				return err
			}
		}
	}

	for _, d := range drafts {
		if d.Err != nil || d.New == nil || !d.changes() {
			continue
		}

		if err := b.put(ctx, d); err != nil {
			return err
		}

		names[d.New.UID] = d.Names

		if d.Old == nil || d.New.Own != nil || !jsobj.Equal(d.Old.Data, d.New.Data) {
			changed[d.New.ID] = true
		}
	}

	all := maps.Clone(b.before)
	maps.Copy(all, b.final)

	for _, uid := range jsobj.SortedKeys(all) {
		if err := b.entries(ctx, uid, names[uid], changed); err != nil {
			return err
		}
	}

	return nil
}

func (b *batch) put(ctx context.Context, d *Draft) error {
	if d.Old != nil {
		d.New.ID, d.New.Created = d.Old.ID, d.Old.Created
	}

	if err := b.w.c.PutItem(ctx, d.New, d.Old); err != nil {
		return err
	}

	if d.New.Own != nil {
		if err := b.w.c.SetItem(ctx, d.New.ID, b.w.User.Subject, d.New.Own); err != nil {
			return err
		}
	}

	files := Files(d.New.Data)

	for _, id := range files {
		if f := b.w.files[id]; f != nil {
			if err := b.w.c.AddFile(ctx, f, b.w.User.Subject); err != nil {
				return err
			}

			delete(b.w.files, id)
		}
	}

	return b.w.c.UseFiles(ctx, d.New.ID, files)
}

func in(items []*store.Item, collection string) (ids []string) {
	for _, i := range items {
		if slices.Contains(i.In, collection) {
			ids = append(ids, i.ID)
		}
	}

	slices.Sort(ids)

	return ids
}

// entries brings the resources of a UID in line with its items.
func (b *batch) entries(ctx context.Context, uid string, names map[string]string, changed map[string]bool) error {
	have, err := b.w.whole.EntriesWith(ctx, b.kind-1, uid)
	if err != nil {
		return err
	}

	secret := len(b.final[uid]) > 0 && b.final[uid][0].Secret

	for id := range b.known {
		old, now := in(b.before[uid], id), in(b.final[uid], id)
		at := slices.IndexFunc(have, func(e *store.Entry) bool { return e.Collection == id })

		switch {
		case len(now) == 0 && at >= 0:
			err = b.w.c.DeleteEntry(ctx, b.kind, have[at])
		case len(now) == 0:
		case at < 0:
			e := &store.Entry{Collection: id, Name: names[id], UID: uid}
			if e.Name == "" {
				e.Name, err = b.w.freeName(ctx, b.kind, id, uid)
			}

			if err == nil {
				err = b.w.c.PutEntry(ctx, b.kind, e, secret)
			}
		case !slices.Equal(old, now) || slices.ContainsFunc(now, func(id string) bool { return changed[id] }):
			have[at].Minor = slices.Equal(old, now) && b.minor(uid)
			err = b.w.c.PutEntry(ctx, b.kind, have[at], secret)
		}

		if err != nil {
			return err
		}
	}

	return nil
}

var plainName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._@-]{0,199}$`)

// FreeName finds a name for a new resource in a collection.
func (w *Writer) FreeName(ctx context.Context, c *store.Collection, uid string) (string, error) {
	return w.freeName(ctx, c.Kind.Of(), c.ID, uid)
}

// freeName finds a name for the resource of a UID.
func (w *Writer) freeName(ctx context.Context, k store.Kind, collection, uid string) (string, error) {
	end := map[store.Kind]string{store.Event: ".ics", store.Task: ".ics", store.Contact: ".vcf"}[k]

	name := uid
	if !plainName.MatchString(uid) {
		name = ""
	}

	// Somebody may have used a name for another object before.
	for n := 0; ; n++ {
		if name != "" {
			if _, err := w.whole.Entry(ctx, collection, name+end); errors.Is(err, store.ErrNotFound) {
				return name + end, nil
			} else if err != nil {
				return "", err
			}
		}

		sum := sha256.Sum256([]byte(strings.Repeat("\x00", n) + uid))
		name = hex.EncodeToString(sum[:20])
	}
}
