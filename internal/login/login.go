// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package login finds out who sends a request. Nauthilus decides; the package
// asks it for the protocol of the request and compares what it says about a
// token with what it says about the person.
package login

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/croessner/syncbinder/internal/clientcreds"
	"github.com/croessner/syncbinder/internal/config"
	"github.com/croessner/syncbinder/internal/credfile"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/nauthilus"
	"github.com/croessner/syncbinder/internal/store"
)

// Errors of a login.
var (
	// ErrRefused is a login that is wrong, or none.
	ErrRefused = errors.New("the login is refused")
	// ErrUnavailable is a login that cannot be checked at the moment.
	ErrUnavailable = errors.New("logins cannot be checked now")
	// ErrScope is a token that is not good for what is asked.
	ErrScope = errors.New("the token does not open this")
)

// names are what the protocols are called at Nauthilus. JMAP has a name of its
// own there, because "jmap" belongs to the mail.
var names = map[string]string{config.CalDAV: "caldav", config.CardDAV: "carddav", config.JMAP: "jmap-groupware"}

type passwords interface {
	Check(ctx context.Context, username, password string, f nauthilus.Facts) nauthilus.Verdict
	Lookup(ctx context.Context, username string, f nauthilus.Facts) nauthilus.Verdict
	Accounts(ctx context.Context, f nauthilus.Facts) ([]string, nauthilus.Verdict)
	Person(ctx context.Context, username string, f nauthilus.Facts) (nauthilus.Verdict, map[string][]string)
	Close() error
}

type tokens interface {
	Check(ctx context.Context, token string) nauthilus.Verdict
	Close()
}

// Checker checks the logins of a tenant.
type Checker struct {
	Tenant *groupware.Tenant
	// Count counts the results by protocol, way and cause.
	Count func(protocol, way, cause string)

	// Key makes the marks of passwords. Without it all of a person are alike.
	Key []byte

	service  *groupware.Service
	settings config.Login
	log      *slog.Logger
	password passwords
	token    map[string]tokens // by protocol
	now      func() time.Time

	mu    sync.Mutex
	known map[[sha256.Size]byte]entry
}

type entry struct {
	verdict nauthilus.Verdict
	until   time.Time
}

// New prepares the connections to Nauthilus for a tenant. It does not connect
// yet.
func New(s *groupware.Service, t *groupware.Tenant, c config.Login, log *slog.Logger) (*Checker, error) {
	k := &Checker{
		Tenant: t, Count: func(string, string, string) {}, service: s, settings: c, log: log.With("tenant", t.Name), token: map[string]tokens{},
		now: time.Now, known: map[[sha256.Size]byte]entry{},
	}

	p, err := passwordCheck(c.Nauthilus)
	if err != nil {
		return nil, fmt.Errorf("nauthilus: %w", err)
	}

	k.password = p

	for _, protocol := range c.Tokens.Protocols {
		o, err := tokenCheck(&c.Tokens, protocol)
		if err != nil {
			return nil, fmt.Errorf("tokens: %w", err)
		}

		k.token[protocol] = o
	}

	t.Directory = k.find

	return k, nil
}

// find looks for a person whose name another one typed.
func (k *Checker) find(ctx context.Context, u *groupware.User, name string) (*store.Person, error) {
	ctx, cancel := context.WithTimeout(ctx, k.settings.Timeout.Std())
	defer cancel()

	v := k.password.Lookup(ctx, name, nauthilus.Facts{Protocol: names[config.JMAP], Method: "plain", SessionID: rand.Text(), ClientIP: u.ClientIP})

	switch v.Result {
	case nauthilus.OK:
		return &store.Person{Subject: v.UniqueID, Name: v.Account, Display: v.DisplayName}, nil
	case nauthilus.Invalid:
		return nil, nil //nolint:nilnil // there is nobody
	}

	return nil, fmt.Errorf("people cannot be looked for: %s", v.Cause)
}

func host(address string) string {
	name, _, _ := strings.Cut(address, ":")
	if i := strings.LastIndexByte(address, ':'); i > 0 {
		name = strings.Trim(address[:i], "[]")
	}

	return name
}

