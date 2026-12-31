// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package front is the entrance for the users of a tenant: it finds out which
// protocol a request belongs to and who sends it, and hands it on.
package front

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/alarm"
	"github.com/croessner/syncbinder/internal/buildinfo"
	"github.com/croessner/syncbinder/internal/config"
	"github.com/croessner/syncbinder/internal/credfile"
	"github.com/croessner/syncbinder/internal/davserver"
	"github.com/croessner/syncbinder/internal/feeds"
	"github.com/croessner/syncbinder/internal/gate"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jmapserver"
	"github.com/croessner/syncbinder/internal/login"
	"github.com/croessner/syncbinder/internal/metrics"
	"github.com/croessner/syncbinder/internal/post"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/submission"
	"github.com/croessner/syncbinder/internal/trace"
	"github.com/croessner/syncbinder/internal/webpush"
)

const (
	wellKnown = "/.well-known/"
	metadata  = wellKnown + "oauth-protected-resource"

	// slotWait is the longest wait for a place.
	slotWait   = 5 * time.Second
	healthTime = 2 * time.Second

	// directoryLook is the pause before looking again whether the address book
	// of the organization has to be renewed.
	directoryLook = time.Minute
	// directoryAgain is the pause after a failure.
	directoryAgain = 5 * time.Minute
)

// Metrics are the counters of all tenants.
type Metrics struct {
	requests, logins, methods, pushes, mails, alerts, feeds *metrics.Counter
	seconds                                                 *metrics.Histogram

	// Tracer follows requests; nil follows none.
	Tracer *trace.Tracer
}

// NewMetrics registers the counters.
func NewMetrics(r *metrics.Registry) *Metrics {
	return &Metrics{
		requests: r.Counter("syncbinder_requests_total", "Requests of users, without event streams that are still open.", "tenant", "protocol", "status"),
		logins:   r.Counter("syncbinder_logins_total", "Checked logins.", "tenant", "protocol", "way", "cause"),
		methods:  r.Counter("syncbinder_jmap_methods_total", "Method calls of JMAP.", "tenant", "method", "result"),
		pushes:   r.Counter("syncbinder_push_messages_total", "Messages to programs that do not run.", "tenant", "result"),
		mails:    r.Counter("syncbinder_mails_total", "Attempts to hand mails about events to SwitchPost.", "tenant", "result"),
		alerts:   r.Counter("syncbinder_alerts_total", "Alerts of events that were due.", "tenant", "result"),
		feeds:    r.Counter("syncbinder_subscription_reads_total", "Attempts to read calendars elsewhere.", "tenant", "result"),
		seconds: r.Histogram("syncbinder_request_seconds", "Time to answer a request, without event streams.",
			[]float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}, "tenant", "protocol"),
	}
}

type checker interface {
	Check(r *http.Request, protocol string) (*groupware.User, error)
	Ways(protocol string) (password, token bool)
	Still(ctx context.Context, u *groupware.User) (bool, error)
	People(ctx context.Context, names config.DirectoryAttributes) ([]groupware.Contact, error)
	Forget()
	Close()
}

// Front answers the requests for a tenant.
type Front struct {
	Tenant   *groupware.Tenant
	JMAP     *jmapserver.Server
	settings *config.Tenant
	service  *groupware.Service
	metrics  *Metrics
	log      *slog.Logger
	login    checker
	mail     *jmapserver.MailStore
	pushes   *webpush.Client
	office   *post.Office
	clock    *alarm.Clock
	feeds    *feeds.Keeper
	mailer   *submission.Client
	dav      map[string]*davserver.Server
	// asking bounds those whose login is not checked yet, and places the
	// others.
	asking, places *gate.Gate
	ending         context.Context //nolint:containedctx // it ends with the front, not with a call
	end            context.CancelFunc
}

var scopes = map[string]groupware.Scope{config.ShareDomain: groupware.SameDomain, config.ShareTenant: groupware.WholeTenant}

