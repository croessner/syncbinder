// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"context"
	"strings"

	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
)

// Feed writes a calendar as a link shows it. busy stands for the title of what
// is not told.
func (f Files) Feed(ctx context.Context, r *groupware.Reader, l *store.Link, busy string) (string, error) {
	calendarsThere, err := r.Collections(ctx, store.Calendar)
	if err != nil {
		return "", err
	}

	for _, c := range calendarsThere {
		if c.ID != l.Collection {
			continue
		}

		events, err := r.Linked(ctx, l, busy)
		if err != nil {
			return "", err
		}

		conv := calendars{f.ProdID}.converter(r, c)

		text, err := conv.Write(events...)
		if err == nil && len(events) == 0 {
			// A calendar object needs a component (RFC 5545, section 3.6).
			text, err = conv.ZoneText(conv.Prefer[0])
		}

		if err != nil {
			return "", err
		}

		name, _ := c.Data["name"].(string)
		if !l.Details {
			if name = r.User.DisplayName; name == "" {
				name = busy // not the name with which they log in
			}
		}

		return titled(text, name), nil
	}

	return "", groupware.ErrNotFound
}

// titled says how the calendar is called and how often a program should look
// (RFC 7986, sections 5.1 and 5.7), also in the older way of many programs.
func titled(text, name string) string {
	head := contentline.Component{Name: "X", Properties: []contentline.Property{
		{Name: "NAME", Value: contentline.Escape(name)}, {Name: "X-WR-CALNAME", Value: contentline.Escape(name)},
		{Name: "REFRESH-INTERVAL", Params: []contentline.Param{{Name: "VALUE", Values: []string{"DURATION"}}}, Value: "PT1H"},
		{Name: "X-PUBLISHED-TTL", Value: "PT1H"},
	}}
	lines := strings.TrimSuffix(strings.TrimPrefix(head.String(), "BEGIN:X\r\n"), "END:X\r\n")

	const version = "VERSION:2.0\r\n"

	return strings.Replace(text, version, version+lines, 1)
}
