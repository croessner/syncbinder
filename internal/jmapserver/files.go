// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/icalconv"
	"github.com/croessner/syncbinder/internal/jsobj"
	"github.com/croessner/syncbinder/internal/store"
)

// file is one of the mail store that a request refers to.
type file struct {
	mediaType string
	data      []byte
	id        string // in this store
	err       error  // why it cannot be used
}

const (
	maxFetched      = 100
	maxFetchedBytes = 64 << 20
)

// foreign collects the IDs of files that are not here.
func foreign(v any, last string, found []string) []string {
	switch v := v.(type) {
	case string:
		if last == "blobId" && v != "" && !strings.HasPrefix(v, store.FilePrefix) && !slices.Contains(found, v) {
			found = append(found, v)
		}
	case groupware.Object:
		for _, k := range jsobj.SortedKeys(v) {
			path := jsobj.Path(k)
			found = foreign(v[k], path[len(path)-1], found)
		}
	}

	return found
}

// fetch reads the files of the mail store that a request refers to, before
// anything is locked.
func (t *turn) fetch(ctx context.Context, q *setRequest) (map[string]*file, *methodError) {
	if t.srv.mail == nil {
		return nil, nil
	}

	var ids []string

	for _, all := range []map[string]groupware.Object{q.create, q.update} {
		for _, name := range jsobj.SortedKeys(all) {
			ids = foreign(all[name], "", ids)
		}
	}

	if len(ids) > maxFetched {
		return nil, &methodError{Type: errRequestTooLarge, Description: "too many files of the mail store"}
	}

	files, left := map[string]*file{}, maxFetchedBytes

	for _, id := range ids {
		f, err := t.fetchFile(ctx, id)
		if err != nil {
			return nil, err
		}

		if left -= len(f.data); left < 0 {
			return nil, &methodError{Type: errRequestTooLarge, Description: "the files of the mail store are too large together"}
		}

		files[id] = f
	}

	return files, nil
}

func (t *turn) fetchFile(ctx context.Context, id string) (*file, *methodError) {
	mediaType, data, err := t.srv.mail.file(ctx, t.login, t.r.Header.Get("Authorization"), id, int64(t.user.Tenant.Limits.FileBytes))

	switch {
	case errors.Is(err, errNoFile):
		return &file{err: errNoFile}, nil
	case errors.Is(err, errFileSize):
		return &file{err: &groupware.Refusal{Kind: groupware.ErrTooLarge}}, nil
	case err != nil:
		t.srv.log.Warn("file of the mail store not read", "account", t.user.Name, "error", err)

		return nil, &methodError{Type: errServerUnavailable, Description: "the mail store cannot be read now"}
	}

	return &file{mediaType: mediaType, data: data}, nil
}

// store keeps the files of the mail store here.
func (s *itemRun) store(ctx context.Context) error {
	for _, id := range jsobj.SortedKeys(s.files) {
		f := s.files[id]
		if f.err != nil {
			continue
		}

		made, err := s.w.Upload(ctx, f.mediaType, f.data)
		if err != nil {
			if refusal(err) == nil {
				return err
			}

			f.err = err

			continue
		}

		f.id = made.ID
	}

	return nil
}

func (s *itemRun) replaceFiles(o groupware.Object) error {
	return groupware.ReplaceFiles(o, func(at groupware.Object, id, mediaType string) error {
		f := s.files[id]

		switch {
		case f == nil || errors.Is(f.err, errNoFile):
			return nil // the check for all files finds it
		case f.err != nil:
			return f.err
		}

		if at["blobId"] = f.id; at[mediaType] == nil {
			at[mediaType] = f.mediaType
		}

		return nil
	})
}

// file reads a file of this store.
func (s *Server) file(ctx context.Context, u *groupware.User, id string) (f *store.File, err error) {
	return f, s.service.Read(ctx, u, func(r *groupware.Reader) error {
		if f, err = r.File(ctx, id); err != nil {
			return err
		}

		if ok, err := r.MayFetch(ctx, f); err != nil || !ok {
			return errors.Join(err, store.ErrNotFound)
		}

		return nil
	})
}

// visit is the user in the account that a path names. Without one it answers
// the request.
func (s *Server) visit(w http.ResponseWriter, r *http.Request, u *groupware.User, account string) (*groupware.User, bool) {
	// A request for a file names no extensions. Only a program that named the one
	// for private events knows the ID of a file in one.
	t := &turn{srv: s, login: u, using: []string{capPrivate}}

	there, _, err := t.visit(r.Context(), account)

	switch {
	case err != nil:
		s.failed(w, u, err)
	case there == nil:
		fail(w, &problem{Status: http.StatusNotFound})
	}

	return there, there != nil
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request, u *groupware.User) {
	account := r.PathValue("account")

	u, ok := s.visit(w, r, u, account)
	if !ok {
		return
	}

	release, ok := s.uploads.Acquire(r.Context(), u.Subject)
	if !ok {
		fail(w, &problem{Type: problemLimit, Status: http.StatusTooManyRequests, Limit: "maxConcurrentUpload"})

		return
	}
	defer release()

	kind, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		kind, params = "application/octet-stream", nil
	}

	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(u.Tenant.Limits.FileBytes)))

	var large *http.MaxBytesError

	switch {
	case errors.As(err, &large):
		fail(w, &problem{Type: problemLimit, Status: http.StatusRequestEntityTooLarge, Limit: "maxSizeUpload"})

		return
	case err != nil:
		fail(w, &problem{Status: http.StatusBadRequest, Detail: "the request is incomplete"})

		return
	}

	var f *store.File

	err = s.service.Write(r.Context(), u, func(w *groupware.Writer) (err error) {
		f, err = w.Upload(r.Context(), mime.FormatMediaType(kind, params), data)

		return err
	})

	switch {
	case errors.Is(err, groupware.ErrForbidden):
		fail(w, &problem{Status: http.StatusForbidden, Detail: "this account is not yours to write to"})
	case errors.Is(err, groupware.ErrOverQuota):
		fail(w, &problem{Status: http.StatusInsufficientStorage, Detail: "the account has no space left"})
	case err != nil:
		s.failed(w, u, err)
	default:
		s.answer(w, http.StatusCreated, map[string]any{"accountId": account, "blobId": f.ID, "type": f.Type, "size": f.Size})
	}
}

