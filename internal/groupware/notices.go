// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"slices"

	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// maxNews bounds how many events one request reports to others. Whoever
// imports a calendar would flood them otherwise.
const maxNews = 50

// notify tells others of changed events.
func (b *batch) notify(ctx context.Context, drafts []*Draft) error {
	if !b.kind.Scheduled() || b.w.quiet {
		return nil
	}

	var news []*store.Notice

	for _, d := range drafts {
		if d.Err != nil {
			continue
		}

		if n := b.w.news(d); n != nil {
			news = append(news, n)
		}
	}

	if len(news) == 0 || len(news) > maxNews {
		return nil
	}

	heard, err := b.w.audience(ctx)
	if err != nil {
		return err
	}

	for _, n := range news {
		if b.w.IsOwner() && b.w.from == nil && !slices.ContainsFunc(n.Collections, heard) {
			continue
		}

		if err := b.w.c.AddNotice(ctx, n); err != nil {
			return err
		}
	}

	return nil
}

// audience tells in which collections somebody else than the owner reads.
func (w *Writer) audience(ctx context.Context) (func(id string) bool, error) {
	if !w.IsOwner() {
		return nil, nil //nolint:nilnil // the owner hears of all
	}

	shares, err := w.whole.Shares(ctx)
	if err != nil {
		return nil, err
	}

	acting, err := w.whole.Delegates(ctx)

	return func(id string) bool {
		return len(acting) > 0 || slices.ContainsFunc(shares, func(s *store.Share) bool { return s.Collection == id && Rights(s.Rights)&MayReadItems != 0 })
	}, err
}

// tells has the names of what a notice tells.
var tells = map[store.Kind]struct{ id, object, patch string }{
	store.EventNotice: {"calendarEventId", "event", "eventPatch"},
	store.TaskNotice:  {"taskId", "task", "taskPatch"},
}

// news describes a change to others, nil if there is nothing to tell.
func (w *Writer) news(d *Draft) *store.Notice {
	i := d.New
	if i == nil {
		i = d.Old
	}

	is := tells[store.EventNotice]
	kind := store.EventNotice

	if i.Kind == store.Task {
		kind, is = store.TaskNotice, tells[store.TaskNotice]
	}

	data := Object{"changedBy": w.User.entity(), is.id: i.ID}
	n := &store.Notice{Kind: kind, About: i.ID, By: store.PersonPrefix + w.User.Subject, Collections: i.In, Data: data}

	if w.from != nil {
		data["changedBy"], n.By = w.from.entity(), "" // the user hears of it too
	}

	switch {
	case d.Old == nil:
		data["type"], data[is.object] = "created", w.common(d.New)
	case d.New == nil:
		data["type"], data[is.object] = "destroyed", w.common(d.Old)
	default:
		before := w.common(d.Old)

		patch := jsobj.Diff(before, w.common(d.New))
		if !significant(patch) {
			return nil
		}

		data["type"], data[is.object], data[is.patch] = "updated", before, patch

		// Who sees it only before or after must not learn the rest.
		n.Collections = slices.DeleteFunc(slices.Clone(d.New.In), func(id string) bool { return !slices.Contains(d.Old.In, id) })
	}

	if d.New != nil && kind == store.EventNotice {
		data["isDraft"] = d.New.Data["isDraft"] == true
	}

	for _, i := range []*store.Item{d.Old, d.New} {
		if i != nil && (i.Private || i.Secret) {
			n.Collections = nil
		}
	}

	return n
}

// common is an event without what each person has for themselves.
func (r *Reader) common(i *store.Item) Object {
	o, _ := split(i.Data)
	r.tidy(o, i.Data)

	return o
}

// Notices returns the news of a kind that the user has not dismissed yet, the
// oldest first.
func (r *Reader) Notices(ctx context.Context, k store.Kind) ([]*store.Notice, error) {
	all, err := r.View.Notices(ctx, k, r.User.Subject)
	if err != nil || r.IsOwner() || k == store.ShareNotice {
		return all, err
	}

	return slices.DeleteFunc(all, func(n *store.Notice) bool { return !r.seeNotice(n) }), nil
}

// NoticesSince returns the news of a kind after a number.
func (r *Reader) NoticesSince(ctx context.Context, k store.Kind, since int64, limit int) (*store.Changes, error) {
	return r.View.NoticesSince(ctx, k, r.User.Subject, since, limit)
}

// seeNotice hides the attendees that the user must not see. It reports whether
// anything is left.
func (r *Reader) seeNotice(n *store.Notice) bool {
	is := tells[n.Kind]
	before, _ := n.Data[is.object].(Object)

	patch, updated := n.Data[is.patch].(Object)
	if !updated {
		n.Data[is.object] = r.withoutAttendees(before, n.Collections)

		return true
	}

	after, err := jsobj.Apply(jsobj.Clone(before), patch)
	if err != nil {
		return false
	}

	before = r.withoutAttendees(before, n.Collections)
	patch = jsobj.Diff(before, r.withoutAttendees(after, n.Collections))
	n.Data[is.object], n.Data[is.patch] = before, patch

	return significant(patch)
}

func (r *Reader) withoutAttendees(o Object, in []string) Object {
	if o["hideAttendees"] != true || r.mayWrite(o, in) {
		return o
	}

	return hideAttendees(o, r.Addresses())
}

// Dismiss takes news away from the user.
func (w *Writer) Dismiss(ctx context.Context, n *store.Notice) error {
	return w.c.Dismiss(ctx, n, w.User.Subject)
}
