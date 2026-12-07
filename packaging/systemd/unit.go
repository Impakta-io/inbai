// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

// Package systemd holds the systemd unit that runs inbaid. The unit file in
// this directory is the only copy; inbai service install writes these bytes.
package systemd

import _ "embed"

// Unit is packaging/systemd/inbaid.service.
//
//go:embed inbaid.service
var Unit []byte
