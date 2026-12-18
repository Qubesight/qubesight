// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// stmtLog: the ClickHouse statements that finished in this database since since (system.query_log); measurement queries excluded.
func (e *tblEnv) stmtLog(since time.Time) []string {
	e.t.Helper()
	e.exec("SYSTEM FLUSH LOGS")
	rows, err := e.conn.Query(e.ctx, `SELECT replaceRegexpAll(query, '\\s+', ' ') FROM system.query_log
		WHERE type = 'QueryFinish' AND event_time_microseconds > fromUnixTimestamp64Micro(toInt64(?)) AND current_database = currentDatabase()
		AND query NOT LIKE '%system.query_log%' AND query NOT LIKE 'SELECT now64%' AND query NOT LIKE 'SYSTEM %' ORDER BY event_time_microseconds`, since.UnixMicro())
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var q string
		if err := rows.Scan(&q); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, q)
	}
	return out
}

// post: a filtered page request (not progressive); "from"/"to" are given.
func (e *tblEnv) post(from, to string, params map[string]any) tblResult {
	e.t.Helper()
	body := map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": "Tüm Aktivite (Özet)",
		"from_date": from, "to_date": to, "fetch_size": 100, "index_from": 1, "parameters": params}
	b, _ := json.Marshal(body)
	clearReportCaches()
	w := httptest.NewRecorder()
	e.gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(b))))
	var out tblResult
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		e.t.Fatalf("%v %.300s", err, w.Body.String())
	}
	return out
}

// TestReportStatementBudget: the ClickHouse statement count of a simple filtered report request (db_user contains X) is pinned (2.0.139 lab: 1 year 22, 24 hours 10 statements;
// independent reads in parallel, the oldest month/time zone/flag scope cached, the constant-false candidate query skipped). If the number grows this test breaks.
// Before/after (the same test, local): table mode 16 -> 11, 24 hours 12 -> 6 (in 24 hours the constant-false candidate query and the page query never run).
// The limits are the MEASURED warmed-up request count; adding a statement deliberately requires raising this number.
func TestReportStatementBudget(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	if err := e.gm.ensureDashTables(e.ctx); err != nil { // summary (rollup) tables exist as in production: pruning reads run in the request
		t.Fatal(err)
	}
	e.gm.ColdPrune = e.s.PruneDays
	e.proveAll()
	e.tick()
	now := time.Now().UTC()
	cases := []struct {
		name     string
		from, to string
		max      int
	}{
		{"tablo kipi (28 Ağu–10 Eyl)", "2026-08-20T00:00:00Z", "2026-09-10T00:00:00Z", 11},
		{"son 24 saat", now.Add(-24 * time.Hour).Format(time.RFC3339), now.Format(time.RFC3339), 6},
	}
	for _, c := range cases {
		params := map[string]any{"user": "~ua"}
		e.post(c.from, c.to, params) // warm-up: the cross-request caches fill
		t0 := e.chNow()
		out := e.post(c.from, c.to, params)
		if out.Err != "" || out.Status == "failed" {
			t.Fatalf("%s: %s %s", c.name, out.Status, out.Err)
		}
		stmts := e.stmtLog(t0)
		t.Logf("%s: %d ifade", c.name, len(stmts))
		for i, q := range stmts {
			t.Logf("  %2d %.150s", i+1, q)
		}
		if len(stmts) > c.max {
			t.Errorf("%s: %d ClickHouse ifadesi, sınır %d", c.name, len(stmts), c.max)
		}
		count := func(sub string) (n int) {
			for _, q := range stmts {
				if strings.Contains(q, sub) {
					n++
				}
			}
			return
		}
		for sub, max := range map[string]int{"system.parts": 1, "SELECT timezone()": 0, "system.mutations": 0, "system.replicas": 0} {
			if n := count(sub); n > max {
				t.Errorf("%s: %q %d kez (en çok %d)", c.name, sub, n, max)
			}
		}
		if n := count("startsWith(source, 'restore:')"); n > 1 {
			t.Errorf("%s: restore yoklaması %d ifade (iki yoklama tek ifadede, önbellekli ilk okuma): en çok 1", c.name, n)
		}
	}
}

// For a constant-false source (pruning left no day: "... WHERE 0") the candidate key query does not go to ClickHouse; the result is empty.
func TestCandidateKeysSkipConstantFalse(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	ctx := context.WithValue(e.ctx, coldQueryKey{}, &coldQueryState{sub: "SELECT * FROM global_db_activity_logs FINAL WHERE 0", hotOnly: true})
	before := candidateKeyScans.Load()
	t0 := e.chNow()
	keys, err := e.gm.candidateKeyList(ctx, "sql_timestamp >= toDateTime64('2026-08-01 00:00:00', 3)", "sql_timestamp DESC, log_id DESC", 10, nil)
	if err != nil || len(keys) != 0 {
		t.Fatalf("%v %v", keys, err)
	}
	if n := len(e.stmtLog(t0)); n != 0 {
		t.Fatalf("sabit-yanlış kaynakta %d ifade çalıştı", n)
	}
	_ = before
	// The same query finds rows with a real source (the skip is specific to a constant-false source).
	real := context.Background()
	keys, err = e.gm.candidateKeyList(real, "sql_timestamp >= toDateTime64('2026-08-01 00:00:00', 3)", "sql_timestamp DESC, log_id DESC", 10, nil)
	if err != nil || len(keys) == 0 {
		t.Fatalf("gerçek kaynak: %d %v", len(keys), err)
	}
	if !constFalseWhere(" 0 ") || constFalseWhere("a AND 0") || constFalseWhere("(0)") {
		t.Fatal("constFalseWhere")
	}
	for _, sub := range []string{"SELECT * FROM t FINAL WHERE a AND 0", "SELECT * FROM t FINAL WHERE 0"} {
		if !coldSourceConstFalse(context.WithValue(context.Background(), coldQueryKey{}, &coldQueryState{sub: sub})) {
			t.Fatalf("%q sabit-yanlış sayılmalı", sub)
		}
	}
	mixed := "SELECT * FROM t FINAL WHERE 0" + coldHotSep + "SELECT x FROM parquet WHERE y"
	if coldSourceConstFalse(context.WithValue(context.Background(), coldQueryKey{}, &coldQueryState{sub: mixed})) {
		t.Fatal("soğuk kolu olan birleşim sabit-yanlış değildir")
	}
}
