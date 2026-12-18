// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/ClickHouse/clickhouse-go/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// Correctness of the dashboard summary round (2.0.4: #23 half slice, #24 lock loss, #28 bucket cursor, #29 regular audit). At the end of each scenario the total of the three summaries
// (events, assets, activity bucket) must equal the event count in the raw table: no double counting, nothing missing.

// In package tests the regular audit does not run by itself (it running once in the process's first round would couple the tests to each other); the audit tests turn it on.
func init() { dashReconcileAuto = false }

// hookConn calls the hook before Exec; if the hook returns an error the statement is not run and that error is returned.
type hookConn struct {
	driver.Conn
	mu   sync.Mutex
	hook func(ctx context.Context, q string) error
}

func (c *hookConn) Exec(ctx context.Context, q string, args ...any) error {
	c.mu.Lock()
	h := c.hook
	c.mu.Unlock()
	if h != nil {
		if err := h(ctx, q); err != nil {
			return err
		}
	}
	return c.Conn.Exec(ctx, q, args...)
}

func (c *hookConn) set(h func(ctx context.Context, q string) error) {
	c.mu.Lock()
	c.hook = h
	c.mu.Unlock()
}

// once: the hook runs only on the FIRST statement whose q contains match.
func once(match string, h func(ctx context.Context, q string) error) func(ctx context.Context, q string) error {
	var done bool
	var mu sync.Mutex
	return func(ctx context.Context, q string) error {
		if !strings.Contains(q, match) {
			return nil
		}
		mu.Lock()
		if done {
			mu.Unlock()
			return nil
		}
		done = true
		mu.Unlock()
		return h(ctx, q)
	}
}

type integrityEnv struct {
	gm   *GuardiumManager
	raw  clickhouse.Conn // a connection without the hook (verification queries)
	hc   *hookConn
	pg   *sql.DB
	ctx  context.Context
	now  time.Time // ClickHouse saati
	next int       // the next log_id
}

// newIntegrityEnv: a single-use ClickHouse + PostgreSQL with the production schema; the summary round's process-level settings are clean.
func newIntegrityEnv(t *testing.T) *integrityEnv {
	t.Helper()
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	ctx := context.Background()
	ensureRestoreColumnsForTest(t, conn)
	if err := gm.Repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	return wireIntegrityEnv(t, gm, conn, pg, ctx)
}

func wireIntegrityEnv(t *testing.T, gm *GuardiumManager, conn clickhouse.Conn, pg *sql.DB, ctx context.Context) *integrityEnv {
	t.Helper()
	hc := &hookConn{Conn: gm.Repo.Conn}
	gm.Repo.Conn = hc
	prevMain, prevTuple := dashAdapt, tupleAdapt
	dashAdapt, tupleAdapt = dashAdaptive{step: dashSliceMs}, dashAdaptive{step: dashSliceMs}
	dashReconcileReset()
	t.Cleanup(func() { dashAdapt, tupleAdapt = prevMain, prevTuple; dashReconcileReset() })
	return &integrityEnv{gm: gm, raw: conn, hc: hc, pg: pg, ctx: ctx, now: time.UnixMilli(gm.chNowMs(ctx)).UTC(), next: 1}
}

// rows: n events; sql_timestamp one per minute from ts, received_at one per second from recv.
func (e *integrityEnv) rows(t *testing.T, n int, ts, recv time.Time) {
	t.Helper()
	var rs []dashRow
	for i := 0; i < n; i++ {
		rs = append(rs, dashRow{id: fmt.Sprintf("00000000-0000-0000-0000-%012d", e.next), source: "kafka:raw-db-logs", file: "", product: "Guardium",
			sql: fmt.Sprintf("SELECT * FROM t%d", e.next%3), objects: fmt.Sprintf("t%d", e.next%3), resp: "5", dbName: "SALES", verb: "SELECT", succeeded: "1",
			ts: ts.Add(time.Duration(i) * time.Minute), recv: recv.Add(time.Duration(i) * time.Second)})
		e.next++
	}
	insertDashRows(t, e.raw, rs)
}

