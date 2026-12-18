// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// 2.0.138: the restore's long INSERT ... SELECT (received_at = the query's start moment, the parts become visible later) and old days not being probed.
// Lab 2026-09-07: raw 6.45 M events, summary 2.23 M.

// A live row arriving while a write is in flight must not move the cursor past that write's stamp: when the write finishes its rows (whose stamp would be left behind the cursor) must not be lost.
func TestRollupBoundHoldsBackWhileALongInsertRuns(t *testing.T) {
	e := newIntegrityEnv(t)
	prev := dashSafetyMs
	dashSafetyMs = 0 // the safety margin protects only short writes; to imitate a long write (restore: 65 s) we remove the margin and keep the write 4 s
	t.Cleanup(func() { dashSafetyMs = prev })
	day := e.now.Add(-40 * time.Hour).Truncate(time.Hour)
	e.rows(t, 3, day, e.now.Add(-3*time.Hour))
	e.refresh(t)

	// Restore-like: 50 rows with old event times, a single INSERT ... SELECT, received_at a single value per query (now64), the query takes 4 s.
	restoreDay := day.Add(2 * time.Hour)
	var wg sync.WaitGroup
	var insErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		insErr = e.raw.Exec(e.ctx, fmt.Sprintf(`INSERT INTO global_db_activity_logs (log_id, received_at, log_source, sql_timestamp, request_type, source, succeeded, session_id, sql_query)
			SELECT generateUUIDv4(), now64(3), 'guardium:x', toDateTime64('%s', 3) + number, 'DB_SQL', 'restore:x', '1', 'sx', 'SELECT 1' FROM numbers(50) WHERE sleep(3) = 0 AND sleep(2) = 0`,
			restoreDay.Format("2006-01-02 15:04:05")))
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if e.count(t, "SELECT count() FROM system.processes WHERE query LIKE '%INSERT INTO global_db_activity_logs%' AND query LIKE '%numbers(50)%'") > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("süren yazım system.processes'te görünmedi")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The live stream: a row stamped AFTER the write's stamp (e.g. Kafka). With the old bound the round would process this and move the cursor past the write's stamp.
	time.Sleep(1300 * time.Millisecond) // the ClickHouse clock has one-second resolution (chNowMs): let the live row's stamp be greater than the write's
	e.rows(t, 1, e.now.Add(-time.Minute), time.UnixMilli(e.gm.chNowMs(e.ctx)).UTC())
	e.refresh(t)
	wg.Wait()
	if insErr != nil {
		t.Fatal(insErr)
	}
	e.refresh(t)
	raw := e.count(t, "SELECT uniqExact(log_id) FROM global_db_activity_logs")
	facts := e.count(t, "SELECT sum(events) FROM dash_facts_hourly")
	if raw != 54 || facts != raw {
		t.Fatalf("yazım bitince 50 restore satırı da özete girmeli: ham %d, özet %d", raw, facts)
	}
}

// The whole-day scan catches and repairs an old day's summary (late rows stamped BEFORE the cursor) even if it is outside the regular audit's near window and daily rotation;
// duplicate row versions (raw row count > distinct events) do not raise a false alarm.
func TestReconcileAuditFindsAnOldDayWhoseRowsBecameVisibleAfterTheCursor(t *testing.T) {
	e := newIntegrityEnv(t)
	for d := 9; d <= 38; d++ { // 30 full days ahead of the rotation: the old rotation (2 probes per day) cannot reach day 40 in one audit
		e.rows(t, 1, e.now.AddDate(0, 0, -d).Truncate(time.Hour), e.now.Add(-4*time.Hour))
	}
	old := e.now.AddDate(0, 0, -40).Truncate(time.Hour)
	e.rows(t, 4, old, e.now.Add(-4*time.Hour+time.Minute))
	// Duplicate versions: the same event is written a second time with the same id (a newer received_at); repair counts it once.
	dupDay := e.now.AddDate(0, 0, -50).Truncate(time.Hour)
	nextBefore := e.next
	e.rows(t, 3, dupDay, e.now.Add(-4*time.Hour+2*time.Minute))
	e.next = nextBefore
	e.rows(t, 3, dupDay, e.now.Add(-4*time.Hour+3*time.Minute))
	e.refresh(t)
	for i := 0; i < 3 && len(e.queueReasons(t)) > 0; i++ {
		e.refresh(t) // the 'rewrite' repair of the duplicate version
	}
	enableReconcile(t)
	e.refresh(t)
	forceReconcile()
	e.refresh(t)
	if st := currentDashReconcileStatus(); st.DaysQueued != 0 || len(st.Mismatches) != 0 || st.Err != "" {
		t.Fatalf("tutarlı özetlerde (yinelenen sürümler dahil) tarama alarm vermemeli: %+v", st)
	}

	// Restore-like late rows: received_at behind the cursor, they became visible in the table after the cursor passed.
	wm, _ := e.cursors(t)
	e.rows(t, 5, old.Add(30*time.Minute), time.UnixMilli(wm-60_000).UTC())
	forceReconcile() // as if the process restarted: the rotation of old days starts over
	e.refresh(t)
	st := currentDashReconcileStatus()
	if st.DaysQueued != 1 || len(st.Mismatches) == 0 || st.Mismatches[0].Day != old.Format("2006-01-02") || st.Mismatches[0].Raw-st.Mismatches[0].Summary != 5 {
		t.Fatalf("tüm-gün taraması 40 gün önceki 5 satırlık farkı bulup onarıma yazmalı: %+v", st)
	}
	if q := e.queueReasons(t); q["reconcile"] != 1 {
		t.Fatalf("gün reconcile ile onarım kuyruğunda olmalı: %v", q)
	}
	e.refresh(t) // repair
	if raw, facts := e.count(t, "SELECT uniqExact(log_id) FROM global_db_activity_logs"), e.count(t, "SELECT sum(events) FROM dash_facts_hourly"); raw != facts {
		t.Fatalf("onarımdan sonra özet ham tabloyla tutmalı: ham %d, özet %d", raw, facts)
	}
	forceReconcile()
	e.refresh(t)
	if st := currentDashReconcileStatus(); st.DaysQueued != 0 || len(st.Mismatches) != 0 {
		t.Fatalf("onarımdan sonra fark kalmamalı: %+v", st)
	}
}

