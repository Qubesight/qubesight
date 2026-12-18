// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// The ready session reports come out filled on the live Guardium stream (no session-open row, session information in the SQL rows): All Sessions and
// Successful Logins list every session once (its first record); Failed Login Attempts, with the same definition as the dashboards, counts the failed
// session row and the Guardium login failure with no partner, and does not count the paired exception. The template fix updates only an unchanged template.
func TestSessionReportsWorkOnLiveGuardiumData(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, "")
	if err := gm.ReportCatalog.EnsureAuditTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	at := func(m int) string { return now.Add(-time.Duration(m) * time.Minute).Format("2006-01-02 15:04:05.000") }
	insertEvents(t, conn, []testEvent{
		// Live: two sessions, no session-open row.
		{ts: at(50), reqType: "DB_SQL", user: "ADMIN", ip: "10.0.0.1", verb: "SELECT", sql: "SELECT 1", sessionID: "L1", sessionStart: at(50)},
		{ts: at(49), reqType: "DB_SQL", user: "ADMIN", ip: "10.0.0.1", verb: "SELECT", sql: "SELECT 2", sessionID: "L1", sessionStart: at(50)},
		{ts: at(40), reqType: "DB_SQL", user: "PWTEST1", ip: "10.0.0.2", verb: "INSERT", sql: "INSERT INTO t VALUES (1)", sessionID: "L2", sessionStart: at(40)},
		// Archive form: a session with a session-open row (successful) and a failed session row + paired exception (one attempt).
		{ts: at(30), reqType: "SESSION_CONNECT", user: "SYS", ip: "10.0.0.3", succeeded: "TRUE", sessionID: "A1"},
		{ts: at(29), reqType: "DB_SQL", user: "SYS", ip: "10.0.0.3", verb: "SELECT", sql: "SELECT 3", sessionID: "A1"},
		{ts: at(20), reqType: "SESSION_CONNECT", user: "ERP", ip: "10.0.0.4", succeeded: "FALSE", sessionID: "F1"},
		{ts: at(20), reqType: "EXCEPTION", user: "ERP", ip: "10.0.0.4", succeeded: "FALSE", sessionID: "F1", rule: "LOGIN_FAILED", errText: "LOGIN_FAILED: ORA-28001"},
		// A Guardium login failure with no partner (the session was never opened).
		{ts: at(10), reqType: "EXCEPTION", user: "?", ip: "10.0.0.5", succeeded: "FALSE", sessionID: "-", rule: "LOGIN_FAILED", errText: "LOGIN_FAILED: TNS-12505"},
		// Form coming from the archive: the login failure exception carries a session id; there is no session-open row. It is not a successful session.
		{ts: at(5), reqType: "EXCEPTION", user: "?", ip: "10.0.0.6", succeeded: "FALSE", sessionID: "X9", rule: "LOGIN_FAILED", errText: "LOGIN_FAILED: TNS-12505"},
	})
	run := func(name string) []string {
		t.Helper()
		def, _ := gm.ReportCatalog.Find(ctx, name)
		if def == nil {
			t.Fatalf("şablon yok: %s", name)
		}
		params := map[string]any{}
		for _, sp := range def.SavedParams {
			params[sp.Key] = sp.Value
		}
		body := map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": name,
			"from_date": now.Add(-2 * time.Hour).Format(time.RFC3339), "to_date": now.Add(time.Minute).Format(time.RFC3339),
			"fetch_size": 100, "index_from": 1, "parameters": params, "progressive": true}
		b, _ := json.Marshal(body)
		w := httptest.NewRecorder()
		gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(b))))
		var out struct {
			Data  []map[string]any `json:"data"`
			Error string           `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Error != "" {
			t.Fatalf("%s: %v %s", name, err, w.Body.String())
		}
		var keys []string
		for _, r := range out.Data {
			keys = append(keys, fmt.Sprintf("%v/%v", r["DB User Name"], r["Session ID"]))
		}
		sort.Strings(keys)
		return keys
	}
	if got := strings.Join(run("Tüm Oturumlar (Kaynak ve Süre)"), ","); got != "?/,?/X9,ADMIN/L1,ERP/F1,PWTEST1/L2,SYS/A1" {
		t.Fatalf("tüm oturumlar: %s", got)
	}
	if got := strings.Join(run("Başarılı Oturum Açmalar"), ","); got != "ADMIN/L1,PWTEST1/L2,SYS/A1" {
		t.Fatalf("başarılı oturum açmalar: %s", got)
	}
	// Failed: ERP's session row (the paired exception is not counted) and two TNS-12505 exceptions.
	if got := strings.Join(run("Başarısız Oturum Açma Denemeleri"), ","); got != "?/,?/X9,ERP/F1" {
		t.Fatalf("başarısız denemeler: %v", got)
	}

	// Template fix (2.0.75): an old-form, unchanged template is updated; a template whose range the user changed is not touched.
	old, _ := gm.ReportCatalog.Find(ctx, "Başarısız Oturum Açma Denemeleri")
	old.TimeRange, old.SavedParams, old.Columns = "30d", templateOldParams2075["Başarısız Oturum Açma Denemeleri"], templateOldSessCols2075
	custom, _ := gm.ReportCatalog.Find(ctx, "Veri Okuma (SELECT)")
	custom.TimeRange = "1y" // user choice
	for _, d := range []*ReportDefinition{old, custom} {
		data, _ := json.Marshal(d)
		if _, err := pg.ExecContext(ctx, `UPDATE report_definitions SET definition = $1 WHERE name_key = $2`, data, reportNameKey(d.Name)); err != nil {
			t.Fatal(err)
		}
	}
	n, err := gm.ReportCatalog.EnsureTemplateFixes(ctx)
	if err != nil || n != 1 {
		t.Fatalf("düzeltme: %d %v", n, err)
	}
	fixed, _ := gm.ReportCatalog.Find(ctx, "Başarısız Oturum Açma Denemeleri")
	if fixed.TimeRange != "7d" || len(fixed.SavedParams) != 1 || fixed.SavedParams[0].Key != "login_attempt" {
		t.Fatalf("düzeltilen şablon: %+v", fixed)
	}
	if kept, _ := gm.ReportCatalog.Find(ctx, "Veri Okuma (SELECT)"); kept.TimeRange != "1y" {
		t.Fatalf("kullanıcının seçimi korunmalı: %s", kept.TimeRange)
	}
	if n, _ := gm.ReportCatalog.EnsureTemplateFixes(ctx); n != 0 {
		t.Fatalf("düzeltme bir kez çalışmalı: %d", n)
	}
}
