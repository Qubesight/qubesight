// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// A row rewritten in place (the same log_id + sql_timestamp, a newer received_at) would be counted a second time in the incremental round (lab 2026-11-17: in 43 days the
// dashboard had 22,791 errors, raw distinct 10,999). The post-slice check writes the day to repair; the repair rebuilds the day with the newest version per log_id.
func TestDashSliceMarksRewrittenRowsAndTheRepairCountsThemOnce(t *testing.T) {
	e := newIntegrityEnv(t)
	day := e.now.Add(-30 * time.Hour).Truncate(time.Hour) // a row returning from the archive: the event time is much older than the write time
	e.rows(t, 5, day, e.now.Add(-3*time.Hour))
	e.refresh(t)
	e.requireExact(t, "ilk tur")

	// Completing an archive row: two events are rewritten with the same id and a new received_at.
	recv := time.UnixMilli(e.gm.chNowMs(e.ctx) - 21_000).UTC()
	var rw []dashRow
	for i := 1; i <= 2; i++ {
		rw = append(rw, dashRow{id: fmt.Sprintf("00000000-0000-0000-0000-%012d", i), source: "kafka:raw-db-logs", product: "Guardium",
			sql: fmt.Sprintf("SELECT * FROM t%d", i%3), objects: fmt.Sprintf("t%d", i%3), resp: "5", dbName: "SALES", verb: "SELECT", succeeded: "1",
			ts: day.Add(time.Duration(i-1) * time.Minute), recv: recv.Add(time.Duration(i) * time.Millisecond)})
	}
	insertDashRows(t, e.raw, rw)
	e.refresh(t) // the incremental round counts the new versions (a temporary difference) and writes the day to repair
	if q := e.queueReasons(t); q["rewrite"] == 0 {
		t.Fatalf("yeniden yazılan satırın günü onarım kuyruğuna yazılmalı: %v", q)
	}
	e.refresh(t) // repair (at the start of the round)
	e.requireExact(t, "onarımdan sonra")
	if n := e.count(t, "SELECT count() FROM dash_repair_queue"); n != 0 {
		t.Fatalf("onarımdan sonra kuyruk boş olmalı: %d", n)
	}
	// New live (recent) rows and single-version rows leave no marker.
	wm, _ := e.cursors(t)
	nowMs := e.gm.chNowMs(e.ctx)
	var live []dashRow
	for i := 0; i < 3; i++ {
		live = append(live, dashRow{id: fmt.Sprintf("00000000-0000-0000-0000-%012d", 900+i), source: "kafka:raw-db-logs", product: "Guardium",
			sql: "SELECT 1", objects: "t1", resp: "5", dbName: "SALES", verb: "SELECT", succeeded: "1",
			ts: time.UnixMilli(nowMs - 300_000).UTC(), recv: time.UnixMilli(wm + 1000).UTC()}) // konumsal parametre saniyeye keser
	}
	insertDashRows(t, e.raw, live)
	e.refresh(t)
	if n := e.count(t, "SELECT count() FROM dash_repair_queue"); n != 0 {
		t.Fatalf("yeniden yazma yokken kuyruğa yazılmamalı: %d", n)
	}
	e.requireExact(t, "canlı satırlardan sonra")
}

// If the old version is merged in the background and disappears the slice check cannot see the rewrite (a single row remains). The regular audit's "last written days"
// step compares the raw distinct count with the summary regardless of the day's age and writes the day to repair.
func TestDashReconcileCatchesARewriteWhoseOldVersionWasMergedAway(t *testing.T) {
	e := newIntegrityEnv(t)
	prevProbes := dashReconcileOlderProbes
	dashReconcileOlderProbes = 0 // the ordered walk of old days must not find this day: only the "last written days" step is tested
	t.Cleanup(func() { dashReconcileOlderProbes = prevProbes })
	day := e.now.AddDate(0, 0, -40).Truncate(time.Hour) // outside the near window (7 days)
	e.rows(t, 4, day, e.now.Add(-3*time.Hour))
	e.refresh(t)
	e.requireExact(t, "ilk tur")
	enableReconcile(t)
	forceReconcile()
	e.refresh(t) // audit: no difference; the "last written" bound reaches the cursor
	if st := currentDashReconcileStatus(); st.DaysQueued != 0 || st.Err != "" {
		t.Fatalf("tutarlı özetlerde fark olmamalı: %+v", st)
	}

	recv := time.UnixMilli(e.gm.chNowMs(e.ctx) - 21_000).UTC()
	insertDashRows(t, e.raw, []dashRow{{id: "00000000-0000-0000-0000-000000000001", source: "kafka:raw-db-logs", product: "Guardium",
		sql: "SELECT * FROM t1", objects: "t1", resp: "5", dbName: "SALES", verb: "SELECT", succeeded: "1", ts: day, recv: recv}})
	if err := e.raw.Exec(e.ctx, "OPTIMIZE TABLE global_db_activity_logs FINAL"); err != nil { // the old version merges and disappears
		t.Fatal(err)
	}
	e.refresh(t) // the incremental round counts the new version; the slice check cannot see it (a single version)
	if raw, facts := e.count(t, "SELECT uniqExact(log_id) FROM global_db_activity_logs"), e.count(t, "SELECT sum(events) FROM dash_facts_hourly"); facts != raw+1 {
		t.Fatalf("düzenek: birleşmiş yeniden yazma özeti bir fazla saymalı: ham %d, özet %d", raw, facts)
	}
	if n := e.count(t, "SELECT count() FROM dash_repair_queue"); n != 0 {
		t.Fatalf("düzenek: dilim denetimi birleşmiş satırı görmemeli: %d", n)
	}
	forceReconcile()
	e.refresh(t)
	if st := currentDashReconcileStatus(); st.DaysQueued != 1 {
		t.Fatalf("40 günlük yeniden yazılan gün denetimde yakalanmalı: %+v", st)
	}
	e.refresh(t) // repair
	e.requireExact(t, "onarımdan sonra")
}

