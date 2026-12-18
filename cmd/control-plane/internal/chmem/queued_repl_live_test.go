// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chmem

import (
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/chmirror"
)

// Live (lab) test on a REAL two-replica ReplicatedMergeTree table (QUBESIGHT_TEST_CH_REPL_A / _B, skipped without them): DETACH PARTITION, ATTACH PARTITION ... FROM, ALTER ... ADD COLUMN,
// OPTIMIZE ... FINAL under concurrent inserts and TRUNCATE on a table that has just been created and is still empty go through the wrapper (the server is told not to wait, alter_sync = 0;
// completion is observed from the replication queue). Each statement must be FINISHED when Exec returns, the OPTIMIZE must finish although ingest never stops, and the statement must
// never wait for ingest. NOT RUN ON THE MAC: it needs the lab ClickHouse with Keeper.
func TestLiveQueuedStatementsOnARealReplicatedTable(t *testing.T) {
	addrA, addrB := os.Getenv("QUBESIGHT_TEST_CH_REPL_A"), os.Getenv("QUBESIGHT_TEST_CH_REPL_B")
	if addrA == "" || addrB == "" {
		t.Skip("no two-replica ClickHouse configured (QUBESIGHT_TEST_CH_REPL_A / _B)")
	}
	user := os.Getenv("QUBESIGHT_TEST_CH_REPL_USER")
	if user == "" {
		user = "default"
	}
	open := func(addr, pwEnv string) driver.Conn {
		pw := os.Getenv("QUBESIGHT_TEST_CH_REPL_PASSWORD")
		if v := os.Getenv(pwEnv); v != "" {
			pw = v
		}
		c, err := chmirror.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: "default", Username: user, Password: pw}, DialTimeout: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	rawA, rawB := open(addrA, ""), open(addrB, "QUBESIGHT_TEST_CH_REPL_PASSWORD_B")
	w := Wrap(rawA)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	must := func(c driver.Conn, q string, args ...any) {
		t.Helper()
		if err := c.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	num := func(c driver.Conn, q string, args ...any) uint64 {
		t.Helper()
		var n uint64
		if err := c.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	suffix := time.Now().UnixNano()
	// both replicas on ONE server (QUBESIGHT_TEST_CH_REPL_A == _B, the 24.3 container with its own Keeper): the peer table has another name
	sameServer := addrA == addrB
	peer := func(tbl string) string {
		if sameServer {
			return tbl + "_peer"
		}
		return tbl
	}
	mk := func(name string) string {
		tbl := fmt.Sprintf("qs_chmem_rq_%s_%d", name, suffix)
		must(rawA, fmt.Sprintf("CREATE TABLE %s (d Date, k UInt64) ENGINE = ReplicatedMergeTree('/clickhouse/tables/qs_chmem_test/%s', 'r1') PARTITION BY toYYYYMM(d) ORDER BY k", tbl, tbl))
		must(rawB, fmt.Sprintf("CREATE TABLE %s (d Date, k UInt64) ENGINE = ReplicatedMergeTree('/clickhouse/tables/qs_chmem_test/%s', 'r2') PARTITION BY toYYYYMM(d) ORDER BY k", peer(tbl), tbl))
		t.Cleanup(func() {
			c2, cancel2 := context.WithTimeout(context.Background(), time.Minute)
			defer cancel2()
			_ = rawA.Exec(c2, "DROP TABLE IF EXISTS "+tbl+" SYNC")
			_ = rawB.Exec(c2, "DROP TABLE IF EXISTS "+peer(tbl)+" SYNC")
		})
		return tbl
	}
	logPtr := func(c driver.Conn, tbl string) (uint64, uint64) {
		t.Helper()
		var ptr, mx uint64
		if err := c.QueryRow(ctx, "SELECT log_pointer, log_max_index FROM system.replicas WHERE database = currentDatabase() AND table = ?", tbl).Scan(&ptr, &mx); err != nil {
			t.Fatal(err)
		}
		return ptr, mx
	}
	syncB := func(tbl string) {
		t.Helper()
		must(rawB, "SYSTEM SYNC REPLICA "+peer(tbl))
	}

	// --- TRUNCATE on a table that has just been created and is still empty: log_pointer = log_max_index = 0 on both replicas; it must not hang.
	empty := mk("empty")
	if p, m := logPtr(rawA, empty); p != 0 || m != 0 {
		t.Logf("fresh table: log_pointer=%d log_max_index=%d", p, m)
	}
	start := time.Now()
	if err := w.Exec(ctx, "TRUNCATE TABLE "+empty); err != nil {
		t.Fatalf("truncate of an empty fresh table: %v", err)
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Fatalf("truncate of an empty fresh table took %s", d)
	}
	p, m := logPtr(rawA, empty)
	t.Logf("after TRUNCATE of the fresh empty table: log_pointer=%d log_max_index=%d (%s)", p, m, time.Since(start).Round(time.Millisecond))

	// --- main table: three months, three inserts each
	tbl := mk("main")
	for _, mo := range []string{"2026-01-15", "2026-02-15", "2026-03-15"} {
		for i := 0; i < 3; i++ {
			must(rawA, fmt.Sprintf("INSERT INTO %s SELECT toDate('%s'), number + %d FROM numbers(10)", tbl, mo, i*10))
		}
	}
	syncB(tbl)

	// --- DETACH PARTITION: finished when Exec returns, on the local replica (the part is no longer active) and, after the peer has pulled the log, on the peer
	if err := w.Exec(ctx, "ALTER TABLE "+tbl+" DETACH PARTITION ID '202601'"); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if n := num(rawA, "SELECT count() FROM "+tbl); n != 60 {
		t.Fatalf("rows after DETACH: %d (want 60)", n)
	}
	if n := num(rawA, "SELECT count() FROM system.parts WHERE database = currentDatabase() AND table = ? AND active AND partition_id = '202601'", tbl); n != 0 {
		t.Fatalf("active parts of the detached partition on A: %d", n)
	}
	syncB(tbl)
	if n := num(rawB, "SELECT count() FROM "+peer(tbl)); n != 60 {
		t.Fatalf("rows on the peer after DETACH + SYNC REPLICA: %d (want 60)", n)
	}
	// --- ATTACH PARTITION ... FROM: the rows of the plain source table come into the partition
	src := fmt.Sprintf("qs_chmem_rq_src_%d", suffix)
	must(rawA, fmt.Sprintf("CREATE TABLE %s (d Date, k UInt64) ENGINE = MergeTree PARTITION BY toYYYYMM(d) ORDER BY k", src))
	t.Cleanup(func() { _ = rawA.Exec(context.Background(), "DROP TABLE IF EXISTS "+src+" SYNC") })
	must(rawA, fmt.Sprintf("INSERT INTO %s SELECT toDate('2026-01-20'), number + 1000 FROM numbers(7)", src))
	if err := w.Exec(ctx, fmt.Sprintf("ALTER TABLE %s ATTACH PARTITION ID '202601' FROM %s", tbl, src)); err != nil {
		t.Fatalf("attach from: %v", err)
	}
	if n := num(rawA, "SELECT count() FROM "+tbl); n != 67 {
		t.Fatalf("rows after ATTACH ... FROM: %d (want 67)", n)
	}
	syncB(tbl)
	if n := num(rawB, "SELECT count() FROM "+peer(tbl)); n != 67 {
		t.Fatalf("rows on the peer after ATTACH ... FROM: %d (want 67)", n)
	}

	// --- ALTER ... ADD COLUMN: the column exists when Exec returns
	if err := w.Exec(ctx, "ALTER TABLE "+tbl+" ADD COLUMN IF NOT EXISTS extra String DEFAULT ''"); err != nil {
		t.Fatalf("add column: %v", err)
	}
	if n := num(rawA, "SELECT count() FROM system.columns WHERE database = currentDatabase() AND table = ? AND name = 'extra'", tbl); n != 1 {
		t.Fatalf("the new column is not there when Exec returned: %d", n)
	}
	if n := num(rawA, "SELECT count() FROM system.replication_queue WHERE database = currentDatabase() AND table = ? AND type = 'ALTER_METADATA'", tbl); n != 0 {
		t.Fatalf("ALTER_METADATA entries still queued on A after Exec returned: %d", n)
	}

	// --- OPTIMIZE ... FINAL under concurrent inserts: it must finish while ingest goes on (and must not wait for ingest to stop)
	var stop atomic.Bool
	var inserted atomic.Int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stop.Load() {
			if err := rawA.Exec(ctx, fmt.Sprintf("INSERT INTO %s (d, k) SELECT toDate('2026-02-10'), number + 5000 FROM numbers(3)", tbl)); err != nil {
				return
			}
			inserted.Add(3)
			time.Sleep(40 * time.Millisecond)
		}
	}()
	time.Sleep(300 * time.Millisecond)
	start = time.Now()
	oerr := w.Exec(ctx, "OPTIMIZE TABLE "+tbl+" FINAL")
	took := time.Since(start)
	ingestDuring := inserted.Load()
	stop.Store(true)
	wg.Wait()
	if oerr != nil {
		t.Fatalf("OPTIMIZE FINAL under concurrent inserts: %v (after %s)", oerr, took)
	}
	if took > 90*time.Second {
		t.Fatalf("OPTIMIZE FINAL under concurrent inserts took %s", took)
	}
	t.Logf("OPTIMIZE FINAL under concurrent inserts finished in %s (%d rows were inserted meanwhile)", took.Round(time.Millisecond), ingestDuring)
	// January and March were not written to meanwhile: one part each when OPTIMIZE returned
	for _, pid := range []string{"202601", "202603"} {
		if n := num(rawA, "SELECT count() FROM system.parts WHERE database = currentDatabase() AND table = ? AND active AND partition_id = ?", tbl, pid); n != 1 {
			t.Fatalf("active parts of %s after OPTIMIZE FINAL: %d (want 1)", pid, n)
		}
	}
	syncB(tbl)
	if a, b := num(rawA, "SELECT count() FROM "+tbl), num(rawB, "SELECT count() FROM "+peer(tbl)); a != b {
		t.Fatalf("replicas differ: A %d, B %d", a, b)
	}

	// --- TRUNCATE of the main table last: empty on A when Exec returns and, after the peer has pulled the log, on B
	if err := w.Exec(ctx, "TRUNCATE TABLE "+tbl); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	if n := num(rawA, "SELECT count() FROM "+tbl); n != 0 {
		t.Fatalf("rows after TRUNCATE: %d", n)
	}
	syncB(tbl)
	if n := num(rawB, "SELECT count() FROM "+peer(tbl)); n != 0 {
		t.Fatalf("rows on the peer after TRUNCATE: %d", n)
	}
}
