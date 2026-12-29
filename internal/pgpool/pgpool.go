// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package pgpool connects to a PostgreSQL server exactly as the configuration
// says: over its Unix socket, or over TCP inside verified TLS. The process environment and the user's files, which the
// driver reads otherwise, never take part.
package pgpool

import (
	"crypto/tls"
	"errors"
	"maps"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Config is one database and role.
type Config struct {
	// Host is the socket directory, an absolute path, or a host name or
	// address, which needs TLS.
	Host                             string
	Port                             uint16
	Database, User, Password         string
	TLS                              *tls.Config
	ConnectTimeout, StatementTimeout time.Duration
	PoolSize                         int32
	// App is the application name; Params are further session settings.
	App    string
	Params map[string]string
}

// scrubEnv removes every PG* variable from the process environment: pgx
// reads 25 of them (pgconn/config.go, parseEnvSettings, v5.13.0).
func scrubEnv() {
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "PG") {
			_ = os.Unsetenv(name)
		}
	}
}

// Pool builds the pool configuration from c alone. pgx accepts only a
// configuration made by ParseConfig, so it parses a fully explicit string
// without the password, then sets every field again and checks them.
func (c Config) Pool() (*pgxpool.Config, error) {
	scrubEnv()

	quote := func(s string) string { return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'" }
	conn := strings.Join([]string{
		"host=" + quote(c.Host), "port=" + strconv.Itoa(int(c.Port)),
		"dbname=" + quote(c.Database), "user=" + quote(c.User),
		"password=''", "passfile=''", "servicefile=''", "sslmode=disable",
		"sslcert=''", "sslkey=''", "sslrootcert=''", "target_session_attrs=any",
	}, " ")

	pc, err := pgxpool.ParseConfig(conn)
	if err != nil {
		// The parse error quotes the connection string: report none of it.
		return nil, errors.New("postgresql: connection settings refused by the driver")
	}

	cc := pc.ConnConfig
	cc.Host, cc.Port, cc.Database, cc.User, cc.Password = c.Host, c.Port, c.Database, c.User, c.Password
	cc.TLSConfig, cc.Fallbacks, cc.ConnectTimeout = nil, nil, c.ConnectTimeout
	cc.KerberosSrvName, cc.KerberosSpn = "", ""
	cc.OnPgError = nil
	cc.Tracer = nil

	if c.TLS != nil {
		cc.TLSConfig = c.TLS.Clone()
	}

	timeout := strconv.FormatInt(c.StatementTimeout.Milliseconds(), 10)
	cc.RuntimeParams = map[string]string{
		"application_name": c.App, "statement_timeout": timeout, "TimeZone": "UTC",
		// Unqualified names resolve in public only (after pg_catalog),
		// whatever the role or database sets.
		"search_path": "public",
		// Every statement here is short. Compiling one, which the server does
		// when it overrates its cost, takes far longer than running it.
		"jit": "off",
	}
	maps.Copy(cc.RuntimeParams, c.Params)

	if err := c.check(cc); err != nil {
		return nil, err
	}

	pc.MaxConns, pc.MinConns = c.PoolSize, 0
	pc.HealthCheckPeriod = time.Minute

	return pc, nil
}

// loopback says whether host is this computer.
func loopback(host string) bool {
	a, err := netip.ParseAddr(host)

	return host == "localhost" || err == nil && a.IsLoopback()
}

// check asserts that the connection goes exactly where c says, and over the
// network only to a server whose certificate is verified. This computer
// needs no TLS.
func (c Config) check(cc *pgx.ConnConfig) error {
	socket := strings.HasPrefix(cc.Host, "/")

	switch {
	case cc.Host != c.Host || cc.Host == "", cc.Port != c.Port:
		return errors.New("postgresql: connection endpoint differs from the configuration")
	case cc.Database != c.Database, cc.User != c.User, cc.Password != c.Password:
		return errors.New("postgresql: connection identity differs from the configuration")
	case len(cc.Fallbacks) != 0, socket && cc.TLSConfig != nil:
		return errors.New("postgresql: connection has fallbacks or TLS on a socket")
	case cc.TLSConfig != nil && (cc.TLSConfig.InsecureSkipVerify || cc.TLSConfig.ServerName != c.Host):
		return errors.New("postgresql: the certificate of the server would not be verified")
	case !socket && !loopback(cc.Host) && cc.TLSConfig == nil:
		return errors.New("postgresql: a network connection needs verified TLS")
	}

	return nil
}

// Endpoint is the server for messages: the socket directory or host:port.
func (c Config) Endpoint() string {
	if strings.HasPrefix(c.Host, "/") {
		return c.Host
	}

	return net.JoinHostPort(c.Host, strconv.Itoa(int(c.Port)))
}
