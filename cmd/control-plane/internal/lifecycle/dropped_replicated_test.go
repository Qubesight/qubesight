// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package lifecycle

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/qubesight/control-plane/internal/chmirror"
)

// #25: in a cluster storage_dropped_events is a replicated table and ClickHouse counts a second block with the same content (same minute, user, source, count)
// as "already exists" and discards it. In drop mode, with steady traffic or on a retried count, the dropped events were under-counted: every block must be written.
// Needs a ClickHouse attached to Keeper (QUBESIGHT_TEST_CLICKHOUSE_ADDR; skipped otherwise).
func TestRecordDroppedIsNotDeduplicatedOnAReplicatedTable(t *testing.T) {
	addr := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR")
	if addr == "" {
		t.Skip("QUBESIGHT_TEST_CLICKHOUSE_ADDR tanımlı değil")
	}
	ctx := context.Background()
	opt := clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Username: "default", Password: os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_PASSWORD")}}
	admin, err := chmirror.Open(&opt)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var macros uint64
	if err := admin.QueryRow(ctx, "SELECT countIf(macro IN ('shard','replica')) FROM system.macros").Scan(&macros); err != nil || macros != 2 {
		t.Skipf("ClickHouse kümeye hazır değil ({shard}/{replica} makroları yok): %v", err)
	}
	db := fmt.Sprintf("qs_lc_%d", time.Now().UnixNano()%1_000_000_000)
	if err := admin.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db+" SYNC") })
	opt.Auth.Database = db
	conn, err := chmirror.Open(&opt)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// The product's DDL, with the engine that cluster mode rewrites it to (same path as chcluster.rewriteCreate).
	var ddl string
	for _, q := range DDL {
		if strings.Contains(q, "storage_dropped_events") {
			ddl = strings.Replace(q, "ENGINE = SummingMergeTree(events)",
				"ENGINE = ReplicatedSummingMergeTree('/clickhouse/tables/{shard}/"+db+"/storage_dropped_events', '{replica}', events)", 1)
		}
	}
	if !strings.Contains(ddl, "ReplicatedSummingMergeTree") {
		t.Fatalf("storage_dropped_events tanımı bulunamadı: %s", ddl)
	}
	if err := conn.Exec(ctx, ddl); err != nil {
		t.Fatal(err)
	}
	minute := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	counts := map[DroppedKey]uint64{{Minute: minute, DBUser: "app", Source: "kafka:raw-db-logs"}: 40}
	for i := 0; i < 3; i++ {
		if err := RecordDropped(ctx, conn, counts); err != nil {
			t.Fatal(err)
		}
	}
	var sum uint64
	if err := conn.QueryRow(ctx, "SELECT sum(events) FROM storage_dropped_events").Scan(&sum); err != nil {
		t.Fatal(err)
	}
	if sum != 120 {
		t.Fatalf("aynı içerikli üç sayım da yazılmalı: toplam %d, beklenen 120", sum)
	}
}
