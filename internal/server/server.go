// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package server puts the parts together and runs them.
package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/croessner/syncbinder/internal/admin"
	"github.com/croessner/syncbinder/internal/buildinfo"
	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/config"
	"github.com/croessner/syncbinder/internal/credfile"
	"github.com/croessner/syncbinder/internal/davserver"
	"github.com/croessner/syncbinder/internal/front"
	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/httpserve"
	"github.com/croessner/syncbinder/internal/metrics"
	"github.com/croessner/syncbinder/internal/pgpool"
	"github.com/croessner/syncbinder/internal/store"
	"github.com/croessner/syncbinder/internal/trace"
)

const (
	forgetEvery = time.Minute
	renewEvery  = 5 * time.Second // that new time zone rules reach accounts
	renewAtOnce = 100
	cleanEvery  = time.Hour
	listenAgain = 5 * time.Second
	jobTime     = 10 * time.Minute
	// deliverEvery finds news that another instance left behind.
	deliverEvery = 10 * time.Second
)

// Log returns the log that the configuration asks for.
func Log(c config.Logging, w io.Writer) *slog.Logger {
	var level slog.Level

	_ = level.UnmarshalText([]byte(c.Level)) // the configuration is checked

	o := &slog.HandlerOptions{Level: level}
	if c.Format == "text" {
		return slog.New(slog.NewTextHandler(w, o))
	}

	return slog.New(slog.NewJSONHandler(w, o))
}

// Open connects to the database.
func Open(ctx context.Context, c *config.Database) (*store.Store, error) {
	p, err := database(c)
	if err != nil {
		return nil, err
	}

	pool, err := p.Pool()
	if err != nil {
		return nil, err
	}

	return store.Open(ctx, pool)
}

// database reads what a connection to the database needs.
func database(c *config.Database) (p pgpool.Config, err error) {
	p = pgpool.Config{
		Host: c.Host, Port: uint16(c.Port), Database: c.Name, User: c.User, ConnectTimeout: c.ConnectTimeout.Std(), //nolint:gosec // the configuration is checked
		StatementTimeout: c.StatementTimeout.Std(), PoolSize: int32(c.PoolSize), App: "syncbinder", //nolint:gosec // likewise
	}

	if c.PasswordFile != "" {
		if p.Password, err = credfile.Secret(c.PasswordFile, "database.password_file"); err != nil {
			return p, err
		}
	}

	if c.TLS != nil {
		if p.TLS, err = credfile.Client(c.TLS, c.Host); err != nil {
			return p, err
		}
	}

	return p, nil
}

// Prepare brings the database to the state that this program needs.
func Prepare(ctx context.Context, st *store.Store, c *config.Config, log *slog.Logger) error {
	from, err := st.Migrate(ctx)
	if err != nil {
		return fmt.Errorf("schema: %w", err)
	}

	if from != store.SchemaVersion {
		log.Info("schema changed", "from", from, "to", store.SchemaVersion)
	}

	active, known, _, err := st.ZoneVersions(ctx)
	if err != nil {
		return fmt.Errorf("time zones: %w", err)
	}

	if len(known) == 0 || known[len(known)-1] < caltime.ShippedVersion {
		z, err := caltime.Shipped()
		if err == nil {
			err = st.AddZones(ctx, z)
		}

		if err != nil {
			return fmt.Errorf("time zones: %w", err)
		}

		log.Info("time zone rules stored", "version", caltime.ShippedVersion)
	}

	if active != "" && active < caltime.ShippedVersion && c.TimeZones.Activate {
		if err := st.ActivateZones(ctx, caltime.ShippedVersion); err != nil {
			return fmt.Errorf("time zones: %w", err)
		}

		log.Info("time zone rules activated", "version", caltime.ShippedVersion, "before", active)
	}

	return nil
}

// server is everything that runs.
type server struct {
	c        *config.Config
	log      *slog.Logger
	service  *groupware.Service
	registry *metrics.Registry
	tracer   *trace.Tracer
	current  func() // sets the gauges
	fronts   []*front.Front
	admin    *admin.Admin
	sent     chan struct{} // news waits for its receivers
}

// Check does what can be done without the database: it reads all files that the
// configuration names.
func Check(c *config.Config) error {
	s := &server{c: c, log: slog.New(slog.DiscardHandler), service: groupware.New(nil), registry: metrics.New(0)}
	defer s.close()

	z, err := caltime.Shipped()
	if err != nil {
		return err
	}

	for _, t := range c.Tenants {
		if _, ok := z.Get(t.TimeZone); !ok {
			return fmt.Errorf("tenant %s: the time zone %s is not known", t.Name, t.TimeZone)
		}

		for _, l := range slices.Concat(t.Listen, t.Links.Listen) {
			if l.TLS != nil {
				if _, err := credfile.Server(l.TLS); err != nil {
					return fmt.Errorf("tenant %s: %w", t.Name, err)
				}
			}
		}
	}

	if m := c.Management; m.TLS != nil {
		if _, err := credfile.Server(m.TLS); err != nil {
			return fmt.Errorf("management: %w", err)
		}
	}

	if t := c.Telemetry; t.Endpoint != "" {
		if _, err := credfile.Client(t.TLS, ""); err != nil {
			return fmt.Errorf("telemetry: %w", err)
		}

		if t.TokenFile != "" {
			if _, err := credfile.Secret(t.TokenFile, "telemetry.token_file"); err != nil {
				return err
			}
		}
	}

	_, err1 := database(&c.Database)
	_, err2 := admin.Keys(c.Management.Tokens)

	return errors.Join(err1, err2, s.prepare())
}

