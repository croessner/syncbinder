// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package davclient reads the calendars and address books of a person from a
// server that speaks CalDAV (RFC 4791) or CardDAV (RFC 6352). It changes nothing
// there.
package davclient

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/davxml"
)

const (
	maxAnswer    = 256 << 20
	maxNodes     = 5_000_000
	maxRedirects = 5
	requestTime  = 5 * time.Minute
	atOnce       = 50
)

// Client reads as one person.
type Client struct {
	http           *http.Client
	user, password string
	home           string // the host that was named
	self           string // the path of the person
}

// Collection is a calendar, a task list or an address book.
type Collection struct {
	URL         *url.URL
	Contacts    bool
	Foreign     bool // it belongs to somebody else
	Name, Color string
}

// Path is the last part of the address.
func (c *Collection) Path() string {
	p := strings.Trim(c.URL.Path, "/")

	return p[strings.LastIndexByte(p, '/')+1:]
}

// New makes a client. transport decides whom to trust.
func New(transport http.RoundTripper, user, password string) *Client {
	return &Client{user: user, password: password, http: &http.Client{
		Transport: transport, Timeout: requestTime, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// ErrStatus is an answer that says no.
type ErrStatus struct {
	Status int
	URL    string
}

func (e *ErrStatus) Error() string {
	text := fmt.Sprintf("%s answered %d %s", e.URL, e.Status, http.StatusText(e.Status))
	if e.Status == http.StatusUnauthorized {
		text += "; the name or the password is wrong, or the server wants an app password"
	}

	return text
}

// may reports whether the password can go to an address: encrypted, and to the
// host that was named or one of the same domain.
func (c *Client) may(u *url.URL) error {
	host := u.Hostname()

	if a, err := netip.ParseAddr(host); u.Scheme != "https" && (u.Scheme != "http" || host != "localhost" && (err != nil || !a.IsLoopback())) {
		return fmt.Errorf("%s is not encrypted", u.Redacted())
	}

	if c.home == "" {
		c.home = host
	}

	if host != c.home && domain(host) != domain(c.home) {
		return fmt.Errorf("the server sends to %s, another domain; if that is right, name it as the address", host)
	}

	return nil
}

// domain is the part of a host name below which its owner decides. It is
// longer than needed where a country has domains of three parts.
func domain(host string) string {
	if net.ParseIP(host) != nil {
		return host
	}

	parts := strings.Split(strings.ToLower(host), ".")
	keep := 2

	if n := len(parts); n > 2 && len(parts[n-1]) == 2 && len(parts[n-2]) <= 3 {
		keep = 3
	}

	return strings.Join(parts[max(0, len(parts)-keep):], ".")
}

// request sends a request, follows redirects and returns the answer with the
// address that gave it.
func (c *Client) request(ctx context.Context, method string, at *url.URL, depth, mediaType string, body []byte) ([]byte, *url.URL, error) {
	for range maxRedirects {
		if err := c.may(at); err != nil {
			return nil, nil, err
		}

		r, err := http.NewRequestWithContext(ctx, method, at.String(), bytes.NewReader(body))
		if err != nil {
			return nil, nil, err
		}

		r.SetBasicAuth(c.user, c.password)
		r.Header.Set("User-Agent", "syncbinderctl")
		r.Header.Set("Depth", depth)
		r.Header.Set("Content-Type", mediaType)

		w, err := c.http.Do(r)
		if err != nil {
			return nil, nil, err
		}

		data, err := io.ReadAll(io.LimitReader(w.Body, maxAnswer+1))
		_ = w.Body.Close()

		switch {
		case err != nil:
			return nil, nil, err
		case len(data) > maxAnswer:
			return nil, nil, fmt.Errorf("%s answers with too much", at.Redacted())
		case w.StatusCode/100 == 2:
			return data, at, nil
		case w.StatusCode/100 != 3:
			return nil, nil, &ErrStatus{w.StatusCode, at.Redacted()}
		}

		next, err := at.Parse(w.Header.Get("Location"))
		if err != nil || w.Header.Get("Location") == "" {
			return nil, nil, fmt.Errorf("%s redirects to nowhere", at.Redacted())
		}

		at = next
	}

	return nil, nil, fmt.Errorf("%s: too many redirects", at.Redacted())
}

// found is what a multistatus says about one resource.
type found struct {
	at    *url.URL
	props *davxml.Node // those that are there
}

func (c *Client) ask(ctx context.Context, method string, at *url.URL, depth string, body *davxml.Node) ([]found, error) {
	raw, at, err := c.request(ctx, method, at, depth, "application/xml; charset=utf-8", body.Document())
	if err != nil {
		return nil, err
	}

	n, err := davxml.ParseUpTo(bytes.NewReader(raw), maxNodes)
	if err != nil || !n.Is(davxml.DAV, "multistatus") {
		return nil, fmt.Errorf("%s does not answer like a calendar or contacts server", at.Redacted())
	}

	var all []found

	for _, r := range n.All(davxml.DAV, "response") {
		href, err := at.Parse(r.Get(davxml.DAV, "href").Value())
		if err != nil {
			continue
		}

		f := found{href, davxml.New(davxml.DAV, "prop")}

		for _, s := range r.All(davxml.DAV, "propstat") {
			if status := s.Get(davxml.DAV, "status").Value(); strings.Contains(status, " 200") {
				if p := s.Get(davxml.DAV, "prop"); p != nil {
					f.props.Add(p.Children...)
				}
			}
		}

		all = append(all, f)
	}

	return all, nil
}

func propfind(names ...*davxml.Node) *davxml.Node {
	return davxml.New(davxml.DAV, "propfind", davxml.New(davxml.DAV, "prop", names...))
}

// service is one of the two protocols.
type service struct{ space, home, wellKnown, multiget, data string }

var services = []service{
	{davxml.CalDAV, "calendar-home-set", "/.well-known/caldav", "calendar-multiget", "calendar-data"},
	{davxml.CardDAV, "addressbook-home-set", "/.well-known/carddav", "addressbook-multiget", "address-data"},
}

// Collections finds the calendars and address books of the person. The address
// is that of the server, or of any of these.
func (c *Client) Collections(ctx context.Context, address string) ([]*Collection, error) {
	at, err := url.Parse(address)
	if err != nil || at.Host == "" {
		return nil, errors.New("the address of the server is no URL")
	}

	var (
		all  []*Collection
		errs []error
	)

	for _, s := range services {
		homes, err := c.homes(ctx, at, s)
		if err != nil {
			errs = append(errs, err)

			continue
		}

		for _, home := range homes {
			some, err := c.collectionsIn(ctx, home, s)
			if err != nil {
				return nil, err
			}

			all = append(all, some...)
		}
	}

	if len(errs) == len(services) {
		return nil, errs[0]
	}

	slices.SortStableFunc(all, func(a, b *Collection) int { return cmp.Compare(a.URL.Path, b.URL.Path) })

	return all, nil
}

// homes finds where the collections of the person lie (RFC 6764).
func (c *Client) homes(ctx context.Context, at *url.URL, s service) ([]*url.URL, error) {
	var first error

	wellKnown := *at
	wellKnown.Path, wellKnown.RawPath = s.wellKnown, ""

	tries := []*url.URL{at, &wellKnown}
	if strings.Trim(at.Path, "/") == "" {
		tries = []*url.URL{&wellKnown, at}
	}

	for _, start := range tries {
		homes, err := c.homesFrom(ctx, start, s)
		if len(homes) > 0 {
			return homes, nil
		}

		var status *ErrStatus
		if errors.As(err, &status) && status.Status == http.StatusUnauthorized {
			return nil, err // asking again could lock the account
		}

		first = cmp.Or(first, err)
	}

	return nil, cmp.Or(first, fmt.Errorf("%s names no home for the collections", at.Redacted()))
}

func (c *Client) homesFrom(ctx context.Context, at *url.URL, s service) ([]*url.URL, error) {
	const principal = "current-user-principal"

	for range 2 {
		all, err := c.ask(ctx, "PROPFIND", at, "0", propfind(davxml.New(davxml.DAV, principal), davxml.New(s.space, s.home)))
		if err != nil || len(all) == 0 {
			return nil, err
		}

		f := all[0]

		var homes []*url.URL

		for _, h := range f.props.Get(s.space, s.home).All(davxml.DAV, "href") {
			if home, err := f.at.Parse(h.Value()); err == nil {
				homes = append(homes, home)
			}
		}

		href := f.props.Get(davxml.DAV, principal).Get(davxml.DAV, "href").Value()
		if self, err := f.at.Parse(href); err == nil && href != "" {
			c.self = strings.TrimRight(self.Path, "/")
		}

		if len(homes) > 0 || href == "" {
			return homes, nil
		}

		if at, err = f.at.Parse(href); err != nil {
			return nil, err
		}
	}

	return nil, nil
}

func (c *Client) collectionsIn(ctx context.Context, home *url.URL, s service) (all []*Collection, _ error) {
	names := []*davxml.Node{davxml.New(davxml.DAV, "resourcetype"), davxml.New(davxml.DAV, "displayname"), davxml.New(davxml.DAV, "owner"), davxml.New(davxml.Apple, "calendar-color")}

	found, err := c.ask(ctx, "PROPFIND", home, "1", propfind(names...))
	if err != nil {
		return nil, err
	}

	for _, f := range found {
		kind := f.props.Get(davxml.DAV, "resourcetype")
		contacts := kind.Get(davxml.CardDAV, "addressbook") != nil

		if s.space == davxml.CardDAV && contacts || s.space == davxml.CalDAV && kind.Get(davxml.CalDAV, "calendar") != nil {
			all = append(all, &Collection{f.at, contacts, c.foreign(f), f.props.Get(davxml.DAV, "displayname").Value(), f.props.Get(davxml.Apple, "calendar-color").Value()})
		}
	}

	return all, nil
}

// foreign reports whether a server says that a collection is of somebody else.
func (c *Client) foreign(f found) bool {
	if f.props.Get(davxml.DAV, "resourcetype").Get(davxml.Server, "shared") != nil {
		return true
	}

	href := f.props.Get(davxml.DAV, "owner").Get(davxml.DAV, "href").Value()
	owner, err := f.at.Parse(href)

	return href != "" && err == nil && c.self != "" && strings.TrimRight(owner.Path, "/") != c.self
}

// Objects calls f with the texts of all objects of a collection, some at a time.
// It returns how many there are.
func (c *Client) Objects(ctx context.Context, from *Collection, f func(texts []string) error) (n int, _ error) {
	s := services[0]
	if from.Contacts {
		s = services[1]
	}

	found, err := c.ask(ctx, "PROPFIND", from.URL, "1", propfind(davxml.New(davxml.DAV, "getetag"), davxml.New(davxml.DAV, "resourcetype")))
	if err != nil {
		return 0, err
	}

	var hrefs []*url.URL

	for _, o := range found {
		if o.props.Get(davxml.DAV, "resourcetype").Get(davxml.DAV, "collection") == nil && strings.TrimRight(o.at.Path, "/") != strings.TrimRight(from.URL.Path, "/") {
			hrefs = append(hrefs, o.at)
		}
	}

	for some := range slices.Chunk(hrefs, atOnce) {
		texts, err := c.read(ctx, from, s, some)
		if err != nil {
			return n, err
		}

		n += len(texts)

		if err := f(texts); err != nil {
			return n, err
		}
	}

	return n, nil
}

func (c *Client) read(ctx context.Context, from *Collection, s service, hrefs []*url.URL) (texts []string, _ error) {
	body := davxml.New(s.space, s.multiget, davxml.New(davxml.DAV, "prop", davxml.New(s.space, s.data)))
	for _, h := range hrefs {
		body.Add(davxml.Href(h.EscapedPath()))
	}

	have := map[string]bool{}

	if found, err := c.ask(ctx, "REPORT", from.URL, "0", body); err == nil {
		for _, o := range found {
			if text := o.props.Get(s.space, s.data); text.Value() != "" {
				texts = append(texts, text.Text)
				have[o.at.Path] = true
			}
		}
	} else if ctx.Err() != nil {
		return nil, err
	}

	// What a server does not give away together is read alone.
	for _, h := range hrefs {
		if have[h.Path] {
			continue
		}

		raw, _, err := c.request(ctx, http.MethodGet, h, "0", "text/plain", nil)

		var status *ErrStatus
		if errors.As(err, &status) && status.Status == http.StatusNotFound {
			continue // deleted in the meantime
		} else if err != nil {
			return nil, err
		}

		texts = append(texts, string(raw))
	}

	return texts, nil
}
