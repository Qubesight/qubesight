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

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/testutil"
)

// Count mode (report_aggregate.go): the report gives the same rows and counts as the question-answer's "most accessed tables" answer; both from the dashboard
// summary (whole history, fast path) and from the raw table (filtered/ranged). A DB_ACCESS row counts as event_count executions.
func TestAggregateReportMatchesAssistantTop(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	insertEvents(t, conn, []testEvent{
		{ts: "2026-10-01 10:00:00", user: "ALI", verb: "SELECT", sql: "SELECT * FROM maas", objects: "maas", db: "ik"},
		{ts: "2026-10-01 10:01:00", user: "ALI", verb: "SELECT", sql: "SELECT * FROM maas", objects: "maas", db: "ik"},
		{ts: "2026-10-02 10:00:00", user: "VELI", verb: "SELECT", sql: "SELECT * FROM personel", objects: "personel, maas", db: "ik"},
		{ts: "2026-10-02 10:01:00", user: "VELI", verb: "SELECT", sql: "SELECT * FROM personel", objects: "personel", db: "ik"},
		{ts: "2026-10-02 10:02:00", user: "VELI", verb: "SELECT", sql: "SELECT * FROM personel", objects: "personel", db: "ik"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	llm := &fakeLLM{plans: map[string]assistantPlan{"en çok erişilen tablolar hangileri?": emptyPlan()}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	s := NewAssistantService(&Assurance{GM: gm})
	res, err := s.ask(ctx, "en çok erişilen tablolar hangileri?", map[string]bool{}, 25)
	if err != nil || res.Report == nil || res.Report.GroupBy != "object" || res.Report.Name != askRepAllSQL {
		t.Fatalf("Raporda aç sayım kipini taşımalı: %+v %v", res.Report, err)
	}
	want := map[string]string{}
	for _, b := range res.ByGroup {
		want[b.Key] = jsonNum(b.Count)
	}
	run := func(fast bool, where string, args ...any) []map[string]any {
		w := httptest.NewRecorder()
		gm.respondAggregateReport(w, ctx, GuardiumReportExecuteRequest{ReportName: askRepAllSQL}, "object", where, args, nil, fast,
			"2020-01-01 00:00:00", time.Now().UTC().Format("2006-01-02 15:04:05"), 50, 1, time.Now())
		var body struct {
			Columns []string         `json:"columns"`
			Data    []map[string]any `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("yanıt: %v %s", err, w.Body.String())
		}
		if len(body.Columns) != 4 || body.Columns[0] != "Object Name" || body.Columns[1] != "Event Count" {
			t.Fatalf("kolonlar (zaman kolonu yok, olay sayısı var): %v", body.Columns)
		}
		return body.Data
	}
	for _, fast := range []bool{true, false} {
		rows := run(fast, "sql_timestamp >= toDateTime64(?, 3) AND request_type IN ('DB_SQL','DB_ACCESS')", "2020-01-01 00:00:00")
		if len(rows) != len(want) || rows[0]["Event Count"] != "3" {
			t.Fatalf("hızlı=%v: %v, cevap %v", fast, rows, want)
		}
		for _, r := range rows {
			if want[r["Object Name"].(string)] != r["Event Count"] {
				t.Fatalf("hızlı=%v: %v cevaptakinden farklı (%v)", fast, r, want)
			}
		}
	}
	// The raw path applies the range and filter: only 1 October -> only maas (2).
	rows := run(false, "sql_timestamp < toDateTime64(?, 3) AND request_type IN ('DB_SQL','DB_ACCESS')", "2026-10-02 00:00:00")
	if len(rows) != 1 || rows[0]["Object Name"] != "maas" || rows[0]["Event Count"] != "2" {
		t.Fatalf("aralıklı sayım: %v", rows)
	}
}

func jsonNum(n uint64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// The fast path is chosen only with whole history + SQL events + exact user name; any other filter, search or short range goes to the raw table.
func TestAggFastUsers(t *testing.T) {
	now := time.Now().UTC().Format("2006-01-02 15:04:05")
	req := GuardiumReportExecuteRequest{TargetIP: "qubesight"}
	if u, ok := aggFastUsers(req, map[string]any{"request_type": sqlOnly, "db_user": "=ROOT", "group_by": "object"}, "", "2020-01-01 00:00:00", now); !ok || len(u) != 1 || u[0] != "ROOT" { // raw spelling; the SQL side (foldSQL) folds
		t.Fatalf("tam kullanıcı: %v %v", u, ok)
	}
	if u, ok := aggFastUsers(req, map[string]any{"request_type": sqlOnly, "db_user": "~(?i)^(ali|veli)$"}, "", "2020-01-01 00:00:00", now); !ok || len(u) != 2 {
		t.Fatalf("soru-cevabın çoklu kullanıcısı: %v %v", u, ok)
	}
	for name, c := range map[string]struct {
		p      map[string]any
		search string
		from   string
	}{
		"içerir":     {map[string]any{"request_type": sqlOnly, "db_user": "ROO"}, "", "2020-01-01 00:00:00"},
		"başka":      {map[string]any{"request_type": sqlOnly, "db_name": "=ik"}, "", "2020-01-01 00:00:00"},
		"arama":      {map[string]any{"request_type": sqlOnly}, "maas", "2020-01-01 00:00:00"},
		"aralık":     {map[string]any{"request_type": sqlOnly}, "", "2026-01-01 00:00:00"},
		"tür yok":    {map[string]any{}, "", "2020-01-01 00:00:00"},
		"ihlal türü": {map[string]any{"request_type": "=POLICY_VIOLATION"}, "", "2020-01-01 00:00:00"},
	} {
		if _, ok := aggFastUsers(req, c.p, c.search, c.from, now); ok {
			t.Fatalf("%s: hızlı yol seçilmemeli", name)
		}
	}
}

// In every dimension the "most" answer and the count mode of "Open in report" give the same rows and counts (2.0.53 lab audit: database/client were counted by row
// count, user/program/operation type by the approximate-pattern summary). A DB_ACCESS row is event_count executions; a row with an empty user
// is counted as "-".
func TestAssistantTopMatchesReportEveryDim(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	insertEvents(t, conn, []testEvent{
		{ts: "2026-10-01 10:00:00", user: "ALI", ip: "10.0.0.1", serverIP: "10.1.0.1", verb: "SELECT", sql: "SELECT * FROM maas", objects: "maas", db: "ik", program: "psql"},
		{ts: "2026-10-01 10:01:00", user: "ALI", ip: "10.0.0.1", serverIP: "10.1.0.1", verb: "UPDATE", sql: "UPDATE maas SET a=1", objects: "maas", db: "ik", program: "psql"},
		{ts: "2026-10-02 10:00:00", reqType: "DB_ACCESS", eventCount: 5, user: "VELI", ip: "10.0.0.2", serverIP: "10.1.0.2", verb: "SELECT", objects: "personel", db: "crm", program: "jdbc"},
		{ts: "2026-10-02 10:01:00", user: "", ip: "10.0.0.2", serverIP: "10.1.0.2", verb: "SET", sql: "SET x=1", db: "crm", program: "jdbc"},
		{ts: "2026-10-03 10:00:00", reqType: "POLICY_VIOLATION", user: "ALI", ip: "10.0.0.1", serverIP: "10.1.0.1", verb: "SELECT", sql: "SELECT * FROM maas", objects: "maas", db: "ik"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	dims := []string{"user", "database", "client", "server", "program", "operation", "object"}
	plans := map[string]assistantPlan{}
	for _, d := range dims {
		p := emptyPlan()
		p.Answer, p.GroupBy = "top", d
		plans["en çok "+d] = p
	}
	veli := emptyPlan()
	veli.Users, veli.Answer = []string{"VELI"}, "last"
	plans["VELI en son ne yaptı"] = veli
	llm := &fakeLLM{plans: plans}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	s := NewAssistantService(&Assurance{GM: gm})
	now := time.Now().UTC().Format("2006-01-02 15:04:05")
	// User only: the exact row count from the dashboard summary (a DB_ACCESS row is one row; like the report's count_only count), the last event in the list.
	if res, err := s.ask(ctx, "VELI en son ne yaptı", map[string]bool{}, 25); err != nil || !res.Summary || res.Total != 1 || len(res.Events) != 1 {
		t.Fatalf("yalnız kullanıcı özetten: özet=%v toplam=%d olay=%d (%v)", res.Summary, res.Total, len(res.Events), err)
	}
	for _, d := range dims {
		res, err := s.ask(ctx, "en çok "+d, map[string]bool{}, 25)
		if err != nil || res.Report == nil || res.Report.GroupBy != d || res.Report.Name != askRepAllSQL {
			t.Fatalf("%s: rapor sayım kipinde açılmalı: %+v %v", d, res.Report, err)
		}
		var got []string
		for _, b := range res.ByGroup {
			got = append(got, b.Key+"="+jsonNum(b.Count))
		}
		_, _, fastOK := aggFastSource(d, nil)
		for _, fast := range []bool{true, false} {
			if fast && !fastOK {
				continue
			}
			w := httptest.NewRecorder()
			gm.respondAggregateReport(w, ctx, GuardiumReportExecuteRequest{ReportName: askRepAllSQL}, d,
				"sql_timestamp >= toDateTime64(?, 3) AND request_type IN ('DB_SQL','DB_ACCESS')", []any{"2020-01-01 00:00:00"}, nil, fast, "2020-01-01 00:00:00", now, 50, 1, time.Now())
			var body struct {
				Columns []string         `json:"columns"`
				Data    []map[string]any `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Columns) != 4 {
				t.Fatalf("%s: yanıt: %v %s", d, err, w.Body.String())
			}
			var rep []string
			for _, r := range body.Data {
				rep = append(rep, r[body.Columns[0]].(string)+"="+r["Event Count"].(string))
			}
			if strings.Join(rep, ",") != strings.Join(got, ",") {
				t.Fatalf("%s (hızlı=%v): rapor %v | cevap %v", d, fast, rep, got)
			}
		}
	}
}

// The operation type filter is the same definition as the report of "Open in report" (command class + partial verb): a CREATE TABLE inside sp_executesql is in the EXEC
// class, not counted as DDL (2.0.53 lab: answer 863, report 858). The answer's and the report's count and first/last event must be the same.
func TestAssistantOpFilterMatchesReport(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, "")
	if err := gm.ReportCatalog.EnsureAuditTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	insertEvents(t, conn, []testEvent{
		{ts: "2026-03-02 10:00:00", user: "SA", verb: "CREATE TABLE", sql: "create table #t(a int)", db: "master", serverIP: "10.1.0.1"},
		{ts: "2026-03-03 10:00:00", user: "SA", verb: "DROP TABLE", sql: "drop table #t", db: "master", serverIP: "10.1.0.1"},
		{ts: "2026-03-04 10:00:00", user: "SA", verb: "EXECUTE", sql: "sp_executesql N'create table #x(a int)'", db: "master", serverIP: "10.1.0.1"},
		{ts: "2026-03-05 10:00:00", user: "SA", verb: "", sql: "  ALTER TABLE t ADD b int", db: "master", serverIP: "10.1.0.1"},
		{ts: "2026-03-06 10:00:00", user: "SA", verb: "SELECT", sql: "SELECT 'drop table x'", db: "master", serverIP: "10.1.0.1"},
		{ts: "2026-03-07 10:00:00", user: "SA", verb: "DROP USER", sql: "DROP USER [semih]", db: "master", serverIP: "10.1.0.1"},
		{ts: "2026-03-08 10:00:00", user: "SA", verb: "SELECT", sql: "SELECT * FROM yok", db: "master", serverIP: "10.1.0.1", succeeded: "FALSE"},
		{ts: "2026-03-09 10:00:00", user: "SA", verb: "UPDATE", sql: "UPDATE t SET a=1", db: "master", serverIP: "10.1.0.1", succeeded: "PARTIAL"},
	})
	ddl := emptyPlan()
	ddl.Operations, ddl.From, ddl.To = []string{"ddl"}, "2026-03-01", "2026-03-31"
	drop := emptyPlan()
	drop.Operations, drop.From, drop.To = []string{"drop"}, "2026-03-01", "2026-03-31"
	failed := emptyPlan()
	failed.From, failed.To = "2026-03-01", "2026-03-31"
	llm := &fakeLLM{plans: map[string]assistantPlan{"mart 2026 DDL": ddl, "mart 2026 DROP komutları": drop, "mart 2026 başarısız sorgular": failed}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	s := NewAssistantService(&Assurance{GM: gm})
	for q, want := range map[string]uint64{"mart 2026 DDL": 4, "mart 2026 DROP komutları": 2, "mart 2026 başarısız sorgular": 2} {
		res, err := s.ask(ctx, q, map[string]bool{}, 25)
		if err != nil || res.Report == nil || res.Total != want {
			t.Fatalf("%s: cevap %d (beklenen %d) %+v %v", q, res.Total, want, res.Report, err)
		}
		params := map[string]any{}
		for _, p := range res.Report.Params {
			params[p.Key] = p.Value
		}
		body, _ := json.Marshal(map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": res.Report.Name,
			"from_date": res.Report.From.UTC().Format("2006-01-02T15:04:05.000Z"), "to_date": res.Report.To.UTC().Format("2006-01-02T15:04:05.000Z"),
			"fetch_size": 50, "index_from": 1, "parameters": params, "sort_column": "time", "sort_order": "DESC"})
		w := httptest.NewRecorder()
		gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(body))))
		var out struct {
			Data  []map[string]any `json:"data"`
			Error string           `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Error != "" {
			t.Fatalf("%s: rapor: %v %s", q, err, w.Body.String())
		}
		if uint64(len(out.Data)) != res.Total {
			t.Fatalf("%s: rapor %d satır, cevap %d (%s %v)", q, len(out.Data), res.Total, res.Report.Name, params)
		}
	}
}

func TestRegexLiteralWords(t *testing.T) {
	for re, want := range map[string]string{
		`(?i)\bDROP\s+DATABASE`:   "DROP,DATABASE",
		`(?i)\bGRANT\b`:           "GRANT",
		`(?i)(maaş|maas)`:         "",
		`~^(DDL|SELECT)$`:         "",
		`(?i)^(DROP)\b`:           "",
		`(?i)\bxp_cmdshell\b`:     "xp_cmdshell",
		`(?i)\bBULK\s+INSERT`:     "BULK,INSERT",
		`(?i)a.b`:                 "",
		`(?i)\bON\s+ALL\s+SERVER`: "ALL,SERVER",
	} {
		if got := strings.Join(regexLiteralWords(re), ","); got != want {
			t.Errorf("%s: %q, beklenen %q", re, got, want)
		}
	}
}

func TestRegexPrefixAlternatives(t *testing.T) {
	for re, want := range map[string]string{
		`(?i)^(DROP)\b`:                       "DROP",
		`(?i)^(DROP|GRANT)\b`:                 "DROP,GRANT",
		`^(FALSE|PARTIAL)$`:                   "",
		`(?i)^(DROP TABLE)\b`:                 "DROP TABLE",
		`(?i)\bDROP\s+TABLE`:                  "",
		`^(DB_SQL|DB_ACCESS)`:                 "DB_SQL,DB_ACCESS",
		`(?i)^(a.b|c)\b`:                      "",
		`(?i)(salary)`:                        "salary",
		`(?i)(maaş|maas)`:                     "maaş,maas",
		`(?i)(dbo\.maas)`:                     "dbo.maas",
		`(?i)(a.*b)`:                          "",
		`(?i)(^|,)\s*(salary|dbo\.x)\s*(,|$)`: "salary,dbo.x",
		`(?i)(^|,)\s*(a.b)\s*(,|$)`:           "",
	} {
		if got := strings.Join(regexPrefixAlternatives(re), ","); got != want {
			t.Errorf("%s: %q, beklenen %q", re, got, want)
		}
	}
}

// Candidate keys are selected without FINAL: if a row's new version no longer matches the filter the old version becomes a candidate, the page query (FINAL) eliminates it;
// if the candidates run out this way the candidate set is enlarged. The newest 6 of 7 X rows were updated to Y: the first page is only the remaining X row.
func TestReportCandidatePagingSkipsObsoleteVersions(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, "")
	if err := gm.ReportCatalog.EnsureAuditTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	ins := func(id string, ts time.Time, user string, recvAgo int) {
		if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, verb, sql_query, source)
			VALUES (?, now64(3) - toIntervalSecond(?), ?, 'DB_SQL', ?, 'SELECT', 'SELECT 1', 'test')`, id, recvAgo, ts, user); err != nil {
			t.Fatal(err)
		}
	}
	var ids []string
	for i := 0; i < 7; i++ {
		ids = append(ids, uuid.NewString())
		ins(ids[i], base.Add(time.Duration(i)*time.Minute), "X", 600)
	}
	for i := 1; i < 7; i++ { // the new version of the newest 6 rows: user Y
		ins(ids[i], base.Add(time.Duration(i)*time.Minute), "Y", 60)
	}
	body, _ := json.Marshal(map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": "SQL Aktivitesi (Tümü)",
		"from_date": "2026-02-28T00:00:00.000Z", "to_date": "2026-03-02T00:00:00.000Z", "fetch_size": 2, "index_from": 1,
		"parameters": map[string]any{"request_type": sqlOnly, "db_user": "=X"}, "sort_column": "time", "sort_order": "DESC"})
	w := httptest.NewRecorder()
	gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(body))))
	var out struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Data) != 1 || out.Data[0]["DB User Name"] != "X" {
		t.Fatalf("ilk sayfa yalnız kalan X satırı olmalı: %v %s", err, w.Body.String())
	}
	// Count mode with a text filter (keyed FINAL path): old X versions are not counted.
	w = httptest.NewRecorder()
	gm.respondAggregateReport(w, ctx, GuardiumReportExecuteRequest{ReportName: askRepAllSQL}, "user",
		"sql_timestamp >= toDateTime64(?, 3) AND positionCaseInsensitiveUTF8(sql_query, ?) > 0", []any{"2026-02-28 00:00:00", "select"}, nil, false,
		"2026-02-28 00:00:00", "2026-03-02 00:00:00", 50, 1, time.Now())
	var agg struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &agg); err != nil || len(agg.Data) != 2 || agg.Data[0]["DB User Name"] != "Y" || agg.Data[0]["Event Count"] != "6" ||
		agg.Data[1]["DB User Name"] != "X" || agg.Data[1]["Event Count"] != "1" {
		t.Fatalf("sayım kipi: %v %s", err, w.Body.String())
	}
}
