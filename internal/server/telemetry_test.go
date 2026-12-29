//go:build pgtest

// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/croessner/syncbinder/internal/config"
)

// What happens to a request reaches a collector, without who it was.
func TestTelemetry(t *testing.T) {
	var (
		mu  sync.Mutex
		got = map[string]string{}
	)

	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)

		mu.Lock()
		defer mu.Unlock()

		got[r.URL.Path] += string(b)
	}))
	defer collector.Close()

	p := newPeers(t)
	p.config.Telemetry = config.Telemetry{
		Endpoint: collector.URL + "/", Metrics: true, Traces: true, Logs: true, Share: 1, Interval: config.Duration(time.Hour), Service: "calendars", Resource: map[string]string{"place": "here"},
	}
	i := p.start()

	p.want(http.StatusOK, []string{"Core/echo"}, http.MethodPost, i.front+"/jmap/api/", "synthetic",
		`{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:calendars"],"methodCalls":[["Core/echo",{},"0"],["Calendar/get",{"accountId":"anna"},"1"],["Secret/get",{},"2"]]}`)

	if err := i.stop(); err != nil {
		t.Fatal(err)
	}

	for path, texts := range map[string][]string{
		"/v1/traces": {
			"calendars", "place", "jmap POST", "login", "Core/echo", "Calendar/get", "unknown", "postgresql SELECT", "nauthilus.auth.v1.AuthService/Authenticate", "http.response.status_code",
		},
		"/v1/metrics": {"syncbinder_requests_total", "syncbinder_database_up", "service.version"},
		"/v1/logs":    {"started", "stopped"},
	} {
		for _, text := range texts {
			if !strings.Contains(got[path], text) {
				t.Errorf("%q is not in what %s got", text, path)
			}
		}
	}

	for _, secret := range []string{"anna", "synthetic", "Secret/get"} {
		if strings.Contains(got["/v1/traces"]+got["/v1/metrics"], secret) {
			t.Errorf("%q went to the collector", secret)
		}
	}
}
