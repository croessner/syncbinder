// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/imip"
)

// The protocols that a login can be good for.
const (
	CalDAV  = "caldav"
	CardDAV = "carddav"
	JMAP    = "jmap"
)

// Protocols are all of them.
var Protocols = []string{CalDAV, CardDAV, JMAP}

// What can identify a person in JMAP.
const ()

// Roles of a token for the administration.
const (
	RoleRead  = "read"
	RoleWrite = "write"
	RoleMail  = "mail" // only for the mail server, to hand in messages about events
)

// tenantName is what Nauthilus allows.
var tenantName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

type checker struct {
	errs []error
}

func (c *checker) wrong(path, format string, a ...any) {
	c.errs = append(c.errs, fmt.Errorf("%s: %s", path, fmt.Sprintf(format, a...)))
}

func (c *checker) needed(path string, values ...any) {
	for pair := range slices.Chunk(values, 2) {
		if v := pair[1]; v == "" || v == 0 || v == Duration(0) || v == Bytes(0) {
			c.wrong(path+pair[0].(string), "is needed")
		}
	}
}

func (c *checker) oneOf(path, v string, allowed ...string) {
	if !slices.Contains(allowed, v) {
		c.wrong(path, "is none of %s", strings.Join(allowed, ", "))
	}
}

func (c *checker) address(path, v string) {
	_, port, err := net.SplitHostPort(v)
	if n, err2 := strconv.Atoi(port); err != nil || err2 != nil || n < 0 || n > 65535 {
		c.wrong(path, "is no address with a port, such as :8443")
	}
}

func (c *checker) https(path, v string, exact bool) {
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || exact && (u.RawQuery != "" || strings.Trim(u.Path, "/") != "") {
		c.wrong(path, "is no https address")
	}
}

func (c *checker) pair(path, cert, key string) {
	if (cert == "") != (key == "") {
		c.wrong(path, "cert_file and key_file belong together")
	}
}

func (c *checker) client(path string, t *ClientTLS) {
	if t != nil {
		c.pair(path, t.CertFile, t.KeyFile)
	}
}

func (c *checker) server(path string, t *ServerTLS) {
	if t != nil {
		c.needed(path+".", "cert_file", t.CertFile, "key_file", t.KeyFile)
	}
}

func loopback(address string) bool {
	host, _, _ := net.SplitHostPort(address)
	a, err := netip.ParseAddr(host)

	return host == "localhost" || err == nil && a.IsLoopback()
}

func (c *Config) check() error {
	k := &checker{}

	k.needed("database.", "host", c.Database.Host, "port", c.Database.Port, "name", c.Database.Name, "user", c.Database.User, "pool_size", c.Database.PoolSize,
		"connect_timeout", c.Database.ConnectTimeout, "statement_timeout", c.Database.StatementTimeout)
	k.client("database.tls", c.Database.TLS)

	if c.Database.Port > 65535 {
		k.wrong("database.port", "is no port")
	}

	if h := c.Database.Host; c.Database.TLS == nil && h != "" && !strings.HasPrefix(h, "/") && !loopback(h+":0") {
		k.wrong("database.tls", "is needed for a database on another host")
	}

	k.oneOf("logging.level", c.Logging.Level, "debug", "info", "warn", "error")
	k.oneOf("logging.format", c.Logging.Format, "json", "text")
	k.needed("retention.", "changes", c.Retention.Changes, "uploads", c.Retention.Uploads)

	if c.Metrics.Listen != "" {
		k.address("metrics.listen", c.Metrics.Listen)
	}

	c.Telemetry.check(k)
	c.Management.check(k)

	if len(c.Tenants) == 0 {
		k.wrong("tenants", "at least one is needed")
	}

	names, addresses := map[string]bool{}, map[string]bool{}

	for i := range c.Tenants {
		t := &c.Tenants[i]
		at := "tenants[" + strconv.Itoa(i) + "]."

		if names[t.Name] {
			k.wrong(at+"name", "is there twice")
		}

		names[t.Name] = true

		t.check(k, at)

		for j, l := range t.Listen {
			if addresses[l.Address] {
				k.wrong(at+"listen["+strconv.Itoa(j)+"].address", "is there twice")
			}

			addresses[l.Address] = true
		}
	}

	return errors.Join(k.errs...)
}

func (t *Telemetry) check(k *checker) {
	if t.Endpoint == "" {
		return
	}

	// A collector on the same host needs no TLS.
	if u, err := url.Parse(t.Endpoint); err != nil || u.Scheme != "http" || !loopback(u.Host) || u.User != nil || u.RawQuery != "" {
		k.https("telemetry.endpoint", t.Endpoint, false)
	}

	k.needed("telemetry.", "service", t.Service)
	k.client("telemetry.tls", t.TLS)

	if t.Interval.Std() < time.Second {
		k.wrong("telemetry.interval", "is less than 1s")
	}
}

