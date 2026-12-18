// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/sqlkey"
	"github.com/qubesight/control-plane/internal/testutil"
)

func ev(kind, sid string, at time.Time) SessionEvent {
	return SessionEvent{Kind: kind, Source: "eventhub:az", ServerHostname: "pgsrv", SessionID: sid, EventTime: at, ClientHostname: "ws-" + kind, Succeeded: "TRUE"}
}

func key(sid string, at time.Time) SessionKey {
	return SessionKey{Source: "eventhub:az", ServerHostname: "pgsrv", SessionID: sid, At: at}
}

func TestPairSessionsBasicAndPidReuse(t *testing.T) {
	t0 := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	now := t0.Add(2 * time.Hour)
	events := []SessionEvent{
		ev("open", "4242", t0),
		ev("close", "4242", t0.Add(10*time.Minute)),
		// The same PID is reused in the second session.
		ev("open", "4242", t0.Add(30*time.Minute)),
		ev("close", "4242", t0.Add(40*time.Minute)),
	}
	keys := []SessionKey{
		key("4242", t0.Add(5*time.Minute)),  // 1. oturum
		key("4242", t0.Add(35*time.Minute)), // 2. oturum
		key("4242", t0.Add(20*time.Minute)), // across sessions: must not match
		key("9999", t0.Add(5*time.Minute)),  // has no event
	}
	got := PairSessions(keys, events, now, nil)
	if s, ok := got[0]; !ok || !s.Start.Equal(t0) || !s.End.Equal(t0.Add(10*time.Minute)) || s.CloseReason != "disconnect" {
		t.Fatalf("1. oturum yanlış: %+v ok=%v", s, ok)
	}
	if s, ok := got[1]; !ok || !s.Start.Equal(t0.Add(30*time.Minute)) || !s.End.Equal(t0.Add(40*time.Minute)) {
		t.Fatalf("2. oturum yanlış (PID yeniden kullanımı): %+v ok=%v", s, ok)
	}
	if s, ok := got[2]; ok {
		t.Fatalf("oturumlar arası olay eşlenmemeliydi: %+v", s)
	}
	if _, ok := got[3]; ok {
		t.Fatal("olayı olmayan oturum eşlenmemeliydi")
	}
	if got[0].DurationMs != 600000 {
		t.Fatalf("süre = %v, beklenen 600000", got[0].DurationMs)
	}
	// A field found in the close and absent in the open is completed; the field in the open is not overwritten.
	if got[0].ClientHostname != "ws-open" {
		t.Fatalf("açılışın istemci adı korunmalı: %q", got[0].ClientHostname)
	}
}

func TestPairSessionsCloseOnlyAndOtherServer(t *testing.T) {
	t0 := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	c := ev("close", "6730ab12.1f4", t0.Add(4*time.Second))
	c.SessionStart, c.SessionEnd = t0.Add(-250*time.Millisecond), t0.Add(4*time.Second)
	other := ev("open", "6730ab12.1f4", t0.Add(-time.Minute))
	other.ServerHostname = "baska-sunucu"
	got := PairSessions([]SessionKey{key("6730ab12.1f4", t0.Add(time.Second))}, []SessionEvent{c, other}, t0.Add(time.Hour), nil)
	s, ok := got[0]
	if !ok || !s.Start.Equal(c.SessionStart) || !s.End.Equal(c.SessionEnd) || s.DurationMs != 4250 {
		t.Fatalf("yalnız kapanışlı oturum yanlış: %+v ok=%v", s, ok)
	}
}

func TestPairSessionsInferredIdle(t *testing.T) {
	t0 := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	now := t0.Add(20 * time.Hour)
	last := t0.Add(3 * time.Hour)
	calls := 0
	la := func(SessionKey, time.Time, time.Time) (time.Time, bool) { calls++; return last, true }
	got := PairSessions([]SessionKey{key("77", t0.Add(time.Hour))}, []SessionEvent{ev("open", "77", t0)}, now, la)
	if s := got[0]; s.CloseReason != "inferred_idle" || !s.End.Equal(last) {
		t.Fatalf("kapanış tahmini yanlış: %+v", s)
	}
	// If the last activity is recent it stays open.
	last = now.Add(-time.Hour)
	got = PairSessions([]SessionKey{key("77", t0.Add(time.Hour))}, []SessionEvent{ev("open", "77", t0)}, now, la)
	if s := got[0]; s.CloseReason != "open" || !s.End.IsZero() {
		t.Fatalf("yakın etkinlikte oturum açık kalmalı: %+v", s)
	}
	// For a session younger than 8 hours the last activity is not queried.
	calls = 0
	_ = PairSessions([]SessionKey{key("77", t0.Add(time.Hour))}, []SessionEvent{ev("open", "77", t0)}, t0.Add(2*time.Hour), la)
	if calls != 0 {
		t.Fatal("genç oturumda son etkinlik sorgulanmamalı")
	}
}

