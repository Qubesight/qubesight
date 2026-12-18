// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/db"
)

// TestBenchmarkReportsRealNumbers measures an environment with the product's own connection setup (db.NewClickHouseRepo / OpenConnForDatabase, the real schema and views) and prints the result.
// It runs only when QUBESIGHT_BENCH_REPORT=1 (CLICKHOUSE_ADDR and CLICKHOUSE_PASSWORD are the same environment variables as the product's); used on a server against a single-use ClickHouse:
//
//	QUBESIGHT_BENCH_REPORT=1 CLICKHOUSE_ADDR=127.0.0.1:9000 CLICKHOUSE_PASSWORD=... go test ./internal/worker -run TestBenchmarkReportsRealNumbers -v
//
// QUBESIGHT_BENCH_DURATION (s, default 20) and QUBESIGHT_BENCH_PROFILES (comma-separated, default simple,heavy) can be set.
func TestBenchmarkReportsRealNumbers(t *testing.T) {
	if os.Getenv("QUBESIGHT_BENCH_REPORT") != "1" {
		t.Skip("QUBESIGHT_BENCH_REPORT=1 (ve CLICKHOUSE_ADDR/CLICKHOUSE_PASSWORD) ile gerçek bir ortamı ölçer")
	}
	addr := os.Getenv("CLICKHOUSE_ADDR")
	if addr == "" {
		t.Fatal("CLICKHOUSE_ADDR gerekli")
	}
	repo, err := db.NewClickHouseRepo(addr)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	if err := repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	m := NewBenchmarkManager(repo.Conn, db.ConfiguredDatabase(), func(database string) (driver.Conn, error) {
		return db.OpenConnForDatabase(addr, database, 4)
	})
	duration := 20
	if v, err := strconv.Atoi(os.Getenv("QUBESIGHT_BENCH_DURATION")); err == nil && v > 0 {
		duration = v
	}
	var profiles []string
	if v := strings.TrimSpace(os.Getenv("QUBESIGHT_BENCH_PROFILES")); v != "" {
		profiles = strings.Split(v, ",")
	}
	if _, err := m.Start(BenchRequest{DurationSeconds: duration, Profiles: profiles}, "report"); err != nil {
		t.Fatal(err)
	}
	var final BenchStatus
	for deadline := time.Now().Add(12 * time.Minute); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		if final = m.Status(); final.State != BenchStateRunning {
			break
		}
	}
	out, _ := json.MarshalIndent(final, "", "  ")
	t.Logf("benchmark sonucu:\n%s", out)
	if final.State != BenchStateDone {
		t.Fatalf("durum %s (%s: %s)", final.State, final.ErrorCode, final.Error)
	}
}
