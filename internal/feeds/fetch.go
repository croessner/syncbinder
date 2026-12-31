// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package feeds reads calendars that somebody publishes elsewhere, for people who
// subscribe to them.
package feeds

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/davserver"
	"github.com/croessner/syncbinder/internal/netguard"
)

// Failure is why a calendar was not read. Programs know these words.
type Failure string

// The failures.
const (
	Unreachable Failure = "unreachable" // no answer, or the address is none that this server may ask
	NotThere    Failure = "notFound"
	Refused     Failure = "accessDenied"
	Failed      Failure = "serverError"
	NoCalendar  Failure = "notCalendar"
	TooLarge    Failure = "tooLarge"
)

func (f Failure) Error() string { return "the calendar was not read: " + string(f) }

// ErrURL is an address that cannot be that of a calendar.
var ErrURL = errors.New("has to be an https or webcal address without a user")

const (
	maxURL       = 2048
	fetchTime    = 30 * time.Second
	maxRedirects = 5
	maxHeader    = 1024
)

// Address brings the address of a calendar into the form that is asked. Many are
// written with the scheme webcal, which programs open by themselves.
func Address(s string) (string, error) {
	s = strings.TrimSpace(s)

	for _, scheme := range []string{"webcal://", "webcals://"} {
		if len(s) > len(scheme) && strings.EqualFold(s[:len(scheme)], scheme) {
			s = "https://" + s[len(scheme):]
		}
	}

	u, err := url.Parse(s)
	if err != nil || !allowed(u) || len(s) > maxURL {
		return "", ErrURL
	}

	u.Fragment, u.RawFragment = "", ""

	return u.String(), nil
}

func allowed(u *url.URL) bool { return u.Scheme == "https" && u.Hostname() != "" && u.User == nil }

// Client asks for calendars.
type Client struct {
	http  *http.Client
	agent string
	most  int64
}

// NewClient returns a client that connects to public addresses only, and to those
// in the given networks. A file may have most octets.
func NewClient(agent string, networks []netip.Prefix, t *tls.Config, most int64) *Client {
	return &Client{agent: agent, most: most, http: &http.Client{
		Timeout: fetchTime,
		// No proxy: it would connect to where this server must not.
		Transport: &http.Transport{
			DialContext: netguard.Dialer(networks).DialContext, TLSClientConfig: t.Clone(), ForceAttemptHTTP2: true,
			MaxIdleConnsPerHost: 1, IdleConnTimeout: time.Minute, TLSHandshakeTimeout: 10 * time.Second, MaxResponseHeaderBytes: 1 << 16,
		},
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects || !allowed(r.URL) {
				return ErrURL
			}

			r.Header.Del("Referer") // the address may be a secret

			return nil
		},
	}}
}

// Close ends the connections.
func (c *Client) Close() { c.http.CloseIdleConnections() }

// answer is what a server says. File is nil if nothing changed.
type answer struct {
	File           *davserver.Foreign
	ETag, Modified string
}

// fetch asks for a calendar, unless it is as it was. An error is a Failure and
// has nothing of the address.
func (c *Client) fetch(ctx context.Context, address, etag, modified string) (*answer, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil || !allowed(req.URL) {
		return nil, Unreachable
	}

	req.Header.Set("Accept", "text/calendar, */*;q=0.1")
	req.Header.Set("User-Agent", c.agent)

	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	if modified != "" {
		req.Header.Set("If-Modified-Since", modified)
	}

	res, err := c.http.Do(req)
	if err != nil {
		return nil, Unreachable
	}

	defer func() { _ = res.Body.Close() }()

	switch code := res.StatusCode; {
	case code == http.StatusNotModified && etag+modified != "":
		return &answer{ETag: etag, Modified: modified}, nil
	case code == http.StatusNotFound, code == http.StatusGone:
		return nil, NotThere
	case code == http.StatusUnauthorized, code == http.StatusForbidden:
		return nil, Refused
	case code != http.StatusOK:
		return nil, Failed
	}

	text, err := io.ReadAll(io.LimitReader(res.Body, c.most+1))

	switch {
	case err != nil:
		return nil, Unreachable
	case int64(len(text)) > c.most:
		return nil, TooLarge
	}

	file, err := davserver.ReadForeign(strings.ToValidUTF8(string(text), "\ufffd"))
	if err != nil {
		return nil, NoCalendar
	}

	return &answer{file, short(res.Header.Get("ETag")), short(res.Header.Get("Last-Modified"))}, nil
}

// short leaves out what is too long to keep.
func short(header string) string {
	if len(header) > maxHeader {
		return ""
	}

	return strings.ToValidUTF8(header, "")
}
