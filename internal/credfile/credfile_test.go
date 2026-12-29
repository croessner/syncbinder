// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package credfile

import (
	"crypto/tls"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/config"
	"github.com/croessner/syncbinder/internal/testpki"
)

func write(t *testing.T, dir, name, text string) string {
	t.Helper()

	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	return p
}

func TestSecret(t *testing.T) {
	dir := t.TempDir()

	for text, want := range map[string]string{
		"synthetic": "synthetic", "synthetic\n": "synthetic", "synthetic\r\n": "synthetic", "": "", "\n": "", "synthetic\nvalue\n": "", "synthetic\x01": "",
		strings.Repeat("a", MaxBytes+1): "",
	} {
		got, err := Secret(write(t, dir, "secret", text), "the.setting")
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%.20q: %q, %v", text, got, err)
		}

		if err != nil && (!strings.HasPrefix(err.Error(), "the.setting: ") || strings.Contains(err.Error(), "synthetic")) {
			t.Errorf("%.20q: error %q", text, err)
		}
	}

	for _, path := range []string{dir, filepath.Join(dir, "missing")} {
		if _, err := Secret(path, "s"); err == nil {
			t.Errorf("%s was read", path)
		}
	}
}

// shake connects client and server.
func shake(t *testing.T, server, client *tls.Config) error {
	t.Helper()

	l, err := tls.Listen("tcp", "127.0.0.1:0", server)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = l.Close() }()

	done := make(chan error, 1)

	go func() {
		c, err := l.Accept()
		if err == nil {
			err = c.(*tls.Conn).HandshakeContext(t.Context()) //nolint:forcetypeassert // it is one
			_ = c.Close()
		}

		done <- err
	}()

	c, err := (&tls.Dialer{Config: client}).DialContext(t.Context(), "tcp", l.Addr().String())
	if err == nil {
		_ = c.Close()
	}

	return errors.Join(err, <-done)
}

func TestTLS(t *testing.T) {
	dir := t.TempDir()
	ca, other := testpki.NewCA(t, "one"), testpki.NewCA(t, "other")
	root := write(t, dir, "ca.pem", string(ca.PEM))
	chain, key := ca.Server(t, "sync.example.com").Write(t, t.TempDir())
	mine, mineKey := ca.Client(t, "client").Write(t, t.TempDir())
	theirs, theirsKey := other.Client(t, "client").Write(t, t.TempDir())

	server, err := Server(&config.ServerTLS{CertFile: chain, KeyFile: key, ClientCAFile: root})
	if err != nil {
		t.Fatal(err)
	}

	for name, c := range map[string]struct {
		config *config.ClientTLS
		host   string
		ok     bool
	}{
		"good":           {&config.ClientTLS{CAFile: root, CertFile: mine, KeyFile: mineKey}, "sync.example.com", true},
		"other name":     {&config.ClientTLS{CAFile: root, CertFile: mine, KeyFile: mineKey}, "example.com", false},
		"set name":       {&config.ClientTLS{CAFile: root, CertFile: mine, KeyFile: mineKey, ServerName: "sync.example.com"}, "example.com", true},
		"no certificate": {&config.ClientTLS{CAFile: root}, "sync.example.com", false},
		"foreign":        {&config.ClientTLS{CAFile: root, CertFile: theirs, KeyFile: theirsKey}, "sync.example.com", false},
		"system roots":   {nil, "sync.example.com", false},
	} {
		client, err := Client(c.config, c.host)
		if err != nil {
			t.Fatal(name, err)
		}

		if err := shake(t, server, client); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}

	empty := write(t, dir, "empty.pem", "nothing")

	for _, c := range []*config.ClientTLS{{CAFile: empty}, {CAFile: filepath.Join(dir, "missing")}, {CertFile: mine, KeyFile: key}} {
		if _, err := Client(c, "h"); err == nil {
			t.Errorf("%+v is accepted", c)
		}
	}
}

func replace(t *testing.T, from, to string) {
	t.Helper()

	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(to+".new", data, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(to+".new", to); err != nil {
		t.Fatal(err)
	}
}

// A new certificate is used without a restart, but only once its key fits.
func TestRotation(t *testing.T) {
	ca := testpki.NewCA(t, "one")
	chain, key := ca.Server(t, "old.example.com").Write(t, t.TempDir())
	chain2, key2 := ca.Server(t, "new.example.com").Write(t, t.TempDir())

	c, err := LoadCertificate(chain, key)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	c.now = func() time.Time { return now }

	name := func() string {
		now = now.Add(2 * checkEvery)

		return c.current().Leaf.DNSNames[0]
	}

	if n := name(); n != "old.example.com" {
		t.Error(n)
	}

	replace(t, chain2, chain)

	if n := name(); n != "old.example.com" {
		t.Errorf("%s, though the key does not fit", n)
	}

	replace(t, key2, key)

	if n := name(); n != "new.example.com" {
		t.Errorf("%s, though chain and key are new", n)
	}
}
