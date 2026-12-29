// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package trace

import (
	"context"
	"strings"
	"testing"
)

type kept []Data

func (k *kept) Span(d Data) { *k = append(*k, d) }

const (
	id     = "4bf92f3577b34da6a3ce929d0e0e4736"
	parent = "00-" + id + "-00f067aa0ba902b7-01"
)

func TestParse(t *testing.T) {
	c, recorded := Parse(parent)
	if !recorded || c.String() != parent {
		t.Error(c, recorded)
	}

	if c, recorded := Parse(strings.TrimSuffix(parent, "1") + "0"); recorded || !c.Valid() {
		t.Error("the decision of the sender does not count")
	}

	if _, recorded := Parse("01" + parent[2:] + "-more"); !recorded {
		t.Error("a later version is refused")
	}

	for _, bad := range []string{
		"", "x", parent + "-more", strings.ToUpper(parent), "ff" + parent[2:], strings.Replace(parent, id, strings.Repeat("0", 32), 1), strings.Replace(parent, "b7-", "zz-", 1),
		strings.Replace(parent, "00f067aa0ba902b7", strings.Repeat("0", 16), 1),
	} {
		if c, _ := Parse(bad); c.Valid() {
			t.Errorf("%q is taken", bad)
		}
	}
}

func TestSpans(t *testing.T) {
	var k kept

	tracer := New(&k, 0)

	if ctx, s := tracer.Root(t.Context(), "", "a", Server); s != nil || Of(ctx).Valid() {
		t.Error("a share of 0 follows something")
	}

	ctx, root := tracer.Root(t.Context(), parent, "request", Server, Attr{"a", "b"})
	inner, child := Start(ctx, "question", Client)

	if Of(inner).Trace != Of(ctx).Trace || Of(inner).Span == Of(ctx).Span {
		t.Error(Of(ctx), Of(inner))
	}

	child.End(true)
	child.End(false)
	root.Set("c", "d")
	root.End(false)

	if len(k) != 2 || !k[0].Failed || k[0].Parent != k[1].Context.Span || k[1].Context.String()[3:35] != id || len(k[1].Attrs) != 2 {
		t.Errorf("%+v", k)
	}

	// What is not followed costs nothing and breaks nothing.
	if _, s := Start(context.Background(), "x", Internal); s != nil {
		t.Error("a span without a request")
	}

	var none *Tracer

	_, s := none.Root(t.Context(), parent, "x", Server)
	s.Set("a", "b")
	s.End(true)

	k = nil
	ctx, _ = New(&k, 1).Root(t.Context(), "", "many", Server)

	for range 2 * maxSpans {
		_, s := Start(ctx, "x", Internal)
		s.End(false)
	}

	if len(k) != maxSpans {
		t.Error(len(k), "spans of one request")
	}
}
