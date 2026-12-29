// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package jmapserver

import (
	"context"
	"crypto/tls"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/croessner/syncbinder/internal/groupware"
)

// MailStore is the JMAP server that keeps the mail of the users. Events and
// contacts can take over files from there. Every request carries the
// credentials of the user who asked, and goes to the configured origin.
type MailStore struct {
	session *url.URL
	client  *http.Client
	timeout time.Duration

	mu   sync.Mutex
	seen map[string]mailSession // by user
}

type mailSession struct {
	account  string
	download string // path and query of the template
	at       time.Time
}

const (
	mailSessionAge  = 5 * time.Minute
	maxMailSessions = 4096
	maxSessionBytes = 4 << 20
)

var (
	errMailStore = errors.New("the mail store does not answer as expected")
	errNoFile    = errors.New("no such file")
	errFileSize  = errors.New("the file is too large")
)

// NewMailStore returns a client for the server with this session resource.
func NewMailStore(session string, tc *tls.Config, timeout time.Duration) (*MailStore, error) {
	u, err := url.Parse(session)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return nil, errors.New("the session URL of the mail store is no https URL")
	}

	return &MailStore{
		session: u, timeout: timeout, seen: map[string]mailSession{},
		client: &http.Client{
			Transport: &http.Transport{TLSClientConfig: tc, Proxy: nil, ForceAttemptHTTP2: true, MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second},
			// A redirect could carry the credentials elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// Close closes the connections that nobody uses.
func (m *MailStore) Close() { m.client.CloseIdleConnections() }

func (m *MailStore) get(ctx context.Context, authorization, target string, limit int64) (string, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.session.Scheme+"://"+m.session.Host+target, http.NoBody)
	if err != nil {
		return "", nil, fmt.Errorf("%w: a URL of its session cannot be used", errMailStore)
	}

	req.Header.Set("Authorization", authorization)
	req.Header.Set("User-Agent", "syncbinder")

	resp, err := m.client.Do(req)
	if err != nil {
		return "", nil, errMailStore // the error may quote the URL
	}

	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden:
		return "", nil, errNoFile // to a login without rights nothing is there
	default:
		return "", nil, fmt.Errorf("%w: status %d", errMailStore, resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))

	switch {
	case err != nil:
		return "", nil, errMailStore
	case int64(len(raw)) > limit:
		return "", nil, errFileSize
	}

	return resp.Header.Get("Content-Type"), raw, nil
}

// localPart is the path and query of a URL or template: the origin it names is
// not used. A relative reference needs a leading slash.
func localPart(v string) (string, bool) {
	if _, rest, ok := strings.Cut(v, "://"); ok {
		i := strings.IndexByte(rest, '/')
		if i < 0 {
			return "", false
		}

		v = rest[i:]
	}

	return v, strings.HasPrefix(v, "/") && !strings.HasPrefix(v, "//") && !strings.ContainsAny(v, "#\\\r\n ")
}

func (m *MailStore) open(ctx context.Context, u *groupware.User, authorization string) (mailSession, error) {
	key := u.Tenant.Name + "\x00" + u.Subject

	m.mu.Lock()
	s, ok := m.seen[key]
	m.mu.Unlock()

	if ok && time.Since(s.at) < mailSessionAge {
		return s, nil
	}

	_, raw, err := m.get(ctx, authorization, m.session.RequestURI(), maxSessionBytes)
	if errors.Is(err, errFileSize) {
		err = errMailStore
	}

	if err != nil {
		return s, err
	}

	var doc struct {
		Primary  map[string]string `json:"primaryAccounts"`
		Download string            `json:"downloadUrl"`
	}

	if json.Unmarshal(raw, &doc) != nil || doc.Primary[capMail] == "" {
		return s, fmt.Errorf("%w: its session names no account for mail", errMailStore)
	}

	s = mailSession{account: doc.Primary[capMail], at: time.Now()}
	if s.download, ok = localPart(doc.Download); !ok {
		return s, fmt.Errorf("%w: its session names no usable URL", errMailStore)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if len(m.seen) >= maxMailSessions {
		clear(m.seen)
	}

	m.seen[key] = s

	return s, nil
}

// file reads a file that the user may read there.
func (m *MailStore) file(ctx context.Context, u *groupware.User, authorization, id string, limit int64) (string, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()

	s, err := m.open(ctx, u, authorization)
	if err != nil {
		return "", nil, err
	}

	target := strings.NewReplacer("{accountId}", url.PathEscape(s.account), "{blobId}", url.PathEscape(id), "{name}", "file", "{type}", "application%2Foctet-stream").Replace(s.download)

	_, data, err := m.get(ctx, authorization, target, limit)
	if err != nil {
		return "", nil, err
	}

	// The store does not say which type a part of a message has.
	return http.DetectContentType(data), data, nil
}
