// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/testutil"
)

// memoryFaultConn makes certain statements fail with a ClickHouse memory error at the ordinary memory tier (0). The main summary slice fails in the error summary AFTER it has
// written the object summary: the slice is left half done (in reality like hitting the server ceiling in the middle of a busy slice).
type memoryFaultConn struct {
	driver.Conn
	match []string
	hits  map[string]int
}

func (c *memoryFaultConn) Exec(ctx context.Context, q string, args ...any) error {
	for _, m := range c.match {
		if strings.Contains(q, m) && chmem.LevelOf(ctx) == 0 {
			c.hits[m]++
			return errors.New("code: 241, message: Memory limit (total) exceeded: would use 4.20 GiB (attempt to allocate chunk of 4 MiB), maximum: 4.20 GiB (test)")
		}
	}
	return c.Conn.Exec(ctx, q, args...)
}

// dashMemoryScenario: summarises the raw rows spread over three hours (two rounds). If faults is given, those statements give a memory error at the ordinary tier.
func dashMemoryScenario(t *testing.T, faults []string) (map[string][]string, *memoryFaultConn) {
	t.Helper()
	gm, conn := testGM(t)
	gm.SetDB(testutil.Postgres(t))
	ctx := context.Background()
	ensureRestoreColumnsForTest(t, conn)
	if err := gm.Repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	fc := &memoryFaultConn{Conn: conn, match: faults, hits: map[string]int{}}
	gm.Repo.Conn = chmem.Wrap(fc)
	prevMain, prevTuple := dashAdapt, tupleAdapt
	dashAdapt, tupleAdapt = dashAdaptive{step: dashSliceMs}, dashAdaptive{step: dashSliceMs}
	t.Cleanup(func() { dashAdapt, tupleAdapt = prevMain, prevTuple })

	now := time.UnixMilli(gm.chNowMs(ctx)).UTC()
	at := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
	var rows []dashRow
	for i := 0; i < 36; i++ { // received_at: every 5 minutes for 3 hours (several slices)
		r := dashRow{id: fmt.Sprintf("00000000-0000-0000-0000-%012d", i+1), source: "restore:collectorX", file: "F1", product: "Guardium",
			sql: fmt.Sprintf("SELECT * FROM t%d", i%5), objects: fmt.Sprintf("t%d", i%5), resp: fmt.Sprint(i), dbName: "SALES", verb: "SELECT", succeeded: "1",
			ts: at.Add(time.Duration(i) * time.Minute), recv: now.Add(-3*time.Hour + time.Duration(i)*5*time.Minute)}
		if i%4 == 0 {
			r.errText, r.succeeded = "ORA-00942: table or view does not exist", "0"
		}
		rows = append(rows, r)
	}
	insertDashRows(t, conn, rows)
	for round := 0; round < 2; round++ { // the activity bucket's half slice is repaired at the start of the next round
		if err := gm.dashRefresh(ctx); err != nil {
			t.Fatalf("tur %d: bellek hatası işi düşürmemeli: %v", round, err)
		}
	}
	if n := countRows(t, gm, "SELECT count() FROM dash_repair_queue"); n != 0 {
		t.Fatalf("onarım kuyruğu boşalmalı: %d", n)
	}
	snap := dashSnapshot(t, conn)
	// dash_slow keeps the 15 slowest of each slice (it depends on the slice length); what the dashboard reads is the day's 15 slowest.
	slow, err := conn.Query(ctx, `SELECT toString(tuple(day, rt, log_id, ts)) AS r FROM dash_slow ORDER BY rt DESC, log_id LIMIT 15 BY day`)
	if err != nil {
		t.Fatal(err)
	}
	snap["dash_slow"] = nil
	for slow.Next() {
		var r string
		if err := slow.Scan(&r); err != nil {
			t.Fatal(err)
		}
		snap["dash_slow"] = append(snap["dash_slow"], r)
	}
	slow.Close()
	return snap, fc
}

// The memory limit cuts the main summary slice in half (some summaries written): the slice is repaired, shrunk and continues with less memory; the activity bucket slice
// likewise. The result is exactly the same as an install with no memory error at all (no double counting, nothing missing).
func TestDashRollupMemoryLimitShrinksSliceAndRepairsPartialWrites(t *testing.T) {
	want, _ := dashMemoryScenario(t, nil)
	got, fc := dashMemoryScenario(t, []string{"INSERT INTO dash_errors_daily", "INSERT INTO dash_tuple_hourly"})
	if fc.hits["INSERT INTO dash_errors_daily"] == 0 || fc.hits["INSERT INTO dash_tuple_hourly"] == 0 {
		t.Fatalf("bellek hatası enjekte edilmedi: %v", fc.hits)
	}
	if dashAdapt.level == 0 || tupleAdapt.level == 0 { // the slice grows again after successful rounds; the tier comes down slowly
		t.Fatalf("bellek kademesi artmalı: ana %+v demet %+v", dashAdapt, tupleAdapt)
	}
	for _, q := range dashSnapshotQueries {
		if len(want[q.table]) == 0 && q.table != "dash_sec_hits" {
			t.Fatalf("%s: ölçü boş (senaryo bu tabloyu beslemiyor)", q.table)
		}
		if !reflect.DeepEqual(got[q.table], want[q.table]) {
			t.Errorf("%s: bellek hatasıyla kurulan özet farklı\n bellek hatalı:\n%s ölçü:\n%s", q.table, joinLines(got[q.table]), joinLines(want[q.table]))
		}
	}
}

var _ clickhouse.Conn = (*memoryFaultConn)(nil)
