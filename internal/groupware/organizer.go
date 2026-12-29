// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package groupware

import (
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/itip"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// organize does the work of an organizer that a program leaves to the server.
func (b *batch) organize(d *Draft) error {
	if b.w.Sending == nil || b.kind != store.Event || d.Send != nil {
		return nil
	}

	d.Send = b.w.Sending

	if d.Old == nil || d.New == nil || jsobj.Equal(d.Old.Data, d.New.Data) {
		return nil
	}

	side := b.w.side()
	d.New.Data = jsobj.Clone(d.New.Data)

	if b.w.Unaware {
		if err := side.KeepAnswers(d.Old.Data, d.New.Data); err != nil {
			return refused(err)
		}
	}

	moved, err := side.Reschedule(d.Old.Data, d.New.Data)
	if err != nil {
		return refused(err)
	}

	before, _ := d.Old.Data["sequence"].(float64)
	if after, _ := d.New.Data["sequence"].(float64); moved && after <= before {
		d.New.Data["sequence"] = before + 1
	}

	return nil
}

// managed are the addresses that a program tells by itself, or that nobody is
// to tell (RFC 6638, section 7.1).
func managed(i *store.Item) (all []string) {
	if i == nil {
		return nil
	}

	agents := jsobj.Get(i.Data, "iCalendar", "convertedProperties")

	for _, pointer := range jsobj.Keys(agents) {
		agent := jsobj.Text(jsobj.Inner(jsobj.Inner(agents, pointer), "parameters"), "schedule-agent")
		if agent == "" || strings.EqualFold(agent, "SERVER") {
			continue
		}

		if at, ok := jsobj.Get(i.Data, jsobj.Path(pointer)...).(string); ok && strings.HasSuffix(strings.ToLower(pointer), "calendaraddress") {
			all = append(all, at)
		}
	}

	return all
}

// minor reports whether a message changed nothing but the answers of others in
// the events with a UID.
func (b *batch) minor(uid string) bool {
	if b.w.from == nil || len(b.before[uid]) != len(b.final[uid]) {
		return false
	}

	return !slices.ContainsFunc(b.final[uid], func(i *store.Item) bool {
		at := slices.IndexFunc(b.before[uid], func(o *store.Item) bool { return o.ID == i.ID })

		return at < 0 || !itip.OnlyAnswers(b.before[uid][at].Data, i.Data)
	})
}