// Before a live row is deleted, the session fields that are empty in the archive row are filled in from the live row (in lab collector1 archives GDM_SESSION is empty).
// The archive's filled field is kept; the archive row's id and version (received_at) do not change.
func TestLiveReconcileFillsEmptyArchiveFieldsFromTheLiveRow(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx := context.Background()
	gm := NewGuardiumManager(&db.ClickHouseRepo{Conn: conn})
	ensureRestoreColumnsForTest(t, conn)
	const L, A = "00000000-0000-0000-0000-0000000000c1", "00000000-0000-0000-0000-0000000000d1"
	ts := t0.Add(10 * time.Second)
	archRecv := t0.Add(24 * time.Hour)
	insertReconRows(t, gm, []reconRow{
		{id: L, source: "kafka:raw-db-logs", product: "Guardium", reqType: "DB_SQL", client: "10.0.0.1", cport: "5000", server: "10.0.0.9", sport: "1521", user: "ERP",
			sql: "SELECT * FROM NON_EXISTENT_TABLE", raw: "LEEF:1.0|IBM|Guardium|11.0|x", ts: ts, recv: t0.Add(12 * time.Second)},
		{id: A, source: "restore:collectorX", reqType: "DB_SQL", file: "F1", client: "10.0.0.1", cport: "5000", server: "10.0.0.9", sport: "1521", user: "ERP",
			sql: "SELECT * FROM NON_EXISTENT_TABLE", ts: ts, recv: archRecv},
	})
	set := func(id, assign string) {
		t.Helper()
		if err := conn.Exec(ctx, "ALTER TABLE global_db_activity_logs UPDATE "+assign+" WHERE log_id = toUUID('"+id+"') SETTINGS mutations_sync = 1"); err != nil {
			t.Fatal(err)
		}
	}
	set(L, "server_type = 'ORACLE', service_name = 'ORCLPDB', os_user = 'oracle', source_program = 'sqlplus', session_start = '2026-10-19 07:59:00', db_name = 'LIVE_DB'")
	set(A, "db_name = 'ARCHIVE_DB'")

	run, err := gm.reconcileLive(ctx, ReconcileOptions{Trigger: "restore", Device: "collectorX", SourceFile: "F1"})
	if err != nil {
		t.Fatal(err)
	}
	if run.Deleted != 1 {
		t.Fatalf("canlı satır silinmeliydi: %+v", run)
	}
	if ids := liveIDs(t, gm); ids[L] {
		t.Fatalf("eşleşen canlı satır kalmamalı: %v", ids)
	}
	var stype, svc, osu, prog, sstart, dbn string
	var recv time.Time
	var n uint64
	if err := conn.QueryRow(ctx, `SELECT count(), any(server_type), any(service_name), any(os_user), any(source_program), any(session_start), any(db_name), any(received_at)
		FROM global_db_activity_logs WHERE log_id = toUUID('`+A+`')`).Scan(&n, &stype, &svc, &osu, &prog, &sstart, &dbn, &recv); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("arşiv satırı tek kalmalı (yeni sürüm yazılmaz): %d", n)
	}
	if stype != "ORACLE" || svc != "ORCLPDB" || osu != "oracle" || prog != "sqlplus" || sstart != "2026-10-19 07:59:00" {
		t.Fatalf("boş arşiv alanları canlıdan dolmalı: type=%q svc=%q os=%q prog=%q start=%q", stype, svc, osu, prog, sstart)
	}
	if dbn != "ARCHIVE_DB" {
		t.Fatalf("arşivin dolu alanı korunmalı: %q", dbn)
	}
	if !recv.UTC().Equal(archRecv) {
		t.Fatalf("arşiv satırının sürümü (received_at) değişmemeli: %s", recv)
	}
}

func TestPlanLiveMergeOnlyFillsEmptyArchiveFieldsAndSkipsLockedRows(t *testing.T) {
	arch := map[string]map[string]string{"a1": {"server_type": "", "db_name": "KEEP"}, "a2": {"server_type": ""}}
	live := map[string]map[string]string{"l1": {"server_type": "ORACLE", "db_name": "LIVE", "os_user": " "}, "l2": {"server_type": "DB2"}}
	plan := planLiveMerge([][2]string{{"l1", "a1"}, {"l2", "a2"}}, arch, live, map[string]bool{"a2": true})
	if len(plan) != 1 || plan["a1"]["server_type"] != "ORACLE" || len(plan["a1"]) != 1 {
		t.Fatalf("plan: %v", plan)
	}
	q, args := liveMergeUpdateSQL(plan, t0, t0)
	if q == "" || len(args) != 5 {
		t.Fatalf("mutasyon: %q %v", q, args)
	}
	if q2, _ := liveMergeUpdateSQL(liveMergePlan{}, t0, t0); q2 != "" {
		t.Fatalf("boş plan mutasyon üretmemeli: %q", q2)
	}
}
