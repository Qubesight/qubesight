// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// E1 (independent verifier, 2026-11-17): in format 110 Central Manager archives errors and violations come only as partition files
// (GDM_EXCEPTION__0.ibd); these must be merged into the main table, and MESSAGE__0 into MESSAGE.
func TestExtraPartitionMembersFoldIntoTheirBaseTable(t *testing.T) {
	cases := map[string]string{
		"GDM_EXCEPTION__0":             "GDM_EXCEPTION",
		"GDM_POLICY_VIOLATIONS_LOG__1": "GDM_POLICY_VIOLATIONS_LOG",
		"GDM_POLICY_VIOLATIONS_LOG_2":  "GDM_POLICY_VIOLATIONS_LOG", // old v11 single-underscore partition
		"MESSAGE__0":                   "MESSAGE",
		"MESSAGE_TEXT__1":              "MESSAGE_TEXT",
	}
	for name, want := range cases {
		if got, ok := extraPartitionMember(name); !ok || got != want {
			t.Errorf("%s: ana tablo %q (%v), beklenen %q", name, got, ok, want)
		}
	}
	for _, name := range []string{
		"GDM_SESSION__0", "GDM_ACCESS_1", // core partitions (importTablespaces takes them)
		"GDM_ACCESS_DIM__0", "GDM_SESSION_MAP__1", // permanent helper tables
		"MESSAGE_1",   // outside GDM a single-underscore number can be a real table name
		"MESSAGE__",   // no number
		"MESSAGE__0a", // not a number
		"GDM_EXCEPTION", "bad`name__0", "__0",
	} {
		if base, ok := extraPartitionMember(name); ok {
			t.Errorf("%s bölüm üyesi sayılmamalı (ana tablo %q)", name, base)
		}
	}

	dir := t.TempDir()
	for _, f := range []string{"GDM_EXCEPTION__1.ibd", "GDM_EXCEPTION__0.ibd", "GDM_POLICY_VIOLATIONS_LOG__0.ibd", "MESSAGE__0.ibd", "MESSAGE.ibd",
		"GDM_SESSION__0.ibd", "GDM_SESSION.ibd", "GUARD_USER_LOGIN.ibd", "GDM_ACCESS_DIM.ibd"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bases, members := extraPartitionPlan(dir)
	if strings.Join(bases, ",") != "GDM_EXCEPTION,GDM_POLICY_VIOLATIONS_LOG,MESSAGE" {
		t.Fatalf("bölümlü ana tablolar: %v", bases)
	}
	if strings.Join(members["GDM_EXCEPTION"], ",") != "GDM_EXCEPTION__0,GDM_EXCEPTION__1" {
		t.Fatalf("üyeler sıralı değil: %v", members["GDM_EXCEPTION"])
	}
	if got := strings.Join(extraArchiveTables(dir), ","); got != "GUARD_USER_LOGIN,MESSAGE" {
		t.Fatalf("ek tablolar (bölüm üyeleri ve çekirdek/yardımcı tablolar hariç): %s", got)
	}
}

func TestIgnoredFlagTextAndSessionEndRefresh(t *testing.T) {
	for in, want := range map[string]string{"": "", " ": "", "0": "No", "1": "Yes", "2": "Yes", "No": "No", "Yes": "Yes"} {
		if got := ignoredFlagText(in); got != want {
			t.Errorf("ignoredFlagText(%q) = %q, beklenen %q", in, got, want)
		}
	}
	const start = "2026-11-16 20:50:00"
	if !sessionEndRefresh(start, "2026-11-16 20:59:59", start, "2026-11-17 01:10:00") {
		t.Error("aynı oturumun sonradan gelen daha geç bitişi yazılmalı")
	}
	if sessionEndRefresh(start, "2026-11-17 01:10:00", start, "2026-11-16 20:59:59") {
		t.Error("daha erken bitiş yazılmamalı")
	}
	if sessionEndRefresh(start, "2026-11-16 20:59:59", "2026-08-04 10:00:00", "2026-11-17 01:10:00") {
		t.Error("başlangıcı farklı (yeniden kullanılmış numara) oturumun bitişi yazılmamalı")
	}
	if sessionEndRefresh("", "2026-11-16 20:59:59", "", "2026-11-17 01:10:00") {
		t.Error("başlangıcı bilinmeyen satır güncellenmemeli")
	}
}

func TestCounterChecksFlagRowsTheArchiveHadButWereNotRead(t *testing.T) {
	got := counterChecks(map[string]uint64{"GDM_EXCEPTION": 77, "GDM_SESSION": 180, "GDM_ACCESS": 0, "MESSAGE": 5},
		map[string]uint64{"GDM_EXCEPTION": 77, "GDM_SESSION": 575, "MESSAGE": 0}, false)
	want := map[string]string{"counter:GDM_EXCEPTION": "ok", "counter:GDM_SESSION": "ok", "counter:MESSAGE": "mismatch"}
	if len(got) != len(want) {
		t.Fatalf("kontrol sayısı %d (sayacı 0 olan tablo atlanmalı): %+v", len(got), got)
	}
	for _, c := range got {
		if want[c.Check] != c.Status {
			t.Errorf("%s: %s, beklenen %s (%+v)", c.Check, c.Status, want[c.Check], c)
		}
		if c.Check == "counter:MESSAGE" && c.Missing != 5 {
			t.Errorf("eksik %d, beklenen 5", c.Missing)
		}
	}
}

// End to end (ClickHouse): E4 error cause, E5 the violation's application user, E6 no unsourced 'No' on a row without a session; D file verification
// catches the missing counter and the record deleted from the report, and the alarm evaluator returns the mismatch.
func TestRestoreMappingFixesAndFileChecksOnClickHouse(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx := context.Background()
	gm := NewGuardiumManager(&db.ClickHouseRepo{Conn: conn})
	ensureRestoreColumnsForTest(t, conn)
	if err := gm.ensureFidelityColumns(ctx); err != nil {
		t.Fatal(err)
	}
	mirrorCols := func(cols ...string) string {
		parts := make([]string, 0, len(cols)+2)
		for _, c := range cols {
			parts = append(parts, "`"+c+"` Nullable(String)")
		}
		parts = append(parts, "_archive_file String", "_version UInt64 DEFAULT 1")
		return strings.Join(parts, ", ")
	}
	for _, ddl := range []string{
		"CREATE TABLE ga_gdm_exception (" + mirrorCols("EXCEPTION_ID", "EXCEPTION_TYPE_ID", "SOURCE_IP", "SOURCE_PORT", "TARGET_IP", "TARGET_PORT", "SESSION_ID", "DB_PROTOCOL",
			"G_ID", "DESCRIPTION", "ERROR_CAUSE", "SQL_STRING", "DB_USER", "APP_USER_NAME", "COUNT", "TIMESTAMP", "ORIGINAL_TIMEZONE", "COLLECTOR_ID") + ") ENGINE = MergeTree ORDER BY _archive_file",
		"CREATE TABLE ga_gdm_session (" + mirrorCols("G_ID", "SESSION_ID", "ACCESS_ID", "SESSION_START", "DB_NAME", "SESSION_END", "CLIENT_PORT", "SERVER_PORT", "IGNORED_FLAG",
			"UID_CHAIN", "PROCESS_ID", "UID_CHAIN_COMPRESSED", "ORIGINAL_TIMEZONE", "SENDER_IP", "COLLECTOR_ID") + ") ENGINE = MergeTree ORDER BY _archive_file",
		"CREATE TABLE ga_gdm_access (" + mirrorCols("ACCESS_ID", "CLIENT_IP", "SERVER_IP", "DB_USER", "OS_USER", "SOURCE_PROGRAM", "SERVICE_NAME", "CLIENT_HOSTNAME",
			"SERVER_HOSTNAME", "SERVER_TYPE", "DB_PROTOCOL", "DB_PROTOCOL_VERSION", "NET_PROTOCOL", "CLIENT_MAC", "ANALYZED_CLIENT_IP") + ") ENGINE = MergeTree ORDER BY _archive_file",
		"CREATE TABLE ga_gdm_policy_violations_log (" + mirrorCols("POLICY_VIOLATION_LOG_ID", "TIMESTAMP", "COLLECTOR_ID", "SESSION_ID", "RULE", "ACCESS_RULE_DESC", "POLICY_DESC",
			"SEVERITY", "VERDICT", "CATEGORY_NAME", "CLASSIFICATION_NAME", "CONSTRUCT_ID", "SQL_STRING", "COUNT", "ORIGINAL_TIMEZONE", "APP_USER_NAME") + ") ENGINE = MergeTree ORDER BY _archive_file",
		"CREATE TABLE ga_gdm_construct (" + mirrorCols("CONSTRUCT_ID", "ORIGINAL_SQL", "FULL_SQL") + ") ENGINE = MergeTree ORDER BY _archive_file",
		"CREATE TABLE ga_gdm_sentence (" + mirrorCols("CONSTRUCT_ID", "DEPTH", "VERB") + ") ENGINE = MergeTree ORDER BY _archive_file",
		"CREATE TABLE ga_gdm_object (" + mirrorCols("CONSTRUCT_ID", "OBJECT_NAME", "OBJECT_TYPE") + ") ENGINE = MergeTree ORDER BY _archive_file",
		"CREATE TABLE ga_agg_export_info (" + mirrorCols("NAME", "VALUE", "DATE_COLUMN_NAME", "IS_SPLIT") + ", RECORDS_INSERTED String) ENGINE = MergeTree ORDER BY _archive_file",
	} {
		if err := conn.Exec(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	const (
		file = "739476-cm1.corp.example-w20240814.050002-d2024-08-13.agg.110.tar.gz.enc"
		env  = "env-test"
	)
	if err := conn.Exec(ctx, `INSERT INTO ga_gdm_exception (EXCEPTION_ID, EXCEPTION_TYPE_ID, SOURCE_IP, SOURCE_PORT, TARGET_IP, TARGET_PORT, SESSION_ID, DB_PROTOCOL,
		G_ID, DESCRIPTION, ERROR_CAUSE, SQL_STRING, DB_USER, APP_USER_NAME, COUNT, TIMESTAMP, ORIGINAL_TIMEZONE, COLLECTOR_ID, _archive_file)
		VALUES ('9101', 'SQL_ERROR', '192.0.2.135', '48936', '192.0.2.243', '1521', '777', 'ORACLE', '1', 'ORA-00942', 'table or view does not exist',
		'SELECT * FROM NON_EXISTENT_TABLE', 'ERP', 'app-x', '1', '2024-08-13 10:00:00', '+03:00', '0', ?)`, file); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `INSERT INTO ga_gdm_policy_violations_log (POLICY_VIOLATION_LOG_ID, TIMESTAMP, COLLECTOR_ID, SESSION_ID, RULE, ACCESS_RULE_DESC, POLICY_DESC,
		SEVERITY, VERDICT, CATEGORY_NAME, CLASSIFICATION_NAME, CONSTRUCT_ID, SQL_STRING, COUNT, ORIGINAL_TIMEZONE, APP_USER_NAME, _archive_file)
		VALUES ('5501', '2024-08-13 10:01:00', '0', '777', '3', 'Alert on DDL', 'ERP Demo Policy', 'HIGH', 'ALERT', '', '', '0', 'DROP TABLE T1', '1', '+03:00', 'app-pv', ?)`, file); err != nil {
		t.Fatal(err)
	}

	v, e, _ := gm.deriveEventsFromMirror(ctx, "cm1.corp.example", file)
	if v != 1 || e != 1 {
		t.Fatalf("türetilen ihlal %d hata %d", v, e)
	}
	var errText, ign string
	if err := conn.QueryRow(ctx, `SELECT error, session_ignored FROM global_db_activity_logs FINAL WHERE request_type = 'EXCEPTION'`).Scan(&errText, &ign); err != nil {
		t.Fatal(err)
	}
	if errText != "SQL_ERROR: ORA-00942 (table or view does not exist)" {
		t.Fatalf("E4: hata metni nedeni taşımıyor: %q", errText)
	}
	if ign != "" {
		t.Fatalf("E6: oturum kaydı olmayan satıra kaynaksız Session Ignored yazıldı: %q", ign)
	}
	var pvApp, pvIgn string
	if err := conn.QueryRow(ctx, `SELECT app_user_name, session_ignored FROM global_db_activity_logs FINAL WHERE request_type = 'POLICY_VIOLATION'`).Scan(&pvApp, &pvIgn); err != nil {
		t.Fatal(err)
	}
	if pvApp != "app-pv" || pvIgn != "" {
		t.Fatalf("E5/E6: ihlal app_user %q ignored %q", pvApp, pvIgn)
	}

	// D: the Guardium counter says 2 for GDM_EXCEPTION, we read 1 (a row in the archive that did not enter the mirror).
	if err := gm.ensureMirrorStatsTable(ctx); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `INSERT INTO ga_agg_export_info (NAME, VALUE, DATE_COLUMN_NAME, IS_SPLIT, RECORDS_INSERTED, _archive_file) VALUES
		('GLOBAL_ID', '1', NULL, NULL, '0', ?), ('GDM_EXCEPTION', '2', 'TIMESTAMP', '0', '2', ?), ('GDM_POLICY_VIOLATIONS_LOG', '1', 'TIMESTAMP', '0', '1', ?)`, file, file, file); err != nil {
		t.Fatal(err)
	}
	// 1 of the 1 physically read row was added to the mirror (loader accounting).
	if err := conn.Exec(ctx, `INSERT INTO guardium_restore_mirror_stats (env_id, file_name, table_name, rows_read, inserted, updated_at) VALUES
		(?, ?, 'GDM_EXCEPTION', 1, 1, now64(3)), (?, ?, 'GDM_POLICY_VIOLATIONS_LOG', 1, 1, now64(3))`, env, file, env, file); err != nil {
		t.Fatal(err)
	}
	status := func(cs []RestoreFileCheck) map[string]RestoreFileCheck {
		m := map[string]RestoreFileCheck{}
		for _, c := range cs {
			m[c.Check] = c
		}
		return m
	}
	got := status(gm.checkRestoredFile(ctx, env, file))
	// The file is a central manager (format 110) archive: Guardium counter is an estimate -> the difference is only a warning; physical rows <-> mirror hold (F8).
	for name, want := range map[string]string{"counter:GDM_EXCEPTION": "warning", "counter:GDM_POLICY_VIOLATIONS_LOG": "ok", "report:EXCEPTION": "ok",
		"report:POLICY_VIOLATION": "ok", "columns:EXCEPTION": "ok", "columns:POLICY_VIOLATION": "ok",
		"physical:GDM_EXCEPTION": "ok", "physical:GDM_POLICY_VIOLATIONS_LOG": "ok", "columns:SQLMETA": "ok"} {
		if got[name].Status != want {
			t.Errorf("%s: %+v, beklenen %s", name, got[name], want)
		}
	}
	if got["counter:GDM_EXCEPTION"].Missing != 1 {
		t.Errorf("sayaç eksiği %d", got["counter:GDM_EXCEPTION"].Missing)
	}
	if _, ok := got["counter:GLOBAL_ID"]; ok {
		t.Error("GLOBAL_ID tablo sayacı değildir")
	}

	// If a violation disappears from the report (and the application user becomes empty) it is caught; the alarm evaluator returns the file.
	if err := conn.Exec(ctx, `ALTER TABLE global_db_activity_logs DELETE WHERE request_type = 'POLICY_VIOLATION' SETTINGS mutations_sync = 2`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs SELECT * REPLACE ('' AS client_port, now64(3) + 1 AS received_at)
		FROM global_db_activity_logs FINAL WHERE request_type = 'EXCEPTION'`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // make the checked_at order (ReplacingMergeTree) deterministic
	got = status(gm.checkRestoredFile(ctx, env, file))
	if got["report:POLICY_VIOLATION"].Status != "mismatch" || got["report:POLICY_VIOLATION"].Missing != 1 {
		t.Errorf("rapordan silinen ihlal yakalanmadı: %+v", got["report:POLICY_VIOLATION"])
	}
	if got["columns:EXCEPTION"].Status != "mismatch" || got["columns:EXCEPTION"].Missing != 1 {
		t.Errorf("raporda boşalan port yakalanmadı: %+v", got["columns:EXCEPTION"])
	}
	saved := status(gm.loadRestoreFileChecks(ctx, env, file))
	if saved["report:POLICY_VIOLATION"].Status != "mismatch" {
		t.Errorf("Restore ekranı son sonucu göstermiyor: %+v", saved["report:POLICY_VIOLATION"])
	}
	e2 := &AlertEngine{gm: gm}
	res, err := evalRestoreMismatch(ctx, e2, 72)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 1 || !strings.Contains(res.Matches[0].Summary, file) {
		t.Fatalf("alarm üretilmedi: %+v", res)
	}
}
