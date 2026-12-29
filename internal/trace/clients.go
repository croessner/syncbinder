// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package trace

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// Unary puts a span around calls over gRPC and tells the other side about it.
func Unary(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, call grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	ctx, s := Start(ctx, strings.TrimPrefix(method, "/"), Client, Attr{"rpc.system.name", "grpc"})
	if s != nil {
		ctx = metadata.AppendToOutgoingContext(ctx, Header, Of(ctx).String())
	}

	err := call(ctx, method, req, reply, cc, opts...)

	s.Set("rpc.response.status_code", status.Code(err).String())
	s.End(err != nil)

	return err
}

// Queries puts a span around each question to PostgreSQL. It names the kind of
// the question only.
type Queries struct{}

// TraceQueryStart is for pgx.
func (Queries) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if !Of(ctx).Valid() {
		return ctx
	}

	verb := ""
	if words := strings.Fields(d.SQL[:min(len(d.SQL), 200)]); len(words) > 0 {
		verb = strings.ToUpper(words[0])
	}

	ctx, s := Start(ctx, "postgresql "+verb, Client, Attr{"db.system.name", "postgresql"}, Attr{"db.operation.name", verb})

	// The outer span must not end in place of one that was not started.
	return context.WithValue(ctx, query{}, s)
}

type query struct{}

// TraceQueryEnd is for pgx.
func (Queries) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	if s, _ := ctx.Value(query{}).(*Span); s != nil {
		s.End(d.Err != nil && !errors.Is(d.Err, pgx.ErrNoRows))
	}
}