func (s *server) prepare() error {
	m := front.NewMetrics(s.registry)
	m.Tracer, s.current = s.tracer, s.gauges()
	s.admin = &admin.Admin{Service: s.service, Files: davserver.Files{Service: s.service, ProdID: front.ProdID()}, Log: s.log, Started: time.Now()}

	for i := range s.c.Tenants {
		t := &s.c.Tenants[i]
		tenant := front.Tenant(t)

		f, err := front.New(s.service, tenant, t, m, s.log)
		if err != nil {
			return fmt.Errorf("tenant %s: %w", t.Name, err)
		}

		s.fronts, s.admin.Tenants = append(s.fronts, f), append(s.admin.Tenants, tenant)
	}

	return nil
}

func (s *server) close() {
	for _, f := range s.fronts {
		f.Close()
	}
}

// Run answers requests until ctx ends.
func Run(ctx context.Context, c *config.Config, log *slog.Logger) error {
	st, err := Open(ctx, &c.Database)
	if err != nil {
		return err
	}
	defer st.Close()

	return run(ctx, st, c, log, func([]*httpserve.Listener) {})
}

// run calls listening once with all listeners, those of the tenants first.
func run(ctx context.Context, st *store.Store, c *config.Config, log *slog.Logger, listening func([]*httpserve.Listener)) error {
	if err := Prepare(ctx, st, c, log); err != nil {
		return err
	}

	registry := metrics.New(0)

	told := observe(&c.Telemetry, log, registry)
	defer told.close()

	log = told.log

	s := &server{c: c, log: log, service: groupware.New(st), registry: registry, tracer: told.tracer, sent: make(chan struct{}, 1)}
	defer s.close()

	if err := s.prepare(); err != nil {
		return err
	}

	listeners, err := s.listen(ctx)
	if err != nil {
		for _, l := range listeners {
			_ = l.Close()
		}

		return err
	}

	g, ctx := errgroup.WithContext(ctx)

	for _, l := range listeners {
		log.Info("listening", "address", l.Addr().String())
		g.Go(func() error { return l.Serve(ctx) })
	}

	defer context.AfterFunc(ctx, func() {
		for _, f := range s.fronts {
			f.End()
		}
	})()

	g.Go(func() error { return s.hear(ctx) })

	s.service.Sent = func() {
		select {
		case s.sent <- struct{}{}:
		default:
		}
	}

	s.service.Mailed = func(tenant string) {
		for _, f := range s.fronts {
			if f.Tenant.Name == tenant {
				f.Mailed()
			}
		}
	}

	for _, f := range s.fronts {
		g.Go(func() error { return f.JMAP.RunPush(ctx) })
		g.Go(func() error { return f.SendMails(ctx) })
		g.Go(func() error { return f.RingAlerts(ctx) })
		g.Go(func() error { return f.KeepDirectory(ctx) })
		g.Go(func() error { return f.KeepFeeds(ctx) })
	}

	g.Go(func() error {
		told.send(ctx, registry, s.current)

		return nil
	})
	g.Go(func() error { return s.deliver(ctx) })
	g.Go(func() error { return s.repeat(ctx, forgetEvery, s.forget) })
	g.Go(func() error { return s.repeat(ctx, renewEvery, s.renew) })
	g.Go(func() error { return s.repeat(ctx, cleanEvery, s.clean) })

	log.Info("started", "version", buildinfo.Effective())
	listening(listeners)

	defer log.Info("stopped")

	return g.Wait()
}

// listen opens all addresses before anything is answered.
func (s *server) listen(ctx context.Context) (all []*httpserve.Listener, err error) {
	for i, t := range s.c.Tenants {
		for _, c := range t.Listen {
			l, err := httpserve.Listen(ctx, c, s.fronts[i], s.log.With("tenant", t.Name))
			if err != nil {
				return all, fmt.Errorf("tenant %s: %w", t.Name, err)
			}

			all = append(all, l)
		}

		for _, c := range t.Links.Listen {
			l, err := httpserve.Listen(ctx, c, s.fronts[i].Links(), s.log.With("tenant", t.Name))
			if err != nil {
				return all, fmt.Errorf("tenant %s: links: %w", t.Name, err)
			}

			all = append(all, l)
		}
	}

	if m := s.c.Management; m.Listen != "" {
		keys, err := admin.Keys(m.Tokens)
		if err != nil {
			return all, err
		}

		l, err := httpserve.Listen(ctx, config.Listen{Address: m.Listen, TLS: m.TLS}, s.admin.Handler(keys, m.MCP), s.log)
		if err != nil {
			return all, fmt.Errorf("management: %w", err)
		}

		all = append(all, l)
	}

	if m := s.c.Metrics; m.Listen != "" {
		l, err := httpserve.Listen(ctx, config.Listen{Address: m.Listen}, s.registry.Handler(s.current), s.log)
		if err != nil {
			return all, fmt.Errorf("metrics: %w", err)
		}

		all = append(all, l)
	}

	return all, nil
}