func passwordCheck(c config.Nauthilus) (*nauthilus.Password, error) {
	t, err := credfile.Client(c.TLS, host(c.Endpoint))
	if err != nil {
		return nil, err
	}

	p := nauthilus.PasswordConfig{Endpoint: c.Endpoint, TLS: t, Tenant: c.Tenant, BasicUser: c.User}

	switch {
	case c.User != "":
		p.BasicPassword, err = credfile.Secret(c.PasswordFile, "password_file")
	case c.TokenFile != "":
		p.Bearer, err = credfile.Secret(c.TokenFile, "token_file")
	default:
		p.Client = &clientcreds.Config{TokenURL: c.Client.TokenURL, ClientID: c.Client.ID, Scopes: c.Client.Scopes}
		if p.Client.ClientSecret, err = credfile.Secret(c.Client.SecretFile, "client.secret_file"); err == nil {
			p.Client.TLS, err = credfile.Client(c.Client.TLS, "")
		}
	}

	if err != nil {
		return nil, err
	}

	return nauthilus.NewPassword(p)
}

func tokenCheck(c *config.Tokens, protocol string) (*nauthilus.OAuth, error) {
	t, err1 := credfile.Client(c.TLS, "")
	secret, err2 := credfile.Secret(c.ClientSecretFile, "client_secret_file")

	if err := errors.Join(err1, err2); err != nil {
		return nil, err
	}

	return nauthilus.NewOAuth(nauthilus.OAuthConfig{
		URL: c.IntrospectionURL, TLS: t, ClientID: c.ClientID, ClientSecret: secret, AccountClaim: c.AccountClaim, Issuer: c.Issuer, Resources: c.For(protocol),
		WithoutResource: c.WithoutResource,
	})
}

// Close ends the connections.
func (k *Checker) Close() {
	_ = k.password.Close()

	for _, t := range k.token {
		t.Close()
	}
}

// Ways reports whether a protocol accepts passwords and tokens.
func (k *Checker) Ways(protocol string) (password, token bool) {
	return slices.Contains(k.settings.Passwords, protocol), k.token[protocol] != nil
}

// Facts are what Nauthilus learns about the connection of a request.
func Facts(r *http.Request, protocol string) nauthilus.Facts {
	f := nauthilus.Facts{Protocol: names[protocol], Method: "plain", SessionID: rand.Text()}

	if a, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		f.ClientIP, f.ClientPort = a.Addr().Unmap().String(), strconv.Itoa(int(a.Port()))
	}

	if r.TLS != nil {
		f.TLSProtocol, f.TLSCipher, f.ClientVerify = strings.Replace(tls.VersionName(r.TLS.Version), " ", "v", 1), tls.CipherSuiteName(r.TLS.CipherSuite), "NONE"
	}

	return f
}

// Check returns the user who sends a request.
func (k *Checker) Check(r *http.Request, protocol string) (*groupware.User, error) {
	ctx, cancel := context.WithTimeout(r.Context(), k.settings.Timeout.Std())
	defer cancel()

	f := Facts(r, protocol)
	password, token := k.Ways(protocol)

	headers := r.Header.Values("Authorization")
	if len(headers) != 1 {
		return nil, k.refuse(f, protocol, "none", "no_login")
	}

	scheme, value, _ := strings.Cut(headers[0], " ")
	value = strings.TrimSpace(value)

	switch {
	case strings.EqualFold(scheme, "Basic") && password:
		name, secret, ok := basic(value)
		if !ok {
			return nil, k.refuse(f, protocol, "password", "form")
		}

		v := k.password.Check(ctx, name, secret, f)

		return k.decide(ctx, f, protocol, "password", k.mark(v.Account, secret), v)
	case strings.EqualFold(scheme, "Bearer") && token && value != "":
		v := k.checkToken(ctx, value, protocol, f)

		return k.decide(ctx, f, protocol, "token", "token:"+v.Client, v)
	}

	return nil, k.refuse(f, protocol, "none", "scheme")
}

// mark names a password without telling it: nobody can try passwords against it
// who does not have the key.
func (k *Checker) mark(account, password string) string {
	if k.Key == nil {
		return "password"
	}

	h := hmac.New(sha256.New, k.Key)
	h.Write([]byte(account + "\x00" + password))

	return "password:" + base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

func basic(v string) (name, password string, ok bool) {
	b, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return "", "", false
	}

	name, password, ok = strings.Cut(string(b), ":")

	return name, password, ok && name != "" && password != ""
}

func (k *Checker) refuse(f nauthilus.Facts, protocol, way, cause string) error {
	k.Count(protocol, way, cause)

	if cause != "no_login" { // programs ask without a login first
		k.log.Info("login refused", "protocol", protocol, "way", way, "cause", cause, "client", f.ClientIP)
	}

	return ErrRefused
}

const maxKnown = 100_000

