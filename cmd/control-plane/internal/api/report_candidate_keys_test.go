// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// TestCandidateKeysOnceEqualsSubqueryPath: reading the candidate keys once and giving them to the page query as a list gives the same
// rows, order and count as the old inner query path: a selective filter, an empty candidate, old versions consuming the candidate slots (the refresh path) and small pages.
func TestCandidateKeysOnceEqualsSubqueryPath(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, filepath.Join(t.TempDir(), "reports.json"))
	if err := gm.ReportCatalog.ImportLegacy(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.ReportCatalog.EnsureStarterTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	var evs []testEvent
	for i := 0; i < 40; i++ {
		evs = append(evs, testEvent{ts: now.Add(-time.Duration(120-i) * time.Minute).Format("2006-01-02 15:04:05.000"), reqType: "DB_SQL", user: fmt.Sprintf("u%d", i%4), ip: "10.0.0.1",
			verb: "SELECT", sql: fmt.Sprintf("SELECT %d", i), objects: "t", sessionID: "S1"})
	}
	insertEvents(t, conn, evs)
	// Old versions: rows whose db_user changed later for the same (sql_timestamp, log_id) (the candidate source reads without FINAL; versions consume slots).
	for i := 0; i < 12; i++ {
		ts := now.Add(-time.Duration(300-i) * time.Minute)
		for v, u := range []string{"obsolete", "u9"} {
			if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, verb, sql_query, source)
				VALUES (toUUID(?), now64(3) + toIntervalSecond(?), ?, 'DB_SQL', ?, 'SELECT', 'SELECT 1', 'live')`, fmt.Sprintf("00000000-0000-0000-0000-0000000000%02d", i), v, ts, u); err != nil {
				t.Fatal(err)
			}
		}
	}
	run := func(user string, fetch, from int) (any, any, any) {
		body := map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": "Tüm Aktivite (Özet)",
			"from_date": now.Add(-8 * time.Hour).Format(time.RFC3339), "to_date": now.Add(time.Minute).Format(time.RFC3339),
			"fetch_size": fetch, "index_from": from, "parameters": map[string]any{"db_user": "=" + user}, "progressive": true}
		b, _ := json.Marshal(body)
		InvalidateReportExecCache()
		w := httptest.NewRecorder()
		gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(b))))
		var out struct {
			Data    []map[string]any `json:"data"`
			Total   any              `json:"total_count"`
			HasMore any              `json:"has_more"`
			Err     string           `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Err != "" {
			t.Fatalf("%v %s", err, w.Body.String())
		}
		return out.Data, out.Total, out.HasMore
	}
	defer func(v int) { candidateKeyListMax = v }(candidateKeyListMax)
	nonEmpty := 0
	scans0 := candidateKeyScans.Load()
	for _, user := range []string{"u0", "u1", "u9", "obsolete", "nobody"} {
		for _, fetch := range []int{1, 3, 5, 100} {
			for _, from := range []int{1, 4} {
				candidateKeyListMax = 0 // eski yol
				od, ot, oh := run(user, fetch, from)
				candidateKeyListMax = 3000
				nd, nt, nh := run(user, fetch, from)
				if !reflect.DeepEqual(od, nd) || !reflect.DeepEqual(ot, nt) || !reflect.DeepEqual(oh, nh) {
					t.Errorf("%s fetch=%d from=%d: eski %v/%v/%v yeni %v/%v/%v", user, fetch, from, od, ot, oh, nd, nt, nh)
				}
				if l, _ := nd.([]map[string]any); len(l) > 0 {
					nonEmpty++
				}
			}
		}
	}
	if candidateKeyScans.Load() == scans0 {
		t.Fatal("aday anahtar yolu hiç çalışmadı")
	}
	if nonEmpty < 10 {
		t.Fatalf("fixture yetersiz: %d", nonEmpty)
	}
}

// TestRareValuePageBench: does NOT RUN in CI (QS_REPORT_BENCH=1). The local counterpart of the situation observed in the lab: a large table with wide rows, a rare db_user with 1 row,
// the page request time (the old inner query path versus the path that reads the candidate keys once). Cold archive files are not present locally; the double read is measured on the hot table.
func TestRareValuePageBench(t *testing.T) {
	if os.Getenv("QS_REPORT_BENCH") != "1" {
		t.Skip("QS_REPORT_BENCH=1 ile çalışır")
	}
	gm, conn := testGM(t)
	ctx := context.Background()
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, filepath.Join(t.TempDir(), "reports.json"))
	if err := gm.ReportCatalog.ImportLegacy(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.ReportCatalog.EnsureStarterTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	n := 2000000
	if err := conn.Exec(ctx, fmt.Sprintf(`INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, verb, sql_query, objects, succeeded, source, db_user)
		SELECT generateUUIDv4(), now64(3), now64(3) - toIntervalSecond(intDiv(number, 20)) - toIntervalHour(1), 'DB_SQL', 'SELECT',
		  concat('SELECT ', toString(rand()), repeat(concat(toString(rand()), ','), 80)), 'obj', 'TRUE', 'live', if(number = 777777, 'RARE USER', concat('u', toString(number %% 30)))
		FROM numbers(%d)`, n)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	call := func() time.Duration {
		body := map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": "Tüm Aktivite (Özet)",
			"from_date": now.Add(-400 * 24 * time.Hour).Format(time.RFC3339), "to_date": now.Add(time.Minute).Format(time.RFC3339),
			"fetch_size": 250, "index_from": 1, "parameters": map[string]any{"db_user": "rare"}, "progressive": true}
		b, _ := json.Marshal(body)
		InvalidateReportExecCache()
		s := time.Now()
		w := httptest.NewRecorder()
		gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(b))))
		return time.Since(s)
	}
	defer func(v int) { candidateKeyListMax = v }(candidateKeyListMax)
	for _, mode := range []struct {
		name string
		max  int
	}{{"eski (iç sorgu + yoklama = 2 tarama)", 0}, {"yeni (aday anahtarları 1 kez)", 3000}} {
		candidateKeyListMax = mode.max
		call()
		best := time.Hour
		for i := 0; i < 3; i++ {
			if d := call(); d < best {
				best = d
			}
		}
		t.Logf("%d satır, %-40s %v", n, mode.name, best.Round(time.Millisecond))
	}
}