func (s *Server) failed(w http.ResponseWriter, u *groupware.User, err error) {
	s.log.Error("request failed", "protocol", "jmap", "account", u.Name, "error", err)
	unavailableNow(w, "the service cannot answer now")
}

func (s *Server) download(w http.ResponseWriter, r *http.Request, u *groupware.User) {
	u, ok := s.visit(w, r, u, r.PathValue("account"))
	if !ok {
		return
	}

	f, err := s.file(r.Context(), u, r.PathValue("blob"))

	switch {
	case errors.Is(err, store.ErrNotFound):
		fail(w, &problem{Status: http.StatusNotFound})

		return
	case err != nil:
		s.failed(w, u, err)

		return
	}

	kind := f.Type
	if wanted, params, err := mime.ParseMediaType(r.URL.Query().Get("accept")); err == nil {
		kind = mime.FormatMediaType(wanted, params)
	}

	if kind == "" {
		kind = "application/octet-stream"
	}

	h := w.Header()
	h.Set("Content-Type", kind)
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": r.PathValue("name")}))
	// What people send each other must not run in the name of the server.
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cache-Control", "private, immutable, max-age=31536000")
	http.ServeContent(w, r, "", time.Time{}, strings.NewReader(string(f.Data)))
}

type parseResponse struct {
	AccountID   string                        `json:"accountId"`
	Parsed      map[string][]groupware.Object `json:"parsed"`
	NotFound    []string                      `json:"notFound"`
	NotParsable []string                      `json:"notParsable"`
}

// maxParsed bounds the files of one CalendarEvent/parse.
const maxParsed = 16

// ofStored are the properties that an event has only once it is stored.
var ofStored = []string{"id", "baseEventId", "calendarIds", "isDraft", "isOrigin"}

func eventParse(ctx context.Context, t *turn, args object) (any, *methodError) {
	var (
		ids        []string
		properties *[]string
	)

	if err := args.take(map[string]any{"blobIds": &ids, "properties": &properties}); err != nil {
		return nil, err
	}

	if ids == nil {
		return nil, invalidArguments("blobIds is missing")
	}

	if len(ids) > maxParsed {
		return nil, &methodError{Type: errRequestTooLarge, Description: "too many files"}
	}

	out := &parseResponse{AccountID: t.account, Parsed: map[string][]groupware.Object{}, NotFound: []string{}, NotParsable: []string{}}

	for _, id := range ids {
		data, merr := t.parsed(ctx, id)
		if merr != nil {
			return nil, merr
		}

		if data == nil {
			out.NotFound = append(out.NotFound, id)

			continue
		}

		events, merr := t.parse(ctx, string(data))

		switch {
		case merr != nil:
			return nil, merr
		case events == nil:
			out.NotParsable = append(out.NotParsable, id)

			continue
		}

		out.Parsed[id] = []groupware.Object{}
		for _, o := range events {
			out.Parsed[id] = append(out.Parsed[id], pickParsed(o, properties))
		}
	}

	return out, nil
}

// parsed reads the file to parse, nil if there is none.
func (t *turn) parsed(ctx context.Context, id string) ([]byte, *methodError) {
	if t.srv.mail != nil && !strings.HasPrefix(id, store.FilePrefix) {
		f, merr := t.fetchFile(ctx, id)
		if merr != nil || f.err != nil {
			return nil, merr
		}

		return append([]byte{}, f.data...), nil
	}

	f, err := t.srv.file(ctx, t.user, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, t.explain(err)
	}

	return append([]byte{}, f.Data...), nil
}

// parse returns nil if the file cannot be understood.
func (t *turn) parse(ctx context.Context, text string) (events []groupware.Object, _ *methodError) {
	return events, t.read(ctx, func(r *groupware.Reader) (err error) {
		c := &icalconv.Converter{Zones: r.Rules, Now: func() time.Time { return r.Now }}

		for _, name := range []string{r.TimeZone, t.user.Tenant.TimeZone} {
			if name != "" {
				c.Prefer = append(c.Prefer, name)
			}
		}

		if events, err = c.Parse(text); err != nil {
			events = nil
		}

		return nil
	})
}

func pickParsed(o groupware.Object, properties *[]string) groupware.Object {
	if properties == nil {
		delete(o, "iCalendar")

		return o
	}

	out := groupware.Object{}

	for _, p := range *properties {
		if v, ok := o[p]; ok {
			out[p] = v
		} else if slices.Contains(ofStored, p) {
			out[p] = nil
		}
	}

	return out
}
