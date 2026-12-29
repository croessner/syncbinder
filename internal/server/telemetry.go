// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package server

import (
	"context"
	"crypto/tls"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/croessner/syncbinder/internal/buildinfo"
	"github.com/croessner/syncbinder/internal/config"
	"github.com/croessner/syncbinder/internal/credfile"
	"github.com/croessner/syncbinder/internal/metrics"
	"github.com/croessner/syncbinder/internal/otlp"
	"github.com/croessner/syncbinder/internal/trace"
)

// telemetry is what goes to a collector of OpenTelemetry.
type telemetry struct {
	log     *slog.Logger // also sends a copy, if that is wanted
	tracer  *trace.Tracer
	metrics *otlp.Config
	closers []func()
}

// batches bounds what waits for the collector.
var batches = otlp.BatchConfig{Buffer: 4096, Batch: 512, Interval: 2 * time.Second, Timeout: 5 * time.Second}

func observe(c *config.Telemetry, log *slog.Logger, r *metrics.Registry) *telemetry {
	t := &telemetry{log: log}
	if c.Endpoint == "" {
		return t
	}

	// These write to the local log only: a failure must not feed itself.
	shared := otlp.Config{
		Interval: c.Interval.Std(), Resource: resource(c), Scope: "syncbinder", Version: buildinfo.Effective(), Start: time.Now(), Log: log,
		TLS: func() (*tls.Config, error) { return credfile.Client(c.TLS, "") },
	}

	if c.TokenFile != "" {
		shared.Token = func() (string, error) { return credfile.Secret(c.TokenFile, "telemetry.token_file") }
	}

	to := func(signal string) otlp.Config {
		n := shared
		n.Endpoint = strings.TrimRight(c.Endpoint, "/") + "/v1/" + signal

		return n
	}

	if c.Metrics {
		n := to("metrics")
		t.metrics = &n
	}

	signals := otlp.NewSignals(r)

	if c.Traces {
		spans := otlp.NewSpans(to("traces"), batches, signals)
		t.tracer, t.closers = trace.New(spans, c.Share), append(t.closers, spans.Close)
	}

	if c.Logs {
		records := otlp.NewRecords(to("logs"), batches, signals)
		t.log, t.closers = slog.New(records.Tee(log.Handler())), append(t.closers, records.Close)
	}

	return t
}

func resource(c *config.Telemetry) []otlp.Attribute {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown"
	}

	all := map[string]string{"service.name": c.Service, "service.version": buildinfo.Effective(), "service.instance.id": host}
	maps.Copy(all, c.Resource)

	var list []otlp.Attribute
	for _, k := range slices.Sorted(maps.Keys(all)) {
		list = append(list, otlp.Attribute{Key: k, Value: all[k]})
	}

	return list
}

// send delivers the metrics until ctx ends. before sets the gauges.
func (t *telemetry) send(ctx context.Context, r *metrics.Registry, before func()) {
	if t.metrics != nil {
		t.metrics.Before = before
		otlp.Run(ctx, *t.metrics, r)
	}
}

// close delivers what waits.
func (t *telemetry) close() {
	for _, f := range t.closers {
		f()
	}
}
