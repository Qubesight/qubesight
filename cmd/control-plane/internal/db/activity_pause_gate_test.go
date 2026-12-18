// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/qubesight/control-plane/internal/chmirror"
)

// When a new worker started in a side-by-side (blue/green) switch it took the pause of the old replica's restore in progress for "left without a crash" and
// reattached the views, locking startup while it reprocessed data for hours (lab, 2.0.4 first installation attempt).
// If a restore is in progress or cannot be checked, the marker and the detached views are not touched. A second pause keeps the old moment.
func TestAggregationRecoveryWaitsForARunningRestore(t *testing.T) {
	addr := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR")
	if addr == "" {
		t.Skip("QUBESIGHT_TEST_CLICKHOUSE_ADDR ayarlanmadı")
	}
	ctx := context.Background()
	opt := clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Username: "default", Password: os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_PASSWORD")}}
	admin, err := chmirror.Open(&opt)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	db := fmt.Sprintf("qs_apg_%d", time.Now().UnixNano()%1_000_000_000)
	if err := admin.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Skipf("ClickHouse yok: %v", err)
	}
	t.Cleanup(func() { _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db+" SYNC") })
	opt.Auth.Database = db
	conn, err := chmirror.Open(&opt)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	repo := &ClickHouseRepo{Conn: conn}
	exec := func(q string) {
		t.Helper()
		if err := conn.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec("CREATE TABLE src (x UInt8) ENGINE = MergeTree ORDER BY x")
	exec("CREATE TABLE dst (x UInt8) ENGINE = MergeTree ORDER BY x")
	for _, mv := range []string{mvActivityEvents, mvActivityDims} {
		exec("CREATE MATERIALIZED VIEW " + mv + " TO dst AS SELECT x FROM src")
	}
	attached := func() int {
		var n uint64
		if err := conn.QueryRow(ctx, "SELECT count() FROM system.tables WHERE database = ? AND name IN (?, ?)", db, mvActivityEvents, mvActivityDims).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return int(n)
	}
	markerAt := func() time.Time {
		var ms int64
		if err := conn.QueryRow(ctx, "SELECT toUnixTimestamp64Milli(paused_at) FROM "+aggPauseMarkerTbl+" FINAL").Scan(&ms); err != nil {
			t.Fatal(err)
		}
		return time.UnixMilli(ms).UTC()
	}

	// The restore in progress of the old replica: the marker is written, the views are detached.
	old := time.Now().UTC().Add(-6 * time.Hour).Truncate(time.Millisecond)
	exec("CREATE TABLE " + aggPauseMarkerTbl + " (marker String, paused_at DateTime64(3)) ENGINE = ReplacingMergeTree ORDER BY marker")
	exec(fmt.Sprintf("INSERT INTO %s VALUES ('pause', fromUnixTimestamp64Milli(%d))", aggPauseMarkerTbl, old.UnixMilli()))
	p := repo.PauseActivityAggregation(ctx)
	if len(p.detached) != 2 || attached() != 0 {
		t.Fatalf("görünümler ayrılmalı: %v", p.detached)
	}
	if got := markerAt(); !got.Equal(old) {
		t.Fatalf("ikinci duraklatma eski anı korumalı: %s, beklenen %s", got, old)
	}

	running := func(context.Context) (bool, error) { return true, nil }
	if pending := repo.RecoverActivityAggregation(ctx, running); !pending || attached() != 0 {
		t.Fatalf("süren restore varken toparlanmamalı (pending=%v, bağlı=%d)", pending, attached())
	}
	broken := func(context.Context) (bool, error) { return false, errors.New("pg yok") }
	if pending := repo.RecoverActivityAggregation(ctx, broken); !pending || attached() != 0 {
		t.Fatalf("restore denetlenemezken toparlanmamalı (pending=%v, bağlı=%d)", pending, attached())
	}
	if got := markerAt(); !got.Equal(old) {
		t.Fatalf("işaret korunmalı: %s", got)
	}
	// Negative control: when there is no restore, recovery reattaches the views (the activity table is not in this test database,
	// the state build fails; the marker stays waiting and is retried in the next round).
	idle := func(context.Context) (bool, error) { return false, nil }
	pending := repo.RecoverActivityAggregation(ctx, idle)
	if attached() != 2 {
		t.Fatalf("restore yokken görünümler yeniden bağlanmalı (bağlı=%d)", attached())
	}
	if !pending {
		t.Fatal("durumlar kurulamadıysa işaret beklemede kalmalı")
	}
}
