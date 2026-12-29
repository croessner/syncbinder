// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Command syncbinder is the SyncBinder server: calendars and contacts over
// JMAP, CalDAV and CardDAV, with all data in PostgreSQL.
package main

import (
	"fmt"
	"os"

	"github.com/croessner/syncbinder/internal/buildinfo"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(buildinfo.Line("syncbinder"))

		return
	}

	fmt.Fprintln(os.Stderr, "usage: syncbinder --version")
	os.Exit(2)
}
