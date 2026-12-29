// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package httpserve runs the HTTP listeners.
package httpserve

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/croessner/syncbinder/internal/config"
	"github.com/croessner/syncbinder/internal/credfile"
	"github.com/croessner/syncbinder/internal/proxyproto"
	"github.com/croessner/syncbinder/internal/trace"
)

const (
	headerTime = 10 * time.Second
	readTime   = 5 * time.Minute
	writeTime  = 10 * time.Minute
	idleTime   = 3 * time.Minute
	// endTime is how long requests may go on after the end was asked for.
	endTime = 20 * time.Second

	maxHeader = 64 << 10
)

// Listener is an address with what is behind it.
type Listener struct {
	net.Listener

	tls     *tls.Config
	handler http.Handler
	log     *slog.Logger
}

// Listen opens an address.
func Listen(ctx context.Context, c config.Listen, h http.Handler, log *slog.Logger) (*Listener, error) {
	l := &Listener{handler: h, log: log}

	var err error

	if c.TLS != nil {
		if l.tls, err = credfile.Server(c.TLS); err != nil {
			return nil, err
		}
	}

	if l.Listener, err = (&net.ListenConfig{}).Listen(ctx, "tcp", c.Address); err != nil {
		return nil, err
	}

	if c.Proxy == "" {
		// Only a proxy in front may say what belongs together.
		l.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Del(trace.Header)
			h.ServeHTTP(w, r)
		})

		return l, nil
	}

	p := &proxied{Listener: l.Listener, version: c.Proxy, log: log, ready: make(chan net.Conn), closed: make(chan struct{})}

	for _, s := range c.TrustedProxies {
		n, err := config.Prefix(s)
		if err != nil {
			return nil, errors.Join(err, p.Listener.Close())
		}

		p.trusted = append(p.trusted, n)
	}

	l.Listener = p

	go p.run(ctx)

	return l, nil
}

// Serve answers requests until ctx ends, and then lets those in work finish.
func (l *Listener) Serve(ctx context.Context) error {
	s := &http.Server{
		Handler: l.handler, TLSConfig: l.tls, ReadHeaderTimeout: headerTime, ReadTimeout: readTime, WriteTimeout: writeTime, IdleTimeout: idleTime,
		MaxHeaderBytes: maxHeader, ErrorLog: slog.NewLogLogger(l.log.Handler(), slog.LevelDebug),
	}

	ended := make(chan error, 1)

	go func() {
		<-ctx.Done()

		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), endTime)
		defer cancel()

		ended <- s.Shutdown(end)
	}()

	var err error
	if l.tls != nil {
		err = s.ServeTLS(l.Listener, "", "")
	} else {
		err = s.Serve(l.Listener)
	}

	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}

	return <-ended
}

// proxied accepts connections of trusted proxies and reads their PROXY header.
type proxied struct {
	net.Listener

	version string
	trusted []netip.Prefix
	log     *slog.Logger
	ready   chan net.Conn
	once    sync.Once
	closed  chan struct{}
	err     error // set before closed
}

func (p *proxied) run(ctx context.Context) {
	for {
		c, err := p.Listener.Accept()

		var temporary net.Error

		switch {
		case err == nil:
			go p.greet(ctx, c)
		case errors.As(err, &temporary) && temporary.Timeout(), !errors.Is(err, net.ErrClosed):
			p.log.Warn("connection not accepted", "error", err)
			time.Sleep(50 * time.Millisecond)
		default:
			p.end(err)

			return
		}
	}
}

func (p *proxied) end(err error) {
	p.once.Do(func() {
		p.err = err
		close(p.closed)
	})
}

func (p *proxied) greet(ctx context.Context, c net.Conn) {
	peer, err := netip.ParseAddrPort(c.RemoteAddr().String())
	if err != nil || !slices.ContainsFunc(p.trusted, func(n netip.Prefix) bool { return n.Contains(peer.Addr().Unmap()) }) {
		p.log.Warn("connection from a proxy that is not trusted", "peer", c.RemoteAddr().String())

		_ = c.Close()

		return
	}

	own, err := proxyproto.Read(ctx, c, p.version, headerTime)
	if err != nil {
		p.log.Debug("no valid PROXY header", "peer", c.RemoteAddr().String(), "error", err)

		_ = c.Close()

		return
	}

	select {
	case p.ready <- own:
	case <-p.closed:
		_ = c.Close()
	}
}

func (p *proxied) Accept() (net.Conn, error) {
	select {
	case c := <-p.ready:
		return c, nil
	case <-p.closed:
		return nil, p.err
	}
}

func (p *proxied) Close() error {
	p.end(net.ErrClosed)

	return p.Listener.Close()
}
