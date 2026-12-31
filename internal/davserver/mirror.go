// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package davserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/croessner/syncbinder/internal/contentline"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// Foreign is a calendar that somebody publishes as a file.
type Foreign struct {
	// Name is what it calls itself, empty if it does not.
	Name   string
	events map[string]string // by UID
	prints map[string]string
}

const maxForeignName = 200

// ReadForeign reads such a file. What concerns only the people there is left out:
// attendees and the organizer, alerts, who may see an event, and files in it.
func ReadForeign(text string) (*Foreign, error) {
	all, err := contentline.Parse(strings.TrimPrefix(text, "\ufeff"), contentline.Limits{Bytes: len(text), Properties: maxProperties, Depth: 4})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFile, err)
	}

	if len(all) == 0 {
		return nil, fmt.Errorf("%w: it is empty", ErrFile)
	}

	f := &Foreign{events: map[string]string{}, prints: map[string]string{}}

	for _, c := range all {
		if c.Name != "VCALENDAR" {
			return nil, fmt.Errorf("%w: it has a %s", ErrFile, c.Name)
		}

		for _, name := range []string{"X-WR-CALNAME", "NAME"} {
			if v := strings.TrimSpace(contentline.Unescape(c.Value(name))); v != "" {
				f.Name = oneLine(v)
			}
		}

		c.Components = slices.DeleteFunc(c.Components, func(in *contentline.Component) bool { return in.Name != "VEVENT" && in.Name != "VTIMEZONE" })

		for _, in := range c.Components {
			if in.Name == "VEVENT" {
				identify(in)
				reduceForeign(in)
			}
		}

		for _, p := range events(c) {
			f.events[p.uid], f.prints[p.uid] = p.text, fingerprint(p.text)
		}
	}

	return f, nil
}

// oneLine is one line of a sensible length.
func oneLine(name string) string {
	name = strings.Join(strings.Fields(strings.ToValidUTF8(name, "")), " ")
	for i := range name {
		if i > maxForeignName {
			return name[:i]
		}
	}

	return name
}

func reduceForeign(e *contentline.Component) {
	e.Components = nil
	e.Properties = slices.DeleteFunc(e.Properties, func(p contentline.Property) bool {
		switch p.Name {
		case "ATTENDEE", "ORGANIZER", "CLASS", "REQUEST-STATUS":
			return true
		case "ATTACH":
			return strings.EqualFold(p.Param("VALUE"), "BINARY")
		}

		return false
	})
}

// fingerprint tells whether an event changed. Many servers write the time of the
// request into each event, which does not count.
func fingerprint(text string) string {
	h := sha256.New()

	for line := range strings.SplitSeq(text, "\r\n") {
		name, _, _ := strings.Cut(line, ":")
		name, _, _ = strings.Cut(name, ";")

		if !slices.Contains([]string{"DTSTAMP", "LAST-MODIFIED", "CREATED", "PRODID"}, strings.ToUpper(name)) {
			_, _ = h.Write([]byte(line + "\n"))
		}
	}

	return hex.EncodeToString(h.Sum(nil)[:16])
}

// Mirror makes a calendar have the events of a file and no others. known are the
// fingerprints of the last time; those of now are returned. An event that is
// refused has none, so it is tried again.
func (f Files) Mirror(ctx context.Context, u *groupware.User, calendar string, file *Foreign, known map[string]string) (now map[string]string, n *Report, err error) {
	if maps.Equal(file.prints, known) {
		return known, &Report{}, nil
	}

	if err := f.dropOthers(ctx, u, calendar, file); err != nil {
		return nil, nil, err
	}

	var changed []piece

	for _, uid := range jsobj.SortedKeys(file.events) {
		if known[uid] != file.prints[uid] {
			changed = append(changed, piece{uid, file.events[uid]})
		}
	}

	if n, err = f.importAll(ctx, u, store.Calendar, calendar, changed, true); err != nil {
		return nil, n, err
	}

	now = maps.Clone(file.prints)
	for _, r := range n.Refused {
		delete(now, r.UID)
	}

	return now, n, nil
}

// dropOthers deletes the events that a file does not have.
func (f Files) dropOthers(ctx context.Context, u *groupware.User, calendar string, file *Foreign) error {
	gone := map[string]bool{}

	if err := f.Service.Read(ctx, u, func(r *groupware.Reader) error {
		return r.Each(ctx, store.Event, store.Range{Collections: []string{calendar}}, func(i *store.Item) error {
			if _, there := file.events[i.UID]; !there {
				gone[i.UID] = true
			}

			return nil
		})
	}); err != nil {
		return err
	}

	for some := range slices.Chunk(jsobj.SortedKeys(gone), atOnce) {
		if err := f.Service.Write(ctx, u, func(w *groupware.Writer) error { return dropEvents(ctx, w, calendar, some) }); err != nil {
			return err
		}
	}

	return nil
}

func dropEvents(ctx context.Context, w *groupware.Writer, calendar string, uids []string) error {
	all, err := w.Collections(ctx, store.Calendar)
	if err != nil {
		return err
	}

	at := slices.IndexFunc(all, func(c *store.Collection) bool { return c.ID == calendar })
	if at < 0 {
		return store.ErrNotFound
	}

	for _, uid := range uids {
		entries, err := w.EntriesWith(ctx, store.Calendar, uid)
		if err != nil {
			return err
		}

		for _, e := range entries {
			err = errors.Join(err, w.DeleteResource(ctx, all[at], e))
		}

		if err != nil {
			return err
		}
	}

	return nil
}
