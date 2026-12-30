// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"
	"errors"
	"slices"

	"github.com/croessner/syncbinder/internal/davserver"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/store"
)

type exportResponse struct {
	AccountID string `json:"accountId"`
	ID        string `json:"id"`
	Type      string `json:"type"`
	Text      string `json:"text"`
}

type importResponse struct {
	AccountID string `json:"accountId"`
	ID        string `json:"id"`
	*davserver.Report
}

func (t *turn) files() davserver.Files {
	return davserver.Files{Service: t.srv.service, ProdID: t.srv.ProdID}
}

// find finds a collection that the user sees, nil if there is none.
func (d *dataType) find(ctx context.Context, r *groupware.Reader, id string) (*store.Collection, error) {
	all, err := r.Collections(ctx, d.kind)
	if err != nil {
		return nil, err
	}

	if at := slices.IndexFunc(all, func(c *store.Collection) bool { return c.ID == id }); at >= 0 {
		return all[at], nil
	}

	return nil, &methodError{Type: errInvalidArguments, Description: "there is no such collection"}
}

// exportOf answers with everything in a collection as one file.
func exportOf(d *dataType) method {
	return func(ctx context.Context, t *turn, args object) (any, *methodError) {
		out := &exportResponse{AccountID: t.account}

		if merr := t.transferArgs(d, args, map[string]any{"id": &out.ID}); merr != nil {
			return nil, merr
		}

		return out, t.read(ctx, func(r *groupware.Reader) error {
			c, err := d.find(ctx, r, out.ID)
			if err != nil {
				return err
			}

			out.Text, out.Type, err = t.files().Export(ctx, r, c)

			return err
		})
	}
}

// importOf adds what stands in a file to a collection. What is there already
// stays as it is, and nobody gets a message.
func importOf(d *dataType) method {
	return func(ctx context.Context, t *turn, args object) (any, *methodError) {
		var (
			out  = &importResponse{AccountID: t.account}
			text *string
		)

		if merr := t.transferArgs(d, args, map[string]any{"id": &out.ID, "text": &text}); merr != nil {
			return nil, merr
		}

		if text == nil {
			return nil, invalidArguments("text is missing")
		}

		merr := t.read(ctx, func(r *groupware.Reader) error {
			_, err := d.find(ctx, r, out.ID)

			return err
		})
		if merr != nil {
			return nil, merr
		}

		var err error

		out.Report, err = t.files().Import(ctx, t.user, d.kind, out.ID, *text, false)
		if errors.Is(err, davserver.ErrFile) {
			return nil, invalidArguments("%s", err)
		}

		return out, t.explain(err)
	}
}

func (t *turn) transferArgs(d *dataType, args object, want map[string]any) *methodError {
	if !may(t.user, d.capability) {
		return &methodError{Type: errNotSupported}
	}

	return args.take(want)
}
