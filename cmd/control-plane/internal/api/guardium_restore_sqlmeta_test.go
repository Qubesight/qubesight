// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// SQL metadata in restore rows (2026-11-17): when the Guardium archive sent GDM_OBJECT/GDM_SENTENCE empty (collector1), the restore
// rows had query_category 0% and objects 7.8%; the live path's parser never ran on restore.

func TestParseRestoreSQLMatchesLiveParser(t *testing.T) {
	pm := parseRestoreSQL("SELECT a.id, b.name FROM orders a JOIN customers b ON a.cid = b.id", "ORACLE")
	if pm.category != "DQL_SELECT" || !reflect.DeepEqual(pm.tables, []string{"orders", "customers"}) {
		t.Fatalf("SELECT: %+v", pm)
	}
	if pm := parseRestoreSQL("DROP TABLE T1", ""); pm.category != "DDL" || !reflect.DeepEqual(pm.tables, []string{"T1"}) {
		t.Fatalf("DDL: %+v", pm)
	}
	if pm := parseRestoreSQL("   ", ""); pm.category != "" || len(pm.tables) != 0 {
		t.Fatalf("boş metin kategori almamalı: %+v", pm)
	}
}

func TestApplyParsedSQLMetaPrefersGuardiumObjects(t *testing.T) {
	pm := parseRestoreSQL("UPDATE accounts SET bal = 1 WHERE id = 2", "")
	// No Guardium object: the parsed table goes to both affected_tables and objects; object_type stays empty.
	c := &IngestRecordCandidate{SQLQuery: "UPDATE accounts SET bal = 1 WHERE id = 2"}
	tables := applyParsedSQLMeta(c, nil, pm)
	if !reflect.DeepEqual(tables, []string{"accounts"}) || c.Objects != "accounts" || c.ObjectType != "" {
		t.Fatalf("Guardium nesnesi yokken: tables=%v objects=%q type=%q", tables, c.Objects, c.ObjectType)
	}
	// Guardium nesnesi var: dokunulmaz.
	c2 := &IngestRecordCandidate{SQLQuery: "UPDATE accounts SET bal = 1", Objects: "SCOTT.ACCOUNTS", ObjectType: "TABLE"}
	tables = applyParsedSQLMeta(c2, []string{"SCOTT.ACCOUNTS"}, pm)
	if !reflect.DeepEqual(tables, []string{"SCOTT.ACCOUNTS"}) || c2.Objects != "SCOTT.ACCOUNTS" || c2.ObjectType != "TABLE" {
		t.Fatalf("Guardium nesnesi ezildi: tables=%v objects=%q", tables, c2.Objects)
	}
}

func TestWithColsReplacesByName(t *testing.T) {
	cols := withCols([]derivedCol{{"objects", "a"}, {"verb", "b"}}, []derivedCol{{"objects", "x"}, {"query_category", "y"}})
	if len(cols) != 3 || cols[0].expr != "x" || cols[2].col != "query_category" {
		t.Fatalf("withCols: %+v", cols)
	}
}

// F8 (docs/testing/2.0.100/guardium-f8-counter.md): Guardium counter estimate in the central manager archive -> warning; the rule is the same in a collector archive.
func TestCounterChecksAggregatorArchiveIsWarningOnly(t *testing.T) {
	agg := "739476-cm1.corp.example-w20240814.050002-d2024-08-13.agg.110.tar.gz.enc"
	col := "740301-collector1.corp.example-w20261117.050002-d2026-11-16.agg.120.tar.gz.enc"
	if !isAggregatorArchive(agg) || isAggregatorArchive(col) {
		t.Fatalf("arşiv türü: agg=%v col=%v", isAggregatorArchive(agg), isAggregatorArchive(col))
	}
	counters := map[string]uint64{"GDM_CONSTRUCT_TEXT": 2404}
	read := map[string]uint64{"GDM_CONSTRUCT_TEXT": 2386}
	if c := counterChecks(counters, read, true); len(c) != 1 || c[0].Status != "warning" || c[0].Missing != 18 {
		t.Fatalf("aggregator: %+v", c)
	}
	if c := counterChecks(counters, read, false); len(c) != 1 || c[0].Status != "mismatch" {
		t.Fatalf("collector: %+v", c)
	}
}

