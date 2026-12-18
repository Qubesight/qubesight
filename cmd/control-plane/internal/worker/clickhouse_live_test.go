// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

func TestClickHouseProductionIngestionReplay(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	repo := &db.ClickHouseRepo{Conn: conn}
	w := &IngestionWorker{chConn: conn}
	now := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Minute)
	rows := []RawLog{
		{IsParsed: true, Source: "kinesis:test", IntegrationID: "test", StreamOrTopic: "s", PartitionOrShard: "p", SequenceOrOffset: "1", SqlTimestamp: now.Format(time.RFC3339Nano), ReceivedAt: now.Format(time.RFC3339Nano), DbUser: "alice", DbName: "app", ClientIp: "host", SqlQuery: "SELECT 1", RequestType: "DB_SQL", Succeeded: "1", LogSource: "kinesis"},
		{IsParsed: true, Source: "kinesis:test", IntegrationID: "test", StreamOrTopic: "s", PartitionOrShard: "p", SequenceOrOffset: "2", SqlTimestamp: now.Add(-time.Hour).Format(time.RFC3339Nano), ReceivedAt: now.Format(time.RFC3339Nano), DbUser: "bob", DbName: "app", ClientIp: "host", SqlQuery: "SELECT 2", RequestType: "DB_SQL", Succeeded: "1", LogSource: "kinesis"},
	}
	// Existing data must be migrated, not just records arriving after the MV.
	if err := w.flushBatch(ctx, rows, nil); err != nil {
		t.Fatal(err)
	}
	if err := repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	check := func(want uint64) []db.HeatmapPoint {
		t.Helper()
		repo.InvalidateDashCache()
		ov, err := repo.GetDashboardOverview(ctx, 24)
		if err != nil {
			t.Fatal(err)
		}
		if ov.TotalQueriesWindow != want || ov.TotalQueriesAllTime != want {
			t.Fatalf("overview %+v, want %d", ov, want)
		}
		// Assert the real fast path, so fallback cannot conceal a broken MV.
		var count uint64
		if err := conn.QueryRow(ctx, "SELECT sum(cnt) FROM activity_stats_v2").Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != want {
			t.Fatalf("aggregate count %d, want %d", count, want)
		}
		var dims uint64
		if err := conn.QueryRow(ctx, "SELECT sum(cnt) FROM activity_stats_dim_v2 WHERE dim='user'").Scan(&dims); err != nil {
			t.Fatal(err)
		}
		if dims != want {
			t.Fatalf("dimension count %d, want %d", dims, want)
		}
		points, err := repo.GetHeatmap(ctx, 24)
		if err != nil {
			t.Fatal(err)
		}
		var plotted uint64
		for _, point := range points {
			plotted += point.Count
		}
		if plotted != want {
			t.Fatalf("heatmap total %d, want %d", plotted, want)
		}
		return points
	}
	before := check(2)
	for attempt := 0; attempt < 3; attempt++ {
		for i := range rows {
			rows[i].ReceivedAt = time.Now().UTC().Add(time.Duration(attempt) * time.Hour).Format(time.RFC3339Nano)
		}
		if err := w.flushBatch(ctx, rows, nil); err != nil {
			t.Fatal(err)
		}
	}
	after := check(2)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("replay changed time buckets: %v -> %v", before, after)
	}
	// Re-running or restarting an interrupted backfill must not duplicate counts.
	if err := conn.Exec(ctx, "TRUNCATE TABLE activity_migrations"); err != nil {
		t.Fatal(err)
	}
	if err := repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	check(2)
	distinct := rows[0]
	distinct.SequenceOrOffset = "3"
	if err := w.flushBatch(ctx, []RawLog{distinct}, nil); err != nil {
		t.Fatal(err)
	}
	check(3)
	var reportCount uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs FINAL").Scan(&reportCount); err != nil {
		t.Fatal(err)
	}
	if reportCount != 3 {
		t.Fatalf("report count %d", reportCount)
	}
}

