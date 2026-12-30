// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package storetest gives each test a database of its own.
package storetest

import (
	"context"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/croessner/syncbinder/internal/caltime"
	"github.com/croessner/syncbinder/internal/pgpool"
	"github.com/croessner/syncbinder/internal/store"
)

func config(t testing.TB, database string) *pgxpool.Config {
	t.Helper()

	// A server on this computer, for a quick test without a container around it.
	if url := os.Getenv("SYNCBINDER_PG_URL"); url != "" {
		c, err := pgxpool.ParseConfig(url)
		if err != nil {
			t.Fatal(err)
		}

		c.ConnConfig.Database = database

		return c
	}

	socket := os.Getenv("SYNCBINDER_PG_SOCKET")
	if socket == "" {
		t.Fatal("SYNCBINDER_PG_SOCKET is not set: run contrib/pgtest/run.sh")
	}

	c, err := pgpool.Config{
		Host: socket, Port: 5432, Database: database, User: os.Getenv("SYNCBINDER_PG_USER"),
		ConnectTimeout: 10 * time.Second, StatementTimeout: time.Minute, PoolSize: 8, App: "syncbinder-test",
	}.Pool()
	if err != nil {
		t.Fatal(err)
	}

	return c
}

var (
	once     sync.Once
	number   atomic.Int64
	template = "sb_template_" + strconv.Itoa(os.Getpid())
)

func admin(t testing.TB, sql string) {
	t.Helper()

	conn, err := pgx.ConnectConfig(context.Background(), config(t, "postgres").ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())

	if _, err := conn.Exec(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
}

// Config returns the connection settings of a new database. With the schema
// and the zone rules of the program, or empty.
func Config(t testing.TB, empty bool) *pgxpool.Config {
	t.Helper()

	name := "sb_test_" + strconv.Itoa(os.Getpid()) + "_" + strconv.FormatInt(number.Add(1), 10)

	if empty {
		admin(t, "CREATE DATABASE "+name)
	} else {
		once.Do(func() { prepare(t) })
		admin(t, "CREATE DATABASE "+name+" TEMPLATE "+template)
	}

	t.Cleanup(func() { admin(t, "DROP DATABASE "+name+" WITH (FORCE)") })

	return config(t, name)
}

// Named returns the connection settings of a database that outlives the test. It
// is made if there is none.
func Named(t testing.TB, name string) *pgxpool.Config {
	t.Helper()

	conn, err := pgx.ConnectConfig(t.Context(), config(t, "postgres").ConnConfig)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = conn.Close(context.Background()) }()

	var there bool
	if err := conn.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&there); err != nil {
		t.Fatal(err)
	}

	if !there {
		admin(t, "CREATE DATABASE "+name)
	}

	return config(t, name)
}

func prepare(t testing.TB) {
	t.Helper()
	admin(t, "CREATE DATABASE "+template)

	s, err := store.Open(context.Background(), config(t, template))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	z, err := caltime.Shipped()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}

	if err := s.AddZones(context.Background(), z); err != nil {
		t.Fatal(err)
	}
}

// Open returns a store with an empty database that has the schema.
func Open(t testing.TB) *store.Store {
	t.Helper()

	s, err := store.Open(t.Context(), Config(t, false))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(s.Close)

	return s
}

// Exec changes a database behind the back of the program.
func Exec(t testing.TB, c *pgxpool.Config, sql string) {
	t.Helper()

	conn, err := pgx.ConnectConfig(t.Context(), c.ConnConfig)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = conn.Close(context.Background()) }()

	if _, err := conn.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

// LetShare allows everybody in some tenants to find everybody else, share with
// them and appoint them.
func LetShare(t testing.TB, s *store.Store, tenants ...string) {
	t.Helper()

	for _, name := range tenants {
		if err := s.PutPeopleRule(t.Context(), name, &store.PeopleRule{Sharing: true, Delegates: true, Others: []string{store.AllDomains}}); err != nil {
			t.Fatal(err)
		}
	}
}
