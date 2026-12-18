// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

type flagRow struct{ verb, sql, objects, succeeded, errText, source string }

var flagRows = []flagRow{
	{"SELECT", "select * from t", "t", "TRUE", "", "live"},
	{"select", "SELECT 1", "", "TRUE", "", "live"},
	{"", "", "", "", "", "live"},
	{"", "   \n\t ", "", "FALSE", "", "live"},
	{"", "\nINSERT INTO t VALUES (1)", "t", "PARTIAL", "", "live"},
	{"İNSERT", "insert into t values (1)", "t", "TRUE", "", "live"},
	{"ınsert", "x", "\n", "TRUE", "", "live"},
	{"DROP", "drop table t", "t", "TRUE", "ORA-00942", "live"},
	{"", "SELECT 1;\nUPDATE t SET a=1;\nDELETE FROM t", "t", "TRUE", "  ", "native_audit"},
	{"GRANT", "grant select on t to u", "t", "false", "", "cloudwatch"},
	{"", "COMMIT", "", "TRUE", "", "das"},
	{"", "BEGIN TRY", "", "TRUE", "", "das"},
	{"", "q", "", "TRUE", "", "live"},
	{"EXEC", "exec sp_who", "", "TRUE", "", "live"},
	{"CREATE INDEX", "create index i on t(a)", "t", "TRUE", "", "live"},
	{"UNKNOWNVERB", "foo bar", "", "TRUE", "", "live"},
	{"", "SELECT 1", "t", "TRUE", "", "restore:g1"},
	{"SELECT", "select 1", "t", "TRUE", "", "restore:g1"},
}