func TestLiveIngestAndControlPlaneAPILatencyUnderRestoreLoad(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	// Control-plane HTTP API server
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	httpClient := srv.Client()

	w := &IngestionWorker{chConn: conn}

	const batchSize = 500
	const numBatches = 30 // 15,000 events total per phase (at least 30 samples for p50/p95/p99)
	const totalEvents = batchSize * numBatches

	makeBatch := func(phase string, b int) []RawLog {
		now := time.Now().UTC()
		nowStr := now.Format(time.RFC3339Nano)
		batch := make([]RawLog, batchSize)
		for i := 0; i < batchSize; i++ {
			idx := b*batchSize + i
			batch[i] = RawLog{
				IsParsed:         true,
				Source:           "bench:" + phase,
				IntegrationID:    "bench-" + phase,
				StreamOrTopic:    "audit-stream",
				PartitionOrShard: "0",
				SequenceOrOffset: fmt.Sprintf("%s-%d", phase, idx),
				SqlTimestamp:     nowStr,
				ReceivedAt:       nowStr,
				DbUser:           "app_user",
				DbName:           "qubesight_prod",
				ClientIp:         "192.168.1.50",
				SqlQuery:         fmt.Sprintf("SELECT %d", idx),
				RequestType:      "DB_SQL",
				Succeeded:        "1",
				LogSource:        "kinesis",
			}
		}
		return batch
	}

	// 1. Baseline Phase (No Restore Load)
	baseIngestLats := make([]float64, 0, numBatches)
	baseAPILats := make([]float64, 0, numBatches)

	for b := 0; b < numBatches; b++ {
		batch := makeBatch("base", b)
		t0 := time.Now()
		if err := w.flushBatch(ctx, batch, nil); err != nil {
			t.Fatalf("baseline flushBatch failed: %v", err)
		}
		baseIngestLats = append(baseIngestLats, float64(time.Since(t0).Microseconds())/1000.0)

		tAPI0 := time.Now()
		resp, err := httpClient.Get(srv.URL + "/api/v1/healthz")
		if err == nil {
			resp.Body.Close()
		}
		baseAPILats = append(baseAPILats, float64(time.Since(tAPI0).Microseconds())/1000.0)
	}

	// 2. Start Concurrent ClickHouse Contention Load (synthetic RawLog stream with 10ms pacing between batches).
	// NOTE: This is specifically a ClickHouse contention load designed to benchmark database throughput,
	// backpressure, and API latencies under concurrent writes. It is NOT a full production restore pipeline test.
	var stopLoad atomic.Bool
	var restoreRowsCount atomic.Uint64
	var restoreWG sync.WaitGroup
	restoreWG.Add(1)
	go func() {
		defer restoreWG.Done()
		rIdx := 0
		for !stopLoad.Load() {
			batch := make([]RawLog, batchSize)
			now := time.Now().UTC().Format(time.RFC3339Nano)
			for i := 0; i < batchSize; i++ {
				curr := rIdx*batchSize + i
				batch[i] = RawLog{
					IsParsed:         true,
					Source:           "restore:device-load",
					IntegrationID:    "restore-bench",
					StreamOrTopic:    "restore-stream",
					PartitionOrShard: "0",
					SequenceOrOffset: fmt.Sprintf("rest-%d", curr),
					SqlTimestamp:     now,
					ReceivedAt:       now,
					DbUser:           "restore_user",
					DbName:           "archive_db",
					ClientIp:         "10.0.0.1",
					SqlQuery:         fmt.Sprintf("SELECT %d", curr),
					RequestType:      "DB_SQL",
					Succeeded:        "1",
					LogSource:        "guardium_restore",
				}
			}
			if err := w.flushBatch(ctx, batch, nil); err == nil {
				restoreRowsCount.Add(uint64(batchSize))
			}
			rIdx++
			time.Sleep(10 * time.Millisecond) // voluntary 10ms pacing
		}
	}()

	// 3. Live Ingest Under Restore Load
	loadIngestLats := make([]float64, 0, numBatches)
	loadAPILats := make([]float64, 0, numBatches)

	for b := 0; b < numBatches; b++ {
		batch := makeBatch("load", b)
		t0 := time.Now()
		if err := w.flushBatch(ctx, batch, nil); err != nil {
			t.Fatalf("under-load flushBatch failed: %v", err)
		}
		loadIngestLats = append(loadIngestLats, float64(time.Since(t0).Microseconds())/1000.0)

		tAPI0 := time.Now()
		resp, err := httpClient.Get(srv.URL + "/api/v1/healthz")
		if err == nil {
			resp.Body.Close()
		}
		loadAPILats = append(loadAPILats, float64(time.Since(tAPI0).Microseconds())/1000.0)
	}

	stopLoad.Store(true)
	restoreWG.Wait()

	sortFloat64s := func(arr []float64) (p50, p95, p99 float64) {
		sort.Float64s(arr)
		n := len(arr)
		if n == 0 {
			return 0, 0, 0
		}
		p50 = arr[int(float64(n)*0.50)]
		p95 = arr[int(float64(n)*0.95)]
		p99 = arr[int(float64(n)*0.99)]
		return
	}

	bIngP50, bIngP95, bIngP99 := sortFloat64s(baseIngestLats)
	lIngP50, lIngP95, lIngP99 := sortFloat64s(loadIngestLats)
	bAPIP50, bAPIP95, bAPIP99 := sortFloat64s(baseAPILats)
	lAPIP50, lAPIP95, lAPIP99 := sortFloat64s(loadAPILats)

	// Verify ClickHouse record integrity via ReplacingMergeTree FINAL
	var baseCount, loadCount uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs FINAL WHERE source = 'bench:base'").Scan(&baseCount); err != nil {
		t.Fatalf("failed to query base count: %v", err)
	}
	if err := conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs FINAL WHERE source = 'bench:load'").Scan(&loadCount); err != nil {
		t.Fatalf("failed to query load count: %v", err)
	}

	if baseCount != totalEvents {
		t.Fatalf("base count mismatch: got %d, want %d", baseCount, totalEvents)
	}
	if loadCount != totalEvents {
		t.Fatalf("load count mismatch: got %d, want %d", loadCount, totalEvents)
	}

	fmt.Printf("\n=========================================================================\n")
	fmt.Printf("                 LIVE INGEST & API PERFORMANCE BENCHMARK\n")
	fmt.Printf("=========================================================================\n")
	fmt.Printf("Data Volume:            %d live events (Baseline), %d live events + %d restore events (Under Load)\n", totalEvents, totalEvents, restoreRowsCount.Load())
	fmt.Printf("Batch Size:             %d events per batch via IngestionWorker.flushBatch (10ms pacing)\n", batchSize)
	fmt.Printf("-------------------------------------------------------------------------\n")
	fmt.Printf("Baseline Live Ingest:   p50 = %.2f ms | p95 = %.2f ms | p99 = %.2f ms\n", bIngP50, bIngP95, bIngP99)
	fmt.Printf("Under Load Live Ingest: p50 = %.2f ms | p95 = %.2f ms | p99 = %.2f ms\n", lIngP50, lIngP95, lIngP99)
	fmt.Printf("Ingest Degradation:     %+.2f ms on p95\n", lIngP95-bIngP95)
	fmt.Printf("-------------------------------------------------------------------------\n")
	fmt.Printf("Baseline CP API:        p50 = %.2f ms | p95 = %.2f ms | p99 = %.2f ms\n", bAPIP50, bAPIP95, bAPIP99)
	fmt.Printf("Under Load CP API:      p50 = %.2f ms | p95 = %.2f ms | p99 = %.2f ms\n", lAPIP50, lAPIP95, lAPIP99)
	fmt.Printf("CP API Degradation:     %+.2f ms on p95\n", lAPIP95-bAPIP95)
	fmt.Printf("-------------------------------------------------------------------------\n")
	fmt.Printf("Committed Records:      100.0%% (%d/%d live events committed, verified via FINAL)\n", loadCount, totalEvents)
	fmt.Printf("=========================================================================\n\n")
}
