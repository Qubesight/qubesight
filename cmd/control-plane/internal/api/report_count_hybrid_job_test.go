// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestHybridCountPollsShareOneJob: the Reports screen polls the same count request until it is exact. Before, each poll ran the facts-hybrid count inside the
// request (cancelled at the poll's end, started again by the next poll). Now N polls = one job = one set of statements; the result is kept for the polls.
func TestHybridCountPollsShareOneJob(t *testing.T) {
	gm, _, count := reportCountEnv(t, false)
	_ = gm
	oldWait, oldHook := hybridCountWait, hybridCountStartHook
	hybridCountWait = 80 * time.Millisecond
	var started atomic.Int64
	hybridCountStartHook = func() { started.Add(1); time.Sleep(900 * time.Millisecond) }
	t.Cleanup(func() { hybridCountWait, hybridCountStartHook = oldWait, oldHook })
	now := time.Now().UTC()
	from, to := now.AddDate(-1, 0, 0).Format(time.RFC3339), now.Format(time.RFC3339)
	body, _ := json.Marshal(map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": "SQL Aktivitesi (Tümü)",
		"from_date": from, "to_date": to, "fetch_size": 1, "index_from": 1, "parameters": opParams("insert"), "count_only": true})
	poll := func() map[string]any {
		w := httptest.NewRecorder()
		gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(body))))
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out["error"] != nil {
			t.Fatalf("response: %v %s", err, w.Body.String())
		}
		return out
	}
	InvalidateReportExecCache()
	var chStart time.Time
	if err := gm.Repo.Conn.QueryRow(context.Background(), "SELECT now()").Scan(&chStart); err != nil {
		t.Fatal(err)
	}
	runs0 := hybridCounts.runCount()
	pending := 0
	var final map[string]any
	for i := 0; i < 40 && final == nil; i++ {
		out := poll()
		if exact, _ := out["total_count_exact"].(bool); exact {
			final = out
			break
		}
		if p, _ := out["count_pending"].(bool); !p {
			t.Fatalf("poll %d: neither exact nor pending: %v", i, out)
		}
		pending++
		time.Sleep(60 * time.Millisecond)
	}
	if final == nil {
		t.Fatal("the count never finished")
	}
	if pending < 4 {
		t.Fatalf("expected several pending polls while the job runs, got %d", pending)
	}
	if n := hybridCounts.runCount() - runs0; n != 1 || started.Load() != 1 {
		t.Fatalf("%d polls must share ONE job: jobs started %d (hook %d)", pending+1, n, started.Load())
	}
	// the finished result stays for the polls of the same filters: more polls start no job
	for i := 0; i < 3; i++ {
		if out := poll(); out["total_count_exact"] != true || out["total_count"] != final["total_count"] {
			t.Fatalf("kept result differs: %v vs %v", out, final)
		}
	}
	if n := hybridCounts.runCount() - runs0; n != 1 {
		t.Fatalf("polls after the result started %d extra jobs", n-1)
	}
	// the number is the report's own raw definition
	hybridCountStartHook = nil
	raw, _ := count(opParams("insert"), from, to, false)
	if raw != uint64(final["total_count"].(float64)) {
		t.Fatalf("job count %v, the report's own count %d", final["total_count"], raw)
	}
	// the facts statement ran once for all the polls (system.query_log of this test database)
	if err := gm.Repo.Conn.Exec(context.Background(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Skipf("query_log not flushed: %v", err)
	}
	var n uint64
	if err := gm.Repo.Conn.QueryRow(context.Background(), `SELECT count() FROM system.query_log WHERE type = 'QueryFinish' AND current_database = currentDatabase()
		AND event_time >= ? AND query LIKE '%SELECT toUInt64(sum(events)) FROM dash_facts_hourly%'`, chStart).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("the facts statement ran %d times for %d polls (want 1)", n, pending+1+3)
	}
}

// TestHybridCountHardLimitIsBilingual: a job that reaches the hard limit ends with one clear TR + EN message (no endless restarts).
func TestHybridCountHardLimitIsBilingual(t *testing.T) {
	gm, _, _ := reportCountEnv(t, false)
	oldWait, oldLimit, oldHook := hybridCountWait, hybridCountLimit, hybridCountStartHook
	hybridCountWait, hybridCountLimit = 2*time.Second, 50*time.Millisecond
	hybridCountStartHook = func() { time.Sleep(200 * time.Millisecond) } // the limit passes before the count starts
	t.Cleanup(func() { hybridCountWait, hybridCountLimit, hybridCountStartHook = oldWait, oldLimit, oldHook })
	now := time.Now().UTC()
	body, _ := json.Marshal(map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": "SQL Aktivitesi (Tümü)",
		"from_date": now.AddDate(-1, 0, 0).Format(time.RFC3339), "to_date": now.Format(time.RFC3339), "fetch_size": 1, "index_from": 1, "parameters": opParams("insert"), "count_only": true})
	InvalidateReportExecCache()
	w := httptest.NewRecorder()
	gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(body))))
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	tr, _ := out["error"].(string)
	en, _ := out["error_en"].(string)
	if w.Code != 503 || !strings.Contains(tr, "10 dakikalık") || !strings.Contains(en, "10-minute limit") || strings.ContainsAny(en, "ğüşıöçİ") {
		t.Fatalf("limit answer: %d %s", w.Code, w.Body.String())
	}
}