func insertFlagRows(t *testing.T, conn interface {
	Exec(context.Context, string, ...any) error
}, ctx context.Context, from int) {
	for i, r := range flagRows {
		err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, verb, sql_query, objects, succeeded, error, source)
			VALUES (generateUUIDv4(), now64(3), ?, 'DB_SQL', ?, ?, ?, ?, ?, ?)`, time.Date(2026, 11, 10, 10, 0, from+i, 0, time.UTC), r.verb, r.sql, r.objects, r.succeeded, r.errText, r.source)
		if err != nil {
			t.Fatal(err)
		}
	}
}

// diffCount: the number of rows that differ between the stored column and the old expression.
func flagDiffs(t *testing.T, ctx context.Context, gm *GuardiumManager) map[string]uint64 {
	t.Helper()
	exprs := map[string]string{
		"has_sql":       "toUInt8(match(sql_query, '\\\\S'))",
		"has_object":    "toUInt8(match(" + guardiumEffectiveObjectsExpr + ", '.'))",
		"is_failed":     "toUInt8(match(toString(succeeded), '" + failedSucceededRE + "') OR notEmpty(trimBoth(toString(error))))",
		"command_class": commandClassExpr(),
	}
	out := map[string]uint64{}
	for col, old := range exprs {
		var n uint64
		// a restore row may need the mapping: has_object / command_class are compared only on non-restore rows (scope rule).
		cond := "1"
		if col == "has_object" || col == "command_class" {
			cond = "NOT startsWith(source, 'restore:')"
		}
		q := fmt.Sprintf("SELECT count() FROM global_db_activity_logs WHERE %s AND toString(%s) != toString(%s)", cond, col, old)
		if err := gm.Repo.Conn.QueryRow(ctx, q).Scan(&n); err != nil {
			t.Fatalf("%s: %.300v", col, err)
		}
		out[col] = n
	}
	return out
}

// TestFlagColumnsEqualComputedExpressions: the stored columns give the same value as today's computed expressions on every row; in parts written BEFORE the ALTER (read-time computation),
// in those written after the ALTER and after MATERIALIZE COLUMN. The scope rules are also tried.
func TestFlagColumnsEqualComputedExpressions(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	gm := &GuardiumManager{Repo: &db.ClickHouseRepo{Conn: conn}}
	applyCommandOverrides(nil)
	if err := gm.ensureGuardiumObjectLookup(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.ensureGuardiumSentenceLookup(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { applyCommandOverrides(nil) })

	insertFlagRows(t, conn, ctx, 0) // before the ALTER
	if gm.flagColumns(ctx) {
		t.Fatal("sütunlar yokken flagColumns true")
	}
	if !EnsureFlagColumns(ctx, conn) {
		t.Fatal("EnsureFlagColumns başarısız")
	}
	if !EnsureFlagColumns(ctx, conn) { // idempotent
		t.Fatal("ikinci çağrı başarısız")
	}
	flagCapCache.Delete(gm) // a negative result is cached for 30 s; ask again after the ALTER
	for step, name := range []string{"eski parçalar (okuma anı hesabı)", "yeni ekleme", "MATERIALIZE COLUMN sonrası"} {
		switch step {
		case 1:
			insertFlagRows(t, conn, ctx, 100)
		case 2:
			for _, c := range []string{"has_sql", "has_object", "is_failed", "command_class"} {
				if err := conn.Exec(ctx, "ALTER TABLE global_db_activity_logs MATERIALIZE COLUMN "+c+" SETTINGS mutations_sync = 2"); err != nil {
					t.Fatal(err)
				}
			}
		}
		for col, n := range flagDiffs(t, ctx, gm) {
			if n != 0 {
				t.Errorf("%s: %s sütununda %d satır farklı", name, col, n)
			}
		}
	}

	// Scope: a restore row requires the mapping (unresolved) -> Object/Class off; SQL/Failed on.
	sc := gm.flagScope(ctx)
	if !sc.SQL || !sc.Failed || !sc.Object || sc.Class { // a restore row without construct_id does not fall to the object mapping, it falls to the verb
		t.Errorf("restore satırlı kapsam: %+v", sc)
	}
	if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, source, construct_id)
		VALUES (generateUUIDv4(), now64(3), '2026-11-10 11:00:00', 'DB_SQL', 'restore:g2', 'c1')`); err != nil {
		t.Fatal(err)
	}
	invalidateFlagScope() // the product paths (restore writing) do this themselves; the test calls it because it writes directly (cross-request scope cache)
	if sc = gm.flagScope(ctx); sc.Object || sc.Class {
		t.Errorf("construct_id'li çözülmemiş restore satırı: %+v", sc)
	}
	if err := conn.Exec(ctx, "ALTER TABLE global_db_activity_logs DELETE WHERE startsWith(source, 'restore:') SETTINGS mutations_sync = 2"); err != nil {
		t.Fatal(err)
	}
	invalidateFlagScope()
	if sc = gm.flagScope(ctx); !sc.SQL || !sc.Failed || !sc.Object || !sc.Class {
		t.Errorf("restore satırsız kapsam: %+v", sc)
	}
	// Administrator assignment: the stored command class is not used (the result changes with the assignment).
	applyCommandOverrides([]commandOverride{{Verb: "SELECT", Class: "DELETE"}})
	invalidateFlagScope()
	if sc = gm.flagScope(ctx); sc.Class || !sc.Object {
		t.Errorf("atamalı kapsam: %+v", sc)
	}
	applyCommandOverrides(nil)

	// Signature: if the built-in command table changes the signature changes; this test pins the signature (if you changed it, raise the column version (flagColumnVersion)
	// and add with the new column name; otherwise the stored values stay with the old table).
	if !strings.HasPrefix(flagSignature(), flagColumnVersion+":") {
		t.Error("imza biçimi")
	}
	// Stale signature: if the column comment differs it is not used.
	if err := conn.Exec(ctx, "ALTER TABLE global_db_activity_logs COMMENT COLUMN has_sql 'old'"); err != nil {
		t.Fatal(err)
	}
	if flagColumnsPresent(ctx, conn) {
		t.Error("bayat imza kabul edildi")
	}
}

// roomyDisk makes the disk-fullness guard of the backfill irrelevant for a test: CI runners are often more than 70 % full.
func roomyDisk(t *testing.T) {
	t.Helper()
	old := flagBackfillMaxDiskPct
	flagBackfillMaxDiskPct = 1000
	t.Cleanup(func() { flagBackfillMaxDiskPct = old })
}