// checkToken asks about a token, and then about its person: the account name
// and the stable identifier must still be theirs.
func (k *Checker) checkToken(ctx context.Context, token, protocol string, f nauthilus.Facts) nauthilus.Verdict {
	key := sha256.Sum256([]byte(protocol + "\x00" + f.ClientIP + "\x00" + token))
	now := k.now()

	k.mu.Lock()
	e, ok := k.known[key]
	k.mu.Unlock()

	if ok && now.Before(e.until) {
		return e.verdict
	}

	v := k.token[protocol].Check(ctx, token)
	if v.Result != nauthilus.OK {
		return v
	}

	person := k.password.Lookup(ctx, v.Account, f)

	switch {
	case person.Result != nauthilus.OK:
		return person
	case person.Account != v.Account || person.UniqueID != v.UniqueID:
		return nauthilus.Verdict{Result: nauthilus.Invalid, Cause: nauthilus.CauseOtherAccount}
	}

	person.Scopes, person.Client = v.Scopes, v.Client

	until := now.Add(k.settings.Tokens.Cache.Std())
	if !v.Expires.IsZero() && v.Expires.Before(until) {
		until = v.Expires
	}

	k.mu.Lock()
	defer k.mu.Unlock()

	if len(k.known) >= maxKnown {
		clear(k.known)
	}

	k.known[key] = entry{person, until}

	return person
}

// Forget drops what is not valid any more.
func (k *Checker) Forget() {
	k.mu.Lock()
	defer k.mu.Unlock()

	for key, e := range k.known {
		if !k.now().Before(e.until) {
			delete(k.known, key)
		}
	}
}

func (k *Checker) decide(ctx context.Context, f nauthilus.Facts, protocol, way, credential string, v nauthilus.Verdict) (*groupware.User, error) {
	switch v.Result {
	case nauthilus.OK:
	case nauthilus.Invalid:
		return nil, k.refuse(f, protocol, way, v.Cause)
	default:
		k.Count(protocol, way, v.Cause)
		k.log.Warn("login not decided", "protocol", protocol, "way", way, "cause", v.Cause)

		return nil, ErrUnavailable
	}

	u := &groupware.User{
		Tenant: k.Tenant, Subject: v.UniqueID, Attribute: v.Attribute, Name: v.Account, DisplayName: v.DisplayName, Groups: v.Groups, ClientIP: f.ClientIP, Credential: credential,
		Calendars: protocol != config.CardDAV, Tasks: protocol != config.CardDAV, Contacts: protocol != config.CalDAV,
	}

	if way == "token" {
		has := func(any []string) bool {
			return slices.ContainsFunc(any, func(s string) bool { return slices.Contains(v.Scopes, s) })
		}

		u.Calendars = u.Calendars && has(k.settings.Tokens.CalendarScopes)
		u.Tasks = u.Calendars
		u.Contacts = u.Contacts && has(k.settings.Tokens.ContactScopes)

		if !u.Calendars && !u.Contacts {
			_ = k.refuse(f, protocol, way, nauthilus.CauseMissingScope)

			return nil, ErrScope
		}
	}

	if err := k.open(ctx, f, u); err != nil {
		k.Count(protocol, way, "account")
		k.log.Warn("account not opened", "account", v.Account, "error", err)

		return nil, ErrUnavailable
	}

	k.Count(protocol, way, v.Cause)

	return u, nil
}

// Still reports whether a person may still log in as at their last login, and
// notes their groups of now.
func (k *Checker) Still(ctx context.Context, u *groupware.User) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, k.settings.Timeout.Std())
	defer cancel()

	v := k.password.Lookup(ctx, u.Name, nauthilus.Facts{Protocol: names[config.JMAP], Method: "plain", SessionID: rand.Text()})

	switch {
	case v.Result == nauthilus.Unavailable:
		return false, fmt.Errorf("a person cannot be checked: %s", v.Cause)
	case v.Result != nauthilus.OK || v.Account != u.Name || v.UniqueID != u.Subject:
		return false, nil
	}

	u.Groups = v.Groups

	return true, nil
}

var errShared = errors.New("the former name of the account still belongs to somebody with the same identifier")

// open finds the account. If its person has a new name, the former one must not
// belong to anybody with the same identifier, or two people would share it.
func (k *Checker) open(ctx context.Context, f nauthilus.Facts, u *groupware.User) error {
	err := k.service.Open(ctx, u, func(before string) error {
		switch v := k.password.Lookup(ctx, before, f); {
		case v.Result == nauthilus.Unavailable:
			return fmt.Errorf("the former name cannot be checked: %s", v.Cause)
		case v.Result == nauthilus.OK && v.Account == before && v.UniqueID == u.Subject:
			return errShared
		}

		k.log.Info("account renamed", "before", before, "account", u.Name)

		return nil
	})
	if errors.Is(err, store.ErrAttribute) {
		return fmt.Errorf("%w; now it is %s", err, u.Attribute)
	}

	return err
}
