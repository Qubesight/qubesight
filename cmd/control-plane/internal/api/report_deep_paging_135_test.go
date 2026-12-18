// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// 2.0.135: deep report pages (offset > 5000) read a DISTINCT key. Since the candidate source is FINAL-less, unmerged versions carry the same
// (sql_timestamp, log_id) key more than once; OFFSET without DISTINCT counts these, when the outer FINAL drops the copies the page stays short and
// a false "last page" appeared. Test: each key in two separate parts (merging stopped) -> walk the pages to the end, total == number of distinct keys.
func TestReportDeepPagingCountsDistinctKeysWithUnmergedDuplicates(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, "")
	const distinct = 6200 // > 5000: derin (offset) yol devrede
	if err := conn.Exec(ctx, "SYSTEM STOP MERGES global_db_activity_logs"); err != nil {
		t.Skipf("birleşme durdurulamadı: %v", err)
	}
	t.Cleanup(func() { _ = conn.Exec(context.Background(), "SYSTEM START MERGES global_db_activity_logs") })
	for version := 0; version < 2; version++ {
		err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, verb, sql_query, source, event_count, succeeded)
			SELECT reinterpretAsUUID(toUInt128(number + 1)), now64(3) + toIntervalSecond(?), toDateTime64('2026-11-01 00:00:00', 3) + toIntervalSecond(number), 'DB_SQL', 'U', 'SELECT', 'select 1', 'test', 1, 'TRUE'
			FROM numbers(?)`, version, distinct)
		if err != nil {
			t.Fatal(err)
		}
	}
	var parts uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM system.parts WHERE table = 'global_db_activity_logs' AND active AND database = currentDatabase()").Scan(&parts); err != nil || parts < 2 {
		t.Fatalf("birleşmemiş en az iki parça beklenir: %d %v", parts, err)
	}
	const fetch = 500
	total := 0
	seen := map[string]bool{}
	for from := 1; ; from += fetch {
		w := httptest.NewRecorder()
		req := GuardiumReportExecuteRequest{TargetIP: "qubesight:all", ReportName: askRepAllSQL}
		gm.executeQubesightReport(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", nil).WithContext(ctx), req,
			"2026-11-01 00:00:00", "2026-11-02 00:00:00", map[string]interface{}{}, fetch, from)
		var body struct {
			Data    []map[string]any `json:"data"`
			HasMore bool             `json:"has_more"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 200 {
			t.Fatalf("sayfa %d: %d %v %s", from, w.Code, err, w.Body.String())
		}
		for _, row := range body.Data {
			k := deepPagingStr(row["Timestamp"]) + "|" + deepPagingStr(row["Log ID"])
			if seen[k] && k != "|" {
				t.Fatalf("aynı satır iki kez geldi: %s", k)
			}
			seen[k] = true
		}
		total += len(body.Data)
		if !body.HasMore {
			break
		}
		if len(body.Data) != fetch {
			t.Fatalf("sayfa %d kısa (%d) ama has_more=true", from, len(body.Data))
		}
		if from > 3*distinct {
			t.Fatal("sayfalama bitmiyor")
		}
	}
	if total != distinct {
		t.Fatalf("sayfaların toplamı %d, farklı anahtar sayısı %d (sahte son sayfa ya da kopya)", total, distinct)
	}
}

func deepPagingStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