func (e *integrityEnv) count(t *testing.T, q string) uint64 {
	t.Helper()
	var n uint64
	if err := e.raw.QueryRow(e.ctx, q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// totals: the raw event count and the total of the three summaries.
func (e *integrityEnv) totals(t *testing.T) (raw, facts, asset, tuple uint64) {
	t.Helper()
	return e.count(t, "SELECT uniqExact(log_id) FROM global_db_activity_logs"),
		e.count(t, "SELECT sum(events) FROM dash_facts_hourly"),
		e.count(t, "SELECT sum(events) FROM dash_asset_hourly"),
		e.count(t, "SELECT sum(events) FROM dash_tuple_hourly")
}

// requireExact: all three summaries match the raw table exactly.
func (e *integrityEnv) requireExact(t *testing.T, what string) {
	t.Helper()
	raw, facts, asset, tuple := e.totals(t)
	if raw == 0 || facts != raw || asset != raw || tuple != raw {
		t.Fatalf("%s: özetler ham tabloyla tutmuyor: ham %d, olaylar %d, varlık %d, demet %d", what, raw, facts, asset, tuple)
	}
}

func (e *integrityEnv) refresh(t *testing.T) {
	t.Helper()
	if err := e.gm.dashRefresh(e.ctx); err != nil {
		t.Fatalf("özet turu: %v", err)
	}
}

func (e *integrityEnv) cursors(t *testing.T) (main, tuple int64) {
	t.Helper()
	m, _, err := e.gm.dashCheckpoint(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	tw, err := e.gm.tupleWatermark(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return m, tw
}

func (e *integrityEnv) queueReasons(t *testing.T) map[string]uint64 {
	t.Helper()
	rows, err := e.raw.Query(e.ctx, "SELECT reason, count() FROM dash_repair_queue GROUP BY reason")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]uint64{}
	for rows.Next() {
		var r string
		var n uint64
		if err := rows.Scan(&r, &n); err != nil {
			t.Fatal(err)
		}
		out[r] = n
	}
	return out
}

// #28: the worker writes rows in batches and received_at is the decode time. A bucket cursor advancing up to "now - 20 s" passes the time of a row that has not entered the table yet
// and the row would never enter the bucket summary (lab, 2.0.3: 159 of 2,425 events). The cursor must not pass the main cursor.
func TestTupleCursorNeverPassesTheMainCursorSoLateRowsAreCounted(t *testing.T) {
	e := newIntegrityEnv(t)
	e.rows(t, 1, e.now.Add(-2*time.Minute), e.now.Add(-60*time.Second))
	e.refresh(t)
	mainWM, tupleWM := e.cursors(t)
	if tupleWM > mainWM {
		t.Fatalf("demet imleci (%d) ana imleci (%d) geçmemeli", tupleWM, mainWM)
	}
	// A row another worker wrote in a batch before the next round: received_at ahead of the main cursor but behind "now - 20 s".
	e.rows(t, 1, e.now.Add(-90*time.Second), e.now.Add(-40*time.Second))
	e.refresh(t)
	e.requireExact(t, "geç yazılan satır")
}

// #23: if a round stops in the middle of a slice (crash, SIGKILL) the slice may have written some summaries and the cursor does not advance. Thanks to the in-flight slice record the next
// round repairs the slice's days, then reprocesses the slice: no double counting. Separately for the main summary and the activity bucket.
func TestDashRoundRepairsASliceInterruptedByACrash(t *testing.T) {
	e := newIntegrityEnv(t)
	e.rows(t, 3, e.now.Add(-5*time.Hour), e.now.Add(-3*time.Hour))
	e.refresh(t)
	e.requireExact(t, "ilk tur")
	lo, tlo := e.cursors(t)
	// The record of a completed slice is stale (the cursor advanced): it asks for no repair.
	for k, c := range map[string]int64{dashInflightMain: lo, dashInflightTuple: tlo} {
		if err := e.gm.dashInflightRecover(e.ctx, nil, k, "probe", c); err != nil {
			t.Fatal(err)
		}
	}
	if q := e.queueReasons(t); q["probe"] != 0 {
		t.Fatalf("tamamlanan dilim onarıma yazılmamalı: %v", q)
	}
	e.rows(t, 4, e.now.Add(-5*time.Hour+10*time.Minute), e.now.Add(-2*time.Hour))
	hi := e.count(t, "SELECT toUInt64(max(toUnixTimestamp64Milli(received_at))) FROM global_db_activity_logs")
	// Crash: the in-flight slice record was written, the slice's event and bucket summaries were written, the process died before it could write the cursors.
	if err := e.gm.dashSetInflight(e.ctx, dashInflightMain, lo, lo, int64(hi)); err != nil {
		t.Fatal(err)
	}
	if err := e.raw.Exec(e.ctx, dashFactsSQL(dashSliceCond(lo, int64(hi)))); err != nil {
		t.Fatal(err)
	}
	if err := e.gm.dashSetInflight(e.ctx, dashInflightTuple, tlo, tlo, int64(hi)); err != nil {
		t.Fatal(err)
	}
	if err := e.raw.Exec(e.ctx, tupleRollupSQL(dashSliceCond(tlo, int64(hi)))); err != nil {
		t.Fatal(err)
	}
	e.refresh(t)
	e.requireExact(t, "yarıda kalan dilimden sonraki tur")
	if n := e.count(t, "SELECT count() FROM dash_repair_queue"); n != 0 {
		t.Fatalf("onarım kuyruğu boşalmalı: %d", n)
	}
	for _, k := range []string{dashInflightMain, dashInflightTuple} {
		if _, _, h, ok, err := e.gm.dashInflight(e.ctx, k); err != nil || ok && h > int64(hi) {
			t.Fatalf("%s: süren dilim kaydı tamamlanmış olmalı (ok=%v hi=%d err=%v)", k, ok, h, err)
		}
	}
}

// If the first slice (no cursor yet) is left half done the repair must delete the day's summaries even when the cursor is 0; otherwise the slice would be counted twice when reprocessed.
func TestDashFirstSliceInterruptedBeforeAnyCheckpointIsRepaired(t *testing.T) {
	e := newIntegrityEnv(t)
	e.rows(t, 5, e.now.Add(-3*time.Hour), e.now.Add(-2*time.Hour))
	minR := e.count(t, "SELECT toUInt64(min(toUnixTimestamp64Milli(received_at))) FROM global_db_activity_logs")
	maxR := e.count(t, "SELECT toUInt64(max(toUnixTimestamp64Milli(received_at))) FROM global_db_activity_logs")
	if err := e.gm.ensureDashTables(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.gm.ensureGuardiumSentenceLookup(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.gm.dashSetInflight(e.ctx, dashInflightMain, 0, int64(minR)-1, int64(maxR)); err != nil {
		t.Fatal(err)
	}
	if err := e.raw.Exec(e.ctx, dashFactsSQL(dashSliceCond(int64(minR)-1, int64(maxR)))); err != nil {
		t.Fatal(err)
	}
	e.refresh(t)
	e.requireExact(t, "imleçsiz yarım ilk dilimden sonra")
}

// #23: the slice was written but the cursor could not be written; the next round would rewrite the same slice. The days are written to repair (checkpoint_failed) and the result stays exact.
func TestDashCheckpointWriteFailureMarksTheSliceForRepair(t *testing.T) {
	e := newIntegrityEnv(t)
	e.rows(t, 6, e.now.Add(-4*time.Hour), e.now.Add(-3*time.Hour))
	e.hc.set(once("INSERT INTO dash_checkpoint", func(ctx context.Context, q string) error {
		return errors.New("code: 999, message: imleç yazımı düştü (test)")
	}))
	err := e.gm.dashRefresh(e.ctx)
	if err == nil || !strings.Contains(err.Error(), "imleci yazılamadı (dilimin günleri onarıma yazıldı)") {
		t.Fatalf("imleç yazılamayınca tur hata vermeli ve günleri işaretlemeli: %v", err)
	}
	if q := e.queueReasons(t); q["checkpoint_failed"] == 0 {
		t.Fatalf("dilimin günleri checkpoint_failed ile onarıma yazılmalı: %v", q)
	}
	e.hc.set(nil)
	e.refresh(t)
	e.refresh(t)
	e.requireExact(t, "imleç hatasından sonra")
}

// #23: the round's time ran out in the middle of a slice. The undo marker could not be written with the round's expired context (the error text still said "the marker remained").
// The marker is written with a context independent of the round.
func TestDashUndoMarkIsWrittenAfterTheRoundContextExpired(t *testing.T) {
	e := newIntegrityEnv(t)
	e.rows(t, 6, e.now.Add(-4*time.Hour), e.now.Add(-3*time.Hour))
	prev := dashSliceReserve
	dashSliceReserve = 0
	t.Cleanup(func() { dashSliceReserve = prev })
	e.hc.set(once("INSERT INTO dash_errors_daily", func(ctx context.Context, q string) error {
		<-ctx.Done() // the slice wrote the object and event summaries; the time runs out in this statement
		return ctx.Err()
	}))
	ctx, cancel := context.WithTimeout(e.ctx, 3*time.Second)
	defer cancel()
	err := e.gm.dashRefresh(ctx)
	if err == nil || !strings.Contains(err.Error(), "yarım dilimin günleri onarıma işaretlendi") {
		t.Fatalf("süre dolunca yarım dilim işaretlenmeli: %v", err)
	}
	if q := e.queueReasons(t); q["slice_retry"] == 0 {
		t.Fatalf("yarım dilimin günleri onarım kuyruğunda olmalı: %v", q)
	}
	e.hc.set(nil)
	e.refresh(t)
	e.refresh(t)
	e.requireExact(t, "süresi dolan turdan sonra")
}

// #23: if little time is left until the end of the round no new slice is started (a slice that would be cut off would ask for repair); the remaining range goes to the next round.
func TestDashRoundDoesNotStartASliceWhenTheDeadlineIsNear(t *testing.T) {
	e := newIntegrityEnv(t)
	e.rows(t, 4, e.now.Add(-4*time.Hour), e.now.Add(-3*time.Hour))
	ctx, cancel := context.WithTimeout(e.ctx, dashSliceReserve/2)
	defer cancel()
	if err := e.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	if wm, _ := e.cursors(t); wm != 0 {
		t.Fatalf("süre azken dilime başlanmamalı: imleç %d", wm)
	}
	if n := e.count(t, "SELECT count() FROM dash_facts_hourly"); n != 0 {
		t.Fatalf("süre azken özet yazılmamalı: %d satır", n)
	}
	if st := currentDashStatus(); st.Ready || st.Lag <= 0 {
		t.Fatalf("durum geride görünmeli: %+v", st)
	}
	e.refresh(t)
	e.requireExact(t, "sonraki tur")
}

// #23: when the process shuts down (SIGTERM) the loop does not start a new slice and waits for the running one.
func TestStopDashRollupWaitsForTheRunningSlice(t *testing.T) {
	e := newIntegrityEnv(t)
	e.rows(t, 5, e.now.Add(-4*time.Hour), e.now.Add(-3*time.Hour))
	entered := make(chan struct{})
	e.hc.set(once("INSERT INTO dash_facts_hourly", func(ctx context.Context, q string) error {
		close(entered)
		time.Sleep(1500 * time.Millisecond)
		return nil
	}))
	e.gm.StartDashRollup()
	waitEntered(t, entered)
	started := time.Now()
	if !e.gm.StopDashRollup(20 * time.Second) {
		t.Fatal("döngü süre içinde durmalı")
	}
	if d := time.Since(started); d > 10*time.Second {
		t.Fatalf("süren dilim bitince hemen durmalı: %s", d)
	}
	maxR := e.count(t, "SELECT toUInt64(max(toUnixTimestamp64Milli(received_at))) FROM global_db_activity_logs")
	if wm, _ := e.cursors(t); wm != int64(maxR) {
		t.Fatalf("süren dilim tamamlanıp imleci yazılmalı: %d, beklenen %d", wm, maxR)
	}
	if n := e.count(t, "SELECT count() FROM dash_repair_queue"); n != 0 {
		t.Fatalf("tamamlanan dilim onarım istememeli: %d", n)
	}
	if dashStarted.Load() {
		t.Fatal("durdurulan döngü yeniden başlatılabilmeli")
	}
}

// #23: if the running slice does not finish within the wait time the query is interrupted and the half slice's days are written to repair; at the next startup the result is exact.
func TestStopDashRollupCancelsAStuckSliceAndMarksItsDays(t *testing.T) {
	e := newIntegrityEnv(t)
	e.rows(t, 5, e.now.Add(-4*time.Hour), e.now.Add(-3*time.Hour))
	entered := make(chan struct{})
	e.hc.set(once("INSERT INTO dash_objects_daily", func(ctx context.Context, q string) error {
		close(entered) // the event summary was written
		<-ctx.Done()
		return ctx.Err()
	}))
	e.gm.StartDashRollup()
	waitEntered(t, entered)
	if !e.gm.StopDashRollup(3 * time.Second) {
		t.Fatal("kesilen dilimden sonra döngü durmalı")
	}
	if q := e.queueReasons(t); q["slice_retry"] == 0 {
		t.Fatalf("kesilen dilimin günleri onarıma yazılmalı: %v", q)
	}
	if wm, _ := e.cursors(t); wm != 0 {
		t.Fatalf("kesilen dilimin imleci yazılmamalı: %d", wm)
	}
	e.hc.set(nil)
	e.refresh(t)
	e.refresh(t)
	e.requireExact(t, "durdurmadan sonraki açılış")
}

func waitEntered(t *testing.T, ch chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(60 * time.Second):
		t.Fatal("özet döngüsü dilime başlamadı")
	}
}

// #24: when the single-writer lock's session drops (Patroni failover, pg_terminate_backend) the lock silently goes away.
func TestFencedLockReportsALostSession(t *testing.T) {
	pg := testutil.Postgres(t)
	ctx := context.Background()
	const key int64 = 0x5153544553540003
	l, ok, err := clusterTryLockFenced(ctx, pg, key)
	if err != nil || !ok {
		t.Fatalf("kilit alınmalı: %v %v", ok, err)
	}
	if err := l.Alive(ctx); err != nil {
		t.Fatalf("elde tutulan kilit canlı görünmeli: %v", err)
	}
	terminateLockHolder(t, pg, key)
	if err := l.Alive(ctx); err == nil {
		t.Fatal("oturumu kopan kilit kaybedilmiş görünmeli")
	}
	other, ok, err := clusterTryLockFenced(ctx, pg, key)
	if err != nil || !ok {
		t.Fatalf("başka bir kopya kilidi devralabilmeli: %v %v", ok, err)
	}
	if err := l.Alive(ctx); err == nil {
		t.Fatal("devralınan kilit eski sahibine canlı görünmemeli")
	}
	l.Release() // releasing is safe on a dropped session
	if err := other.Alive(ctx); err != nil {
		t.Fatalf("yeni sahip kilidi tutmalı: %v", err)
	}
	other.Release()
	if l, _, _ := clusterTryLockFenced(ctx, nil, key); l.Alive(ctx) != nil {
		t.Fatal("PostgreSQL'siz (tek kopya) kilit her zaman canlıdır")
	}
}

// terminateLockHolder ends the PostgreSQL session holding the advisory lock key and waits for the lock to go away.
func terminateLockHolder(t *testing.T, pg *sql.DB, key int64) {
	t.Helper()
	hiK, loK := int64(uint32(uint64(key)>>32)), int64(uint32(uint64(key)))
	if _, err := pg.Exec(`SELECT pg_terminate_backend(pid) FROM pg_locks WHERE locktype = 'advisory' AND classid::bigint = $1 AND objid::bigint = $2 AND objsubid = 1
		AND pid <> pg_backend_pid()`, hiK, loK); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		var n int
		if err := pg.QueryRow(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND classid::bigint = $1 AND objid::bigint = $2 AND objsubid = 1`, hiK, loK).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
	t.Fatal("sonlandırılan oturumun kilidi düşmedi")
}

// #24: A loses its lock while writing a slice, B takes over and processes the same slice. A must not write the cursor and must leave the slice's days to repair; otherwise
// the slice is counted twice and no marker fixes it.
func TestDashRoundThatLostItsLockLeavesTheSliceToTheNewWriter(t *testing.T) {
	e := newIntegrityEnv(t)
	e.rows(t, 6, e.now.Add(-4*time.Hour), e.now.Add(-3*time.Hour))
	nodeB := &GuardiumManager{Repo: &db.ClickHouseRepo{Conn: e.raw}}
	nodeB.SetDB(e.pg)
	var errB error
	e.hc.set(once("INSERT INTO dash_facts_hourly", func(ctx context.Context, q string) error {
		// A's PostgreSQL session drops (Patroni changed the leader); B takes the lock and runs its own round fully. Then A continues from where it stopped.
		terminateLockHolder(t, e.pg, lockDashRollup)
		dashRefreshMu.Unlock() // two "nodes" in the same process: B's round must not wait for A's process lock
		errB = nodeB.dashRefresh(context.Background())
		dashRefreshMu.Lock()
		return nil
	}))
	errA := e.gm.dashRefresh(e.ctx)
	if errB != nil {
		t.Fatalf("B'nin turu: %v", errB)
	}
	if !errors.Is(errA, errDashLockLost) {
		t.Fatalf("kilidini kaybeden A turu bırakmalı: %v", errA)
	}
	if q := e.queueReasons(t); q["lock_lost"] == 0 {
		t.Fatalf("A dilimin günlerini onarıma bırakmalı: %v", q)
	}
	e.hc.set(nil)
	if err := nodeB.dashRefresh(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.requireExact(t, "kilit devrinden sonra")
}

// enableReconcile: turns the audit on for this test and makes it ready to run immediately.
func enableReconcile(t *testing.T) {
	t.Helper()
	prev := dashReconcileAuto
	dashReconcileAuto = true
	dashReconcileReset()
	t.Cleanup(func() { dashReconcileAuto = prev; dashReconcileReset() })
}

// forceReconcile: the next round runs the audit immediately; the walk of old days starts over.
func forceReconcile() { dashReconcileState.last, dashReconcileState.olderNext = time.Time{}, "" }

// #29: a late row that entered the table after the cursor passed (several workers) leaves no marker; the regular audit compares the day with the raw table,
// writes it to repair, and the repair adds the row to the summaries. Rate limit: the same day is not rewritten before 6 hours elapse.
func TestDashReconcileQueuesAMismatchingDayAndTheRepairFixesIt(t *testing.T) {
	e := newIntegrityEnv(t)
	enableReconcile(t)
	day := e.now.Add(-26 * time.Hour).Truncate(time.Hour)
	e.rows(t, 5, day, e.now.Add(-3*time.Hour))
	e.refresh(t)
	e.requireExact(t, "ilk tur")
	st := currentDashReconcileStatus()
	if st.LastRun.IsZero() || st.DaysChecked == 0 || st.DaysQueued != 0 || st.Err != "" {
		t.Fatalf("tutarlı özetlerde denetim fark bulmamalı: %+v", st)
	}
	// Late row: received_at behind the cursor, it entered the table after the cursor passed.
	wm, _ := e.cursors(t)
	e.rows(t, 1, day.Add(30*time.Minute), time.UnixMilli(wm-5000).UTC())
	forceReconcile()
	e.refresh(t)
	st = currentDashReconcileStatus()
	if st.DaysQueued != 1 || len(st.Mismatches) != 3 {
		t.Fatalf("geç satırlı gün üç özette de fark vermeli ve onarıma yazılmalı: %+v", st)
	}
	if q := e.queueReasons(t); q["reconcile"] != 1 {
		t.Fatalf("gün reconcile ile onarım kuyruğunda olmalı: %v", q)
	}
	api := st.apiMap()
	if api["days_queued"] != 1 || api["days_checked"] != st.DaysChecked || api["last_run"] == "" {
		t.Fatalf("durum API'si: %v", api)
	}
	e.refresh(t) // repair (at the start of the round)
	e.requireExact(t, "onarımdan sonra")
	forceReconcile()
	e.refresh(t)
	if st := currentDashReconcileStatus(); st.DaysQueued != 0 || len(st.Mismatches) != 0 {
		t.Fatalf("onarımdan sonra fark kalmamalı: %+v", st)
	}

	// Rate limit: if the day breaks again it is not rewritten to the queue before 6 hours, the difference is still shown.
	e.rows(t, 1, day.Add(40*time.Minute), time.UnixMilli(wm-4000).UTC())
	forceReconcile()
	e.refresh(t)
	st = currentDashReconcileStatus()
	if st.DaysQueued != 0 || len(st.Mismatches) == 0 || st.Mismatches[0].Queued {
		t.Fatalf("yakında onarılan gün yeniden yazılmamalı ama fark gösterilmeli: %+v", st)
	}
	if n := e.count(t, "SELECT count() FROM dash_repair_queue"); n != 0 {
		t.Fatalf("hız sınırında kuyruğa yazılmamalı: %d", n)
	}
}

// #29: the audit gives no false alarm: a day whose raw month retention deleted (the summary deliberately stays), a day not yet behind the cursor, and a day at the end of the activity
// bucket's retention period are not written to repair.
func TestDashReconcileSkipsDaysItCannotJudge(t *testing.T) {
	e := newIntegrityEnv(t)
	prevProbes, prevPer := dashReconcileOlderProbes, dashReconcileOlderPerRun
	dashReconcileOlderProbes, dashReconcileOlderPerRun = 400, 400 // up to the oldest day in a single audit
	t.Cleanup(func() { dashReconcileOlderProbes, dashReconcileOlderPerRun = prevProbes, prevPer })

	retained := e.now.AddDate(0, 0, -40).Truncate(time.Hour)
	ttlEdge := e.now.AddDate(0, 0, -(dashTupleTTLDays + 5)).Truncate(time.Hour)
	recentDay := e.now.Add(-50 * time.Hour).Truncate(time.Hour)
	e.rows(t, 3, retained, e.now.Add(-4*time.Hour))
	e.rows(t, 3, ttlEdge, e.now.Add(-4*time.Hour+10*time.Minute))
	e.rows(t, 3, recentDay, e.now.Add(-4*time.Hour+20*time.Minute))
	e.refresh(t) // audit off: no day should be written to repair while the setup is being built
	enableReconcile(t)
	// Retention: the raw rows were deleted, the summaries stay.
	if err := e.raw.Exec(e.ctx, fmt.Sprintf("ALTER TABLE global_db_activity_logs DELETE WHERE toDate(sql_timestamp) = toDate(fromUnixTimestamp64Milli(toInt64(%d))) SETTINGS mutations_sync = 2", retained.UnixMilli())); err != nil {
		t.Fatal(err)
	}
	// The bucket summary's TTL may have deleted the rows.
	if err := e.raw.Exec(e.ctx, fmt.Sprintf("ALTER TABLE dash_tuple_hourly DELETE WHERE toDate(hour) = toDate(fromUnixTimestamp64Milli(toInt64(%d))) SETTINGS mutations_sync = 2", ttlEdge.UnixMilli())); err != nil {
		t.Fatal(err)
	}
	if raw, facts := e.count(t, fmt.Sprintf("SELECT count() FROM global_db_activity_logs WHERE toDate(sql_timestamp) = toDate(fromUnixTimestamp64Milli(toInt64(%d)))", retained.UnixMilli())),
		e.count(t, fmt.Sprintf("SELECT sum(events) FROM dash_facts_hourly WHERE toDate(hour) = toDate(fromUnixTimestamp64Milli(toInt64(%d)))", retained.UnixMilli())); raw != 0 || facts != 3 {
		t.Fatalf("düzenek: saklama süresinin sildiği gün: ham %d, özet %d", raw, facts)
	}
	if raw, tuple := e.count(t, fmt.Sprintf("SELECT count() FROM global_db_activity_logs WHERE toDate(sql_timestamp) = toDate(fromUnixTimestamp64Milli(toInt64(%d)))", ttlEdge.UnixMilli())),
		e.count(t, fmt.Sprintf("SELECT sum(events) FROM dash_tuple_hourly WHERE toDate(hour) = toDate(fromUnixTimestamp64Milli(toInt64(%d)))", ttlEdge.UnixMilli())); raw != 3 || tuple != 0 {
		t.Fatalf("düzenek: demet TTL'inin sildiği gün: ham %d, demet %d", raw, tuple)
	}
	// A day not yet behind the cursor: its row was taken after the cursor (will be processed in the next round).
	e.rows(t, 1, recentDay.Add(5*time.Minute), e.now.Add(10*time.Minute))
	forceReconcile()
	e.refresh(t)
	st := currentDashReconcileStatus()
	if st.DaysQueued != 0 || len(st.Mismatches) != 0 || st.Err != "" {
		t.Fatalf("yargılanamayan günler onarıma yazılmamalı: %+v", st)
	}
	if st.DaysChecked != 1 {
		// near day not behind the cursor; no raw row on the day retention deleted: only the day within the bucket TTL (events and assets) is audited
		t.Fatalf("yalnız yargılanabilen eski gün denetlenmeli: %+v", st)
	}
	if n := e.count(t, "SELECT count() FROM dash_repair_queue"); n != 0 {
		t.Fatalf("kuyruk boş kalmalı: %d", n)
	}
}
