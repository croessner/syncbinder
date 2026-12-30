// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package server

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/v2"
	"encoding/pem"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/config"
	"github.com/croessner/syncbinder/internal/httpserve"
	"github.com/croessner/syncbinder/internal/nauthilus/nauthilustest"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/storetest"
	"github.com/croessner/syncbinder/internal/testpki"
)

const settings = `
database: {host: /unused}
management:
  listen: 127.0.0.1:0
  mcp: true
  tokens: [{name: test, file: DIR/admin, role: write}, {name: mail, file: DIR/mail, role: mail}]
metrics: {listen: "127.0.0.1:0"}
tenants:
  - name: example
    time_zone: Europe/Berlin
    public_url: https://mail.example.com
    listen:
      - address: 127.0.0.1:0
        tls: {cert_file: DIR/chain.pem, key_file: DIR/key.pem}
      - address: localhost:0
        proxy_protocol: v1
        trusted_proxies: [127.0.0.0/8, "::1"]
    people: {sharing: tenant, delegates: true}
    links: {public_url: "https://calendars.example.com", listen: [{address: "127.0.0.1:0"}]}
    login:
      nauthilus: {endpoint: "NAUTHILUS", tls: {ca_file: DIR/nauthilus.pem}, user: service, password_file: DIR/service}
      passwords: [caldav, jmap]
      tokens:
        protocols: [carddav, jmap]
        issuer: https://login.example.com
        introspection_url: INTROSPECTION
        client_id: check
        client_secret_file: DIR/service
        tls: {ca_file: DIR/introspection.pem}
        resource: https://mail.example.com
        calendar_scopes: [calendars]
        contact_scopes: [contacts]
`

type peers struct {
	*testing.T

	store  *store.Store
	login  *nauthilustest.Server
	config *config.Config
	client *http.Client
	log    io.Writer // nil for the output of the test
}