// gauges returns what sets the current values before they are read.
func (s *server) gauges() func() {
	var (
		info    = s.registry.Gauge("syncbinder_info", "The version of the program and of the active time zone rules.", "version", "time_zones")
		pool    = s.registry.Gauge("syncbinder_database_connections", "Connections of this instance to the database.", "state")
		behind  = s.registry.Gauge("syncbinder_time_zones_accounts_behind", "Accounts that do not use the active time zone rules yet.")
		up      = s.registry.Gauge("syncbinder_database_up", "Whether the database answers.")
		streams = s.registry.Gauge("syncbinder_event_streams", "Open event streams.", "tenant")
		mails   = s.registry.Gauge("syncbinder_mails_waiting", "Mails about events that SwitchPost does not have yet.", "tenant")
		oldest  = s.registry.Gauge("syncbinder_mails_waiting_seconds", "How long the oldest of them waits.", "tenant")
	)

	return func() {
		p := s.service.Store.Pool()
		pool.Set(float64(p.AcquiredConns()), "in_use")
		pool.Set(float64(p.IdleConns()), "idle")
		pool.Set(float64(p.MaxConns()), "most")

		for _, f := range s.fronts {
			streams.Set(float64(f.JMAP.OpenStreams()), f.Tenant.Name)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		active, _, n, err := s.service.Store.ZoneVersions(ctx)
		if err != nil {
			up.Set(0)

			return
		}

		up.Set(1)

		for _, f := range s.fronts {
			if n, since, err := s.service.Store.MailCounts(ctx, f.Tenant.Name); err == nil {
				mails.Set(float64(n), f.Tenant.Name)
				oldest.Set(since.Seconds(), f.Tenant.Name)
			}
		}

		behind.Set(float64(n))
		info.Only(1, strings.ReplaceAll(strings.ToLower(buildinfo.Effective()), "+", "-"), active)
	}
}

// hear passes on what other instances and this one change.
func (s *server) hear(ctx context.Context) error {
	for {
		err := s.service.Store.Listen(ctx, func() {
			for _, f := range s.fronts {
				f.Changed(0)
			}
		}, func(account int64) {
			for _, f := range s.fronts {
				f.Changed(account)
			}
		}, func(account int64, alert string) {
			for _, f := range s.fronts {
				f.JMAP.Rung(account, alert)
			}
		})
		if ctx.Err() != nil {
			return nil //nolint:nilerr // the end was asked for
		}

		s.log.Warn("changes of other instances are not heard", "error", err)

		if !wait(ctx, listenAgain) {
			return nil
		}
	}
}

func wait(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// repeat does a job again and again. A failure is noted, and the next turn tries
// again.
func (s *server) repeat(ctx context.Context, every time.Duration, job func(context.Context) error) error {
	for wait(ctx, every) {
		if err := func() error {
			ctx, cancel := context.WithTimeout(ctx, jobTime)
			defer cancel()

			return job(ctx)
		}(); err != nil && ctx.Err() == nil {
			s.log.Warn("job failed", "error", err)
		}
	}

	return nil
}

// deliver brings news about shares to those whom it concerns, at once and
// again from time to time.
func (s *server) deliver(ctx context.Context) error {
	for {
		more, err := s.service.Deliver(ctx)
		if err != nil && ctx.Err() == nil {
			s.log.Warn("news about shares not delivered", "error", err)
		}

		if more && err == nil {
			continue
		}

		select {
		case <-ctx.Done():
			return nil
		case <-s.sent:
		case <-time.After(deliverEvery):
		}
	}
}

func (s *server) forget(context.Context) error {
	for _, f := range s.fronts {
		f.Forget()
	}

	return nil
}

func (s *server) renew(ctx context.Context) error {
	for {
		n, err := s.service.RenewAll(ctx, renewAtOnce)
		if n > 0 {
			s.log.Info("accounts moved to the active time zone rules", "accounts", n)
		}

		if err != nil || n < renewAtOnce {
			return err
		}
	}
}

func (s *server) clean(ctx context.Context) error {
	files, traces, err := s.service.Store.Clean(ctx, s.c.Retention.Uploads.Std(), s.c.Retention.Changes.Std())
	if files+traces > 0 {
		s.log.Info("cleaned", "files", files, "traces", traces)
	}

	return err
}