// Tenant is what the rules need to know of a tenant.
func Tenant(c *config.Tenant) *groupware.Tenant {
	l := groupware.DefaultLimits
	l.ItemBytes, l.FileBytes, l.Items, l.Bytes = int(c.Limits.ItemSize), int(c.Limits.FileSize), int64(c.Limits.Items), int64(c.Limits.Storage)
	l.Collections, l.Participants, l.Occurrences, l.SearchedDuration = c.Limits.Collections, c.Limits.Participants, c.Limits.Occurrences, c.Limits.SearchPeriod.Std()

	t := &groupware.Tenant{Name: c.Name, TimeZone: c.TimeZone, CalendarName: c.CalendarName, TaskListName: c.TaskListName, AddressBookName: c.AddressBookName, Limits: l, Tasks: c.JMAPTasks, Enter: c.Mail.Invitations == config.Enter, Links: strings.TrimSuffix(c.Links.PublicURL, "/"), Feeds: c.Subscriptions.PerPerson > 0,
		People: groupware.People{Sharing: scopes[c.People.Sharing], Delegates: c.People.Delegates}}
	if c.Mail.SwitchPost.Endpoint != "" {
		t.Mail = &groupware.Mailing{Language: c.Mail.Language, ProdID: ProdID(), PerDay: int64(c.Mail.PerDay)}
	}

	return t
}

// ProdID names the program in the files that it writes.
func ProdID() string { return "-//SyncBinder//SyncBinder " + buildinfo.Effective() + "//EN" }

// New prepares everything for a tenant. It does not connect to anything yet.
func New(s *groupware.Service, t *groupware.Tenant, c *config.Tenant, m *Metrics, log *slog.Logger) (*Front, error) {
	k, err := login.New(s, t, c.Login, log)
	if err != nil {
		return nil, err
	}

	log = log.With("tenant", c.Name)

	k.Count = func(protocol, way, cause string) { m.logins.Inc(c.Name, protocol, way, cause) }

	f := &Front{
		Tenant: t, settings: c, service: s, metrics: m, log: log, login: k,
		dav: map[string]*davserver.Server{
			config.CalDAV: davserver.NewCalDAV(s, t, ProdID(), c.PublicURL, log), config.CardDAV: davserver.NewCardDAV(s, ProdID(), c.PublicURL, log),
		},
		asking: gate.New(c.Limits.Concurrent, (c.Limits.Concurrent+1)/2, slotWait),
		places: gate.New(c.Limits.Concurrent, c.Limits.ConcurrentPerUser, slotWait),
	}

	f.ending, f.end = context.WithCancel(context.Background())

	if c.MailStore.SessionURL != "" {
		t, err := credfile.Client(c.MailStore.TLS, "")
		if err == nil {
			f.mail, err = jmapserver.NewMailStore(c.MailStore.SessionURL, t, c.MailStore.Timeout.Std())
		}

		if err != nil {
			f.end()
			k.Close()

			return nil, err
		}
	}

	push, err := f.push(k)
	if err == nil {
		err = errors.Join(f.openOffice(), f.openFeeds())
	}

	if err != nil {
		f.Close()

		return nil, err
	}

	f.clock = &alarm.Clock{
		Service: s, Tenant: t, Still: k.Still, Count: func(result string) { m.alerts.Inc(c.Name, result) }, Log: log,
	}

	f.JMAP = jmapserver.New(s, jmapserver.Options{
		Tenant: t, Push: push, ProdID: ProdID(), Feeds: f.feeds,
		PublicURL: f.origin(), Requests: c.Limits.ConcurrentPerUser, Streams: c.Limits.EventStreams, StreamsEach: c.Limits.EventStreamsPerUser, Mail: f.mail, Log: log,
		Count: func(method, result string) {
			m.methods.Inc(c.Name, strings.ToLower(strings.ReplaceAll(method, "/", ".")), strings.ToLower(result))
		},
	})

	return f, nil
}

// push prepares the messages to programs that do not run, nil without a key.
func (f *Front) push(k *login.Checker) (*jmapserver.Push, error) {
	c := f.settings.Push
	if c.KeyFile == "" {
		return nil, nil //nolint:nilnil // there is none
	}

	key, err := credfile.ReadFile(c.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("push.key_file: %w", err)
	}

	signer, err := webpush.ReadSigner(string(key), c.Contact)
	if err != nil {
		return nil, fmt.Errorf("push.key_file: %w", err)
	}

	t, err := credfile.Client(c.TLS, "")
	if err != nil {
		return nil, fmt.Errorf("push.tls: %w", err)
	}

	k.Key = signer.Derive("password mark")

	f.pushes = webpush.NewClient(signer, c.Prefixes(), t)

	return &jmapserver.Push{Client: f.pushes, Still: k.Still, Count: func(result string) { f.metrics.pushes.Inc(f.Tenant.Name, result) }}, nil
}

