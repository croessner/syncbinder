// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/config"
	"github.com/croessner/syncbinder/internal/credfile"
)

// client talks to the administration.
type client struct {
	url, tokenFile, caFile, certFile, keyFile string

	http  *http.Client
	token string
}

func (c *client) connect() error {
	if c.http != nil {
		return nil
	}

	u, err := url.Parse(c.url)
	if err != nil || u.Host == "" || u.Scheme != "https" && (u.Scheme != "http" || !loopback(u.Hostname())) {
		return errors.New("--url is no https address (http only for this computer)")
	}

	if c.tokenFile == "" {
		return errors.New("--token-file or SYNCBINDER_TOKEN_FILE is needed")
	}

	if c.token, err = credfile.Secret(c.tokenFile, "token file"); err != nil {
		return err
	}

	t, err := credfile.Client(&config.ClientTLS{CAFile: c.caFile, CertFile: c.certFile, KeyFile: c.keyFile}, u.Hostname())
	if err != nil {
		return err
	}

	c.http = &http.Client{
		Transport: &http.Transport{TLSClientConfig: t, Proxy: nil}, Timeout: 10 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	return nil
}

func loopback(host string) bool { return host == "localhost" || host == "127.0.0.1" || host == "::1" }

// path builds an address from parts that are escaped.
func path(parts ...string) string {
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}

	return "/v1/" + strings.Join(parts, "/")
}

func account(tenant, subject string, more ...string) string {
	return path(append([]string{"tenants", tenant, "accounts", subject}, more...)...)
}

// failure is an answer that says what went wrong.
type failure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (f *failure) Error() string { return f.Message + " (" + f.Code + ")" }

// call sends a request and returns the body of the answer.
func (c *client) call(ctx context.Context, method, path string, body any) ([]byte, error) {
	if err := c.connect(); err != nil {
		return nil, err
	}

	var (
		data      []byte
		mediaType = "application/octet-stream"
		err       error
	)

	switch body := body.(type) {
	case nil:
	case []byte:
		data = body
	default:
		mediaType = "application/json"

		if data, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}

	r, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.url, "/")+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}

	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("Content-Type", mediaType)

	w, err := c.http.Do(r)
	if err != nil {
		return nil, err
	}

	defer func() { _ = w.Body.Close() }()

	answer, err := io.ReadAll(w.Body)
	if err != nil {
		return nil, err
	}

	if w.StatusCode/100 != 2 {
		f := &failure{}
		if json.Unmarshal(answer, f) != nil || f.Code == "" {
			return nil, fmt.Errorf("the server answered %s", w.Status)
		}

		return nil, f
	}

	return answer, nil
}

// get reads an answer into v.
func (c *client) get(ctx context.Context, path string, v any) ([]byte, error) {
	raw, err := c.call(ctx, http.MethodGet, path, nil)
	if err == nil {
		err = json.Unmarshal(raw, v)
	}

	return raw, err
}

func indented(v any) ([]byte, error) {
	raw, err := json.Marshal(v, jsontext.WithIndent("  "), json.Deterministic(true))

	return append(raw, '\n'), err
}

func env(name, standard string) string { return cmp.Or(os.Getenv(name), standard) }
