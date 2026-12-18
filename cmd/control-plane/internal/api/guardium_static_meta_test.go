// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// Guardium turns ORIGINAL_SQL literals into "?"; the raw Full SQL must come down to the same key, a different table/identifier must not.
func TestGuardiumSQLKeyMatchesGuardiumOriginalSQL(t *testing.T) {
	same := [][2]string{
		{"ALTER SESSION SET TIME_ZONE = 'Europe/Istanbul'", "ALTER SESSION SET TIME_ZONE = ?"},
		{"select * from t1 where id = 42 and name='O''Brien';", "SELECT * FROM t1 WHERE id = ? AND name=?"},
		{"select length(LPAD('test',4001)) from dual", "select length(LPAD(?,?)) from dual"},
		{"SELECT a,\n   b\tFROM  x WHERE v = 3.14", "SELECT a, b FROM x WHERE v = ?"},
		{"select sql_id from v$sql where sql_text = 'x'", "select sql_id from v$sql where sql_text = ?"},
	}
	for _, p := range same {
		if a, b := guardiumSQLKey(p[0]), guardiumSQLKey(p[1]); a != b {
			t.Fatalf("aynı anahtar beklenirdi:\n %q → %q\n %q → %q", p[0], a, p[1], b)
		}
	}
	diff := [][2]string{
		{"select * from t1", "select * from t2"},
		{"select col1 from x", "select col2 from x"},
		{"delete from x where a = 1", "select * from x where a = 1"},
	}
	for _, p := range diff {
		if guardiumSQLKey(p[0]) == guardiumSQLKey(p[1]) {
			t.Fatalf("farklı anahtar beklenirdi: %q / %q → %q", p[0], p[1], guardiumSQLKey(p[0]))
		}
	}
	if got := guardiumSQLKey("select * from t1"); !strings.Contains(got, "T1") {
		t.Fatalf("tanımlayıcıdaki rakam sabit sayılmamalı: %q", got)
	}
	idx := map[string]string{guardiumSQLKey("ALTER SESSION SET TIME_ZONE = ?"): "cid-1"}
	if matchConstructBySQL(idx, "alter session set time_zone = 'UTC'") != "cid-1" || matchConstructBySQL(idx, "select 1 from dual") != "" ||
		matchConstructBySQL(nil, "x") != "" {
		t.Fatal("matchConstructBySQL")
	}
}

func TestMonthStartCompanions(t *testing.T) {
	d := func(s string) time.Time { v, _ := time.Parse("2006-01-02", s); return v }
	f := func(name, dev, day string) GuardiumRestoreFile {
		return GuardiumRestoreFile{EnvID: "e", FileName: name, Device: dev, DataDate: d(day)}
	}
	known := map[string]restoreFileState{}
	put := func(file GuardiumRestoreFile, status string) {
		known[file.FileName] = restoreFileState{file: file, status: status}
	}
	put(f("a-1101", "col1", "2026-11-01"), "available")
	put(f("a-1116", "col1", "2026-11-16"), "available")
	put(f("a-1201", "col1", "2026-12-01"), "discovered")
	put(f("b-1101", "col2", "2026-11-01"), "available") // another device
	put(f("a-1001", "col1", "2026-10-01"), "done")      // already restored
	put(f("a-1015", "col1", "2026-10-15"), "available")
	put(f("a-1101b", "col1", "2026-11-01"), "restoring") // a running file is not added

	got := monthStartCompanions([]GuardiumRestoreFile{known["a-1116"].file}, known)
	names := []string{}
	for _, g := range got {
		names = append(names, g.FileName)
	}
	if strings.Join(names, ",") != "a-1101,a-1201" {
		t.Fatalf("eşlikçiler: %v (beklenen a-1101,a-1201)", names)
	}
	// Mid-October: October 1 is 'done' (not added), November 1 is added.
	got = monthStartCompanions([]GuardiumRestoreFile{known["a-1015"].file}, known)
	if len(got) != 1 || got[0].FileName != "a-1101" {
		t.Fatalf("Ekim ortası eşlikçileri: %v", got)
	}
	// If the 1st of the month is selected, no companion is looked up; a file already in the selection is not added again.
	if got = monthStartCompanions([]GuardiumRestoreFile{known["a-1101"].file}, known); len(got) != 0 {
		t.Fatalf("ay başı seçiminde eşlikçi: %v", got)
	}
	if got = monthStartCompanions([]GuardiumRestoreFile{known["a-1116"].file, known["a-1101"].file}, known); len(got) != 1 || got[0].FileName != "a-1201" {
		t.Fatalf("seçimdeki ay başı yeniden eklendi: %v", got)
	}
}