// openOffice prepares the way of the mails, if there is one.
func (f *Front) openOffice() error {
	c := f.settings.Mail.SwitchPost
	if c.Endpoint == "" {
		return nil
	}

	t, err := credfile.Client(c.TLS, "")
	if err != nil {
		return fmt.Errorf("mail.switchpost.tls: %w", err)
	}

	f.mailer, err = submission.New(submission.Config{Endpoint: c.Endpoint, TLS: t, Instance: c.Instance, Timeout: c.Timeout.Std()})
	if err != nil {
		return fmt.Errorf("mail.switchpost: %w", err)
	}

	f.office = &post.Office{
		Store: f.service.Store, Tenant: f.Tenant.Name, Mailer: f.mailer, Timeout: c.Timeout.Std(), Log: f.log,
		Inside:  func(ctx context.Context, m *store.Mail) (bool, error) { return f.service.Hand(ctx, f.Tenant, m) },
		Changed: func(ctx context.Context, m *store.Mail) error { return f.service.Noted(ctx, f.Tenant.Name, m) },
		Tracer:  f.metrics.Tracer,
		Count:   func(result string) { f.metrics.mails.Inc(f.Tenant.Name, result) },
	}

	return nil
}

// openFeeds prepares to read calendars elsewhere. Without permission it only
// clears up.
func (f *Front) openFeeds() error {
	c := f.settings.Subscriptions
	f.feeds = &feeds.Keeper{
		Service: f.service, Files: davserver.Files{Service: f.service, ProdID: ProdID()}, Tenant: f.Tenant, Most: c.PerPerson, Refresh: c.Refresh.Std(), Log: f.log,
		Count: func(result string) { f.metrics.feeds.Inc(f.Tenant.Name, result) },
	}

	if c.PerPerson == 0 {
		return nil
	}

	t, err := credfile.Client(c.TLS, "")
	if err != nil {
		return fmt.Errorf("subscriptions.tls: %w", err)
	}

	f.feeds.Client = feeds.NewClient("SyncBinder/"+buildinfo.Effective(), c.Prefixes(), t, int64(c.FileSize))

	return nil
}

// KeepFeeds reads the calendars elsewhere until ctx ends.
func (f *Front) KeepFeeds(ctx context.Context) error { return f.feeds.Run(ctx) }

// SendMails sends mails about events until ctx ends.
func (f *Front) SendMails(ctx context.Context) error {
	if f.office == nil {
		return nil
	}

	return f.office.Run(ctx)
}

// Mailed says that mails wait.
func (f *Front) Mailed() {
	if f.office != nil {
		f.office.Look()
	}
}

// RingAlerts rings the alerts of events until ctx ends.
func (f *Front) RingAlerts(ctx context.Context) error { return f.clock.Run(ctx) }

// KeepDirectory renews the address book of the organization until ctx ends.
func (f *Front) KeepDirectory(ctx context.Context) error {
	c := f.settings.Directory

	// The settings may be new after a start.
	every := min(directoryAgain, c.Refresh.Std())

	for {
		var err error

		if c.Name == "" {
			err = f.service.RemoveDirectory(ctx, f.Tenant)
			if err == nil {
				return nil
			}
		} else {
			err = f.service.DirectoryAlone(ctx, f.Tenant, func() error { return f.renewDirectory(ctx, c, every) })
			every = c.Refresh.Std()
		}

		if err != nil && ctx.Err() == nil {
			f.log.Warn("address book of the organization not renewed", "error", err)
		}

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(directoryLook):
		}
	}
}

func (f *Front) renewDirectory(ctx context.Context, c config.Directory, every time.Duration) (err error) {
	due, err := f.service.DirectoryDue(ctx, f.Tenant, every)
	if err != nil || !due {
		return err
	}

	ctx, span := f.metrics.Tracer.Root(ctx, "", "directory", trace.Internal, trace.Attr{Key: "syncbinder.tenant", Value: f.Tenant.Name})
	defer func() { span.End(err != nil) }()

	people, err := f.login.People(ctx, c.Attributes)
	if err == nil {
		var n groupware.Changed

		n, err = f.service.PutDirectory(ctx, f.Tenant, c.Name, people)
		f.log.Info("address book of the organization", "people", len(people), "written", n.Written, "removed", n.Removed, "refused", n.Refused, "complete", err == nil)
	}

	if err != nil {
		return errors.Join(err, f.service.DirectoryFailed(ctx, f.Tenant, c.Refresh.Std(), directoryAgain))
	}

	return nil
}