func TestPhysicalChecksUseProofThenAccounting(t *testing.T) {
	got := physicalChecks(map[string]mirrorTableStat{
		"GDM_CONSTRUCT_TEXT":        {read: 2386, inserted: 2386, stored: 2386, digest: "d"},
		"GDM_EXCEPTION":             {read: 10, stored: 9, digest: "d"},      // proof: 1 missing in ClickHouse
		"GDM_POLICY_VIOLATIONS_LOG": {read: 5, inserted: 3, ignored: 2},      // no proof, but it keeps the accounting
		"MESSAGE":                   {read: 4, inserted: 4, errText: "boom"}, // transfer error
		"GDM_SESSION":               {},                                      // no row -> skipped
	})
	want := map[string]string{"physical:GDM_CONSTRUCT_TEXT": "ok", "physical:GDM_EXCEPTION": "mismatch", "physical:GDM_POLICY_VIOLATIONS_LOG": "ok", "physical:MESSAGE": "mismatch"}
	if len(got) != len(want) {
		t.Fatalf("kontrol sayısı %d: %+v", len(got), got)
	}
	for _, c := range got {
		if want[c.Check] != c.Status {
			t.Errorf("%s: %s, beklenen %s (%+v)", c.Check, c.Status, want[c.Check], c)
		}
	}
}

