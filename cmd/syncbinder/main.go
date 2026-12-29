// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Command syncbinder is the SyncBinder server: calendars and contacts over
// JMAP, CalDAV and CardDAV, with all data in PostgreSQL.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/croessner/syncbinder/internal/buildinfo"
	"github.com/croessner/syncbinder/internal/config"
	"github.com/croessner/syncbinder/internal/server"
)

const usage = `usage: syncbinder <command> [--config FILE]

commands:
  serve    answer requests; the database is prepared first
  check    check the configuration and the files that it names
  migrate  prepare the database only

options:
  --config FILE  the configuration (default /etc/syncbinder/syncbinder.yaml)
  --version      show the version
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)

	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, out, errs io.Writer) int {
	if len(args) == 1 && args[0] == "--version" {
		_, _ = fmt.Fprintln(out, buildinfo.Line("syncbinder"))

		return 0
	}

	jobs := map[string]func(context.Context, *config.Config) error{
		"serve": func(ctx context.Context, c *config.Config) error {
			return server.Run(ctx, c, server.Log(c.Logging, errs))
		},
		"check": func(_ context.Context, c *config.Config) error { return server.Check(c) },
		"migrate": func(ctx context.Context, c *config.Config) error {
			st, err := server.Open(ctx, &c.Database)
			if err != nil {
				return err
			}
			defer st.Close()

			return server.Prepare(ctx, st, c, server.Log(c.Logging, errs))
		},
	}

	if len(args) == 0 || jobs[args[0]] == nil {
		_, _ = fmt.Fprint(errs, usage)

		return 2
	}

	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)

	file := flags.String("config", "/etc/syncbinder/syncbinder.yaml", "")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() > 0 {
		_, _ = fmt.Fprint(errs, usage)

		return 2
	}

	c, err := config.Read(*file)
	if err == nil {
		err = jobs[args[0]](ctx, c)
	}

	if err != nil {
		_, _ = fmt.Fprintln(errs, "syncbinder:", err)

		return 1
	}

	return 0
}