// Changed says that an account changed, or anything if it is 0.
func (f *Front) Changed(account int64) {
	if account == 0 {
		f.JMAP.ChangedAll()
	} else {
		f.JMAP.Changed(account)
	}

	f.clock.Changed(account)
}

// End ends the event streams, which would go on for ever.
func (f *Front) End() { f.end() }

// Close ends the connections to other services.
func (f *Front) Close() {
	f.end()
	f.login.Close()

	if f.mail != nil {
		f.mail.Close()
	}

	if f.pushes != nil {
		f.pushes.Close()
	}

	if f.mailer != nil {
		f.mailer.Close()
	}

	if f.feeds != nil && f.feeds.Client != nil {
		f.feeds.Client.Close()
	}
}

// Forget drops what is not valid any more.
func (f *Front) Forget() { f.login.Forget() }

func (f *Front) origin() string { return strings.TrimRight(f.settings.PublicURL, "/") }

// protocolOf finds the protocol that a path belongs to.
func protocolOf(path string) string {
	if jmapserver.Handles(path) {
		return config.JMAP
	}

	for _, p := range []string{config.CalDAV, config.CardDAV} {
		if path == "/"+p || strings.HasPrefix(path, "/"+p+"/") {
			return p
		}
	}

	return ""
}

// written notes the status of an answer.
type written struct {
	http.ResponseWriter

	status int
}

func (w *written) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}

	w.ResponseWriter.WriteHeader(status)
}

func (w *written) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}

	return w.ResponseWriter.Write(b)
}

func (w *written) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (f *Front) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	path := r.URL.Path

	switch {
	case path == "/healthz" || path == "/jmap/healthz": // the second one is where a Director asks
		f.health(rw, r)

		return
	case path == metadata || strings.HasPrefix(path, metadata+"/"):
		f.describe(rw, r)

		return
	case path == wellKnown+config.CalDAV || path == wellKnown+config.CardDAV:
		// A relative address, because only the client knows how it came here.
		w := rw.Header()
		w.Set("Location", "/"+path[len(wellKnown):]+"/")
		rw.WriteHeader(http.StatusMovedPermanently)

		return
	}

	protocol := protocolOf(path)
	if protocol == "" {
		http.NotFound(rw, r)

		return
	}

	begin, w := time.Now(), &written{ResponseWriter: rw}

	ctx, span := f.follow(r, protocol)
	if span != nil {
		r = r.WithContext(ctx)
	}

	defer func() { span.End(w.status >= http.StatusInternalServerError || w.status == 0) }()

	f.serve(w, r, protocol)

	if w.status == 0 {
		w.status = http.StatusOK
	}

	span.Set("http.response.status_code", strconv.Itoa(w.status))
	f.metrics.requests.Inc(f.Tenant.Name, protocol, strconv.Itoa(w.status))

	if !jmapserver.IsStream(path) {
		f.metrics.seconds.Observe(time.Since(begin).Seconds(), f.Tenant.Name, protocol)
	}
}

// follow starts the span of a request. A stream stays open too long for one.
func (f *Front) follow(r *http.Request, protocol string) (context.Context, *trace.Span) {
	if jmapserver.IsStream(r.URL.Path) {
		return r.Context(), nil
	}

	return f.metrics.Tracer.Root(r.Context(), r.Header.Get(trace.Header), protocol+" "+methodOf(r), trace.Server,
		trace.Attr{Key: "syncbinder.tenant", Value: f.Tenant.Name}, trace.Attr{Key: "syncbinder.protocol", Value: protocol}, trace.Attr{Key: "http.request.method", Value: methodOf(r)})
}

// methodOf is the method, if it is one that is known here: a client may write
// anything there.
func methodOf(r *http.Request) string {
	if slices.Contains([]string{"GET", "HEAD", "POST", "PUT", "DELETE", "OPTIONS", "PROPFIND", "PROPPATCH", "REPORT", "MKCOL", "MKCALENDAR", "COPY", "MOVE"}, r.Method) {
		return r.Method
	}

	return "_OTHER"
}

