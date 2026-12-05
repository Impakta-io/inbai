// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

// Package doctor checks whether a mail host can be reached and trusted.
// It reports DNS, reverse DNS, port 25, TLS, and common blocklists, and, when
// the API has a public URL, the address and certificate of that endpoint.
package doctor
