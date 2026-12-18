// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// TestReportsIdenticalWithStoredFlagColumns: every default report (starter templates + audit reports) and the command class/outcome/non-empty
// filter operators return the same rows, in the same order and with the same count on the same fixture, WITHOUT the stored flag columns (old computed expressions) and WITH them.
// Fixture: values close to empty/NULL, PARTIAL, mixed case, Turkish İ/ı verbs, multi-statement SQL, native audit, CloudWatch, DAS.
func TestReportsIdenticalWithStoredFlagColumns(t *testing.T) {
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
	applyCommandOverrides(nil)
	now := time.Now().UTC().Truncate(time.Second)
	at := func(m int) string { return now.Add(-time.Duration(m) * time.Minute).Format("2006-01-02 15:04:05.000") }
	var evs []testEvent
	for i, r := range flagRows {
		src := r.source
		evs = append(evs, testEvent{ts: at(100 - i), reqType: []string{"DB_SQL", "DB_ACCESS", "EXCEPTION", "SESSION_CONNECT", "SESSION_DISCONNECT"}[i%5], user: "u" + string(rune('a'+i)), ip: "10.0.0.1",
			verb: r.verb, sql: r.sql, objects: r.objects, succeeded: r.succeeded, errText: r.errText, sessionID: "S" + string(rune('a'+i%4)), source: src})
	}
	insertEvents(t, conn, evs)

	type result struct {
		Data  []map[string]any `json:"data"`
		Total any              `json:"total_count"`
		Err   string           `json:"error"`
	}
	run := func(name string, params map[string]any) result {
		body := map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": name,
			"from_date": now.Add(-3 * time.Hour).Format(time.RFC3339), "to_date": now.Add(time.Minute).Format(time.RFC3339),
			"fetch_size": 100, "index_from": 1, "parameters": params, "progressive": true}
		b, _ := json.Marshal(body)
		InvalidateReportExecCache()
		w := httptest.NewRecorder()
		gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(b))))
		var out result
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: %v %.300s", name, err, w.Body.String())
		}
		return out
	}
	type job struct {
		name   string
		params map[string]any
	}
	var jobs []job
	// Audit reports are in the Guardium category and run only on a live device; their filters (SavedParams) are given to the runnable report.
	for i, defs := range [][]ReportDefinition{starterReportTemplates(), defaultAuditReportTemplates()} {
		for _, d := range defs {
			params := map[string]any{}
			for _, sp := range d.SavedParams {
				params[sp.Key] = sp.Value
			}
			name := d.Name
			if i == 1 {
				name = "Tüm Aktivite (Özet)"
			}
			jobs = append(jobs, job{name, params})
		}
	}
	for _, kv := range [][2]string{
		{"command_class", "=SELECT"}, {"command_class", "=DML"}, {"command_class", "=DDL"}, {"command_class", "!=DML"}, {"command_class", "~^(DDL|DML)$"},
		{"command_class", "~^(SESSION|TCL|PROC)$"}, {"command_class", "~(?i)^ddl$"}, {"command_class", "DD"}, {"command_class", "=%"}, {"command_class", "=SEL%"},
		{"outcome", "=failed"}, {"outcome", "=bogus"}, {"sql_query", `~\S`}, {"objects", "~."}, {"objects", "=t"}, {"succeeded", "~^(FALSE|PARTIAL)$"},
		{"request_type", "~^(DB_SQL|DB_ACCESS)$"}, {"request_type", "=DB_SQL"}, {"verb", "~^(INSERT|SELECT)$"},
	} {
		jobs = append(jobs, job{"Tüm Aktivite (Özet)", map[string]any{kv[0]: kv[1]}})
	}
	jobs = append(jobs, job{"Tüm Aktivite (Özet)", map[string]any{"command_class": "=DML", "outcome": "=failed", "objects": "~.", "sql_query": `~\S`}})

	// 1) Old path: no columns.
	old := make([]result, len(jobs))
	for i, j := range jobs {
		old[i] = run(j.name, j.params)
	}
	// 2) New path: columns exist.
	if !EnsureFlagColumns(ctx, conn) {
		t.Fatal("EnsureFlagColumns")
	}
	flagCapCache.Delete(gm)
	if sc := gm.flagScope(ctx); !sc.SQL || !sc.Failed || !sc.Object {
		t.Fatalf("kapsam beklenen açık değil: %+v", sc)
	}
	nonEmpty := 0
	for i, j := range jobs {
		got := run(j.name, j.params)
		if !reflect.DeepEqual(old[i].Data, got.Data) || !reflect.DeepEqual(old[i].Total, got.Total) || old[i].Err != got.Err {
			t.Errorf("%s %v:\n eski %v (%v) %s\n yeni %v (%v) %s", j.name, j.params, old[i].Data, old[i].Total, old[i].Err, got.Data, got.Total, got.Err)
		}
		if len(got.Data) > 0 {
			nonEmpty++
		}
	}
	if nonEmpty < len(jobs)/2 {
		t.Fatalf("fixture çok az rapora satır verdi: %d/%d", nonEmpty, len(jobs))
	}
	// 3) With an administrator assignment the stored command class is not used; the result reflects the assignment (the same as the old path).
	applyCommandOverrides([]commandOverride{{Verb: "SELECT", Class: "DELETE"}})
	t.Cleanup(func() { applyCommandOverrides(nil) })
	withOverride := run("Tüm Aktivite (Özet)", map[string]any{"command_class": "=DML"})
	if err := conn.Exec(ctx, "ALTER TABLE global_db_activity_logs DROP COLUMN has_sql"); err != nil { // without columns = old path
		t.Fatal(err)
	}
	flagCapCache.Delete(gm)
	oldOverride := run("Tüm Aktivite (Özet)", map[string]any{"command_class": "=DML"})
	if !reflect.DeepEqual(withOverride.Data, oldOverride.Data) || len(withOverride.Data) == 0 {
		t.Errorf("atamalı: yeni %v, eski %v", withOverride.Data, oldOverride.Data)
	}
}