// serve checks the login and hands the request on.
func (f *Front) serve(w http.ResponseWriter, r *http.Request, protocol string) {
	if r.Method == http.MethodOptions && f.dav[protocol] != nil {
		f.dav[protocol].Options(w, r)

		return
	}

	ctx, span := trace.Start(r.Context(), "login", trace.Internal)
	u := f.user(w, r.WithContext(ctx), protocol)

	span.End(false)

	if u == nil {
		return
	}

	if jmapserver.IsStream(r.URL.Path) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		defer context.AfterFunc(f.ending, cancel)()

		r = r.WithContext(ctx)
	} else {
		release, ok := f.places.Acquire(r.Context(), u.Subject)
		if !ok {
			f.busy(w, protocol)

			return
		}
		defer release()
	}

	if protocol == config.JMAP {
		f.JMAP.Serve(w, r, u)
	} else {
		f.dav[protocol].Serve(w, r, u)
	}
}

func problem(w http.ResponseWriter, status int, kind string, more map[string]any) {
	body := map[string]any{"type": kind, "status": status}
	for k, v := range more {
		body[k] = v
	}

	raw, _ := json.Marshal(body, json.Deterministic(true))

	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func (f *Front) busy(w http.ResponseWriter, protocol string) {
	if protocol == config.JMAP {
		problem(w, http.StatusTooManyRequests, "urn:ietf:params:jmap:error:limit", map[string]any{"limit": "maxConcurrentRequests"})

		return
	}

	unavailable(w)
}

func unavailable(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "10")
	problem(w, http.StatusServiceUnavailable, "about:blank", nil)
}

// user checks the login; nil means that the request is answered.
func (f *Front) user(w http.ResponseWriter, r *http.Request, protocol string) *groupware.User {
	client, _ := netip.ParseAddrPort(r.RemoteAddr)

	release, ok := f.asking.Acquire(r.Context(), client.Addr().String())
	if !ok {
		unavailable(w)

		return nil
	}

	u, err := f.login.Check(r, protocol)

	release()

	switch {
	case err == nil:
		return u
	case errors.Is(err, login.ErrRefused):
		f.challenge(w, r, protocol, "")
		problem(w, http.StatusUnauthorized, "about:blank", nil)
	case errors.Is(err, login.ErrScope):
		f.challenge(w, r, protocol, "insufficient_scope")
		problem(w, http.StatusForbidden, "about:blank", nil)
	default:
		unavailable(w)
	}

	return nil
}

func (f *Front) scopes(protocol string) []string {
	t := f.settings.Login.Tokens

	switch protocol {
	case config.CalDAV:
		return t.CalendarScopes
	case config.CardDAV:
		return t.ContactScopes
	}

	return slices.Concat(t.CalendarScopes, t.ContactScopes)
}

// challenge says how to log in (RFC 7617, RFC 6750, RFC 9728).
func (f *Front) challenge(w http.ResponseWriter, r *http.Request, protocol, failure string) {
	password, token := f.login.Ways(protocol)

	if password && failure == "" {
		w.Header().Add("WWW-Authenticate", `Basic realm="SyncBinder", charset="UTF-8"`)
	}

	if !token {
		return
	}

	bearer := `Bearer realm="SyncBinder"` //nolint:gosec // no credentials

	switch {
	case failure != "":
		bearer += `, error="` + failure + `"`
	case strings.HasPrefix(strings.ToLower(r.Header.Get("Authorization")), "bearer "):
		bearer += `, error="invalid_token"` //nolint:gosec // no credentials
	}

	w.Header().Add("WWW-Authenticate", bearer+`, scope="`+strings.Join(f.scopes(protocol), " ")+`", resource_metadata="`+f.origin()+metadata+plain(r.URL)+`"`)
}

// plain is the path of a URL as a quoted string can carry it.
func plain(u *url.URL) string {
	return strings.NewReplacer(`"`, "%22", `\`, "%5C").Replace(u.EscapedPath())
}

// describe answers with the metadata of the resource whose address follows the
// well-known part. It is the same for all that lies below an entrance, but
// names the address asked for, as RFC 9728, section 3.3, demands.
func (f *Front) describe(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, metadata)

	protocol := protocolOf(path)
	if _, token := f.login.Ways(protocol); !token {
		http.NotFound(w, r)

		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)

		return
	}

	raw, _ := json.Marshal(map[string]any{
		"resource": f.origin() + strings.TrimPrefix(plain(r.URL), metadata), "authorization_servers": []string{f.settings.Login.Tokens.Issuer},
		"scopes_supported": f.scopes(protocol), "bearer_methods_supported": []string{"header"}, "resource_name": "SyncBinder",
	}, json.Deterministic(true))

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	_, _ = w.Write(raw)
}

// health tells a load balancer whether requests can be answered.
func (f *Front) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), healthTime)
	defer cancel()

	if err := f.service.Store.Ping(ctx); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}
