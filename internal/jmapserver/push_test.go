// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

//go:build pgtest

package jmapserver_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/croessner/syncbinder/internal/groupware"
	"github.com/croessner/syncbinder/internal/jmapserver"
	"github.com/croessner/syncbinder/internal/webpush"
)

// service is a push service that keeps what it gets.
type service struct {
	*httptest.Server

	got    chan map[string]any
	status atomic.Int64
	banned atomic.Bool // the person may not log in any more
}

func (f *fixture) pushTo() *service {
	f.Helper()

	p := &service{got: make(chan map[string]any, 10)}
	p.status.Store(201)

	p.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)

		var o map[string]any
		if json.Unmarshal(raw, &o) != nil {
			o = map[string]any{"encoding": r.Header.Get("Content-Encoding")}
		}

		status := int(p.status.Load()) // before the test goes on and sets another one
		p.got <- o

		w.WriteHeader(status)
	}))
	f.Cleanup(p.Close)

	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	raw, _ := x509.MarshalPKCS8PrivateKey(key)

	signer, err := webpush.ReadSigner(string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw})), "mailto:a@example.org")
	if err != nil {
		f.Fatal(err)
	}

	c := webpush.NewClient(signer, []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, &tls.Config{RootCAs: p.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs})
	f.Cleanup(c.Close)

	f.srv = jmapserver.New(f.s, jmapserver.Options{
		PublicURL: "https://dav.example.org", Requests: 8, Streams: 2, StreamsEach: 2, Tenant: f.u.Tenant, Log: slog.New(slog.DiscardHandler),
		Push: &jmapserver.Push{Client: c, Still: func(context.Context, *groupware.User) (bool, error) { return !p.banned.Load(), nil }},
	})

	ctx, cancel := context.WithCancel(f.Context())
	end := make(chan struct{})

	go func() {
		defer close(end)

		_ = f.srv.RunPush(ctx)
	}()

	f.Cleanup(func() {
		cancel()
		<-end
	})

	return p
}

func (p *service) next(t *testing.T) map[string]any {
	t.Helper()

	select {
	case o := <-p.got:
		return o
	case <-time.After(10 * time.Second):
		t.Fatal("no message")
	}

	return nil
}

func (p *service) nothing(t *testing.T) {
	t.Helper()

	select {
	case o := <-p.got:
		t.Error("unexpected message:", o)
	case <-time.After(300 * time.Millisecond):
	}
}

func (f *fixture) sql(q string) {
	f.Helper()

	c, err := pgx.ConnectConfig(f.Context(), f.db.ConnConfig)
	if err != nil {
		f.Fatal(err)
	}

	defer func() { _ = c.Close(f.Context()) }()

	if _, err := c.Exec(f.Context(), q); err != nil {
		f.Fatal(err)
	}
}