// The repair of a busy hour is split into minute slices (memory is bounded) and the result is the same as the unsplit repair.
func TestRepairSplitsACrowdedHourAndRebuildsTheSameTotals(t *testing.T) {
	e := newIntegrityEnv(t)
	prev := dashRepairSplitRows
	dashRepairSplitRows = 4
	t.Cleanup(func() { dashRepairSplitRows = prev })
	day := e.now.AddDate(0, 0, -3).Truncate(time.Hour)
	e.rows(t, 20, day, e.now.Add(-4*time.Hour)) // 20 rows in the same hour, one per minute
	e.refresh(t)
	e.requireExact(t, "ilk tur")
	wm, _ := e.cursors(t)
	slices, err := e.gm.dashRepairSlices(e.ctx, "toDate('"+day.Format("2006-01-02")+"')", wm)
	if err != nil {
		t.Fatal(err)
	}
	if len(slices) < 4 {
		t.Fatalf("20 satırlık saat 4 satırlık dilimlere bölünmeli: %d dilim", len(slices))
	}
	if err := e.raw.Exec(e.ctx, "INSERT INTO dash_repair_queue (day, marked, reason) VALUES (toDate(?), now64(3), 'test')", day.Format("2006-01-02")); err != nil {
		t.Fatal(err)
	}
	e.refresh(t)
	e.requireExact(t, "bölünmüş onarımdan sonra")
}

// The "sqls" flag in the activity states is NOT stale (2.0.138 review; lab 2026-11-27: 193 289 / raw 193 308): it is fed by the MV at insert time and a
// later new version of the row that turns into SQL (the same log_id in a restore, a newer received_at) also passes through the MV and adds the same event (set union); the state is always equal to the raw table's uniqCombined64. A +/-0.1-0.4%
// difference from the raw distinct count is the HyperLogLog estimate (per bucket), not stale data.
func TestActivityStatsSqlsFlagFollowsRewrittenVersionsAndEqualsTheSketchOfRaw(t *testing.T) {
	e := newIntegrityEnv(t)
	day := e.now.Add(-30 * time.Hour).Truncate(time.Hour)
	ins := func(id int, rtype, sqlText string, recv time.Time) {
		t.Helper()
		if err := e.raw.Exec(e.ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, log_source, sql_timestamp, request_type, source, succeeded, session_id, sql_query)
			VALUES (?, ?, 'guardium:x', ?, ?, 'restore:x', '1', 'sx', ?)`, fmt.Sprintf("00000000-0000-0000-0000-%012d", 9000+id), recv, day.Add(time.Duration(id)*time.Second), rtype, sqlText); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 6; i++ {
		ins(i, "DB_ACCESS", "", e.now.Add(-3*time.Hour)) // first version: no SQL text
	}
	sqls := func() uint64 {
		return e.count(t, "SELECT toUInt64(sum(sqls)) FROM activity_stats_v2")
	}
	if n := sqls(); n != 0 {
		t.Fatalf("ilk sürümler SQL değil: %d", n)
	}
	for i := 1; i <= 4; i++ {
		ins(i, "DB_SQL", "SELECT 1", e.now.Add(-2*time.Hour)) // the same event, a newer version: SQL text filled
	}
	if n := sqls(); n != 4 {
		t.Fatalf("yeniden yazılan 4 olay SQL sayılmalı (bayrak bayat kalmamalı): %d", n)
	}
	var sketch uint64
	if err := e.raw.QueryRow(e.ctx, `SELECT sum(c) FROM (SELECT toUInt64(uniqCombined64If(log_id, request_type = 'DB_SQL' OR sql_query != '')) AS c FROM global_db_activity_logs
		GROUP BY toStartOfFiveMinute(sql_timestamp), source, log_source)`).Scan(&sketch); err != nil {
		t.Fatal(err)
	}
	if sketch != sqls() {
		t.Fatalf("durum ham tablonun aynı kovalardaki uniqCombined64'üne eşit olmalı: durum %d, ham %d", sqls(), sketch)
	}
}