func TestSessionsForKeysClickHouse(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx := context.Background()
	if err := conn.Exec(ctx, `CREATE TABLE activity_migrations (name String, completed_at DateTime64(3)) ENGINE = ReplacingMergeTree(completed_at) ORDER BY name`); err != nil {
		t.Fatal(err)
	}
	if !EnsureSessionMetricTables(ctx, conn) {
		t.Fatal("tablolar kurulamadı")
	}
	base := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	insertActivity(t, ctx, conn, uuid.New(), base, "SESSION_CONNECT", "s1", "TRUE", "", "", base)
	insertActivity(t, ctx, conn, uuid.New(), base, "SESSION_DISCONNECT", "s1", "TRUE", "2026-11-17 10:00:00.000", "2026-11-17 10:05:00.000", base.Add(5*time.Minute))
	got := SessionsForKeys(ctx, conn, []SessionKey{{Source: "eventhub:test", ServerHostname: "pgsrv", ServerIP: "10.0.0.5", SessionID: "s1", At: base.Add(time.Minute)}}, base.Add(time.Hour))
	s, ok := got[0]
	if !ok || !s.Start.Equal(base) || !s.End.Equal(base.Add(5*time.Minute)) || s.ClientHostname != "ws1" || s.LoginSucceeded != "TRUE" {
		t.Fatalf("CH eşlemesi yanlış: %+v ok=%v", s, ok)
	}
}

// End to end (S5): in the report query the empty session_start/session_end/client_hostname are filled from session events, response_time from the statement metric;
// the event rows do not change; the derivation key is in the row, the hidden keys are not in the result.
func TestExecuteReportEnrichesSessionsAndMetrics(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx := context.Background()
	if err := conn.Exec(ctx, `CREATE TABLE activity_migrations (name String, completed_at DateTime64(3)) ENGINE = ReplacingMergeTree(completed_at) ORDER BY name`); err != nil {
		t.Fatal(err)
	}
	if !EnsureSessionMetricTables(ctx, conn) {
		t.Fatal("tablolar kurulamadı")
	}
	now := time.Now().UTC().Truncate(time.Second)
	base := now.Add(-time.Hour)
	insertActivity(t, ctx, conn, uuid.New(), base, "SESSION_CONNECT", "s9", "TRUE", "", "", base)
	sqlID := uuid.New()
	insertActivity(t, ctx, conn, sqlID, base, "DB_SQL", "s9", "TRUE", "", "", base.Add(10*time.Second))
	if err := conn.Exec(ctx, `ALTER TABLE global_db_activity_logs UPDATE sql_query = 'SELECT * FROM orders WHERE id = 7', client_hostname = 'row-host' WHERE log_id = ?`, sqlID); err != nil {
		t.Fatal(err)
	}
	insertActivity(t, ctx, conn, uuid.New(), base, "SESSION_DISCONNECT", "s9", "TRUE", FormatWall(base), FormatWall(base.Add(time.Minute)), base.Add(time.Minute))
	if err := conn.Exec(ctx, `INSERT INTO statement_metrics_v1 (metric_id, kind, source, server_hostname, server_ip, session_id, event_time, query_hash, sql_text, duration_ms, rows_returned)
		VALUES ('m1', 'pg_duration', 'eventhub:test', 'pgsrv', '10.0.0.5', 's9', ?, ?, 'SELECT * FROM orders WHERE id = 99', 1532.5, -1)`,
		base.Add(11*time.Second), sqlkeyHashForTest("SELECT * FROM orders WHERE id = 99")); err != nil {
		t.Fatal(err)
	}
	// Mutasyonun bitmesini bekle.
	for i := 0; i < 50; i++ {
		var n uint64
		_ = conn.QueryRow(ctx, "SELECT count() FROM system.mutations WHERE database = currentDatabase() AND NOT is_done").Scan(&n)
		if n == 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	repo := &ClickHouseRepo{Conn: conn}
	res, err := repo.ExecuteReport(ctx, ReportQuery{Columns: []string{"session_id", "request_type", "session_start", "session_end", "client_hostname", "response_time"},
		TimeRange: "24h", Filters: map[string]string{"request_type": "DB_SQL"}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Data) != 1 {
		t.Fatalf("satır %d", len(res.Data))
	}
	row := res.Data[0]
	if row["session_start"] != FormatWall(base) || row["session_end"] != FormatWall(base.Add(time.Minute)) || row["response_time"] != "1532.5" {
		t.Fatalf("doldurma yanlış: %+v", row)
	}
	if row["client_hostname"] != "row-host" { // already filled in the event row: not overwritten, the source is not "session"
		t.Fatalf("dolu alan değişmemeli: %+v", row)
	}
	origin, _ := row[FieldOriginRowKey].(string)
	if origin != "session:session_end,session_start;metric:response_time" {
		t.Fatalf("türetilme anahtarı: %q", origin)
	}
	for k := range row {
		if len(k) > 6 && k[:6] == "__qs_k" {
			t.Fatalf("gizli anahtar sonuçta: %s", k)
		}
	}
	// The event row did not change.
	var ss string
	if err := conn.QueryRow(ctx, "SELECT session_start FROM global_db_activity_logs WHERE log_id = ?", sqlID).Scan(&ss); err != nil || ss != "" {
		t.Fatalf("olay satırı yeniden yazılmamalı: %q %v", ss, err)
	}
}

func sqlkeyHashForTest(s string) string { return sqlkey.Hash(s) }