// TestFlagBackfillPass: a hot partition is filled, state is written, the second round finds no work; pause and old signature behaviour.
func TestFlagBackfillPass(t *testing.T) {
	roomyDisk(t)
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	gm := &GuardiumManager{Repo: &db.ClickHouseRepo{Conn: conn}}
	insertFlagRows(t, conn, ctx, 0)
	if gm.FlagBackfillPass(ctx) != 0 {
		t.Fatal("sütunsuz iş yapıldı")
	}
	if !EnsureFlagColumns(ctx, conn) {
		t.Fatal("ensure")
	}
	flagCapCache.Delete(gm)
	flagBackfillPause = 0
	if n := gm.FlagBackfillPass(ctx); n != 1 {
		t.Fatalf("ilk tur %d bölüm doldurdu, beklenen 1", n)
	}
	var st uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM report_flag_backfill_state WHERE signature = ?", flagSignature()).Scan(&st); err != nil || st != 1 {
		t.Fatalf("durum satırı %d %v", st, err)
	}
	// The stored values are really in the file: there is a column file per part (bin).
	var cols uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM system.parts_columns WHERE database = currentDatabase() AND table = 'global_db_activity_logs' AND active AND column = 'command_class'`).Scan(&cols); err != nil || cols == 0 {
		t.Fatalf("parts_columns: %d %v", cols, err)
	}
	if n := gm.FlagBackfillPass(ctx); n != 0 {
		t.Fatalf("ikinci tur %d bölüm yaptı", n)
	}
	if err := gm.ensureGuardiumObjectLookup(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.ensureGuardiumSentenceLookup(ctx); err != nil {
		t.Fatal(err)
	}
	for col, n := range flagDiffs(t, ctx, gm) {
		if n != 0 {
			t.Errorf("%s: %d satır farklı", col, n)
		}
	}
}

// TestFlagBackfillSkipsColdVolume (F1): the backfill touches only partitions on the hot VOLUME. cold_local is a local disk but on the cold volume;
// looking at the disk type counted it as "hot". When a partition moves to the cold volume it is skipped (its parts and mutations do not change), the hot partition is filled.
func TestFlagBackfillSkipsColdVolume(t *testing.T) {
	roomyDisk(t)
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	gm := &GuardiumManager{Repo: &db.ClickHouseRepo{Conn: conn}}
	var policy string
	if err := conn.QueryRow(ctx, "SELECT storage_policy FROM system.tables WHERE database = currentDatabase() AND name = 'global_db_activity_logs'").Scan(&policy); err != nil {
		t.Fatal(err)
	}
	if policy != "tiered_s3_storage" { // the test database is built with the default policy; switched to the production policy (the default disk is the first disk of the hot volume)
		// The policy cannot be changed in place: the table is rebuilt with the same structure under the production policy (empty table).
		for _, q := range []string{
			"RENAME TABLE global_db_activity_logs TO global_db_activity_logs_default_policy",
			"CREATE TABLE global_db_activity_logs AS global_db_activity_logs_default_policy ENGINE = ReplacingMergeTree(received_at) PARTITION BY toYYYYMM(sql_timestamp) ORDER BY (sql_timestamp, log_id) SETTINGS storage_policy = 'tiered_s3_storage'",
		} {
			if err := conn.Exec(ctx, q); err != nil {
				t.Skipf("tablo üretim depolama ilkesiyle kurulamadı: %v", err)
			}
		}
	}
	hot, err := flagBackfillHotDisks(ctx, conn)
	if err != nil || len(hot) == 0 {
		t.Fatalf("sıcak diskler: %v %v", hot, err)
	}
	ins := func(month int) {
		if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, verb, sql_query, objects, succeeded, error, source)
			VALUES (generateUUIDv4(), now64(3), ?, 'DB_SQL', 'SELECT', 'select 1', 't', 'TRUE', '', 'live')`, time.Date(2026, time.Month(month), 10, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
	ins(9)
	ins(10)
	if !EnsureFlagColumns(ctx, conn) {
		t.Fatal("ensure")
	}
	flagCapCache.Delete(gm)
	if err := conn.Exec(ctx, "ALTER TABLE global_db_activity_logs MOVE PARTITION ID '202609' TO VOLUME 'cold'"); err != nil {
		t.Skipf("bölüm soğuk hacme taşınamadı: %v", err)
	}
	flagBackfillPause = 0
	if n := gm.FlagBackfillPass(ctx); n != 1 {
		t.Fatalf("tur %d bölüm doldurdu, beklenen 1 (yalnız sıcak 202610)", n)
	}
	var coldDone, hotDone uint64
	_ = conn.QueryRow(ctx, "SELECT count() FROM report_flag_backfill_state WHERE partition_id = '202609'").Scan(&coldDone)
	_ = conn.QueryRow(ctx, "SELECT count() FROM report_flag_backfill_state WHERE partition_id = '202610'").Scan(&hotDone)
	if coldDone != 0 || hotDone != 1 {
		t.Errorf("soğuk hacimdeki bölüm doldurulmuş olmamalı: soğuk=%d sıcak=%d", coldDone, hotDone)
	}
	// The flag column must NOT have been written in the cold partition's part (computed at read time); it must have been written in the hot partition's. The mutation
	// version in the part name is not a criterion: for a mutation given to another partition ClickHouse also renames the other parts (with a hard link) without writing data.
	stored := func(partition string) uint64 { // parts_columns lists only the columns the part KEEPS on disk
		var n uint64
		if err := conn.QueryRow(ctx, `SELECT count() FROM system.parts_columns WHERE database = currentDatabase()
			AND table = 'global_db_activity_logs' AND active AND partition_id = ? AND column IN ('has_sql','has_object','is_failed','command_class')`, partition).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := stored("202609"); n != 0 {
		t.Errorf("soğuk hacimdeki bölümün parçasına bayrak sütunu yazılmış (%d sütun)", n)
	}
	if n := stored("202610"); n == 0 {
		t.Error("sıcak bölümde bayrak sütunu yazılmadı")
	}
}

// TestFlagBackfillPauseResumesWithinPoll (F2): a pause does not skip the round; when the flag is lifted the round runs at a short interval without waiting 6 hours.
func TestFlagBackfillPauseResumesWithinPoll(t *testing.T) {
	roomyDisk(t)
	conn := testutil.ClickHouse(t)
	pg := testutil.Postgres(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	gm := &GuardiumManager{Repo: &db.ClickHouseRepo{Conn: conn}}
	gm.SetDB(pg)
	insertFlagRows(t, conn, ctx, 0)
	if !EnsureFlagColumns(ctx, conn) {
		t.Fatal("ensure")
	}
	flagCapCache.Delete(gm)
	oldPause, oldEvery, oldStart, oldPoll := flagBackfillPause, flagBackfillEvery, flagBackfillStartDelay, flagBackfillPausePoll
	flagBackfillPause, flagBackfillEvery, flagBackfillStartDelay, flagBackfillPausePoll = 0, time.Hour, 0, 100*time.Millisecond
	t.Cleanup(func() {
		flagBackfillPause, flagBackfillEvery, flagBackfillStartDelay, flagBackfillPausePoll = oldPause, oldEvery, oldStart, oldPoll
		_, _ = pg.Exec(`DELETE FROM system_settings WHERE key = $1`, flagBackfillSettingPause)
	})
	if _, err := pg.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, 'true'::jsonb) ON CONFLICT (key) DO UPDATE SET value = 'true'::jsonb`, flagBackfillSettingPause); err != nil {
		t.Fatal(err)
	}
	if !gm.flagBackfillPaused(ctx) {
		t.Fatal("duraklatma okunamadı")
	}
	gm.StartFlagBackfill(ctx)
	time.Sleep(600 * time.Millisecond)
	count := func() uint64 {
		var n uint64
		_ = conn.QueryRow(ctx, "SELECT count() FROM report_flag_backfill_state WHERE signature = ?", flagSignature()).Scan(&n)
		return n
	}
	if count() != 0 {
		t.Fatal("duraklatılmışken bölüm dolduruldu")
	}
	if _, err := pg.Exec(`DELETE FROM system_settings WHERE key = $1`, flagBackfillSettingPause); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second) // round interval 1 hour: only the short poll can run this within 10 s
	for time.Now().Before(deadline) && count() == 0 {
		time.Sleep(100 * time.Millisecond)
	}
	if count() != 1 {
		t.Fatal("duraklatma kalkınca tur kısa sürede çalışmadı")
	}
}
