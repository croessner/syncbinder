// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package credfile

import (
	"bytes"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// checkEvery is how often a handshake looks for changed files.
const checkEvery = time.Minute

// Certificate is a chain with its key. When the files change, both are read
// again, and replace the ones in use only if they fit together and are valid.
type Certificate struct {
	chain, key string
	log        *slog.Logger
	now        func() time.Time
	cur        atomic.Pointer[pair]

	mu      sync.Mutex // one check at a time; handshakes never wait for it
	checked time.Time
	failed  bool
}

type pair struct {
	tls.Certificate

	files [2]os.FileInfo
}

// LoadCertificate reads a chain and its key.
func LoadCertificate(chain, key string) (*Certificate, error) {
	c := &Certificate{chain: chain, key: key, log: slog.Default(), now: time.Now}

	p, err := c.read()
	if err != nil {
		return nil, err
	}

	c.cur.Store(p)
	c.checked = c.now()

	return c, nil
}

// stat follows symbolic links, so a switched link shows as another file.
func (c *Certificate) stat() (files [2]os.FileInfo, err error) {
	for i, name := range []string{c.chain, c.key} {
		if files[i], err = os.Stat(name); err != nil {
			return files, errors.New("a certificate or key file cannot be read")
		}
	}

	return files, nil
}

func same(a, b [2]os.FileInfo) bool {
	for i := range a {
		if !os.SameFile(a[i], b[i]) || !a[i].ModTime().Equal(b[i].ModTime()) || a[i].Size() != b[i].Size() {
			return false
		}
	}

	return true
}

// read reads both files and refuses them if they changed meanwhile.
func (c *Certificate) read() (*pair, error) {
	before, err := c.stat()
	if err != nil {
		return nil, err
	}

	chain, err1 := ReadFile(c.chain)
	key, err2 := ReadFile(c.key)

	if err := errors.Join(err1, err2); err != nil {
		return nil, err
	}

	cert, err := tls.X509KeyPair(chain, key)
	if err != nil {
		return nil, errors.New("chain and key do not form a key pair")
	}

	if !wholePEM(chain) {
		return nil, errors.New("the certificate file holds a damaged block")
	}

	after, err := c.stat()
	if err != nil {
		return nil, err
	}

	if !same(before, after) {
		return nil, errors.New("the files changed while they were read")
	}

	return &pair{cert, before}, nil
}

// wholePEM reports whether every block a file begins also decodes. The pair
// only proves its leaf: tls.X509KeyPair skips a cut-off intermediate.
func wholePEM(data []byte) bool {
	blocks := 0

	for rest := data; ; blocks++ {
		var b *pem.Block
		if b, rest = pem.Decode(rest); b == nil {
			return blocks == bytes.Count(data, []byte("-----BEGIN "))
		}
	}
}

// current returns the certificate for a handshake and looks at the files now
// and then. Only one handshake does; the others go on.
func (c *Certificate) current() *tls.Certificate {
	if c.mu.TryLock() {
		if now := c.now(); now.Sub(c.checked) >= checkEvery {
			c.checked = now
			c.check(now)
		}

		c.mu.Unlock()
	}

	return &c.cur.Load().Certificate
}

func (c *Certificate) check(now time.Time) {
	files, err := c.stat()
	if err == nil && same(files, c.cur.Load().files) {
		c.failed = false

		return
	}

	var next *pair
	if err == nil {
		next, err = c.read()
	}

	if err == nil && (now.Before(next.Leaf.NotBefore) || now.After(next.Leaf.NotAfter)) {
		err = errors.New("the certificate is outside its validity period")
	}

	if err != nil {
		// Once until a check succeeds, not at every one.
		if !c.failed {
			c.log.Error("changed certificate files refused, the previous certificate stays", "error", err)
		}

		c.failed = true

		return
	}

	c.failed = false
	c.cur.Store(next)
	c.log.Info("certificate files read again", "not_after", next.Leaf.NotAfter.UTC().Format(time.RFC3339))
}

// Until is when the certificate in use ends.
func (c *Certificate) Until() time.Time { return c.cur.Load().Leaf.NotAfter }
