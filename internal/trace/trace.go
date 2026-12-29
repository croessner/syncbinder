// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package trace follows a request through the server and to those it asks, after
// W3C Trace Context. What a span says never holds data of users: names of
// operations, tenants and results only.
package trace

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Header carries a context, in HTTP and in gRPC.
const Header = "traceparent"

// Context names a span everywhere. The zero value is no span.
type Context struct {
	Trace [16]byte
	Span  [8]byte
}

// Valid reports whether c names a span.
func (c Context) Valid() bool { return c.Trace != [16]byte{} && c.Span != [8]byte{} }

// String is the value of the header for a span that is recorded.
func (c Context) String() string {
	if !c.Valid() {
		return ""
	}

	return "00-" + hex.EncodeToString(c.Trace[:]) + "-" + hex.EncodeToString(c.Span[:]) + "-01"
}

// Parse reads the header. recorded reports whether the sender records its span.
func Parse(s string) (c Context, recorded bool) {
	// A later version may append something.
	if len(s) < 55 || s[2] != '-' || s[35] != '-' || s[52] != '-' || strings.ToLower(s) != s || s[:2] == "ff" ||
		len(s) > 55 && (s[:2] == "00" || s[55] != '-') {
		return Context{}, false
	}

	var version, flags [1]byte

	for _, p := range []struct {
		to   []byte
		from string
	}{{version[:], s[:2]}, {c.Trace[:], s[3:35]}, {c.Span[:], s[36:52]}, {flags[:], s[53:55]}} {
		if _, err := hex.Decode(p.to, []byte(p.from)); err != nil {
			return Context{}, false
		}
	}

	if !c.Valid() {
		return Context{}, false
	}

	return c, flags[0]&1 != 0
}

// Attr is something that a span says.
type Attr struct{ Key, Value string }

// Kind is the part that a span has in a conversation.
type Kind int

// The kinds.
const (
	Internal Kind = iota
	Server
	Client
)

// Data is a span that has ended.
type Data struct {
	Context    Context
	Parent     [8]byte
	Name       string
	Kind       Kind
	Failed     bool
	Start, End time.Time
	Attrs      []Attr
}

// Sink takes the spans that have ended. It must not block.
type Sink interface{ Span(d Data) }

// Tracer decides which requests are followed.
type Tracer struct {
	sink  Sink
	below uint64 // bound of the low 63 bits of the ID of a trace
}

// New returns a tracer that follows a share of the requests, from 0 to 1.
func New(sink Sink, share float64) *Tracer {
	t := &Tracer{sink: sink}

	switch {
	case share >= 1:
		t.below = 1 << 63
	case share > 0:
		t.below = uint64(share * (1 << 63))
	}

	return t
}

// maxSpans bounds the spans of one request here.
const maxSpans = 500

// Span is something that goes on. Nil is one that is not recorded.
type Span struct {
	t    *Tracer
	left *atomic.Int64

	mu   sync.Mutex
	data Data
	done bool
}

type key struct{}

// Root starts a span for a request or a job. header is the one of a caller who
// can be trusted, or empty: then the share decides.
func (t *Tracer) Root(ctx context.Context, header, name string, kind Kind, attrs ...Attr) (context.Context, *Span) {
	if t == nil {
		return ctx, nil
	}

	c, recorded := Parse(header)
	parent := c.Span

	if !c.Valid() {
		_, _ = rand.Read(c.Trace[:])
		recorded = binary.BigEndian.Uint64(c.Trace[8:])>>1 < t.below
	}

	if !recorded {
		return ctx, nil
	}

	_, _ = rand.Read(c.Span[:])

	left := &atomic.Int64{}
	left.Store(maxSpans)

	return begin(ctx, &Span{t: t, left: left, data: Data{Context: c, Parent: parent, Name: name, Kind: kind, Start: time.Now(), Attrs: attrs}})
}

func begin(ctx context.Context, s *Span) (context.Context, *Span) {
	return context.WithValue(ctx, key{}, s), s
}

// Start starts a span within the one of ctx, if there is one.
func Start(ctx context.Context, name string, kind Kind, attrs ...Attr) (context.Context, *Span) {
	p, _ := ctx.Value(key{}).(*Span)
	if p == nil || p.left.Add(-1) < 0 {
		return ctx, nil
	}

	c := Context{Trace: p.data.Context.Trace}
	_, _ = rand.Read(c.Span[:])

	return begin(ctx, &Span{t: p.t, left: p.left, data: Data{Context: c, Parent: p.data.Context.Span, Name: name, Kind: kind, Start: time.Now(), Attrs: attrs}})
}

// Of returns the context of the span in ctx.
func Of(ctx context.Context) Context {
	if s, _ := ctx.Value(key{}).(*Span); s != nil {
		return s.data.Context
	}

	return Context{}
}

// Set adds an attribute.
func (s *Span) Set(name, value string) {
	if s == nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.data.Attrs = append(s.data.Attrs, Attr{name, value})
}

// End ends the span. Only the first call counts.
func (s *Span) End(failed bool) {
	if s == nil {
		return
	}

	s.mu.Lock()

	if s.done {
		s.mu.Unlock()

		return
	}

	s.done, s.data.Failed, s.data.End = true, failed, time.Now()
	d := s.data
	s.mu.Unlock()

	s.t.sink.Span(d)
}