func (m *Management) check(k *checker) {
	if m.Listen == "" {
		if m.MCP || len(m.Tokens) > 0 {
			k.wrong("management.listen", "is needed")
		}

		return
	}

	k.address("management.listen", m.Listen)
	k.server("management.tls", m.TLS)

	if m.TLS == nil && !loopback(m.Listen) {
		k.wrong("management.tls", "is needed unless the address is a loopback one")
	}

	if len(m.Tokens) == 0 {
		k.wrong("management.tokens", "at least one is needed")
	}

	for i, t := range m.Tokens {
		at := "management.tokens[" + strconv.Itoa(i) + "]."
		k.needed(at, "name", t.Name, "file", t.File)
		k.oneOf(at+"role", t.Role, RoleRead, RoleWrite, RoleMail)
	}
}

func (t *Tenant) check(k *checker, at string) {
	if !tenantName.MatchString(t.Name) {
		k.wrong(at+"name", "is no name of small letters, digits and hyphens")
	}

	k.needed(at, "time_zone", t.TimeZone, "calendar_name", t.CalendarName, "task_list_name", t.TaskListName, "address_book_name", t.AddressBookName, "public_url", t.PublicURL)

	if t.PublicURL != "" {
		k.https(at+"public_url", t.PublicURL, true)
	}

	if len(t.Listen) == 0 {
		k.wrong(at+"listen", "at least one is needed")
	}

	for i, l := range t.Listen {
		l.check(k, at+"listen["+strconv.Itoa(i)+"].")
	}

	t.Links.check(k, at+"links.")
	t.Subscriptions.check(k, at+"subscriptions.")
	t.People.check(k, at+"people.")
	t.Login.check(k, at+"login.")

	if t.MailStore.SessionURL != "" {
		k.https(at+"mail_store.session_url", t.MailStore.SessionURL, false)
		k.needed(at+"mail_store.", "timeout", t.MailStore.Timeout)
		k.client(at+"mail_store.tls", t.MailStore.TLS)
	}

	t.Push.check(k, at+"push.")
	t.Mail.check(k, at+"mail.")
	t.Directory.check(k, at+"directory.")

	if t.Directory.Name != "" && t.People.Sharing != ShareTenant {
		k.wrong(at+"directory", "shows people to each other, for which people.sharing has to be tenant")
	}

	l := t.Limits
	k.needed(at+"limits.", "item_size", l.ItemSize, "file_size", l.FileSize, "items", l.Items, "storage", l.Storage, "collections", l.Collections,
		"participants", l.Participants, "occurrences", l.Occurrences, "search_period", l.SearchPeriod, "concurrent", l.Concurrent,
		"concurrent_per_user", l.ConcurrentPerUser, "event_streams", l.EventStreams, "event_streams_per_user", l.EventStreamsPerUser)

	if l.ItemSize > 64<<20 || l.FileSize > 512<<20 {
		k.wrong(at+"limits", "item_size is at most 64MiB, file_size at most 512MiB")
	}
}

func (l *Links) check(k *checker, at string) {
	if (l.PublicURL == "") != (len(l.Listen) == 0) {
		k.wrong(at+"listen", "belongs together with public_url")
	}

	if l.PublicURL != "" {
		k.https(at+"public_url", l.PublicURL, true)
	}

	for i, o := range l.Listen {
		o.check(k, at+"listen["+strconv.Itoa(i)+"].")
	}
}

const (
	maxSubscriptions = 1000
	maxSubscribed    = 64 << 20
)

func (s *Subscriptions) check(k *checker, at string) {
	if s.PerPerson < 0 || s.PerPerson > maxSubscriptions {
		k.wrong(at+"per_person", "is at most %d", maxSubscriptions)
	}

	if s.PerPerson == 0 && (len(s.Networks) > 0 || s.TLS != nil) {
		k.wrong(at+"per_person", "is needed for subscriptions")
	}

	if s.Refresh.Std() < 5*time.Minute {
		k.wrong(at+"refresh", "is at least 5m")
	}

	if s.FileSize < 1 || s.FileSize > maxSubscribed {
		k.wrong(at+"file_size", "is at most 64MiB")
	}

	k.client(at+"tls", s.TLS)

	if len(s.Prefixes()) != len(s.Networks) {
		k.wrong(at+"networks", "names something that is no network")
	}
}

func (p *People) check(k *checker, at string) {
	k.oneOf(at+"sharing", p.Sharing, ShareNone, ShareDomain, ShareTenant)

	if p.Delegates && p.Sharing == ShareNone {
		k.wrong(at+"delegates", "needs people.sharing")
	}
}

func (d *Directory) check(k *checker, at string) {
	if d.Name == "" && d.Attributes != (DirectoryAttributes{}) {
		k.wrong(at+"name", "is needed for an address book of the organization")
	}

	if d.Refresh.Std() < time.Minute {
		k.wrong(at+"refresh", "is at least 1m")
	}
}