// A row that is resolved (meta_resolved = 1) but has an empty stored object/verb must fall back to the cumulative mapping in the query (the month-start archive arrives later).
func TestResolvedExpressionsFallBackWhenStoredValueEmpty(t *testing.T) {
	saved := []string{guardiumEffectiveVerbExpr, guardiumEffectiveObjectsExpr, guardiumEffectiveTablesExpr, guardiumEffectiveObjectTypesExpr}
	t.Cleanup(func() {
		guardiumEffectiveVerbExpr, guardiumEffectiveObjectsExpr, guardiumEffectiveTablesExpr, guardiumEffectiveObjectTypesExpr = saved[0], saved[1], saved[2], saved[3]
	})
	enableResolvedMetadataExpressions()
	for _, c := range []struct{ expr, cond string }{
		{guardiumEffectiveObjectsExpr, "objects != ''"},
		{guardiumEffectiveVerbExpr, "toString(verb) != ''"},
		{guardiumEffectiveTablesExpr, "notEmpty(affected_tables)"},
		{guardiumEffectiveObjectTypesExpr, "object_type != ''"},
	} {
		if !strings.Contains(c.expr, "meta_resolved = 1 AND "+c.cond) || !strings.Contains(c.expr, "joinGet") {
			t.Fatalf("boş saklı değerde eşlemeye düşmüyor: %s", c.expr)
		}
	}
	if r := restoreJoinRisk(); !strings.Contains(r, "objects = ''") {
		t.Fatalf("ön süzgeç boş nesneli çözülmüş satırı dışarıda bırakıyor: %s", r)
	}
}

// The Go key and the ClickHouse expression must give the same result (the mapping is built on both sides: restore in Go, re-resolution in CH).
func TestGuardiumSQLKeyGoEqualsClickHouse(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx := context.Background()
	samples := []string{
		"ALTER SESSION SET NLS_TIMESTAMP_FORMAT = 'YYYY-MM-DD HH24:MI:SS.FF'  NLS_TIMESTAMP_TZ_FORMAT = 'YYYY-MM-DD HH24:MI:SS.FF TZH:TZM'",
		"select * from t1 where id = 42 and name='O''Brien';  ",
		"SELECT\ndtb.name AS [Name],\nCAST(0 AS bit) AS [IsFabricDatabase]\nFROM master.sys.databases dtb",
		"BEGIN DBMS_SESSION.SET_IDENTIFIER ('com.ibm.guardium.jdbc.oracle.base.ah'); END;",
		"select ğüşıöç from tablo where x = 'İstanbul'",
	}
	for _, s := range samples {
		var ch string
		if err := conn.QueryRow(ctx, "SELECT "+guardiumSQLKeyExpr("?"), s).Scan(&ch); err != nil {
			t.Fatal(err)
		}
		if g := guardiumSQLKey(s); g != ch {
			t.Fatalf("Go ve ClickHouse anahtarı farklı:\n sql %q\n go  %q\n ch  %q", s, g, ch)
		}
	}
}