func TestPush(t *testing.T) {
	f := newFixture(t)
	p := f.pushTo()
	f.u.Credential = "token:a"

	phone := f.as("eva")
	other := *f.u
	other.Credential = "token:b"
	g := *f
	g.u = &other

	f.call("PushSubscription/set", `{"create":{
			"bad":{"deviceClientId":"d","url":"http://example.org"},"old":{"deviceClientId":"d","url":"`+p.URL+`","expires":"2020-01-01T00:00:00Z"},
			"code":{"deviceClientId":"d","url":"`+p.URL+`","verificationCode":"x"},"key":{"deviceClientId":"d","url":"`+p.URL+`","keys":{"p256dh":"x","auth":"y"}},
			"more":{"deviceClientId":"d","url":"`+p.URL+`","colour":"x"}}}`).
		want(`notCreated/bad/properties = ["url"]`, `notCreated/old/properties = ["expires"]`, `notCreated/code/properties = ["verificationCode"]`,
			`notCreated/key/properties = ["keys"]`, `notCreated/more/properties = ["colour"]`)

	f.call("PushSubscription/set", `{"create":{"j":{"id":"joined-1","deviceClientId":"d1","url":"`+p.URL+`/0"}}}`).want(`notCreated/j/properties = ["id"]`)

	// One that another server has given an ID.
	f.more = `,"https://nauthilus.org/ns/jmap/joined-subscriptions"`
	f.call("PushSubscription/set", `{"create":{"j":{"id":"joined-1","deviceClientId":"d1","url":"`+p.URL+`/0"},"k":{"id":"a b","deviceClientId":"d1","url":"`+p.URL+`/0"}}}`).
		want(`created/j/id = "joined-1"`, `notCreated/k/properties = ["id"]`)

	if hello := p.next(t); hello["pushSubscriptionId"] != "joined-1" {
		t.Fatal(hello)
	}

	f.call("PushSubscription/set", `{"create":{"j":{"id":"joined-1","deviceClientId":"d1","url":"`+p.URL+`/0"}}}`).want(`notCreated/j/type = "overQuota"`)
	f.more = ""

	g.call("PushSubscription/set", `{"destroy":["joined-1","joined-1x"]}`).want(`destroyed = ["joined-1"]`, `notDestroyed/joined-1x/type = "notFound"`)

	f.call("PushSubscription/set", `{"create":{"s":{"deviceClientId":"d1","url":"`+p.URL+`/1","types":["Calendar","CalendarEvent"],"expires":"2099-01-01T00:00:00Z"}}}`).
		want("notCreated = {}").keep("s = created/s/id", "until = created/s/expires")

	hello := p.next(t)
	f.vars["code"], _ = hello["verificationCode"].(string)

	if hello["@type"] != "PushVerification" || hello["pushSubscriptionId"] != f.vars["s"] || len(f.vars["code"]) < 20 {
		t.Fatal(hello)
	}

	f.call("PushSubscription/get", `{"ids":null}`).want(`list/0/deviceClientId = "d1"`, "list/0/verificationCode = null", `list/0/types = ["Calendar","CalendarEvent"]`, "list/0/url = -", "state = -")
	f.call("PushSubscription/get", `{"ids":null,"properties":["url"]}`).want(`type = "forbidden"`)
	f.call("PushSubscription/get", `{"accountId":"max-1","ids":null}`).want(`type = "invalidArguments"`)
	g.call("PushSubscription/get", `{"ids":["$s"]}`).want("list = []", `notFound = ["$s"]`)
	phone.call("PushSubscription/set", `{"destroy":["$s"]}`).want(`notDestroyed/$s/type = "notFound"`)

	change := func(who *fixture, more string) {
		t.Helper()

		who.call("Calendar/set", `{`+more+`"create":{"c":{"name":"New"}}}`).want("notCreated = {}").keep("c = created/c/id")
		f.srv.Changed(who.u.Account)
	}

	f.call("PushSubscription/set", `{"update":{"$s":{"types":["Calendar","CalendarEvent"]}}}`).want("notUpdated = {}")
	change(f, "")
	p.nothing(t) // not confirmed yet, and the code comes only once

	f.call("PushSubscription/set", `{"update":{"$s":{"verificationCode":"wrong"}}}`).want(`notUpdated/$s/properties = ["verificationCode"]`)
	f.call("PushSubscription/set", `{"update":{"$s":{"verificationCode":"$code"}}}`).want("notUpdated = {}", "updated/$s = null")

	// What happened in the meantime comes at once.
	state := p.next(t)

	f.call("Calendar/get", `{"ids":[]}`).keep("state = state")

	if own, _ := state["changed"].(map[string]any)["max-1"].(map[string]any); state["@type"] != "StateChange" || own["Calendar"] != f.vars["state"] || own["AddressBook"] != nil {
		t.Fatal(state)
	}

	rest := func() { f.sql("UPDATE subscriptions SET rest = now()"); f.srv.Changed(0) }

	rest()
	p.nothing(t)

	// Only what the program wants to hear of.
	f.call("AddressBook/set", `{"create":{"a":{"name":"New"}}}`).want("notCreated = {}")
	rest()
	p.nothing(t)

	// Somebody else shares a calendar and changes it.
	phone.call("Calendar/set", `{"accountId":"eva","create":{"e":{"name":"Eva","shareWith":{"max-1":{`+writing+`}}}}}`).want("notCreated = {}").keep("e = created/e/id")
	f.deliver()
	rest()

	if state = p.next(t); state["changed"].(map[string]any)["eva"] == nil {
		t.Error(state)
	}

	f.sql("UPDATE subscriptions SET rest = now()")
	phone.call("Calendar/set", `{"accountId":"eva","update":{"$e":{"color":"red"}}}`).want("notUpdated = {}")
	f.srv.Changed(phone.u.Account)

	if state = p.next(t); state["changed"].(map[string]any)["eva"] == nil {
		t.Error(state)
	}

	// A failure is no end. The message comes again.
	p.status.Store(503)
	f.sql("UPDATE subscriptions SET rest = now()")
	change(f, "")
	p.next(t)
	p.status.Store(201)
	time.Sleep(200 * time.Millisecond)
	p.nothing(t)
	rest()
	p.next(t)

	// An alert comes once, and only to those who want it.
	f.ring("unwanted")
	f.srv.Rung(f.u.Account, "")
	p.nothing(t)
	f.call("PushSubscription/set", `{"update":{"$s":{"types":["CalendarAlert"]}}}`).want("notUpdated = {}")
	p.nothing(t)
	p.status.Store(503)
	f.ring("wanted")
	f.srv.Rung(f.u.Account, "")

	if o := p.next(t); o["alertId"] != "wanted" {
		t.Error(o)
	}

	p.status.Store(201)
	time.Sleep(200 * time.Millisecond)
	rest()

	if o := p.next(t); o["alertId"] != "wanted" {
		t.Error(o)
	}

	time.Sleep(200 * time.Millisecond)
	rest()
	p.nothing(t)

	// One that waited too long is left out, those after it are not.
	p.status.Store(503)
	f.ring("old")
	f.srv.Rung(f.u.Account, "")
	p.next(t)
	time.Sleep(200 * time.Millisecond)
	f.sql("UPDATE subscriptions SET alerts_at[1] = now() - interval '13 hours'")
	f.ring("new")
	p.status.Store(201)
	rest()

	if o := p.next(t); o["alertId"] != "new" {
		t.Error(o)
	}

	time.Sleep(200 * time.Millisecond)
	rest()
	p.nothing(t)
	f.call("PushSubscription/set", `{"update":{"$s":{"types":null}}}`).want("notUpdated = {}")
	time.Sleep(200 * time.Millisecond)

	// Who may not log in any more hears nothing.
	p.banned.Store(true)
	f.sql("UPDATE subscriptions SET rest = now(), checked = now() - interval '2 hours'")
	change(f, "")
	p.nothing(t)
	f.call("PushSubscription/get", `{"ids":null}`).want("list = []")
}

func TestPushKeys(t *testing.T) {
	f := newFixture(t)
	f.call("PushSubscription/set", `{"create":{"s":{"deviceClientId":"d1","url":"https://push.example.org/1"}}}`).want(`notCreated/s/type = "forbidden"`)

	p := f.pushTo()

	f.call("PushSubscription/set", `{"create":{"s":{"deviceClientId":"d1","url":"`+p.URL+`/1","keys":
		{"p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"BTBZMqHH6r4Tts7J_aSIgg"}}}}`).want("notCreated = {}")

	if o := p.next(t); o["encoding"] != "aes128gcm" {
		t.Error(o)
	}

	// An address that refuses the first message gets no second one.
	p.status.Store(410)
	f.call("PushSubscription/set", `{"create":{"s":{"deviceClientId":"d2","url":"`+p.URL+`/2"}}}`).want("notCreated = {}")
	p.next(t)
	time.Sleep(200 * time.Millisecond)
	f.call("PushSubscription/get", `{"ids":null}`).want(`list/0/deviceClientId = "d1"`, "list/1 = -")
}
