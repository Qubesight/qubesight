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

// Lab 2026-11-17: in the collector1 archive GDM_SESSION/GDM_ACCESS are empty; the error record of the same session (GDM_EXCEPTION) carries the client/server port and
// the server type (DB_PROTOCOL). Client Port, Server Port and Server Type stayed empty in the report row.
func TestExceptionInsertSQLMapsOwnConnectionFields(t *testing.T) {
	for _, hasCtx := range []bool{false, true} {
		q := exceptionInsertSQL("collector1.corp.example", "740301-x.tar.gz.enc", hasCtx)
		for _, want := range []string{"e.SOURCE_PORT", "e.TARGET_PORT", "e.DB_PROTOCOL", "e.APP_USER_NAME", "e.SOURCE_IP", "e.TARGET_IP"} {
			if !strings.Contains(q, want) {
				t.Fatalf("hasCtx=%v: %s eşlenmiyor:\n%s", hasCtx, want, q)
			}
		}
		if hasCtx != strings.Contains(q, "ga_session_ctx") {
			t.Fatalf("hasCtx=%v: oturum bağlamı birleşimi yanlış", hasCtx)
		}
	}
}

func TestExcSessionFactsWindowCollectorAndFill(t *testing.T) {
	at := time.Date(2026, 11, 16, 20, 59, 36, 0, time.UTC)
	x := &excSessionFacts{clientIP: "192.0.2.135", serverIP: "192.0.2.243", clientPort: "48936", serverPort: "1521", serverType: "ORACLE", dbUser: "ERP",
		collector: "0", first: at, last: at}
	if !x.matches(at.Add(-time.Second), "") || !x.matches(at.Add(23*time.Hour), "0") {
		t.Fatal("aynı oturumun yakın olayı eşleşmedi")
	}
	if x.matches(at.Add(25*time.Hour), "") {
		t.Fatal("pencere dışındaki olay eşleşti (oturum numarası tek başına kimlik değildir)")
	}
	if x.matches(at, "7") {
		t.Fatal("başka collector'ın olayı eşleşti")
	}
	amb := *x
	amb.ambiguous = true
	if amb.matches(at, "") {
		t.Fatal("belirsiz (çok collector'lı) oturum kullanıldı")
	}
	cip, sip, cp, sp, st, usr, app := "10.0.0.1", "", "", "9999", "", "", ""
	x.fill(&cip, &sip, &cp, &sp, &st, &usr, &app)
	if cip != "10.0.0.1" || sp != "9999" {
		t.Fatal("dolu alanın üzerine yazıldı")
	}
	if sip != "192.0.2.243" || cp != "48936" || st != "ORACLE" || usr != "ERP" {
		t.Fatalf("boş alanlar dolmadı: %q %q %q %q", sip, cp, st, usr)
	}
}

