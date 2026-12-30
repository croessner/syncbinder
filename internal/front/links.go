// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package front

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/davserver"
	"github.com/croessner/syncbinder/internal/gate"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/imip"
	"github.com/croessner/syncbinder/internal/store"
)

// How many people without an account can read at once, all together and from one
// address.
const (
	linkReaders     = 8
	linkReadersEach = 2
	// linkWrite is the time in which a reader has to take the answer.
	linkWrite = time.Minute
)

// readerOf is the holder of a place: an address, and for IPv6 the network that
// one connection usually has for itself.
func readerOf(r *http.Request) string {
	from, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}

	a := from.Addr().Unmap().WithZone("")
	if a.Is6() {
		if p, err := a.Prefix(64); err == nil {
			return p.String()
		}
	}

	return a.String()
}

// Links answers those who have the address of a calendar. It serves nothing
// else, and has a listener of its own, so that no other request of a stranger
// reaches SyncBinder through it. The address is a secret: it is never logged.
func (f *Front) Links() http.Handler {
	places := gate.New(linkReaders, linkReadersEach, slotWait)

	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		status := f.serveLink(rw, r, places)
		f.metrics.requests.Inc(f.Tenant.Name, "links", strconv.Itoa(status))
	})
}

func (f *Front) serveLink(rw http.ResponseWriter, r *http.Request, places *gate.Gate) int {
	fail := func(status int) int {
		http.Error(rw, http.StatusText(status), status)

		return status
	}

	h := rw.Header()
	h.Set("X-Robots-Tag", "noindex, nofollow")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, no-cache")

	if !strings.HasPrefix(r.URL.Path, groupware.LinkPath) {
		return fail(http.StatusNotFound)
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")

		return fail(http.StatusMethodNotAllowed)
	}

	release, ok := places.Acquire(r.Context(), readerOf(r))
	if !ok {
		h.Set("Retry-After", "60")

		return fail(http.StatusServiceUnavailable)
	}
	defer release()

	ctx, cancel := context.WithTimeout(r.Context(), groupware.RequestTime)
	defer cancel()

	text, err := f.linked(ctx, r.URL.Path)

	// Who reads the answer slowly takes no place from others.
	release()

	_ = http.NewResponseController(rw).SetWriteDeadline(time.Now().Add(linkWrite)) // the time of the listener remains

	switch {
	case errors.Is(err, groupware.ErrNotFound) || errors.Is(err, store.ErrNotFound):
		return fail(http.StatusNotFound)
	case err != nil:
		if ctx.Err() == nil {
			f.log.Warn("a calendar could not be shown to somebody without an account", "error", err)
		}

		h.Set("Retry-After", "60")

		return fail(http.StatusServiceUnavailable)
	}

	sum := sha256.Sum256([]byte(text))
	tag := `"` + hex.EncodeToString(sum[:16]) + `"`
	h.Set("ETag", tag)

	if known := r.Header.Get("If-None-Match"); known == "*" || strings.Contains(known, tag) {
		rw.WriteHeader(http.StatusNotModified)

		return http.StatusNotModified
	}

	h.Set("Content-Type", "text/calendar; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(text)))
	_, _ = io.WriteString(rw, text) //nolint:gosec // a calendar, and no browser takes it for anything else

	return http.StatusOK
}

// linked writes the calendar of a path. Nothing is shown any more once its owner
// cannot log in.
func (f *Front) linked(ctx context.Context, path string) (text string, err error) {
	l, u, err := f.service.Shown(ctx, f.Tenant, path)
	if err != nil {
		return "", err
	}

	if ok, err := f.login.Still(ctx, u); err != nil {
		return "", err
	} else if !ok {
		return "", groupware.ErrNotFound
	}

	files := davserver.Files{Service: f.service, ProdID: ProdID()}

	if err := f.service.Read(ctx, u, func(r *groupware.Reader) (err error) {
		text, err = files.Feed(ctx, r, l, imip.Busy(f.settings.Mail.Language))

		return err
	}); err != nil {
		return "", err
	}

	if err := f.service.Store.LinkUsed(ctx, f.Tenant.Name, l.ID, f.service.Now()); err != nil {
		f.log.Warn("the use of a link was not noted", "error", err)
	}

	return text, nil
}
