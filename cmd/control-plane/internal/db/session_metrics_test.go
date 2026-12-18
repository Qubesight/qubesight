// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/testutil"
)

func insertActivity(t *testing.T, ctx context.Context, conn interface {
	Exec(context.Context, string, ...any) error
}, id uuid.UUID, recv time.Time, reqType, sessionID, succeeded, sessStart, sessEnd string, ts time.Time) {
	t.Helper()
	if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, source, log_source, request_type, server_ip, server_hostname,
 service_name, db_name, session_id, db_user, client_ip, client_hostname, source_program, os_user, sql_timestamp, session_start, session_end, succeeded)
 VALUES (?, ?, 'eventhub:test', 'azure:postgresql', ?, '10.0.0.5', 'pgsrv', 'pgsrv', 'appdb', ?, 'alice', '10.0.0.9', 'ws1', 'psql', '', ?, ?, ?, ?)`,
		id, recv, reqType, sessionID, ts, sessStart, sessEnd, succeeded); err != nil {
		t.Fatal(err)
	}
}

func TestSessionMetricTablesFromActivity(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx := context.Background()
	if err := conn.Exec(ctx, `CREATE TABLE activity_migrations (name String, completed_at DateTime64(3)) ENGINE = ReplacingMergeTree(completed_at) ORDER BY name`); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	// A historical open written before the view was set up: it must be transferred once at first installation.
	old := uuid.New()
	insertActivity(t, ctx, conn, old, base, "SESSION_CONNECT", "6730ab12.1f4", "TRUE", "", "", base)

	if !EnsureSessionMetricTables(ctx, conn) {
		t.Fatal("tablolar kurulamadı")
	}
	// Running again makes no change (DDL IF NOT EXISTS, the transfer is marked).
	if !EnsureSessionMetricTables(ctx, conn) {
		t.Fatal("ikinci kurulum başarısız")
	}

	closeID, failID, sqlID := uuid.New(), uuid.New(), uuid.New()
	insertActivity(t, ctx, conn, closeID, base.Add(5*time.Second), "SESSION_DISCONNECT", "6730ab12.1f4", "TRUE", "2026-11-17 09:59:59.748", "2026-11-17 10:00:04.000", base.Add(4*time.Second))
	insertActivity(t, ctx, conn, failID, base.Add(6*time.Second), "SESSION_CONNECT", "6730ab12.1f5", "FALSE", "", "", base.Add(6*time.Second))
	insertActivity(t, ctx, conn, sqlID, base.Add(7*time.Second), "DB_SQL", "6730ab12.1f4", "TRUE", "", "", base.Add(2*time.Second))
	// Dashboard rule: the same event is rewritten with the same log_id (new received_at) - only one row must remain in the session table.
	insertActivity(t, ctx, conn, closeID, base.Add(60*time.Second), "SESSION_DISCONNECT", "6730ab12.1f4", "TRUE", "2026-11-17 09:59:59.748", "2026-11-17 10:00:04.000", base.Add(4*time.Second))

	rows, err := conn.Query(ctx, "SELECT event_id, kind, duration_ms FROM "+SessionEventsTable+" FINAL ORDER BY event_time")
	if err != nil {
		t.Fatal(err)
	}
	type ev struct {
		id, kind string
		dur      float64
	}
	var got []ev
	for rows.Next() {
		var e ev
		if err := rows.Scan(&e.id, &e.kind, &e.dur); err != nil {
			t.Fatal(err)
		}
		got = append(got, e)
	}
	rows.Close()
	if len(got) != 3 {
		t.Fatalf("oturum olayı sayısı = %d, beklenen 3 (açılış, kapanış, başarısız): %+v", len(got), got)
	}
	want := []ev{{old.String(), "open", -1}, {closeID.String(), "close", 4252}, {failID.String(), "fail", -1}}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("olay %d = %+v, beklenen %+v", i, got[i], want[i])
		}
	}
	for _, e := range got {
		if e.id == sqlID.String() {
			t.Fatal("SQL olayı oturum tablosuna girmemeli")
		}
	}
	if !HasStatementMetricsTable(ctx, conn) {
		t.Fatal("ifade ölçüm tablosu yok")
	}
	// There must be no statement in the DDL that changes the event table (the principle that a written row is not rewritten).
	for _, stmt := range SessionMetricsDDL("", "") {
		one := strings.ToUpper(sessionDDLOneLine(stmt))
		if strings.Contains(one, "ALTER TABLE GLOBAL_DB_ACTIVITY_LOGS") || strings.Contains(one, "INSERT INTO GLOBAL_DB_ACTIVITY_LOGS") {
			t.Fatalf("DDL olay tablosunu değiştiriyor: %s", stmt)
		}
	}
}