func newPeers(t *testing.T) *peers {
	t.Helper()

	dir := t.TempDir()
	write := func(name string, data []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	p := &peers{T: t, store: storetest.Open(t)}
	storetest.LetShare(t, p.store, "example")
	p.login = nauthilustest.Start(t, "service", "synthetic-service", map[string]nauthilustest.Identity{
		"anna@example.com": {Password: "synthetic", Account: "anna@example.com", UniqueID: "anna", DisplayName: "Anna"},
	})

	tokens := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.PostFormValue("token")

		w.Header().Set("Content-Type", "application/json")
		_ = json.MarshalWrite(w, map[string]any{
			"active": strings.HasPrefix(token, "good"), "iss": "https://login.example.com", "aud": []string{"https://mail.example.com"}, "sub": "anna", "username": "anna@example.com",
			"client_id": "program", "exp": time.Now().Add(time.Hour).Unix(), "scope": strings.TrimPrefix(token, "good-"),
		})
	}))
	t.Cleanup(tokens.Close)

	ca := testpki.NewCA(t, "server")
	leaf := ca.Server(t, "127.0.0.1")

	write("chain.pem", leaf.ChainPEM)
	write("key.pem", leaf.KeyPEM)
	write("nauthilus.pem", p.login.CA.PEM)
	write("introspection.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tokens.Certificate().Raw}))
	write("service", []byte("synthetic-service\n"))
	write("admin", []byte("synthetic-token-of-the-admin\n"))
	write("mail", []byte("synthetic-token-of-the-mail-server\n"))

	c, err := config.Parse([]byte(strings.NewReplacer("DIR", dir, "NAUTHILUS", p.login.Addr, "INTROSPECTION", tokens.URL).Replace(settings)))
	if err != nil {
		t.Fatal(err)
	}

	p.config = c

	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(ca.PEM)
	p.client = &http.Client{
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	t.Cleanup(p.client.CloseIdleConnections)

	return p
}

// instance is a running server.
type instance struct {
	front, proxied, links, admin, metrics string

	stop func() error
}

func (p *peers) start() *instance {
	p.Helper()

	ctx, cancel := context.WithCancel(p.Context())
	up, done := make(chan []*httpserve.Listener, 1), make(chan error, 1)

	go func() {
		done <- run(ctx, p.store, p.config, slog.New(slog.NewTextHandler(cmp.Or(p.log, p.Output()), &slog.HandlerOptions{Level: slog.LevelDebug})), func(l []*httpserve.Listener) { up <- l })
	}()

	i := &instance{}
	i.stop = func() error {
		cancel()

		if done == nil {
			return nil
		}

		defer func() { done = nil }()

		return <-done
	}

	p.Cleanup(func() { _ = i.stop() })

	select {
	case l := <-up:
		i.front, i.proxied, i.links = "https://"+l[0].Addr().String(), l[1].Addr().String(), "http://"+l[2].Addr().String()
		i.admin, i.metrics = "http://"+l[3].Addr().String(), "http://"+l[4].Addr().String()
	case err := <-done:
		done = nil

		p.Fatal(err)
	}

	return i
}

type answer struct {
	*http.Response

	text string
}

func (p *peers) do(method, url, login, body string) *answer {
	p.Helper()

	r, err := http.NewRequestWithContext(p.Context(), method, url, strings.NewReader(body))
	if err != nil {
		p.Fatal(err)
	}

	if token, ok := strings.CutPrefix(login, "Bearer "); ok {
		r.Header.Set("Authorization", "Bearer "+token)
	} else if login != "" {
		r.SetBasicAuth("anna@example.com", login)
	}

	if strings.HasPrefix(body, "{") {
		r.Header.Set("Content-Type", "application/json")
	}

	r.Header.Set("Depth", "0")
	r.Header.Set("Accept", "application/json, text/event-stream")

	w, err := p.client.Do(r)
	if err != nil {
		p.Fatal(err)
	}

	defer func() { _ = w.Body.Close() }()

	text, err := io.ReadAll(w.Body)
	if err != nil {
		p.Fatal(err)
	}

	return &answer{w, string(text)}
}

func (p *peers) want(status int, texts []string, method, url, login, body string) *answer {
	p.Helper()

	a := p.do(method, url, login, body)
	if a.StatusCode != status {
		p.Errorf("%s %s: %d instead of %d: %s", method, url, a.StatusCode, status, a.text)
	}

	for _, t := range texts {
		if !strings.Contains(a.text, t) {
			p.Errorf("%s %s: %q is not in %s", method, url, t, a.text)
		}
	}

	return a
}

func TestEntrance(t *testing.T) {
	p := newPeers(t)
	i := p.start()

	p.want(204, nil, "GET", i.front+"/healthz", "", "")
	p.want(204, nil, "GET", i.front+"/jmap/healthz", "", "")
	p.want(404, nil, "GET", i.front+"/", "", "")

	if l := p.want(301, nil, "PROPFIND", i.front+"/.well-known/caldav", "", "").Header.Get("Location"); l != "/caldav/" {
		t.Error(l)
	}

	// Without a login each entrance names the ways that it knows.
	const bearer = `Bearer realm="SyncBinder", scope="contacts", resource_metadata="https://mail.example.com/.well-known/oauth-protected-resource/carddav/"`

	if h := p.want(401, nil, "PROPFIND", i.front+"/carddav/", "", "").Header.Values("Www-Authenticate"); len(h) != 1 || h[0] != bearer {
		t.Errorf("%q", h)
	}

	if h := p.want(401, nil, "PROPFIND", i.front+"/caldav/", "", "").Header.Values("Www-Authenticate"); len(h) != 1 || !strings.HasPrefix(h[0], "Basic ") {
		t.Errorf("%q", h)
	}

	if h := p.want(401, nil, "GET", i.front+"/.well-known/jmap", "Bearer wrong", "").Header.Values("Www-Authenticate"); len(h) != 2 || !strings.Contains(h[1], `error="invalid_token"`) {
		t.Errorf("%q", h)
	}

	if h := p.want(403, nil, "PROPFIND", i.front+"/carddav/", "Bearer good-calendars", "").Header.Values("Www-Authenticate"); len(h) != 1 || !strings.Contains(h[0], `error="insufficient_scope"`) {
		t.Errorf("%q", h)
	}

	const metadata = "/.well-known/oauth-protected-resource"

	p.want(200, []string{`"resource":"https://mail.example.com/carddav/"`, `"scopes_supported":["contacts"]`, `"authorization_servers":["https://login.example.com"]`}, "GET", i.front+metadata+"/carddav/", "", "")
	p.want(200, []string{`"resource":"https://mail.example.com/.well-known/jmap"`, `"scopes_supported":["calendars","contacts"]`}, "GET", i.front+metadata+"/.well-known/jmap", "", "")
	p.want(404, nil, "GET", i.front+metadata+"/caldav/", "", "") // no tokens there
	p.want(404, nil, "GET", i.front+metadata, "", "")

	if h := p.want(204, nil, "OPTIONS", i.front+"/caldav/", "", "").Header.Get("Dav"); !strings.Contains(h, "calendar-access") {
		t.Error(h)
	}

	p.want(207, []string{"/caldav/principals/"}, "PROPFIND", i.front+"/caldav/", "synthetic", `<propfind xmlns="DAV:"><prop><current-user-principal/></prop></propfind>`)
	p.want(207, nil, "PROPFIND", i.front+"/carddav/", "Bearer good-contacts", "")

	a := p.want(200, []string{"urn:ietf:params:jmap:calendars", "https://mail.example.com/jmap/"}, "GET", i.front+"/.well-known/jmap", "synthetic", "")
	if a.ProtoMajor != 2 {
		t.Error("no HTTP/2")
	}

	if a := p.want(200, []string{"urn:ietf:params:jmap:contacts"}, "GET", i.front+"/.well-known/jmap", "Bearer good-contacts", ""); strings.Contains(a.text, "jmap:calendars") {
		t.Errorf("a token for contacts sees calendars: %s", a.text)
	}

	p.login.SetDown(true)

	if h := p.want(503, nil, "PROPFIND", i.front+"/caldav/", "synthetic", "").Header.Get("Retry-After"); h == "" {
		t.Error("no Retry-After")
	}

	p.want(200, []string{
		`syncbinder_requests_total{tenant="example",protocol="caldav",status="207"} 1`, `syncbinder_database_up 1`, `syncbinder_info{version="`, `syncbinder_event_streams{tenant="example"} 0`,
		`syncbinder_logins_total{tenant="example",protocol="jmap",way="password"`,
	}, "GET", i.metrics+"/metrics", "", "")

	if err := i.stop(); err != nil {
		t.Error(err)
	}
}

// The address in the PROXY header is what Nauthilus gets to see.
func TestProxied(t *testing.T) {
	p := newPeers(t)
	i := p.start()

	ask := func(header string) string {
		c, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", i.proxied)
		if err != nil {
			t.Fatal(err)
		}

		defer func() { _ = c.Close() }()

		_ = c.SetDeadline(time.Now().Add(20 * time.Second))

		if _, err := io.WriteString(c, header+"PROPFIND /caldav/ HTTP/1.1\r\nHost: x\r\nConnection: close\r\nDepth: 0\r\nAuthorization: Basic YW5uYUBleGFtcGxlLmNvbTpzeW50aGV0aWM=\r\n\r\n"); err != nil {
			t.Fatal(err)
		}

		line, _ := bufio.NewReader(c).ReadString('\n')

		return strings.TrimSpace(line)
	}

	if got := ask("PROXY TCP4 192.0.2.7 192.0.2.1 1234 443\r\n"); got != "HTTP/1.1 207 Multi-Status" {
		t.Error(got)
	}

	if got := ask(""); got != "" {
		t.Errorf("an answer without a PROXY header: %s", got)
	}

	seen := p.login.Requests()
	if len(seen) != 1 || seen[0].ClientIP != "192.0.2.7" || seen[0].Protocol != "caldav" {
		t.Errorf("%+v", seen)
	}
}

// What one instance changes, the event stream of another one tells.
func TestTwoInstances(t *testing.T) {
	p := newPeers(t)
	one, two := p.start(), p.start()

	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, two.front+"/jmap/eventsource/?types=*&closeafter=no&ping=0", nil)
	if err != nil {
		t.Fatal(err)
	}

	r.SetBasicAuth("anna@example.com", "synthetic")

	w, err := p.client.Do(r)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = w.Body.Close() }()

	if w.StatusCode != http.StatusOK {
		t.Fatal(w.Status)
	}

	lines := make(chan string, 100)

	go func() {
		defer close(lines)

		for s := bufio.NewScanner(w.Body); s.Scan(); {
			if strings.HasPrefix(s.Text(), "data:") {
				lines <- s.Text()
			}
		}
	}()

	body := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\nBEGIN:VEVENT\r\nUID:a\r\nDTSTAMP:20260101T000000Z\r\nDTSTART:20260105T090000Z\r\nSUMMARY:Test\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	home := p.want(207, nil, "PROPFIND", one.front+"/caldav/", "synthetic", `<propfind xmlns="DAV:"><prop><current-user-principal/></prop></propfind>`).text
	_, id, _ := strings.Cut(home, "/caldav/principals/")
	id, _, _ = strings.Cut(id, "/")

	p.want(201, nil, "PUT", one.front+"/caldav/calendars/"+id+"/default/a.ics", "synthetic", body)

	timeout := time.After(15 * time.Second)

	for found := false; !found; {
		select {
		case l := <-lines:
			found = strings.Contains(l, "CalendarEvent")
		case <-timeout:
			t.Fatal("the other instance told nothing")
		}
	}

	begin := time.Now()

	if err := two.stop(); err != nil {
		t.Error(err)
	}

	if d := time.Since(begin); d > 5*time.Second {
		t.Errorf("an open event stream held the end up for %s", d)
	}
}

