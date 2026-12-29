// Copyright (C) 2026 Christian Rößner
//
// SPDX-License-Identifier: GPL-3.0-only

// Package api carries the published contracts of the HTTP interfaces.
package api

import _ "embed"

// AdminV1 is the contract of the administration.
//
//go:embed admin-v1.yaml
var AdminV1 []byte