// End to end (ClickHouse): the error event is derived with its own fields; the Full SQL row of the same session (no session record) is completed
// from the error record, log_id is preserved, the row outside the window is untouched, the second round rewrites no row; the old (incomplete) error row
// is fixed in place with repairRestoreExceptionFields.
func TestRestoreSessionFieldsFromExceptionsOnClickHouse(t *testing.T) {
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
			"G_ID", "DESCRIPTION", "SQL_STRING", "DB_USER", "APP_USER_NAME", "COUNT", "TIMESTAMP", "ORIGINAL_TIMEZONE", "COLLECTOR_ID") + ") ENGINE = MergeTree ORDER BY _archive_file",
		"CREATE TABLE ga_gdm_session (" + mirrorCols("G_ID", "SESSION_ID", "ACCESS_ID", "SESSION_START", "DB_NAME", "SESSION_END", "CLIENT_PORT", "SERVER_PORT", "IGNORED_FLAG",
			"UID_CHAIN", "PROCESS_ID", "UID_CHAIN_COMPRESSED", "ORIGINAL_TIMEZONE", "SENDER_IP", "COLLECTOR_ID") + ") ENGINE = MergeTree ORDER BY _archive_file",
		"CREATE TABLE ga_gdm_access (" + mirrorCols("ACCESS_ID", "CLIENT_IP", "SERVER_IP", "DB_USER", "OS_USER", "SOURCE_PROGRAM", "SERVICE_NAME", "CLIENT_HOSTNAME",
			"SERVER_HOSTNAME", "SERVER_TYPE", "DB_PROTOCOL", "DB_PROTOCOL_VERSION", "NET_PROTOCOL", "CLIENT_MAC", "ANALYZED_CLIENT_IP") + ") ENGINE = MergeTree ORDER BY _archive_file",
	} {
		if err := conn.Exec(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	const (
		file = "740301-collector1.corp.example-w20261117.050002-d2026-11-16.agg.120.tar.gz.enc"
		sid  = "741384000000173481"
	)
	if err := conn.Exec(ctx, `INSERT INTO ga_gdm_exception (EXCEPTION_ID, EXCEPTION_TYPE_ID, SOURCE_IP, SOURCE_PORT, TARGET_IP, TARGET_PORT, SESSION_ID, DB_PROTOCOL,
		G_ID, DESCRIPTION, SQL_STRING, DB_USER, APP_USER_NAME, COUNT, TIMESTAMP, ORIGINAL_TIMEZONE, COLLECTOR_ID, _archive_file)
		VALUES ('9001', 'SQL_ERROR', '192.0.2.135', '48936', '192.0.2.243', '1521', ?, 'ORACLE', '1020741384', 'ORA-00942',
		'SELECT * FROM NON_EXISTENT_TABLE', 'ERP', 'com.ibm.guardium.jdbc.oracle.base.ah', '1', '2026-11-16 20:59:36', '+03:00', '0', ?)`, sid, file); err != nil {
		t.Fatal(err)
	}

	// 1) The error event is derived: with its own port and server type fields.
	_, exc, _ := gm.deriveEventsFromMirror(ctx, "collector1.corp.example", file)
	if exc != 1 {
		t.Fatalf("hata olayı türetilmedi: %d", exc)
	}
	var cp, sp, st, app, cip string
	if err := conn.QueryRow(ctx, `SELECT client_port, server_port, server_type, app_user_name, client_ip FROM global_db_activity_logs FINAL WHERE request_type = 'EXCEPTION'`).Scan(&cp, &sp, &st, &app, &cip); err != nil {
		t.Fatal(err)
	}
	if cp != "48936" || sp != "1521" || st != "ORACLE" || app == "" || cip != "192.0.2.135" {
		t.Fatalf("hata olayı alanları: port %q/%q tür %q app %q ip %q", cp, sp, st, app, cip)
	}

	// 2) Full SQL rows of the same session: one at the moment of the event (must be completed), one 3 days later (session number reused: must not be touched).
	at := time.Date(2026, 11, 16, 20, 59, 36, 0, time.UTC)
	recv := time.Date(2026, 11, 17, 4, 0, 0, 0, time.UTC)
	const near, far = "00000000-0000-0000-0000-00000000c001", "00000000-0000-0000-0000-00000000c002"
	for _, r := range []struct {
		id string
		ts time.Time
	}{{near, at.Add(-2 * time.Second)}, {far, at.Add(72 * time.Hour)}} {
		if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, log_source, source, source_file, sql_timestamp, session_id, client_ip, server_ip, db_user,
			sql_query, request_type, collector_id, objects, affected_tables, query_category, affected_columns) VALUES (?, ?, 'guardium:collector1.corp.example', 'restore:collector1.corp.example', ?, ?, ?, '192.0.2.135', '192.0.2.243', 'ERP',
			'select USER from DUAL', 'DB_SQL', '0', 'dual', ['dual'], 'DQL_SELECT', ['USER'])`, r.id, recv, file, r.ts, sid); err != nil {
			t.Fatal(err)
		}
	}
	fixed, err := gm.backfillEnrichment(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if fixed != 1 {
		t.Fatalf("tamamlanan Full SQL satırı: %d, beklenen 1", fixed)
	}
	read := func(id string) (string, string, string, string) {
		var a, b, c, d string
		if err := conn.QueryRow(ctx, `SELECT client_port, server_port, server_type, app_user_name FROM global_db_activity_logs FINAL WHERE log_id = toUUID(?)`, id).Scan(&a, &b, &c, &d); err != nil {
			t.Fatal(err)
		}
		return a, b, c, d
	}
	if a, b, c, d := read(near); a != "48936" || b != "1521" || c != "ORACLE" || d == "" {
		t.Fatalf("yakın satır tamamlanmadı: %q %q %q %q", a, b, c, d)
	}
	// The rewrite preserves the SQL metadata (it used to be absent from the INSERT list: affected_tables/query_category/affected_columns were reset).
	var qc string
	var tabs, qcols []string
	if err := conn.QueryRow(ctx, `SELECT query_category, affected_tables, affected_columns FROM global_db_activity_logs FINAL WHERE log_id = toUUID(?)`, near).Scan(&qc, &tabs, &qcols); err != nil {
		t.Fatal(err)
	}
	if qc != "DQL_SELECT" || len(tabs) != 1 || tabs[0] != "dual" || len(qcols) != 1 || qcols[0] != "USER" {
		t.Fatalf("yeniden yazılan satırda SQL üst verisi kayboldu: %q %v %v", qc, tabs, qcols)
	}
	if a, b, c, _ := read(far); a != "" || b != "" || c != "" {
		t.Fatalf("pencere dışındaki satıra yazıldı: %q %q %q", a, b, c)
	}
	var n uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM global_db_activity_logs FINAL WHERE request_type = 'DB_SQL'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("Full SQL satır sayısı değişti (kimlik korunmalı): %d %v", n, err)
	}
	// Second round: no new information, no row is rewritten.
	if again, err := gm.backfillEnrichment(ctx); err != nil || again != 0 {
		t.Fatalf("ikinci tur %d satır yeniden yazdı (%v)", again, err)
	}

	// 3) The incomplete error row written by the old version (same log_id, port/type empty, newer) is fixed in place by the repair.
	if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs SELECT * REPLACE ('' AS client_port, '' AS server_port, '' AS server_type, now64(3) + 1 AS received_at)
		FROM global_db_activity_logs FINAL WHERE request_type = 'EXCEPTION'`); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, `SELECT client_port FROM global_db_activity_logs FINAL WHERE request_type = 'EXCEPTION'`).Scan(&cp); err != nil || cp != "" {
		t.Fatalf("hazırlık: eksik hata satırı kurulamadı (%q %v)", cp, err)
	}
	time.Sleep(1500 * time.Millisecond)
	if files := gm.repairRestoreExceptionFields(ctx); files != 1 {
		t.Fatalf("onarılan dosya: %d", files)
	}
	if err := conn.QueryRow(ctx, `SELECT client_port, server_port, server_type FROM global_db_activity_logs FINAL WHERE request_type = 'EXCEPTION'`).Scan(&cp, &sp, &st); err != nil {
		t.Fatal(err)
	}
	if cp != "48936" || sp != "1521" || st != "ORACLE" {
		t.Fatalf("onarım sonrası: %q %q %q", cp, sp, st)
	}
	if err := conn.QueryRow(ctx, `SELECT count() FROM global_db_activity_logs FINAL WHERE request_type = 'EXCEPTION'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("onarım satır ekledi: %d %v", n, err)
	}
	if files := gm.repairRestoreExceptionFields(ctx); files != 0 {
		t.Fatalf("ikinci onarım turu %d dosyayı yeniden yazdı", files)
	}
}

// The two versions of a row rewritten in place (same log_id, newer received_at) coexist in the raw table until they merge; when the dashboard day
// is repaired only the newest version must be counted (2026-11-17 lab: the repair rewrote 8,893 error rows, the incremental summary counted twice).
func TestDashRepairCondCountsRewrittenRowOnce(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx := context.Background()
	ensureRestoreColumnsForTest(t, conn)
	at := time.Date(2024, 7, 17, 10, 15, 0, 0, time.UTC)
	ins := func(id, port string, recv time.Time) {
		if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, log_source, source, sql_timestamp, client_port, request_type)
			VALUES (?, ?, 'guardium:c', 'restore:c', ?, ?, 'EXCEPTION')`, id, recv, at, port); err != nil {
			t.Fatal(err)
		}
	}
	r1 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	ins("00000000-0000-0000-0000-00000000d001", "", r1)
	ins("00000000-0000-0000-0000-00000000d001", "48936", r1.Add(time.Hour)) // the completed version of the same event
	ins("00000000-0000-0000-0000-00000000d002", "", r1)
	wm := r1.Add(2 * time.Hour).UnixMilli()
	var n uint64
	var port string
	q := "SELECT count(), max(client_port) FROM global_db_activity_logs WHERE " + dashRepairCond(at.Truncate(time.Hour).Unix(), wm)
	if err := conn.QueryRow(ctx, q).Scan(&n, &port); err != nil {
		t.Fatal(err)
	}
	if n != 2 || port != "48936" {
		t.Fatalf("onarım sayımı %d (beklenen 2), sürüm %q (beklenen en yeni)", n, port)
	}
}
