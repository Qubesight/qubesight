// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/qubesight/control-plane/internal/chmirror"
)

// Fourth review H1: on a fully synced replica log_pointer is log_max_index + 1. The rows below were measured on a real lab HA pair (two nodes, synced, queue 0).
func TestColdReplicaLagReasonUsesTheRealSystemReplicasShape(t *testing.T) {
	cases := []struct {
		name string
		r    coldReplicaRow
		lag  bool
	}{
		{"lab node1 synced (27286/27285)", coldReplicaRow{LogPointer: 27286, LogMaxIndex: 27285}, false},
		{"lab node2 synced (27286/27285)", coldReplicaRow{LogPointer: 27286, LogMaxIndex: 27285}, false},
		{"lab small table (25008/25007)", coldReplicaRow{LogPointer: 25008, LogMaxIndex: 25007}, false},
		{"lab tiny log (2/1)", coldReplicaRow{LogPointer: 2, LogMaxIndex: 1}, false},
		{"empty log (0/0)", coldReplicaRow{}, false},
		{"pointer not yet past the last entry", coldReplicaRow{LogPointer: 27285, LogMaxIndex: 27285}, true},
		{"pointer behind", coldReplicaRow{LogPointer: 27200, LogMaxIndex: 27285}, true},
		{"pending fetch/attach of the dropped month", coldReplicaRow{LogPointer: 27286, LogMaxIndex: 27285, MonthQueue: 1}, true},
		{"read-only", coldReplicaRow{LogPointer: 27286, LogMaxIndex: 27285, ReadOnly: 1}, true},
		{"Keeper session expired", coldReplicaRow{LogPointer: 27286, LogMaxIndex: 27285, SessionExpired: 1}, true},
		{"Keeper exception", coldReplicaRow{LogPointer: 27286, LogMaxIndex: 27285, ZKException: "Coordination::Exception: Session expired"}, true},
		{"delay over the limit", coldReplicaRow{LogPointer: 27286, LogMaxIndex: 27285, AbsoluteDelay: coldReplicaMaxDelaySec + 1}, true},
		{"delay at the limit", coldReplicaRow{LogPointer: 27286, LogMaxIndex: 27285, AbsoluteDelay: coldReplicaMaxDelaySec}, false},
	}
	for _, c := range cases {
		why := replicaLagReason(c.r)
		if (why != "") != c.lag {
			t.Errorf("%s: lagging=%v, reason=%q", c.name, c.lag, why)
		}
	}
}

func TestColdReplicaPeersDown(t *testing.T) {
	for _, c := range []struct {
		p    replicaPeers
		down uint64
	}{{replicaPeers{2, 2}, 0}, {replicaPeers{2, 1}, 1}, {replicaPeers{3, 1}, 2}, {replicaPeers{0, 0}, 0}, {replicaPeers{1, 2}, 0}} {
		if c.p.Down() != c.down {
			t.Errorf("%+v: down=%d want %d", c.p, c.p.Down(), c.down)
		}
	}
	if _, err := syncReplicasForTable(context.Background(), nil, "t", "2026-09"); err == nil {
		t.Error("a malformed month id must be refused, not silently match nothing")
	}
}

