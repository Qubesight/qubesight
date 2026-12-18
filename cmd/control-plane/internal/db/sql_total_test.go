// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// countConn records every query and answers a fixed number for the all-time and the window count.
type countConn struct {
	driver.Conn
	mu      sync.Mutex
	queries []string
	all     uint64
	win     uint64
}
type countRow struct{ v uint64 }

func (r countRow) Scan(dest ...any) error {
	reflect.ValueOf(dest[0]).Elem().SetUint(r.v)
	return nil
}
func (r countRow) ScanStruct(any) error { return nil }
func (r countRow) Err() error           { return nil }
func (c *countConn) QueryRow(_ context.Context, q string, _ ...any) driver.Row {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queries = append(c.queries, q)
	if strings.Contains(q, " WHERE ") {
		return countRow{c.win}
	}
	return countRow{c.all}
}

// 2.0.140 (docs/testing/2.0.140/dash-speed.md): the Activity summary's DB_SQL count read the WHOLE raw table at every refresh of every watched
// window (lab: 288 MiB, 1.1-3.9 s, every 20 s while the page was open). Now the window's count reads only the window, and the all-time figure
// is read once per sqlTotalTTL for all windows together.
func TestDBSQLCountReadsTheWindowAndSharesTheAllTimeFigure(t *testing.T) {
	c := &countConn{all: 7_000_000, win: 132}
	r := &ClickHouseRepo{Conn: c}
	ctx := context.Background()
	w24 := HomeWindow{Start: 1_796_800_000}
	w7 := HomeWindow{Start: 1_796_300_000, End: 1_796_800_000}

	all, win := r.countDBSQLWin(ctx, w24)
	if all != 7_000_000 || win != 132 {
		t.Fatalf("first read: all=%d win=%d", all, win)
	}
	c.all, c.win = 7_000_500, 140 // the table grew
	all, win = r.countDBSQLWin(ctx, w7)
	if win != 140 {
		t.Fatalf("the window figure is always read: got %d", win)
	}
	if all != 7_000_000 {
		t.Fatalf("the all-time figure is shared for sqlTotalTTL: got %d", all)
	}
	whole, windowed := 0, 0
	for _, q := range c.queries {
		if strings.Contains(q, " WHERE ") {
			windowed++
			if !strings.Contains(q, "WHERE sql_timestamp >= toDateTime(") {
				t.Fatalf("the window count must be bounded by the sorting key: %s", q)
			}
			continue
		}
		whole++
	}
	if whole != 1 || windowed != 2 {
		t.Fatalf("whole-table reads=%d (want 1), window reads=%d (want 2): %q", whole, windowed, c.queries)
	}
	if got := dbSQLWindowCountSQL(w7); got != "SELECT uniqExactIf(log_id, request_type = 'DB_SQL') FROM global_db_activity_logs WHERE sql_timestamp >= toDateTime(1796300000) AND sql_timestamp < toDateTime(1796800000)" {
		t.Fatalf("window query: %s", got)
	}

	// After sqlTotalTTL the all-time figure is read again.
	r.setSQLTotal(7_000_000, time.Now().Add(-sqlTotalTTL-time.Second))
	if all, _ = r.countDBSQLWin(ctx, w24); all != 7_000_500 {
		t.Fatalf("after the TTL: all=%d, want the new figure", all)
	}
	// A wipe (InvalidateDashCache) drops it at once: no old total after the logs are gone.
	c.all = 0
	r.InvalidateDashCache()
	if all, _ = r.countDBSQLWin(ctx, w24); all != 0 {
		t.Fatalf("after a cache invalidation: all=%d, want a fresh read (0)", all)
	}
	// The all-time window is one read: both figures are the all-time figure.
	c.all = 9
	r.InvalidateDashCache()
	before := len(c.queries)
	if all, win = r.countDBSQLWin(ctx, HomeWindow{All: true}); all != 9 || win != 9 || len(c.queries)-before != 1 {
		t.Fatalf("all-time window: all=%d win=%d reads=%d", all, win, len(c.queries)-before)
	}
}