// TestFlagScopeRaceRerunsWithComputedExpressions: if a restore row that needs the mapping is added while the query is running (after the scope check) the response
// is discarded and the request runs again with computed expressions; the result is the same as the old path that works as if the row had existed from the start.
func TestFlagScopeRaceRerunsWithComputedExpressions(t *testing.T) {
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
	applyCommandOverrides(nil)
	if !EnsureFlagColumns(ctx, conn) {
		t.Fatal("ensure")
	}
	now := time.Now().UTC().Truncate(time.Second)
	at := func(m int) string { return now.Add(-time.Duration(m) * time.Minute).Format("2006-01-02 15:04:05.000") }
	insertEvents(t, conn, []testEvent{
		{ts: at(30), reqType: "DB_SQL", user: "a", ip: "1", verb: "SELECT", sql: "select 1", objects: "t"},
		{ts: at(20), reqType: "DB_SQL", user: "b", ip: "1", verb: "DROP", sql: "drop table t", objects: "t"},
	})
	run := func() []map[string]any {
		body := map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": "Tüm Aktivite (Özet)",
			"from_date": now.Add(-3 * time.Hour).Format(time.RFC3339), "to_date": now.Add(time.Minute).Format(time.RFC3339),
			"fetch_size": 100, "index_from": 1, "parameters": map[string]any{"command_class": "=DDL"}, "progressive": true}
		b, _ := json.Marshal(body)
		InvalidateReportExecCache()
		w := httptest.NewRecorder()
		gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(b))))
		var out struct {
			Data []map[string]any `json:"data"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out.Data
	}
	flagCapCache.Delete(gm)
	if sc := gm.flagScope(ctx); !sc.Class {
		t.Fatalf("kapsam açık olmalıydı: %+v", sc)
	}
	fired := 0
	flagRaceHook = func() {
		fired++
		if fired == 1 {
			if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, source, construct_id, sql_query, db_user)
				VALUES (generateUUIDv4(), now64(3), ?, 'DB_SQL', 'restore:g1', 'c9', 'create table z (a int)', 'restored')`, now.Add(-10*time.Minute)); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(func() { flagRaceHook = nil })
	first := run() // race: runs again
	flagRaceHook = nil
	second := run() // the row now exists, scope off: computed path
	if !reflect.DeepEqual(first, second) {
		t.Errorf("yarışlı sonuç hesaplanan yoldan farklı:\n %v\n %v", first, second)
	}
	if fired == 0 {
		t.Fatal("kanca çalışmadı")
	}
	if len(first) != 2 { // a DROP row and a restore row (whose verb is CREATE from the first word of sql_query)
		t.Errorf("beklenen 2 DDL satırı, gelen %d: %v", len(first), first)
	}
}
