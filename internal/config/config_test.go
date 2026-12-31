// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package config

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

func example(t *testing.T) string {
	t.Helper()

	data, err := os.ReadFile("../../docs/syncbinder.full.yaml")
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func TestExample(t *testing.T) {
	c, err := Parse([]byte(example(t)))
	if err != nil {
		t.Fatal(err)
	}

	n := c.Tenants[0]
	if n.Login.Tokens.AccountClaim != "username" || n.Limits.ItemSize != 1<<20 || c.Retention.Changes.Std() != 90*24*time.Hour || n.Listen[0].Proxy != "v2" {
		t.Errorf("%+v", c)
	}
}

// The commented defaults of the example are the real ones: with them the
// configuration stays the same.
func TestExampleDefaults(t *testing.T) {
	text := example(t)

	for _, block := range []string{"time_zones:", "logging:", "retention:"} {
		text = strings.Replace(text, "# "+block, block, 1)
	}

	for _, line := range []string{
		"port: 5432", "name: syncbinder", "user: syncbinder", "pool_size: 20", "connect_timeout: 5s", "statement_timeout: 30s", "calendar_name: Calendar",
		"task_list_name: Tasks", "address_book_name: Contacts", "account_claim: username", "cache: 30s", "timeout: 10s", "timeout: 20s", "refresh: 6h", "refresh: 1h", "file_size: 10MiB # of one calendar",
		"metrics: true # do not read the same ones with Prometheus as well", "traces: true", "logs: false", "share: 0.01", "interval: 30s # between two deliveries of the metrics", "service: syncbinder",
	} {
		before := text
		if text = strings.Replace(text, "# "+line+"\n", line+"\n", 1); text == before {
			t.Errorf("%q is not in the example", line)
		}
	}

	text = regexp.MustCompile(`(?m)^#   ([a-z])`).ReplaceAllString(text, "  $1")

	i := strings.Index(text, "    # limits:")
	text = text[:i] + strings.ReplaceAll(text[i:], "    # ", "    ")

	want, err := Parse([]byte(example(t)))
	if err != nil {
		t.Fatal(err)
	}

	got, err := Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}

	if a, b := want.Tenants[0].Limits, got.Tenants[0].Limits; a != b {
		t.Errorf("limits %+v, %+v", a, b)
	}

	if want.Retention != got.Retention || want.Logging != got.Logging || want.TimeZones != got.TimeZones || want.Database.PoolSize != got.Database.PoolSize {
		t.Errorf("%+v\n%+v", want, got)
	}
}

func TestRefused(t *testing.T) {
	text := example(t)

	for _, c := range []struct{ old, by, want string }{
		{"  host: db.example.com", "  hosts: db", "database.hosts: there is no such setting"},
		{"  host: db.example.com", "  host: 7\n  host: 8", "duplicate_key"},
		{"password_file: /etc/syncbinder/secrets/database", "password_file:", "database.password_file: has no value"},
		{"  mcp: true", "  mcp: yes", "management.mcp: is neither true nor false"},
		{"  tls:\n    ca_file: /etc/syncbinder/tls/ca.pem\n", "", "database.tls: is needed for a database on another host"},
		{"listen: 127.0.0.1:8444\n", "listen: 0.0.0.0:8444\n  #", ""},
		{"role: write", "role: admin", "management.tokens[0].role: is none of read, write"},
		{"  - name: example", "  - name: Example", "tenants[0].name"},
		{"https://mail.example.com\n\n", "http://mail.example.com\n\n", "tenants[0].public_url: is no https address"},
		{"https://mail.example.com\n\n", "https://mail.example.com/dav\n\n", "tenants[0].public_url: is no https address"},
		{"        proxy_protocol: v2\n", "", "trusted_proxies: belongs together with proxy_protocol"},
		{"192.0.2.10", "proxy.example.com", "trusted_proxies[0]: is neither an address nor a network"},
		{"        # user: syncbinder\n", "        user: syncbinder\n", "login.nauthilus: exactly one is needed"},
		{"        - jmap\n\n", "        - imap\n\n", "login.passwords[2]: is none of caldav, carddav, jmap"},
		{"        resource: https://mail.example.com\n", "", "login.tokens.resource: is needed, or one in resources for caldav"},
		{"    # limits:\n", "    limits:\n      item_size: 100MiB\n", "limits: item_size is at most 64MiB"},
		{"      sharing: tenant", "      sharing: all", "people.sharing: is none of none, domain, tenant"},
		{"      sharing: tenant", "      sharing: domain", "tenants[0].directory: shows people to each other"},
		{"      sharing: tenant # without it, none\n", "", "people.delegates: needs people.sharing"},
		{"      per_person: 50 # at most; 0 is nobody\n      # refresh: 1h\n", "      per_person: 50\n      refresh: 1m\n", "subscriptions.refresh: is at least 5m"},
		{"per_person: 50", "per_person: 5000", "subscriptions.per_person: is at most 1000"},
		{"      per_person: 50 # at most; 0 is nobody\n", "      networks: [x]\n", "subscriptions.per_person: is needed for subscriptions"},
		{"    # limits:\n", "    limits:\n      items: 0\n", "limits.items: is needed"},
	} {
		n := strings.Replace(text, c.old, c.by, 1)
		if n == text {
			t.Errorf("%q is not in the example", c.old)
		}

		_, err := Parse([]byte(n))
		if c.want == "" && err == nil {
			continue
		}

		if err == nil || c.want == "" || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v", c.by, err)
		}
	}

	if _, err := Parse(nil); err == nil {
		t.Error("an empty configuration is accepted")
	}

	twice := text + text[strings.Index(text, "  - name: example"):]
	if _, err := Parse([]byte(twice)); err == nil || !strings.Contains(err.Error(), "tenants[1].name: is there twice") || !strings.Contains(err.Error(), "tenants[1].listen[0].address: is there twice") {
		t.Errorf("two equal tenants: %v", err)
	}
}