// End to end (ClickHouse): Full SQL (Go path), error and violation (SQL derivation path) rows get the live parser's category/table/column/object
// information; a violation with a Guardium object keeps the Guardium value; the nightly check measures coverage and catches a row whose category became empty.
func TestRestoreSQLMetaOnClickHouse(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx := context.Background()
	gm := NewGuardiumManager(&db.ClickHouseRepo{Conn: conn})
	_ = gm.ensureRestoreTables(ctx)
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
		"CREATE TABLE ga_gdm_policy_violations_log (" + mirrorCols("POLICY_VIOLATION_LOG_ID", "TIMESTAMP", "COLLECTOR_ID", "SESSION_ID", "RULE", "ACCESS_RULE_DESC", "POLICY_DESC",
			"SEVERITY", "VERDICT", "CATEGORY_NAME", "CLASSIFICATION_NAME", "CONSTRUCT_ID", "SQL_STRING", "COUNT", "ORIGINAL_TIMEZONE", "APP_USER_NAME") + ") ENGINE = MergeTree ORDER BY _archive_file",
		"CREATE TABLE ga_gdm_construct (" + mirrorCols("CONSTRUCT_ID", "ORIGINAL_SQL", "FULL_SQL") + ") ENGINE = MergeTree ORDER BY _archive_file",
		"CREATE TABLE ga_gdm_sentence (" + mirrorCols("CONSTRUCT_ID", "DEPTH", "VERB") + ") ENGINE = MergeTree ORDER BY _archive_file",
		"CREATE TABLE ga_gdm_object (" + mirrorCols("CONSTRUCT_ID", "OBJECT_NAME", "OBJECT_TYPE") + ") ENGINE = MergeTree ORDER BY _archive_file",
	} {
		if err := conn.Exec(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	const file = "740301-collector1.corp.example-w20261117.050002-d2026-11-16.agg.120.tar.gz.enc"
	if err := conn.Exec(ctx, `INSERT INTO ga_gdm_exception (EXCEPTION_ID, EXCEPTION_TYPE_ID, SOURCE_IP, SOURCE_PORT, TARGET_IP, TARGET_PORT, SESSION_ID, DB_PROTOCOL,
		G_ID, DESCRIPTION, SQL_STRING, DB_USER, COUNT, TIMESTAMP, ORIGINAL_TIMEZONE, COLLECTOR_ID, _archive_file) VALUES
		('9101', 'SQL_ERROR', '192.0.2.135', '48936', '192.0.2.243', '1521', '741384000000173481', 'ORACLE', '1', 'ORA-00942',
		 'SELECT * FROM NON_EXISTENT_TABLE', 'ERP', '1', '2026-11-16 20:59:36', '+03:00', '0', ?),
		('9102', 'SQL_ERROR', '192.0.2.135', '48936', '192.0.2.243', '1521', '741384000000173481', 'ORACLE', '1', 'ORA-00942',
		 'SELECT * FROM NON_EXISTENT_TABLE', 'ERP', '1', '2026-11-16 20:59:37', '+03:00', '0', ?)`, file, file); err != nil {
		t.Fatal(err)
	}
	// Two violations: one without a Guardium object (parser), one with a Guardium object (CONSTRUCT 'c1' -> SCOTT.EMP / TABLE; the Guardium value must be preserved).
	if err := conn.Exec(ctx, `INSERT INTO ga_gdm_policy_violations_log (POLICY_VIOLATION_LOG_ID, TIMESTAMP, COLLECTOR_ID, SESSION_ID, RULE, ACCESS_RULE_DESC, POLICY_DESC,
		SEVERITY, VERDICT, CONSTRUCT_ID, SQL_STRING, COUNT, ORIGINAL_TIMEZONE, _archive_file) VALUES
		('5501', '2026-11-16 10:01:00', '0', '777', '3', 'Alert on DDL', 'ERP Demo Policy', 'HIGH', 'ALERT', '0', 'DROP TABLE T1', '1', '+03:00', ?),
		('5502', '2026-11-16 10:02:00', '0', '777', '3', 'Log', 'ERP Demo Policy', 'INFO', 'LOG', 'c1', 'UPDATE emp e SET sal = 1', '1', '+03:00', ?)`, file, file); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `INSERT INTO ga_gdm_construct (CONSTRUCT_ID, ORIGINAL_SQL, _archive_file) VALUES ('c1', 'UPDATE emp e SET sal = ?', ?)`, file); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `INSERT INTO ga_gdm_sentence (CONSTRUCT_ID, DEPTH, VERB, _archive_file) VALUES ('c1', '0', 'update', ?)`, file); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `INSERT INTO ga_gdm_object (CONSTRUCT_ID, OBJECT_NAME, OBJECT_TYPE, _archive_file) VALUES ('c1', 'SCOTT.EMP', 'TABLE', ?)`, file); err != nil {
		t.Fatal(err)
	}
	if v, e, _ := gm.deriveEventsFromMirror(ctx, "collector1.corp.example", file); v != 2 || e != 2 {
		t.Fatalf("türetilen ihlal %d hata %d", v, e)
	}

	// Full SQL row (Go bulk write path): no Guardium object.
	logID := "aaaabbbb-0000-4000-8000-000000000001"
	cands := []IngestRecordCandidate{{
		LogID: logID, Hash: logID, Source: "restore:collector1.corp.example", ClientIP: "192.0.2.135", ServerIP: "192.0.2.243",
		SQLTimestamp: time.Date(2026, 11, 16, 20, 59, 35, 0, time.UTC), SQLQuery: "select USER from DUAL", SessionID: "741384000000173481",
		RequestType: "DB_SQL", SourceFile: file,
	}, {
		LogID: "aaaabbbb-0000-4000-8000-000000000002", Hash: "aaaabbbb-0000-4000-8000-000000000002", Source: "restore:collector1.corp.example",
		ClientIP: "192.0.2.135", ServerIP: "192.0.2.243", SQLTimestamp: time.Date(2026, 11, 16, 20, 59, 36, 0, time.UTC),
		SQLQuery: "SELECT o.id, c.name FROM orders o JOIN customers c ON o.cid = c.id", SessionID: "741384000000173481", RequestType: "DB_SQL", SourceFile: file,
	}}
	var ign []IgnoredRecordSample
	if _, _, err := gm.flushCandidateBatch(ctx, "192.0.2.243", "restore:collector1.corp.example", cands, []string{cands[0].LogID, cands[1].LogID}, &ign); err != nil {
		t.Fatal(err)
	}

	type row struct {
		cat, objects, otype string
		tables, cols        []string
	}
	get := func(where string, args ...any) row {
		t.Helper()
		var r row
		if err := conn.QueryRow(ctx, "SELECT query_category, objects, object_type, affected_tables, affected_columns FROM global_db_activity_logs FINAL WHERE "+where, args...).
			Scan(&r.cat, &r.objects, &r.otype, &r.tables, &r.cols); err != nil {
			t.Fatalf("%s: %v", where, err)
		}
		return r
	}
	if r := get("request_type = 'EXCEPTION' ORDER BY sql_timestamp LIMIT 1"); r.cat != "DQL_SELECT" ||
		!reflect.DeepEqual(r.tables, []string{"NON_EXISTENT_TABLE"}) || r.objects != "NON_EXISTENT_TABLE" || !reflect.DeepEqual(r.cols, []string{"*"}) {
		t.Errorf("hata satırı: %+v", r)
	}
	if r := get("request_type = 'POLICY_VIOLATION' AND violation_id = '5501'"); r.cat != "DDL" || !reflect.DeepEqual(r.tables, []string{"T1"}) || r.objects != "T1" {
		t.Errorf("ihlal (Guardium nesnesiz): %+v", r)
	}
	if r := get("request_type = 'POLICY_VIOLATION' AND violation_id = '5502'"); r.cat != "DML_MODIFY" || !reflect.DeepEqual(r.tables, []string{"SCOTT.EMP"}) ||
		r.objects != "SCOTT.EMP" || r.otype != "TABLE" {
		t.Errorf("ihlal (Guardium nesneli) Guardium değerini korumalı: %+v", r)
	}
	if r := get("log_id = ?", logID); r.cat != "DQL_SELECT" || r.objects != "dual" || !reflect.DeepEqual(r.tables, []string{"dual"}) {
		// Same as the live path's parser: DUAL counts as an object (Guardium also keeps DUAL in GDM_OBJECT).
		t.Errorf("Full SQL (DUAL): %+v", r)
	}
	if r := get("log_id = ?", cands[1].LogID); r.cat != "DQL_SELECT" || !reflect.DeepEqual(r.tables, []string{"orders", "customers"}) || r.objects != "orders,customers" {
		t.Errorf("Full SQL (JOIN): %+v", r)
	}

	// Guardium's own audit record (GUARDIUM_ACTIVITY): its text is not database SQL, it is not parsed; it does not enter the coverage measure.
	if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, sql_timestamp, received_at, source, source_file, request_type, sql_query)
		VALUES (generateUUIDv4(), '2026-11-16 10:00:00', now64(3), 'restore:collector1.corp.example', ?, 'GUARDIUM_ACTIVITY', 'grdapi list_policy')`, file); err != nil {
		t.Fatal(err)
	}
	// Nightly check: all filled -> ok; if a row's category becomes empty it is caught.
	if c := gm.sqlMetaCoverageCheck(ctx, file); c.Status != "ok" || c.Expected != 6 || c.Found != 6 {
		t.Fatalf("SQLMETA kapsamı: %+v", c)
	}
	if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs SELECT * REPLACE ('' AS query_category, now64(3) + 1 AS received_at)
		FROM global_db_activity_logs FINAL WHERE log_id = ?`, cands[1].LogID); err != nil {
		t.Fatal(err)
	}
	if c := gm.sqlMetaCoverageCheck(ctx, file); c.Status != "mismatch" || c.Missing != 1 {
		t.Fatalf("kategorisi boşalan satır yakalanmadı: %+v", c)
	}
}