// Re-resolution: (a) a Full SQL without an execution is mapped to a construct, the object/verb come from Guardium; (b) a row that is resolved but has an empty object is filled by the month
// start mapping; (c) an ambiguous key (two constructs) and an unrelated row do not change; all columns and log_id are preserved.
func TestReresolveRestoreMetadataOnClickHouse(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx := context.Background()
	gm := NewGuardiumManager(&db.ClickHouseRepo{Conn: conn})
	_ = gm.ensureRestoreTables(ctx)
	ensureRestoreColumnsForTest(t, conn)
	if err := gm.ensureFidelityColumns(ctx); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `CREATE TABLE ga_gdm_construct (CONSTRUCT_ID String, ORIGINAL_SQL Nullable(String), _archive_file LowCardinality(String),
		_version UInt64 DEFAULT 1) ENGINE = MergeTree ORDER BY CONSTRUCT_ID`); err != nil {
		t.Fatal(err)
	}
	const dev = "collector1.corp.example"
	const file = "740301-collector1.corp.example-w20261117.050002-d2026-11-16.agg.120.tar.gz.enc"
	for _, c := range [][2]string{
		{"cid-tz", "ALTER SESSION SET TIME_ZONE = ?"},
		{"cid-emp", "SELECT * FROM HR.EMPLOYEES WHERE ID = ?"},
		{"cid-amb1", "SELECT * FROM AMB WHERE A = ?"},
		{"cid-amb2", "SELECT * FROM AMB WHERE A = ?"}, // same key -> ambiguous, not mapped
	} {
		if err := conn.Exec(ctx, "INSERT INTO ga_gdm_construct (CONSTRUCT_ID, ORIGINAL_SQL, _archive_file) VALUES (?, ?, ?)", c[0], c[1], file); err != nil {
			t.Fatal(err)
		}
	}
	// Another device's construct must not enter the mapping.
	if err := conn.Exec(ctx, "INSERT INTO ga_gdm_construct (CONSTRUCT_ID, ORIGINAL_SQL, _archive_file) VALUES ('cid-other', 'SELECT * FROM OTHER WHERE X = ?', '740302-col2.corp.example-w20261117.050002-d2026-11-16.agg.120.tar.gz.enc')"); err != nil {
		t.Fatal(err)
	}
	if err := gm.ensureGuardiumObjectLookup(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.ensureGuardiumSentenceLookup(ctx); err != nil {
		t.Fatal(err)
	}
	for _, o := range []struct {
		cid   string
		names []string
		types []string
	}{
		{"cid-emp", []string{"HR.EMPLOYEES"}, []string{"TABLE"}},
		{"cid-late", []string{"SALES.ORDERS"}, []string{"TABLE"}}, // an object that arrives later from the month-start archive
	} {
		if err := conn.Exec(ctx, "INSERT INTO guardium_object_lookup (device, construct_id, object_names, object_types, table_names) VALUES (?, ?, ?, ?, ?)",
			dev, o.cid, o.names, o.types, o.names); err != nil {
			t.Fatal(err)
		}
		if err := conn.Exec(ctx, "INSERT INTO guardium_object_join VALUES (?, ?, ?, ?, ?)", dev, o.cid, o.names, o.types, o.names); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Exec(ctx, "INSERT INTO guardium_sentence_global_join VALUES ('cid-emp', 'SELECT'), ('cid-tz', 'ALTER SESSION')"); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 16, 20, 59, 35, 0, time.UTC)
	recv := time.Now().Add(-time.Hour)
	const (
		rowMatch = "00000000-0000-0000-0000-0000000b0001" // no execution, will be mapped (emp)
		rowLate  = "00000000-0000-0000-0000-0000000b0002" // construct exists, object empty (month start)
		rowAmb   = "00000000-0000-0000-0000-0000000b0003" // belirsiz anahtar
		rowSame  = "00000000-0000-0000-0000-0000000b0004" // already correct
		rowTZ    = "00000000-0000-0000-0000-0000000b0005" // no execution, construct without an object (verb only)
	)
	ins := func(id, cid, sqlText, objects, verb string, tables []string) {
		t.Helper()
		if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, log_source, source, sql_timestamp, session_id, client_ip, server_ip,
			db_user, sql_query, request_type, construct_id, objects, verb, rule_id, error, affected_tables, meta_resolved)
			VALUES (?, ?, 'guardium:collector1.corp.example', 'restore:collector1.corp.example', ?, '7413', '10.0.0.1', '10.0.0.2', 'ERP', ?, 'DB_SQL', ?, ?, ?, 'R-9', 'keep', ?, 1)`,
			id, recv, at, sqlText, cid, objects, verb, tables); err != nil {
			t.Fatal(err)
		}
	}
	ins(rowMatch, "", "select * from hr.employees where id = 7", "HR.EMPLOYEES_PARSED", "SELECT", []string{"HR.EMPLOYEES"})
	ins(rowLate, "cid-late", "select * from sales.orders", "", "SELECT", []string{})
	ins(rowAmb, "", "select * from amb where a = 1", "AMB", "SELECT", []string{"AMB"})
	ins(rowSame, "cid-emp", "select * from hr.employees where id = 9", "HR.EMPLOYEES", "SELECT", []string{"HR.EMPLOYEES"})
	ins(rowTZ, "", "ALTER SESSION SET TIME_ZONE = 'Europe/Istanbul'", "", "ALTER", []string{})

	dry, err := gm.reresolveRestoreMetadata(ctx, dev, "", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if dry.Rows != 3 || dry.Matched != 2 || dry.Objects != 2 || dry.Verbs != 1 {
		t.Fatalf("kuru koşu: %+v (beklenen 3 satır, 2 eşleme, 2 nesne, 1 fiil)", dry)
	}
	var before uint64
	_ = conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs").Scan(&before)
	if before != 5 {
		t.Fatalf("kuru koşu yazdı: %d sürüm", before)
	}
	st, err := gm.reresolveRestoreMetadata(ctx, dev, "", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if st.Rows != 3 {
		t.Fatalf("yazılan: %+v", st)
	}
	type row struct{ cid, objects, otype, verb, origin, rule, errText, tables string }
	read := func(id string) row {
		t.Helper()
		var r row
		if err := conn.QueryRow(ctx, `SELECT construct_id, objects, object_type, toString(verb), toString(field_origin), rule_id, error, arrayStringConcat(affected_tables, '|')
			FROM global_db_activity_logs FINAL WHERE log_id = toUUID(?)`, id).Scan(&r.cid, &r.objects, &r.otype, &r.verb, &r.origin, &r.rule, &r.errText, &r.tables); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := read(rowMatch); r.cid != "cid-emp" || r.objects != "HR.EMPLOYEES" || r.otype != "TABLE" || r.tables != "HR.EMPLOYEES" ||
		r.origin != "sqlmatch:construct_id" || r.rule != "R-9" || r.errText != "keep" {
		t.Fatalf("eşlenen satır: %+v", r)
	}
	if r := read(rowLate); r.objects != "SALES.ORDERS" || r.tables != "SALES.ORDERS" || r.origin != "" || r.rule != "R-9" {
		t.Fatalf("ay başı nesnesi: %+v", r)
	}
	if r := read(rowTZ); r.cid != "cid-tz" || r.verb != "ALTER SESSION" || r.objects != "" || r.origin != "sqlmatch:construct_id" {
		t.Fatalf("nesnesiz construct: %+v", r)
	}
	if r := read(rowAmb); r.cid != "" || r.objects != "AMB" || r.origin != "" {
		t.Fatalf("belirsiz anahtar eşlendi: %+v", r)
	}
	var distinct uint64
	if err := conn.QueryRow(ctx, "SELECT uniqExact(log_id) FROM global_db_activity_logs").Scan(&distinct); err != nil || distinct != 5 {
		t.Fatalf("satır kimlikleri değişti: %d %v", distinct, err)
	}
	// The second round must write nothing.
	var versions uint64
	_ = conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs").Scan(&versions)
	if again, err := gm.reresolveRestoreMetadata(ctx, dev, "", false, 0); err != nil || again.Rows != 0 {
		t.Fatalf("ikinci tur: %+v %v", again, err)
	}
	var after uint64
	_ = conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs").Scan(&after)
	if after != versions {
		t.Fatal("ikinci tur yeni sürüm yazdı")
	}
	// The key mapping on the restore path must give the same (Go) result.
	idx := gm.loadConstructKeyIndex(ctx, dev)
	if idx[guardiumSQLKey("select * from hr.employees where id = 1")] != "cid-emp" || idx[guardiumSQLKey("select * from amb where a = 2")] != "" ||
		idx[guardiumSQLKey("select * from other where x = 1")] != "" {
		t.Fatalf("restore anahtar eşlemesi: %v", idx)
	}
	// Restore bulk write path: the origin of the mapped construct (field_origin) is written, the object/verb are resolved from the mapping.
	newID := "00000000-0000-0000-0000-0000000b0099"
	cid := matchConstructBySQL(idx, "select * from hr.employees where id = 11")
	cands := []IngestRecordCandidate{{
		LogID: newID, Hash: newID, Source: "restore:" + dev, ClientIP: "10.0.0.1", ServerIP: "10.0.0.2", SQLTimestamp: at.Add(time.Second),
		SQLQuery: "select * from hr.employees where id = 11", SessionID: "7413", RequestType: "DB_SQL", ConstructID: cid,
		FieldOrigin: mergeFieldOrigin("", "sqlmatch", []string{"construct_id"}),
	}}
	var ign []IgnoredRecordSample
	if _, _, err := gm.flushCandidateBatch(ctx, "10.0.0.2", "restore:"+dev, cands, []string{newID}, &ign); err != nil {
		t.Fatal(err)
	}
	if r := read(newID); r.cid != "cid-emp" || r.objects != "HR.EMPLOYEES" || r.verb != "SELECT" || r.origin != "sqlmatch:construct_id" || r.tables != "HR.EMPLOYEES" {
		t.Fatalf("restore yazımı: %+v", r)
	}
}