// A real two-replica ClickHouse (ReplicatedReplacingMergeTree + Keeper): QUBESIGHT_TEST_CH_REPL_A / _B (host:port) and QUBESIGHT_TEST_CH_REPL_PASSWORD. When QUBESIGHT_REQUIRE_WORM_TESTS=1 and they are absent
// the test fails (it is not skipped). The table name is qs138z_probe; the real activity table is not touched.
func TestColdReplicaPreDropCheckOnARealTwoReplicaClickHouse(t *testing.T) {
	addrA, addrB := os.Getenv("QUBESIGHT_TEST_CH_REPL_A"), os.Getenv("QUBESIGHT_TEST_CH_REPL_B")
	if addrA == "" || addrB == "" {
		if os.Getenv("QUBESIGHT_REQUIRE_WORM_TESTS") == "1" {
			t.Fatal("QUBESIGHT_TEST_CH_REPL_A / _B (two-replica ClickHouse with Keeper) are required: see docs/testing/2.0.138/cold-tier-ci.md")
		}
		t.Skip("no two-replica ClickHouse configured")
	}
	// Lab proof: if the two nodes have different passwords QUBESIGHT_TEST_CH_REPL_PASSWORD_B (optional) and the user QUBESIGHT_TEST_CH_REPL_USER. Only the throwaway qs138z_probe table is touched.
	open := func(addr string) clickhouse.Conn {
		pw := os.Getenv("QUBESIGHT_TEST_CH_REPL_PASSWORD")
		if addr == addrB && os.Getenv("QUBESIGHT_TEST_CH_REPL_PASSWORD_B") != "" {
			pw = os.Getenv("QUBESIGHT_TEST_CH_REPL_PASSWORD_B")
		}
		user := os.Getenv("QUBESIGHT_TEST_CH_REPL_USER")
		if user == "" {
			user = "default"
		}
		c, err := chmirror.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: "default", Username: user, Password: pw}, DialTimeout: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	a, b := open(addrA), open(addrB)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	const tbl = "qs138z_probe"
	exec := func(c clickhouse.Conn, q string) {
		t.Helper()
		if err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, c := range []clickhouse.Conn{a, b} {
		_ = c.Exec(ctx, "SYSTEM START FETCHES "+tbl)
	}
	// Remove the table left from a previous interrupted run on both replicas; remove it on exit too.
	cleanup := func() {
		c2, cancel2 := context.WithTimeout(context.Background(), time.Minute)
		defer cancel2()
		for _, c := range []clickhouse.Conn{a, b} {
			_ = c.Exec(c2, "SYSTEM START FETCHES "+tbl)
			_ = c.Exec(c2, "DROP TABLE IF EXISTS "+tbl+" SYNC")
		}
	}
	cleanup()
	t.Cleanup(cleanup)
	ddl := "CREATE TABLE " + tbl + " (id UInt64, ts DateTime) ENGINE = ReplicatedReplacingMergeTree('/clickhouse/tables/{shard}/" + tbl + "', '{replica}') PARTITION BY toYYYYMM(ts) ORDER BY id"
	exec(a, ddl)
	exec(b, ddl)
	oldTimeout := coldReplicaSyncTimeout
	coldReplicaSyncTimeout = 8 * time.Second
	t.Cleanup(func() { coldReplicaSyncTimeout = oldTimeout })

	row := func(name string, c clickhouse.Conn) coldReplicaRow {
		var r coldReplicaRow
		var q, ins uint64
		if err := c.QueryRow(ctx, `SELECT toUInt64(queue_size), toUInt64(inserts_in_queue), toUInt64(log_pointer), toUInt64(log_max_index), toUInt64(absolute_delay), toUInt8(is_readonly), toUInt8(is_session_expired), zookeeper_exception FROM system.replicas WHERE database = currentDatabase() AND table = ?`, tbl).
			Scan(&q, &ins, &r.LogPointer, &r.LogMaxIndex, &r.AbsoluteDelay, &r.ReadOnly, &r.SessionExpired, &r.ZKException); err != nil {
			t.Fatal(err)
		}
		t.Logf("system.replicas %s: queue=%d inserts=%d log_pointer=%d log_max_index=%d delay=%d readonly=%d session_expired=%d zk_exception=%q", name, q, ins, r.LogPointer, r.LogMaxIndex, r.AbsoluteDelay, r.ReadOnly, r.SessionExpired, r.ZKException)
		return r
	}
	insertM := func(c clickhouse.Conn, ts string, from, n int) {
		exec(c, "INSERT INTO "+tbl+" SELECT number + "+strconv.Itoa(from)+", toDateTime('"+ts+"') FROM numbers("+strconv.Itoa(n)+")")
	}
	insert := func(c clickhouse.Conn, from, n int) { insertM(c, "2026-09-15 10:00:00", from, n) }
	countP := func(c clickhouse.Conn, part string) uint64 {
		var n uint64
		if err := c.QueryRow(ctx, "SELECT count() FROM "+tbl+" WHERE toYYYYMM(ts) = "+part).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	count := func(c clickhouse.Conn) uint64 {
		var n uint64
		if err := c.QueryRow(ctx, "SELECT count() FROM "+tbl).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const month = "202609"
	// N1: LIGHTWEIGHT must really exist in this ClickHouse version (24.3); otherwise the production path would silently fall back to plain sync.
	exec(a, "SYSTEM SYNC REPLICA "+tbl+" LIGHTWEIGHT")

	// 1. a synced pair: allowed and the real shape log_pointer = log_max_index + 1
	insert(a, 0, 100)
	exec(b, "SYSTEM SYNC REPLICA "+tbl)
	ra, rb := row("A synced", a), row("B synced", b)
	for n, r := range map[string]coldReplicaRow{"A": ra, "B": rb} {
		if r.LogPointer != r.LogMaxIndex+1 {
			t.Errorf("replica %s: log_pointer=%d log_max_index=%d: the premise 'synced replica shows pointer = max + 1' is wrong on this ClickHouse", n, r.LogPointer, r.LogMaxIndex)
		}
	}
	for n, c := range map[string]clickhouse.Conn{"A": a, "B": b} {
		peers, err := syncReplicasForTable(ctx, c, tbl, month)
		if err != nil {
			t.Fatalf("synced replica %s must be allowed: %v", n, err)
		}
		if peers.Total != 2 || peers.Active != 2 || peers.Down() != 0 {
			t.Errorf("replica %s: both peers are up, got %+v", n, peers)
		}
	}
	// The old check (==) would have rejected on these rows: regression proof
	if ra.LogPointer == ra.LogMaxIndex {
		t.Fatal("the old equality check would have passed: the test no longer proves H1")
	}

	// 2. this node's (B) fetching is stopped, an insert is made into the month to be dropped on the peer node (A): B has a part it has not yet seen -> must be rejected
	exec(b, "SYSTEM STOP FETCHES "+tbl)
	insert(a, 1000, 50)
	t0 := time.Now()
	_, err := syncReplicasForTable(ctx, b, tbl, month)
	refusedIn := time.Since(t0)
	if err == nil {
		t.Fatalf("B has fetches stopped and A holds rows B never saw: must be refused (B count=%d, A count=%d)", count(b), count(a))
	}
	t.Logf("N1 PROOF refused with fetches stopped on the runner after %.1f s (sync timeout %v): %v", refusedIn.Seconds(), coldReplicaSyncTimeout, err)
	if !strings.Contains(err.Error(), "replika") {
		t.Errorf("unexpected reason: %v", err)
	}
	if count(b) != 100 || count(a) != 150 {
		t.Errorf("setup: B=%d A=%d, want 100 / 150", count(b), count(a))
	}
	// The condition that skips the SYNC and only looks at the queue (GET_PART, the dropped month) alone also rejects while fetching is stopped: B's queue shows the month's pending fetch.
	pending, perr := replicaMonthQueue(ctx, b, tbl, month)
	if perr != nil || pending == 0 {
		t.Errorf("production queue count: B's queue must hold a pending fetch of month %s (%d, %v)", month, pending, perr)
	}
	if other, err := replicaMonthQueue(ctx, b, tbl, "202601"); err != nil || other != 0 {
		t.Errorf("a month without parts must count 0 (%d, %v)", other, err)
	}
	errA := func() error { _, e := syncReplicasForTable(ctx, a, tbl, month); return e }()
	t.Logf("A's own view while the PEER has fetches stopped: err=%v (the peer's lag does not hide rows from A)", errA)
	row("A with stopped peer", a)

	// 3. fetching restarts -> allowed again
	exec(b, "SYSTEM START FETCHES "+tbl)
	if _, err := syncReplicasForTable(ctx, b, tbl, month); err != nil {
		t.Fatalf("after START FETCHES B must be allowed again: %v", err)
	}
	if count(b) != 150 {
		t.Errorf("B count=%d, want 150", count(b))
	}
	row("B resynced", b)

	// 4. N1 proof: a busy HA pair. While a live insert (the current month, many small parts) + a forced merge continue the check must pass on B and a real DROP PARTITION must succeed.
	// The old check (queue_size = 0, plain SYNC REPLICA) would either time out under this load or be rejected because the queue was not zero.
	loadCtx, stopLoad := context.WithCancel(ctx)
	var wg sync.WaitGroup
	var inserted atomic.Int64
	workers := 1 // QUBESIGHT_TEST_CH_REPL_LOAD: more concurrent writers to beat the latency on a remote (tunnelled) lab pair
	if n, err := strconv.Atoi(os.Getenv("QUBESIGHT_TEST_CH_REPL_LOAD")); err == nil && n > 0 {
		workers = n
	}
	wg.Add(2 + workers)
	for w := 0; w < workers; w++ {
		w := w
		go func() { // live insert (alternating to A and B)
			defer wg.Done()
			c := a
			if w%2 == 1 {
				c = b
			}
			for i := 0; loadCtx.Err() == nil; i++ {
				if c.Exec(loadCtx, "INSERT INTO "+tbl+" SELECT number + "+strconv.Itoa(100000+w*10000000+i*10)+", toDateTime('2026-12-02 10:00:00') FROM numbers(10)") == nil {
					inserted.Add(10)
				}
			}
		}()
	}
	go func() { // forced merge (on both replicas)
		defer wg.Done()
		for loadCtx.Err() == nil {
			_ = a.Exec(loadCtx, "OPTIMIZE TABLE "+tbl+" PARTITION 202612 FINAL")
			_ = b.Exec(loadCtx, "OPTIMIZE TABLE "+tbl+" PARTITION 202612 FINAL")
		}
	}()
	var maxQueue, busySamples, mergeSamples int64
	go func() { // sample B's queue: to show why the old check would reject
		defer wg.Done()
		for loadCtx.Err() == nil {
			var q, m uint64
			if b.QueryRow(loadCtx, "SELECT toUInt64(queue_size) FROM system.replicas WHERE database = currentDatabase() AND table = ?", tbl).Scan(&q) == nil {
				if int64(q) > maxQueue {
					maxQueue = int64(q)
				}
				if q > 0 {
					busySamples++
				}
			}
			if b.QueryRow(loadCtx, "SELECT count() FROM system.replication_queue WHERE database = currentDatabase() AND table = ? AND type = 'MERGE_PARTS'", tbl).Scan(&m) == nil && m > 0 {
				mergeSamples++
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	time.Sleep(3 * time.Second) // let the load settle
	// Comparison (record only): the OLD check's criterion - plain SYNC REPLICA + queue_size = 0 for the whole table - under the same load.
	{
		o0 := time.Now()
		octx, ocancel := context.WithTimeout(ctx, 20*time.Second)
		oerr := b.Exec(octx, "SYSTEM SYNC REPLICA "+tbl)
		ocancel()
		var oq uint64
		_ = b.QueryRow(ctx, "SELECT toUInt64(queue_size) FROM system.replicas WHERE database = currentDatabase() AND table = ?", tbl).Scan(&oq)
		t.Logf("N1 baseline (OLD criterion under the same load): plain SYNC REPLICA took %.1f s (err=%v), queue_size right after = %d -> %s", time.Since(o0).Seconds(), oerr, oq,
			map[bool]string{true: "old check would have REFUSED (queue_size != 0 or sync timeout)", false: "old check happened to pass this instant"}[oerr != nil || oq != 0])
	}
	oldTimeout4 := coldReplicaSyncTimeout
	coldReplicaSyncTimeout = 60 * time.Second // production value
	var checkTimes []time.Duration
	for i := 0; i < 5; i++ {
		t1 := time.Now()
		if _, err := syncReplicasForTable(ctx, b, tbl, month); err != nil {
			stopLoad()
			wg.Wait()
			t.Fatalf("busy pair (live ingest + merges): the pre-drop check #%d must pass for the old month %s: %v (queue seen up to %d)", i+1, month, err, maxQueue)
		}
		checkTimes = append(checkTimes, time.Since(t1))
	}
	t2 := time.Now()
	exec(b, "ALTER TABLE "+tbl+" DROP PARTITION '"+month+"'")
	dropTook := time.Since(t2)
	stopLoad()
	wg.Wait()
	coldReplicaSyncTimeout = oldTimeout4
	t.Logf("N1 PROOF busy pair: %d rows ingested live, merges forced on both; B queue_size > 0 in %d samples (max %d), MERGE_PARTS queued in %d samples; checks passed in %v; real DROP PARTITION %s took %.2f s",
		inserted.Load(), busySamples, maxQueue, mergeSamples, checkTimes, month, dropTook.Seconds())
	exec(a, "SYSTEM SYNC REPLICA "+tbl)
	exec(b, "SYSTEM SYNC REPLICA "+tbl)
	if countP(a, month) != 0 || countP(b, month) != 0 {
		t.Errorf("the dropped month must be gone on BOTH replicas: A=%d B=%d", countP(a, month), countP(b, month))
	}
	if ca, cb := countP(a, "202612"), countP(b, "202612"); ca == 0 || ca != cb || uint64(inserted.Load()) > ca {
		t.Errorf("live ingest must be intact and equal on both replicas (rows of inserts cancelled mid-flight may also be there): A=%d B=%d acknowledged=%d", ca, cb, inserted.Load())
	}

	// 5. N2: the peer replica is DOWN (B left: its active marker in Keeper goes away). The check does NOT REJECT (no loss path), reports that the peer is down, the DROP is applied, and when the peer returns it applies the same DROP.
	const m2 = "202608"
	insertM(a, "2026-08-10 10:00:00", 500000, 60)
	exec(b, "SYSTEM SYNC REPLICA "+tbl)
	if countP(b, m2) != 60 {
		t.Fatalf("setup: B must hold the 60 August rows, has %d", countP(b, m2))
	}
	exec(b, "DETACH TABLE "+tbl)
	insertM(a, "2026-08-11 10:00:00", 600000, 40) // an insert ACCEPTED while B is down: in the Keeper log
	wantA := countP(a, m2)
	var peers replicaPeers
	for i := 0; i < 40; i++ { // the active marker disappearing
		if peers, err = syncReplicasForTable(ctx, a, tbl, m2); peers.Down() > 0 {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err != nil || peers.Down() != 1 || peers.Total != 2 || peers.Active != 1 {
		t.Fatalf("N2: with the peer detached the check on A must PASS and report one unreachable peer: peers=%+v err=%v", peers, err)
	}
	exec(a, "ALTER TABLE "+tbl+" DROP PARTITION '"+m2+"'")
	if wantA != 100 || countP(a, m2) != 0 {
		t.Fatalf("N2: A had %d August rows (want 100), after the drop %d", wantA, countP(a, m2))
	}
	exec(b, "ATTACH TABLE "+tbl)
	for i := 0; i < 60 && countP(b, m2) != 0; i++ {
		_ = b.Exec(ctx, "SYSTEM SYNC REPLICA "+tbl)
		time.Sleep(500 * time.Millisecond)
	}
	if countP(b, m2) != 0 {
		t.Errorf("N2: the returning peer must apply the drop range (documented no-loss path): B still has %d August rows", countP(b, m2))
	}
	if ca, cb := countP(a, "202612"), countP(b, "202612"); ca != cb {
		t.Errorf("N2: other months must be untouched and equal: A=%d B=%d", ca, cb)
	}
	t.Logf("N2 PROOF peer detached: check passed with %d/%d replicas active, DROP applied on A (100 acknowledged rows incl. 40 written while the peer was away), peer applied the drop after returning", peers.Active, peers.Total)
}