func TestAssistants(t *testing.T) {
	p := newPeers(t)
	i := p.start()

	const key = "Bearer synthetic-token-of-the-admin"

	call := func(login, method, params string) *answer {
		return p.do("POST", i.admin+"/mcp", login, `{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`)
	}

	if a := call("Bearer wrong", "tools/list", "{}"); a.StatusCode != 401 {
		t.Errorf("%d", a.StatusCode)
	}

	for _, c := range [][3]string{
		{"tools/list", "{}", `"accounts_list"`},
		{"tools/call", `{"name":"status","arguments":{}}`, `"time_zones"`},
		{"tools/call", `{"name":"accounts_list","arguments":{"tenant":"example"}}`, `"items":[]`},
		{"tools/call", `{"name":"account_get","arguments":{"tenant":"example","subject":"nobody"}}`, `not_found`},
	} {
		if a := call(key, c[0], c[1]); a.StatusCode != 200 || !strings.Contains(a.text, c[2]) {
			t.Errorf("%s %s: %d %s", c[0], c[1], a.StatusCode, a.text)
		}
	}
}

// Somebody without an account reads a calendar under its address, and nothing
// else is there.
func TestLinks(t *testing.T) {
	var log bytes.Buffer

	p := newPeers(t)
	p.log = &log
	i := p.start()

	const (
		key     = "Bearer synthetic-token-of-the-admin"
		account = "/v1/tenants/example/accounts/anna"
	)

	p.want(200, []string{"https://syncbinder.de/jmap/calendar-links"}, "GET", i.front+"/.well-known/jmap", "synthetic", "")

	var a struct {
		Collections []struct{ ID, Kind string } `json:"collections"`
	}

	if err := json.Unmarshal([]byte(p.want(200, nil, "GET", i.admin+account, key, "").text), &a, json.MatchCaseInsensitiveNames(true)); err != nil {
		t.Fatal(err)
	}

	calendar := a.Collections[slices.IndexFunc(a.Collections, func(c struct{ ID, Kind string }) bool { return c.Kind == "calendar" })].ID

	link := func(at, body string) (id, path string) {
		var l struct{ ID, URL string }
		if err := json.Unmarshal([]byte(p.want(201, nil, "POST", i.admin+account+"/links"+at, key, body).text), &l, json.MatchCaseInsensitiveNames(true)); err != nil {
			t.Fatal(err)
		}

		path, ok := strings.CutPrefix(l.URL, "https://calendars.example.com")
		if !ok {
			t.Fatal(l.URL)
		}

		return l.ID, path
	}

	id, path := link("", `{"collection":"`+calendar+`","name":"Family","details":true}`)

	w := p.want(200, []string{"BEGIN:VCALENDAR", "X-WR-CALNAME:Calendar"}, "GET", i.links+path, "", "")
	for name, value := range map[string]string{"Content-Type": "text/calendar; charset=utf-8", "X-Robots-Tag": "noindex, nofollow", "Referrer-Policy": "no-referrer", "Cache-Control": "private, no-cache"} {
		if w.Header.Get(name) != value {
			t.Errorf("%s: %q", name, w.Header.Get(name))
		}
	}

	r, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, i.links+path, nil)
	r.Header.Set("If-None-Match", w.Header.Get("ETag"))

	if again, err := p.client.Do(r); err != nil || again.StatusCode != http.StatusNotModified || again.Body.Close() != nil {
		t.Error(again, err)
	}

	if h := p.want(200, nil, "HEAD", i.links+path, "", ""); h.text != "" {
		t.Error(h.text)
	}

	p.want(405, nil, "PUT", i.links+path, "", "x")
	p.want(404, nil, "GET", i.links+path[:len(path)-6]+"A.ics", "", "")
	p.want(404, nil, "GET", i.links+"/jmap/api", "synthetic", "")
	p.want(404, nil, "PROPFIND", i.links+"/caldav/", "synthetic", "")
	p.want(404, nil, "GET", i.links+"/healthz", "", "")
	p.want(404, nil, "GET", i.front+path, "", "")

	secret := strings.TrimSuffix(path[strings.LastIndex(path, "/")+1:], ".ics")

	for _, a := range []*answer{
		p.want(200, []string{id, `"last_used": "`}, "GET", i.admin+account+"/links", key, ""),
		p.want(200, []string{id}, "POST", i.admin+"/mcp", key, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"account_links","arguments":{"tenant":"example","subject":"anna"}}}`),
	} {
		if strings.Contains(a.text, secret) {
			t.Error("a list tells the address")
		}
	}

	p.want(400, nil, "POST", i.admin+account+"/links", key, `{"collection":"nothing"}`)
	p.want(404, nil, "POST", i.admin+account+"/links/nothing/renew", key, "")

	next, now := link("/"+id+"/renew", "")

	p.want(404, nil, "GET", i.links+path, "", "")
	p.want(200, []string{"X-WR-CALNAME:Calendar"}, "GET", i.links+now, "", "")

	// Nothing is shown of somebody who cannot log in any more, or while nobody
	// knows.
	p.login.SetDown(true)

	if h := p.want(503, nil, "GET", i.links+now, "", "").Header.Get("Retry-After"); h == "" {
		t.Error("no Retry-After")
	}

	p.login.SetDown(false)
	p.want(204, nil, "DELETE", i.admin+account+"/links/"+next, key, "")
	p.want(404, nil, "GET", i.links+now, "", "")
	p.want(404, nil, "DELETE", i.admin+account+"/links/"+next, key, "")
	p.want(200, []string{`syncbinder_requests_total{tenant="example",protocol="links",status="200"} 3`}, "GET", i.metrics+"/metrics", "", "")

	if err := i.stop(); err != nil {
		t.Error(err)
	}

	for _, path := range []string{path, now} {
		if strings.Contains(log.String(), path[strings.LastIndex(path, "/")+1:]) {
			t.Error("the log has an address")
		}
	}
}

// The mail server may hand in messages and nothing else.
func TestMessageOfMailServer(t *testing.T) {
	p := newPeers(t)
	i := p.start()

	const (
		key  = "Bearer synthetic-token-of-the-mail-server"
		path = "/v1/tenants/example/messages"
	)

	p.want(200, []string{`"ignored"`, `"no_calendar"`}, "POST", i.admin+path, key, `{"account":"anna@example.com","calendar":"BEGIN:VCALENDAR"}`)
	p.want(400, []string{`"invalid"`}, "POST", i.admin+path, key, `{"account":"anna@example.com"}`)
	p.want(404, nil, "POST", i.admin+"/v1/tenants/other/messages", key, `{"account":"anna@example.com","calendar":"x"}`)
	p.want(403, nil, "GET", i.admin+"/v1/tenants", key, "")
	p.want(403, nil, "POST", i.admin+"/mcp", key, `{}`)
	p.want(401, nil, "POST", i.admin+path, "", `{}`)
}

// An empty database is prepared, and one of a newer program is left alone.
func TestPrepare(t *testing.T) {
	st, err := store.Open(t.Context(), storetest.Config(t, true))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var log bytes.Buffer

	c := &config.Config{}
	l := slog.New(slog.NewTextHandler(&log, nil))

	for range 2 {
		if err := Prepare(t.Context(), st, c, l); err != nil {
			t.Fatal(err)
		}
	}

	if n := strings.Count(log.String(), "time zone rules stored"); n != 1 {
		t.Errorf("rules stored %d times:\n%s", n, &log)
	}

	if active, _, _, err := st.ZoneVersions(t.Context()); active == "" || err != nil {
		t.Errorf("%q, %v", active, err)
	}
}