func (l *Listen) check(k *checker, at string) {
	k.address(at+"address", l.Address)
	k.server(at+"tls", l.TLS)

	if l.TLS == nil && !loopback(l.Address) {
		k.wrong(at+"tls", "is needed unless the address is a loopback one")
	}

	if l.Proxy != "" {
		k.oneOf(at+"proxy_protocol", l.Proxy, "v1", "v2")
	}

	if (l.Proxy == "") != (len(l.TrustedProxies) == 0) {
		k.wrong(at+"trusted_proxies", "belongs together with proxy_protocol")
	}

	for i, p := range l.TrustedProxies {
		if _, err := Prefix(p); err != nil {
			k.wrong(at+"trusted_proxies["+strconv.Itoa(i)+"]", "is neither an address nor a network")
		}
	}
}

// Prefix reads an address or a network.
func Prefix(s string) (netip.Prefix, error) {
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Prefix(a.BitLen())
	}

	p, err := netip.ParsePrefix(s)

	return p.Masked(), err
}

func (l *Login) check(k *checker, at string) {
	n := &l.Nauthilus
	k.address(at+"nauthilus.endpoint", n.Endpoint)
	k.client(at+"nauthilus.tls", n.TLS)
	k.needed(at, "timeout", l.Timeout)

	ways := 0

	for _, set := range []bool{n.User != "", n.TokenFile != "", n.Client != nil} {
		if set {
			ways++
		}
	}

	if ways != 1 || (n.User == "") != (n.PasswordFile == "") {
		k.wrong(at+"nauthilus", "exactly one is needed: user with password_file, token_file, or client")
	}

	if n.Client != nil {
		k.https(at+"nauthilus.client.token_url", n.Client.TokenURL, false)
		k.needed(at+"nauthilus.client.", "id", n.Client.ID, "secret_file", n.Client.SecretFile)
		k.client(at+"nauthilus.client.tls", n.Client.TLS)
	}

	for name, list := range map[string][]string{"passwords": l.Passwords, "tokens.protocols": l.Tokens.Protocols} {
		for i, p := range list {
			k.oneOf(at+name+"["+strconv.Itoa(i)+"]", p, Protocols...)
		}
	}

	if len(l.Passwords)+len(l.Tokens.Protocols) == 0 {
		k.wrong(at+"passwords", "nobody can log in without passwords or tokens.protocols")
	}

	if len(l.Tokens.Protocols) > 0 {
		l.Tokens.check(k, at+"tokens.")
	}
}

func (t *Tokens) check(k *checker, at string) {
	k.https(at+"issuer", t.Issuer, false)
	k.https(at+"introspection_url", t.IntrospectionURL, false)
	k.needed(at, "client_id", t.ClientID, "client_secret_file", t.ClientSecretFile, "account_claim", t.AccountClaim)
	k.client(at+"tls", t.TLS)

	for _, p := range t.Protocols {
		if len(t.For(p)) == 0 {
			k.wrong(at+"resource", "is needed, or one in resources for %s", p)
		}
	}

	if len(t.CalendarScopes)+len(t.ContactScopes) == 0 {
		k.wrong(at+"calendar_scopes", "a scope for calendars or contacts is needed")
	}
}

// For lists the resources of tokens that are good for a protocol.
func (t *Tokens) For(protocol string) []string {
	own := map[string]string{JMAP: t.Resources.JMAP, CalDAV: t.Resources.CalDAV, CardDAV: t.Resources.CardDAV}[protocol]

	return slices.DeleteFunc([]string{t.Resource, own}, func(s string) bool { return s == "" })
}

func (m Mail) check(k *checker, at string) {
	k.oneOf(at+"language", m.Language, imip.Languages()...)
	k.oneOf(at+"invitations", m.Invitations, Enter, Ignore)
	k.needed(at, "messages_per_day", m.PerDay)

	s := m.SwitchPost
	if s.Endpoint == "" {
		if s.Instance != "" || s.TLS != nil {
			k.wrong(at+"switchpost.endpoint", "is needed")
		}

		return
	}

	k.address(at+"switchpost.endpoint", s.Endpoint)
	k.needed(at+"switchpost.", "instance", s.Instance, "timeout", s.Timeout)

	// SwitchPost knows the service by its certificate only.
	if s.TLS == nil || s.TLS.CertFile == "" {
		k.wrong(at+"switchpost.tls.cert_file", "is needed")
	}

	k.client(at+"switchpost.tls", s.TLS)
}

func (p Push) check(k *checker, at string) {
	if p.KeyFile == "" {
		if p.Contact != "" || len(p.Networks) > 0 || p.TLS != nil {
			k.wrong(at+"key_file", "is needed for push")
		}

		return
	}

	if u, err := url.Parse(p.Contact); err != nil || u.Scheme != "mailto" && u.Scheme != "https" {
		k.wrong(at+"contact", "has to be a mailto or https address for the people who run push services")
	}

	k.client(at+"tls", p.TLS)

	if len(p.Prefixes()) != len(p.Networks) {
		k.wrong(at+"networks", "names something that is no network")
	}
}
