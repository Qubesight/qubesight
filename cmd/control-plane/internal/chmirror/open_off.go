// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !chmirror

// Package chmirror is the differential test harness for ClickHouse version bumps. Built without the chmirror tag (every shipped binary) Open is
// clickhouse.Open and nothing else exists. With `-tags chmirror` and QUBESIGHT_TEST_CH_OLD_ADDR set, every connection to the test server
// (QUBESIGHT_TEST_CLICKHOUSE_ADDR) is mirrored to a second, older server: statements and inserts run on both, and every SELECT result the product reads
// is compared with the result of the same text on the old server. See open_on.go and docs/testing/2.0.141/clickhouse-26.8/README.md.
package chmirror

import (
	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Open is clickhouse.Open in a build without the chmirror tag.
func Open(o *clickhouse.Options) (driver.Conn, error) { return clickhouse.Open(o) }

// Enabled reports whether this process mirrors its ClickHouse connections (never, without the chmirror tag).
func Enabled() bool { return false }

// Divergences returns the differences recorded so far (none, without the chmirror tag).
func Divergences() []string { return nil }
