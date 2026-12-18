// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// A re-restore skips existing Full SQL rows (dup); past rows are brought to the 2.0.101 mapping with repairRestoreDBSQLFile.
func TestRepairRestoreDBSQLFileOnClickHouse(t *testing.T) {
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
		"CREATE TABLE ga_gdm_session (" + mirrorCols("G_ID", "SESSION_ID", "ACCESS_ID", "SESSION_START", "DB_NAME", "SESSION_END", "CLIENT_PORT", "SERVER_PORT", "IGNORED_FLAG",
			"UID_CHAIN", "PROCESS_ID", "UID_CHAIN_COMPRESSED", "ORIGINAL_TIMEZONE", "SENDER_IP", "COLLECTOR_ID") + ") ENGINE = MergeTree ORDER BY _archive_file",
		"CREATE TABLE ga_gdm_access (" + mirrorCols("ACCESS_ID", "CLIENT_IP", "SERVER_IP", "DB_USER", "OS_USER", "SOURCE_PROGRAM", "SERVICE_NAME", "CLIENT_HOSTNAME",
			"SERVER_HOSTNAME", "SERVER_TYPE", "DB_PROTOCOL", "DB_PROTOCOL_VERSION", "NET_PROTOCOL", "CLIENT_MAC", "ANALYZED_CLIENT_IP") + ") ENGINE = MergeTree ORDER BY _archive_file",
	} {
		if err := conn.Exec(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	// A session that exists in the mirror: its session_ignored value has a source and must be kept.
	if err := conn.Exec(ctx, `INSERT INTO ga_gdm_access (ACCESS_ID, CLIENT_IP, SERVER_IP, DB_USER, _archive_file) VALUES ('a1', '10.0.0.1', '10.0.0.2', 'U', 'x')`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `INSERT INTO ga_gdm_session (SESSION_ID, ACCESS_ID, SESSION_START, IGNORED_FLAG, COLLECTOR_ID, _archive_file) VALUES ('s-var', 'a1', '2024-01-09 09:00:00', '0', '0', 'x')`); err != nil {
		t.Fatal(err)
	}
	const file = "739259-collector2.corp.example-w20240110.050001-d2024-01-09.agg.110.tar.gz.enc"
	// 1: old row (category empty, unsourced 'No'), 2: Guardium table filled, 3: already repaired (category filled) - must not be touched.
	if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, sql_timestamp, received_at, source, source_file, request_type, session_id,
		sql_query, server_type, session_ignored, rule_id, affected_tables, objects, query_category) VALUES
		('00000000-0000-0000-0000-000000000001', '2024-01-09 10:00:00', now64(3) - INTERVAL 1 DAY, 'restore:collector2.corp.example', ?, 'DB_SQL', 's-yok',
		 'SELECT a, b FROM scott.emp WHERE id = 1', 'ORACLE', 'No', 'r-7', [], '', ''),
		('00000000-0000-0000-0000-000000000002', '2024-01-09 10:00:01', now64(3) - INTERVAL 1 DAY, 'restore:collector2.corp.example', ?, 'DB_SQL', 's-yok',
		 'UPDATE x SET a = 1', 'ORACLE', '', 'r-8', ['GUARD.T'], 'GUARD.T', ''),
		('00000000-0000-0000-0000-000000000003', '2024-01-09 10:00:02', now64(3) - INTERVAL 1 DAY, 'restore:collector2.corp.example', ?, 'DB_SQL', 's-yok',
		 'DELETE FROM y', 'ORACLE', '', 'r-9', ['Y'], 'Y', 'DML_MODIFY'),
		('00000000-0000-0000-0000-000000000004', '2024-01-09 10:00:03', now64(3) - INTERVAL 1 DAY, 'restore:collector2.corp.example', ?, 'DB_SQL', 's-var',
		 'SELECT 1 FROM dual', 'ORACLE', 'No', 'r-10', [], '', 'DQL_SELECT')`, file, file, file, file); err != nil {
		t.Fatal(err)
	}
	n, err := gm.repairRestoreDBSQLFile(ctx, file)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("yeniden yazılan satır = %d, beklenen 2 (zaten onarılmış satır yazılmamalı)", n)
	}
	type row struct {
		cat, ign, rule, objs string
		tabs                 []string
		versions             uint64
	}
	get := func(id string) row {
		var r row
		if err := conn.QueryRow(ctx, `SELECT argMax(query_category, received_at), argMax(session_ignored, received_at), argMax(rule_id, received_at),
			argMax(objects, received_at), argMax(affected_tables, received_at), count() FROM global_db_activity_logs WHERE log_id = toUUID(?)`, id).
			Scan(&r.cat, &r.ign, &r.rule, &r.objs, &r.tabs, &r.versions); err != nil {
			t.Fatal(err)
		}
		return r
	}
	r1 := get("00000000-0000-0000-0000-000000000001")
	if r1.cat == "" || r1.ign != "" || r1.rule != "r-7" || len(r1.tabs) == 0 || r1.objs == "" {
		t.Fatalf("eski satır onarılmadı ya da kolon kaybetti: %+v", r1)
	}
	r2 := get("00000000-0000-0000-0000-000000000002")
	if r2.cat == "" || len(r2.tabs) != 1 || r2.tabs[0] != "GUARD.T" || r2.objs != "GUARD.T" || r2.rule != "r-8" {
		t.Fatalf("Guardium nesnesi korunmadı: %+v", r2)
	}
	r3 := get("00000000-0000-0000-0000-000000000003")
	if r3.versions != 1 || r3.cat != "DML_MODIFY" {
		t.Fatalf("onarılmış satır yeniden yazıldı: %+v", r3)
	}
	r4 := get("00000000-0000-0000-0000-000000000004")
	if r4.versions != 1 || r4.ign != "No" {
		t.Fatalf("oturumu aynada olan satırın session_ignored'ı değişti: %+v", r4)
	}
	// Second round: no candidates remain (idempotent).
	if n2, err := gm.repairRestoreDBSQLFile(ctx, file); err != nil || n2 != 0 {
		t.Fatalf("ikinci tur %d satır yazdı (err %v), beklenen 0", n2, err)
	}
}
