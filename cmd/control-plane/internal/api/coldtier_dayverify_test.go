// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// TestDayVerifySQLCountsKeysAndDimensionDisagreement: dayVerifySQL counts duplicate versions of the same key as a single key and reports the key whose dimensions
// diverge. The raw table is read without FINAL as the source (merging is stopped: versions stay side by side).
func TestDayVerifySQLCountsKeysAndDimensionDisagreement(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	_ = gm
	if err := conn.Exec(ctx, "SYSTEM STOP MERGES global_db_activity_logs"); err != nil {
		t.Skipf("birleşme durdurulamadı: %v", err)
	}
	t.Cleanup(func() { _ = conn.Exec(context.Background(), "SYSTEM START MERGES global_db_activity_logs") })
	ins := func(id, user string, recv int) {
		if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, verb, sql_query, source)
			VALUES (toUUID(?), toDateTime64('2026-09-06 12:00:00', 3) + ?, '2026-09-06 10:00:00', 'DB_SQL', ?, 'SELECT', 'select 1', 'restore:g')`, id, recv, user); err != nil {
			t.Fatal(err)
		}
	}
	// Duplicate but same-dimension versions.
	ins("00000000-0000-0000-0000-000000000001", "ALI", 0)
	ins("00000000-0000-0000-0000-000000000001", "ALI", 1)
	ins("00000000-0000-0000-0000-000000000002", "VELI", 0)
	var rows, keys, dis uint64
	if err := conn.QueryRow(ctx, dayVerifySQL("global_db_activity_logs")).Scan(&rows, &keys, &dis); err != nil {
		t.Fatal(err)
	}
	if rows != 3 || keys != 2 || dis != 0 {
		t.Fatalf("yinelenen sürümler: satır %d anahtar %d ayrışan %d", rows, keys, dis)
	}
	// A key's versions diverge in dimensions (db_user differs).
	ins("00000000-0000-0000-0000-000000000002", "KEMAL", 1)
	if err := conn.QueryRow(ctx, dayVerifySQL("global_db_activity_logs")).Scan(&rows, &keys, &dis); err != nil {
		t.Fatal(err)
	}
	if rows != 4 || keys != 2 || dis != 1 {
		t.Fatalf("ayrışan sürüm: satır %d anahtar %d ayrışan %d", rows, keys, dis)
	}
}

// TestVerifiedDaysPruneOnlyWhenProven: the verification record makes only the proven day prunable.
func TestVerifiedDaysPruneOnlyWhenProven(t *testing.T) {
	gm, _ := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	a := NewAssurance(gm)
	s := a.ColdTier
	ctx := context.Background()
	addDay := func(day string, rows int64, digest string) {
		if _, err := pg.ExecContext(ctx, `INSERT INTO cold_days (day, batch, data_key, rows, digest) VALUES ($1::char(8), 1, 'daily/v1/d='||$1::text||'/day-1.parquet', $2, $3)
			ON CONFLICT (day, batch) DO UPDATE SET rows = EXCLUDED.rows, digest = EXCLUDED.digest`, day, rows, digest); err != nil {
			t.Fatal(err)
		}
	}
	record := func(day string, fileRows, keys int64, agree bool) {
		sigs, err := daySignatures(ctx, pg, []string{day})
		if err != nil || sigs[day] == "" {
			t.Fatalf("imza: %v", err)
		}
		if err := s.storeDayVerification(ctx, day, dayVerification{signature: sigs[day], fileRows: fileRows, distinctKeys: keys, dimsAgree: agree}, fileRows); err != nil {
			t.Fatal(err)
		}
	}
	// 09-06 form: archive 3747 (duplicate versions), summary 3470, distinct keys 3470, dimensions the same.
	addDay("20260906", 3747, "3747:a:b")
	record("20260906", 3747, 3470, true)
	// The dimensions diverge.
	addDay("20260908", 100, "100:a:b")
	record("20260908", 100, 90, false)
	// A changed archive: after the record the digest changes.
	addDay("20260909", 50, "50:a:b")
	record("20260909", 50, 40, true)
	addDay("20260909", 50, "50:c:d")
	// 12-03 form: a really missing summary row (archive 12602, distinct 12602, summary 12601).
	addDay("20261203", 12602, "12602:a:b")
	record("20261203", 12602, 12602, true)
	// An unverified day.
	addDay("20260910", 70, "70:a:b")

	archived := map[string]uint64{"20260906": 3747, "20260908": 100, "20260909": 50, "20261203": 12602, "20260910": 70}
	totals := map[string]uint64{"20260906": 3470, "20260908": 90, "20260909": 40, "20261203": 12601, "20260910": 60}
	verified, todo := s.verifiedKeyCounts(ctx, archived, totals)
	if len(verified) != 2 || verified["20260906"] != 3470 || verified["20261203"] != 12602 {
		t.Fatalf("doğrulanan günler: %v", verified)
	}
	todoSet := map[string]bool{}
	for _, d := range todo {
		todoSet[d] = true
	}
	for _, d := range []string{"20260908", "20260909", "20260910"} {
		if !todoSet[d] {
			t.Errorf("%s doğrulama kuyruğuna yazılmalı: %v", d, todo)
		}
	}
	eff := map[string]uint64{}
	for d, n := range archived {
		eff[d] = n
	}
	for d, n := range verified {
		eff[d] = n
	}
	match := map[string]bool{}
	allowed, _ := pruneDecision(eff, totals, match)
	if allowed["20260906"] {
		t.Error("kanıtlanan yinelenen sürümlü gün (eşleşme yok) budanmalıydı")
	}
	for _, d := range []string{"20260908", "20260909", "20261203", "20260910"} {
		if !allowed[d] {
			t.Errorf("%s doğrulanamayan kalmalı ve okunmalı", d)
		}
	}
	// A matching day is always read.
	if a2, _ := pruneDecision(eff, totals, map[string]bool{"20260906": true}); !a2["20260906"] {
		t.Error("filtrenin eşleştiği gün okunmalı")
	}
	// If the file rows do not match cold_days no record is written.
	if err := s.storeDayVerification(ctx, "20260910", dayVerification{signature: "x", fileRows: 69, distinctKeys: 60, dimsAgree: true}, 70); err == nil {
		t.Error("eşleşmeyen dosya satırı kabul edildi")
	}
	_ = time.Second
}

// TestVerifyDayReadsTheRealArchive: the verification record is extracted from the real (locked) archive daily file; if there is a duplicate version the distinct key count is
// smaller than the file rows. Skipped if QUBESIGHT_TEST_WORM_S3_ENDPOINT is absent (the same gate as coldtier_integration_test.go).
func TestVerifyDayReadsTheRealArchive(t *testing.T) {
	month := time.Now().UTC().AddDate(0, -3, 0)
	old := time.Date(month.Year(), month.Month(), 10, 8, 0, 0, 0, time.UTC)
	e := newColdEnv(t, old.Add(72*time.Hour))
	id1, id2 := "00000000-0000-0000-0000-0000000000a1", "00000000-0000-0000-0000-0000000000a2"
	_ = e.gm.Repo.Conn.Exec(e.ctx, "SYSTEM STOP MERGES global_db_activity_logs")
	t.Cleanup(func() { _ = e.gm.Repo.Conn.Exec(context.Background(), "SYSTEM START MERGES global_db_activity_logs") })
	e.insert(t, id1, "syslog", "Oracle", "A", "SELECT * FROM B", old, old.Add(time.Minute))
	e.insert(t, id1, "syslog", "Oracle", "A", "SELECT * FROM B", old, old.Add(2*time.Minute)) // duplicate version, same dimensions
	e.insert(t, id2, "syslog", "Oracle", "B", "SELECT 2", old.Add(time.Second), old.Add(2*time.Minute))
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	day := old.Format("20060102")
	var fileRows int64
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT coalesce(sum(rows),0) FROM cold_days WHERE day = $1`, day).Scan(&fileRows); err != nil || fileRows == 0 {
		t.Fatalf("günlük dosya yok: %d %v", fileRows, err)
	}
	if err := e.s.VerifyDay(e.ctx, day); err != nil {
		t.Fatalf("VerifyDay: %v", err)
	}
	var keys, rows int64
	var agree bool
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT file_rows, distinct_keys, dims_agree FROM cold_day_verification WHERE day = $1`, day).Scan(&rows, &keys, &agree); err != nil {
		t.Fatal(err)
	}
	t.Logf("arşiv satırı %d, ayrık anahtar %d, boyutlar aynı %v", rows, keys, agree)
	if rows != fileRows || keys != 2 || !agree {
		t.Fatalf("beklenen anahtar 2 ve boyutlar aynı: %d %d %v", rows, keys, agree)
	}
}

// TestDuplicateVersionDayPrunesAndResultsMatch: a day with a duplicate version in the archive (summary 2 as FINAL, archive 3 rows) is read unverified,
// once verified it is pruned on a non-matching filter; read on a matching filter; the results of pruned and unpruned queries are the same.
func TestDuplicateVersionDayPrunesAndResultsMatch(t *testing.T) {
	month := time.Now().UTC().AddDate(0, -3, 0)
	old := time.Date(month.Year(), month.Month(), 10, 8, 0, 0, 0, time.UTC)
	e := newColdEnv(t, old.Add(72*time.Hour))
	conn := e.gm.Repo.Conn
	id1, id2 := "00000000-0000-0000-0000-0000000000b1", "00000000-0000-0000-0000-0000000000b2"
	_ = conn.Exec(e.ctx, "SYSTEM STOP MERGES global_db_activity_logs")
	t.Cleanup(func() { _ = conn.Exec(context.Background(), "SYSTEM START MERGES global_db_activity_logs") })
	e.insert(t, id1, "syslog", "Oracle", "ALI", "SELECT * FROM B", old, old.Add(time.Minute))
	e.insert(t, id1, "syslog", "Oracle", "ALI", "SELECT * FROM B", old, old.Add(2*time.Minute))
	e.insert(t, id2, "syslog", "Oracle", "VELI", "SELECT 2", old.Add(time.Second), old.Add(2*time.Minute))
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	part := old.Format("200601")
	if err := conn.Exec(e.ctx, "ALTER TABLE global_db_activity_logs DROP PARTITION ?", part); err != nil {
		t.Fatal(err)
	}
	e.s.NoteHotDrop(e.ctx, part)
	day := old.Format("20060102")
	// The summary keeps it as FINAL: 2 events (ALI 1, VELI 1).
	if err := e.gm.dashRefresh(e.ctx); err != nil { // sets up the summary tables
		t.Fatal(err)
	}
	if err := conn.Exec(e.ctx, "TRUNCATE TABLE IF EXISTS dash_facts_hourly"); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{"ALI", "VELI"} {
		if err := conn.Exec(e.ctx, `INSERT INTO dash_facts_hourly (hour, request_type, db_user, source, events) VALUES (?, 'DB_SQL', ?, 'syslog', 1)`, old.Truncate(time.Hour), u); err != nil {
			t.Fatal(err)
		}
	}
	from, to := old.Add(-6*time.Hour), old.Add(6*time.Hour)
	fromStr, toStr := from.Format("2006-01-02 15:04:05"), to.Format("2006-01-02 15:04:05")
	dayRead := func(user string) (bool, uint64, uint64) {
		conds, args := []string{"toString(db_user) = ?"}, []any{user}
		p, ok := e.s.PruneDays(e.ctx, from, to, conds, args)
		if !ok {
			t.Fatal("budama yapılamadı")
		}
		count := func(c context.Context) uint64 {
			var n uint64
			q := "SELECT count() FROM global_db_activity_logs FINAL WHERE sql_timestamp >= toDateTime64(?, 3) AND sql_timestamp <= toDateTime64(?, 3) AND db_user = ?"
			if err := conn.QueryRow(c, coldSQL(c, q), fromStr, toStr, user).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		pruned := count(e.gm.withColdRange(e.gm.withColdPrune(e.ctx, fromStr, toStr, conds, args), fromStr, toStr))
		plain := count(e.gm.withColdRange(e.ctx, fromStr, toStr))
		return p.coldDays[day], pruned, plain
	}
	// Before verification: summary 2, archive 3 -> the day is unverifiable, read on a non-matching filter too.
	if read, _, _ := dayRead("NOBODY"); !read {
		t.Fatal("doğrulamadan önce gün okunmalı (bugünkü davranış)")
	}
	if err := e.s.VerifyDay(e.ctx, day); err != nil {
		t.Fatal(err)
	}
	if read, pruned, plain := dayRead("NOBODY"); read || pruned != plain || plain != 0 {
		t.Fatalf("doğrulanan gün eşleşmeyen süzgeçte budanmalı: okunur=%v budamalı=%d budamasız=%d", read, pruned, plain)
	}
	for _, u := range []string{"ALI", "VELI"} {
		read, pruned, plain := dayRead(u)
		if !read || pruned != plain || plain == 0 {
			t.Fatalf("%s: eşleşen gün okunmalı, sonuç aynı olmalı: okunur=%v budamalı=%d budamasız=%d", u, read, pruned, plain)
		}
	}
	// If the archive changes the record is invalid: the day is unverifiable again.
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_days SET digest = digest || 'x' WHERE day = $1`, day); err != nil {
		t.Fatal(err)
	}
	if read, _, _ := dayRead("NOBODY"); !read {
		t.Fatal("değişen arşiv kaydı geçersiz kılmalı")
	}
}

func init() { dayVerifyStartDelay = time.Hour } // tests: so that the background verification worker does not touch other tests' environment
