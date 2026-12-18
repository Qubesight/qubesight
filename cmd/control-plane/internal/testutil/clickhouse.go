// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package testutil

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/chmirror"
)

// ClickHouse opens an explicitly configured server and a disposable database.
// The caller is part of a mandatory acceptance scope, so missing configuration
// is a failure rather than a skipped test.
func ClickHouse(t *testing.T) clickhouse.Conn {
	t.Helper()
	addr := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR")
	if addr == "" {
		t.Fatal("QUBESIGHT_TEST_CLICKHOUSE_ADDR is required for this mandatory integration test")
	}
	user := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_USER")
	if user == "" {
		user = "default"
	}
	options := clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: "default", Username: user, Password: os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_PASSWORD")}, DialTimeout: 3 * time.Second}
	admin, err := chmirror.Open(&options)
	if err != nil {
		t.Fatal("open test ClickHouse:", err)
	}
	t.Cleanup(func() { admin.Close() })
	var pingErr error
	for i := 0; i < 20; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		pingErr = admin.Ping(ctx)
		cancel()
		if pingErr == nil {
			break
		}
		time.Sleep(1 * time.Second)
	}
	if pingErr != nil {
		t.Fatal("configured test ClickHouse unavailable:", pingErr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	name := "core02_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := admin.Exec(ctx, "DROP DATABASE "+name); err != nil {
			t.Error("cleanup test database:", err)
		}
	})
	options.Auth.Database = name
	conn, err := chmirror.Open(&options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	// Use the production log column/key schema. Only storage-policy/TTL are
	// omitted: the isolated test server has no customer S3 cold volume.
	candidates := []string{
		"../../../../pipeline/clickhouse/init.sql",
		"../../../pipeline/clickhouse/init.sql",
		"../../pipeline/clickhouse/init.sql",
		"../pipeline/clickhouse/init.sql",
		"pipeline/clickhouse/init.sql",
	}
	var schema []byte
	for _, p := range candidates {
		if data, err := os.ReadFile(p); err == nil {
			schema = data
			break
		}
	}
	if len(schema) == 0 {
		t.Fatal("could not find pipeline/clickhouse/init.sql")
	}
	text := string(schema)
	start := strings.Index(text, "CREATE TABLE IF NOT EXISTS global_db_activity_logs")
	if start < 0 {
		t.Fatal("production log schema not found")
	}
	end := strings.Index(text[start:], "TTL toDateTime(received_at)")
	if start < 0 || end < 0 {
		t.Fatal("production log schema boundary not found")
	}
	if err := conn.Exec(ctx, text[start:start+end]); err != nil {
		t.Fatal(err)
	}
	return conn
}
