// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"time"

	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// linkedPast is how far back a link shows events.
const linkedPast = 365 * 24 * time.Hour

// Linked returns the events of a calendar as a link shows them. busy stands for
// the title where the owner does not tell more than that they are busy.
func (r *Reader) Linked(ctx context.Context, l *store.Link, busy string) (all []Object, _ error) {
	if !r.IsOwner() {
		return nil, errRights
	}

	return all, r.Each(ctx, store.Event, store.Range{Collections: []string{l.Collection}, From: r.Now.Add(-linkedPast)}, func(i *store.Item) error {
		switch {
		case i.Secret || i.Data["isDraft"] == true:
		case l.Details && !i.Private:
			o := only(i.Data, linkedDetails)
			for _, id := range jsobj.Keys(o[overrides]) {
				o[overrides].(Object)[id] = only(jsobj.Inner(o[overrides], id), linkedDetails)
			}

			all = append(all, hidden(o, l, i.UID))
		default:
			for _, o := range r.busyTimes(i.Data) {
				o["title"] = busy
				all = append(all, hidden(o, l, jsobj.Text(o, "uid")))
			}
		}

		return nil
	})
}

// hidden gives an event an identifier that does not tell where it comes from.
func hidden(o Object, l *store.Link, uid string) Object {
	sum := sha256.Sum256([]byte(l.ID + "\n" + uid))
	o["uid"] = hex.EncodeToString(sum[:16])

	return o
}

// busyTimes is what an event tells of when the owner is busy: nothing, itself
// without the dates on which they are not, or the dates on which they are.
func (r *Reader) busyTimes(o Object) (all []Object) {
	base := only(o, linkedTimes)
	base["uid"] = o["uid"]

	always, dates := r.busy(o, false) != "", Object{}

	for _, id := range jsobj.SortedKeys(jsobj.Inner(o, overrides)) {
		patch := jsobj.Inner(o[overrides], id)

		one, err := jsobj.Apply(jsobj.Clone(o), patch)
		if err != nil {
			continue
		}

		busy := patch["excluded"] != true && r.busy(one, false) != ""

		switch {
		case always && busy:
			dates[id] = only(patch, linkedTimes)
		case always:
			dates[id] = Object{"excluded": true}
		case busy:
			if patch["start"] == nil {
				one["start"] = id
			}

			one = only(one, linkedTimes)
			delete(one, "recurrenceRule")
			delete(one, overrides)
			one["uid"] = jsobj.Text(o, "uid") + "\n" + id
			all = append(all, one)
		}
	}

	if !always {
		return all
	}

	if len(dates) > 0 {
		base[overrides] = dates
	}

	return []Object{base}
}

// only is an object or a patch with nothing but some properties.
func only(o Object, allowed []string) Object {
	o = maps.Clone(o)
	maps.DeleteFunc(o, func(pointer string, _ any) bool { return !slices.Contains(allowed, jsobj.Path(pointer)[0]) })

	return jsobj.Clone(o)
}
