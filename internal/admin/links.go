// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package admin

import (
	"context"
	"errors"
	"time"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
)

// Link shows a calendar to who has its address.
type Link struct {
	ID         string    `json:"id"`
	Collection string    `json:"collection"`
	Name       string    `json:"name"`
	Details    bool      `json:"details"` // more than when the owner is busy
	Created    time.Time `json:"created"`
	Expires    time.Time `json:"expires,omitzero"`
	LastUsed   string    `json:"last_used,omitzero"` // the day
	// URL is told only when the link is new.
	URL string `json:"url,omitzero"`
}

// NewLink is what a link is made with.
type NewLink struct {
	Collection string    `json:"collection"`
	Name       string    `json:"name"`
	Details    bool      `json:"details"`
	Expires    time.Time `json:"expires"`
}

func showLink(l *store.Link) Link {
	out := Link{ID: l.ID, Collection: l.Collection, Name: l.Name, Details: l.Details, Created: l.Created.UTC(), Expires: l.Expires}
	if !l.Expires.IsZero() {
		out.Expires = l.Expires.UTC()
	}

	if !l.Used.IsZero() {
		out.LastUsed = l.Used.Format(time.DateOnly)
	}

	return out
}

// Links returns the links to the calendars of an account, without their
// addresses.
func (a *Admin) Links(ctx context.Context, tenant, subject string) (*List[Link], error) {
	u, _, err := a.user(ctx, tenant, subject)
	if err != nil {
		return nil, err
	}

	out := &List[Link]{Items: []Link{}}

	return out, a.Service.Read(ctx, u, func(r *groupware.Reader) error {
		all, err := r.Links(ctx)
		for _, l := range all {
			out.Items = append(out.Items, showLink(l))
		}

		return err
	})
}

// AddLink makes a link and tells its address.
func (a *Admin) AddLink(ctx context.Context, tenant, subject string, n NewLink) (*Link, error) {
	return a.newLink(ctx, tenant, subject, func(context.Context, *groupware.Writer) (*store.Link, error) {
		return &store.Link{Collection: n.Collection, Name: n.Name, Details: n.Details, Expires: n.Expires}, nil
	})
}

// RenewLink gives a link a new address. The one before shows nothing any more.
func (a *Admin) RenewLink(ctx context.Context, tenant, subject, id string) (*Link, error) {
	return a.newLink(ctx, tenant, subject, func(ctx context.Context, w *groupware.Writer) (*store.Link, error) {
		all, err := w.Links(ctx)
		if err != nil {
			return nil, err
		}

		for _, l := range all {
			if l.ID == id {
				return &store.Link{Collection: l.Collection, Name: l.Name, Details: l.Details, Expires: l.Expires}, w.DeleteLink(ctx, id)
			}
		}

		return nil, missing("link")
	})
}

func (a *Admin) newLink(ctx context.Context, tenant, subject string, what func(context.Context, *groupware.Writer) (*store.Link, error)) (*Link, error) {
	u, _, err := a.user(ctx, tenant, subject)
	if err != nil {
		return nil, err
	}

	if u.Tenant.Links == "" {
		return nil, wrong("the configuration of the tenant has no links")
	}

	var out Link

	return &out, a.Service.Write(ctx, u, func(w *groupware.Writer) error {
		l, err := what(ctx, w)
		if err != nil {
			return err
		}

		if err := w.PutLink(ctx, l); err != nil {
			return err
		}

		out = showLink(l)
		out.URL = u.Tenant.LinkAddress(l)

		return nil
	})
}

// DeleteLink ends a link.
func (a *Admin) DeleteLink(ctx context.Context, tenant, subject, id string) error {
	u, _, err := a.user(ctx, tenant, subject)
	if err != nil {
		return err
	}

	err = a.Service.Write(ctx, u, func(w *groupware.Writer) error { return w.DeleteLink(ctx, id) })
	if errors.Is(err, groupware.ErrNotFound) {
		return missing("link")
	}

	return err
}
