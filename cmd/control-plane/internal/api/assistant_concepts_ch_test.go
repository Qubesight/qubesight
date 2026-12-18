// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/testutil"
)

// 2.0.119 WP-E2 concept queries on REAL ClickHouse: off-hours (toTimeZone binding), sensitive group (has(?, ...) array), row threshold (text
// columns), dormant accounts (dash_facts_hourly) and the failed -> successful login sequence (windowFunnel). For every concept Q&A (ask) and
// "Open the report" (qs_* parameters) must return the SAME rows. Skipped if ClickHouse or PostgreSQL is missing.

type conceptEnv struct {
	s    *AssistantService
	gm   *GuardiumManager
	ctx  context.Context
	fake *fakeLLM
}

func newConceptEnv(t *testing.T, questions ...string) (*conceptEnv, func(evs []testEvent)) {
	t.Helper()
	if os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR") == "" {
		t.Skip("QUBESIGHT_TEST_CLICKHOUSE_ADDR tanımlı değil")
	}
	capabilities.SetLicenseCheck(func() bool { return true })
	t.Cleanup(func() { capabilities.SetLicenseCheck(nil) })
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, "")
	ctx := context.Background()
	if err := gm.ReportCatalog.EnsureAuditTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	a := &Assurance{GM: gm}
	an := NewAnalysisService(a)
	if err := an.ensureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	plans := map[string]assistantPlan{}
	for _, q := range questions {
		plans[q] = emptyPlan() // the concepts come out of the question (rules): the model only returns an empty plan
	}
	llm := &fakeLLM{plans: plans}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	env := &conceptEnv{s: NewAssistantService(a), gm: gm, ctx: ctx, fake: llm}
	seed := func(evs []testEvent) {
		insertEvents(t, conn, evs)
		if err := an.ensureBackfill(ctx); err != nil {
			t.Fatal(err)
		}
		if err := gm.dashRefresh(ctx); err != nil {
			t.Fatal(err)
		}
	}
	return env, seed
}

// reportRows: "Open the report" = the report handler with the parameters of askResult.Report.
func (e *conceptEnv) reportRows(t *testing.T, rep *AskReport) []map[string]any {
	t.Helper()
	if rep == nil {
		t.Fatal("cevapta rapor yok")
	}
	params := map[string]any{}
	for _, p := range rep.Params {
		params[p.Key] = p.Value
	}
	body, _ := json.Marshal(map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": rep.Name, "fetch_size": 5000,
		"from_date": rep.From.UTC().Format(time.RFC3339), "to_date": rep.To.UTC().Format(time.RFC3339), "parameters": params})
	w := httptest.NewRecorder()
	e.gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(body))))
	var out struct {
		Data []map[string]any `json:"data"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("rapor %q params=%v: %d %s", rep.Name, params, w.Code, w.Body)
	}
	return out.Data
}

func ccSorted(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

func ccAskSQLs(res askResult) []string {
	var out []string
	for _, ev := range res.Events {
		out = append(out, ev.SQL)
	}
	return ccSorted(out)
}

func ccReportSQLs(rows []map[string]any) []string {
	var out []string
	for _, r := range rows {
		out = append(out, strings.TrimSpace(ccStr(r["Full Sql"])))
	}
	return ccSorted(out)
}

func ccStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func ccFilter(res askResult, key string) *askFilter {
	for i := range res.Plan.Filters {
		if res.Plan.Filters[i].Key == key {
			return &res.Plan.Filters[i]
		}
	}
	return nil
}

// day: n days before today (UTC), at hour h:00.
func ccDayAt(daysAgo, hour int) string {
	d := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -daysAgo)
	return d.Add(time.Duration(hour) * time.Hour).Format("2006-01-02 15:04:05")
}

func ccWeekdayAgo(wd time.Weekday, min int) int {
	for n := min; n < min+14; n++ {
		if time.Now().UTC().AddDate(0, 0, -n).Weekday() == wd {
			return n
		}
	}
	return min
}

func ccWeekdayNotWeekend(min int) int {
	for n := min; n < min+14; n++ {
		w := time.Now().UTC().AddDate(0, 0, -n).Weekday()
		if w != time.Saturday && w != time.Sunday {
			return n
		}
	}
	return min
}

func TestConceptOffHoursOnClickHouse(t *testing.T) {
	q := "DDL statements after hours in the last 30 days"
	env, seed := newConceptEnv(t, q)
	wd, sat := ccWeekdayNotWeekend(3), ccWeekdayAgo(time.Saturday, 3)
	base := testEvent{db: "crm", serverType: "ORACLE", serverIP: "10.0.0.5", verb: "CREATE"}
	mk := func(ts, user, sql string) testEvent { e := base; e.ts, e.user, e.sql = ts, user, sql; return e }
	evs := []testEvent{
		mk(ccDayAt(wd, 3), "a", "CREATE TABLE off_night (x int)"),
		mk(ccDayAt(wd, 12), "b", "CREATE TABLE on_noon (x int)"),
		mk(ccDayAt(wd, 22), "d", "CREATE TABLE off_evening (x int)"),
		mk(ccDayAt(sat, 12), "c", "CREATE TABLE off_weekend (x int)"),
	}
	seed(evs)
	res, err := env.s.ask(env.ctx, q, map[string]bool{}, 500)
	if err != nil {
		t.Fatal(err)
	}
	f := ccFilter(res, "offhours")
	if f == nil {
		t.Fatalf("mesai dışı süzgeci yok: %+v / notlar %+v", res.Plan.Filters, res.Unsupported)
	}
	mode, cfg, ok := decodeOffHours(f.Value)
	if !ok || mode != conceptOffHours {
		t.Fatalf("süzgeç değeri: %q", f.Value)
	}
	loc, err := time.LoadLocation(cfg.TZ)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, e := range evs {
		ts := parseTS(t, e.ts).In(loc)
		off := ts.Hour() < cfg.Start || ts.Hour() >= cfg.End || (cfg.WeekdaysOnly && (ts.Weekday() == time.Saturday || ts.Weekday() == time.Sunday))
		if off {
			want = append(want, e.sql)
		}
	}
	want = ccSorted(want)
	if len(want) == 0 || len(want) == len(evs) {
		t.Fatalf("senaryo ayırt edici değil (%s): beklenen %v", cfg.TZ, want)
	}
	if got := ccAskSQLs(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("ask mesai dışı satırları\n got %v\nwant %v", got, want)
	}
	if got := ccReportSQLs(env.reportRows(t, res.Report)); !reflect.DeepEqual(got, want) {
		t.Fatalf("rapor mesai dışı satırları (params %v)\n got %v\nwant %v", res.Report.Params, got, want)
	}
	// "within hours" is the complement.
	q2 := "DDL statements during business hours in the last 30 days"
	env.fake.mu.Lock()
	env.fake.plans[q2] = emptyPlan()
	env.fake.mu.Unlock()
	in, err := env.s.ask(env.ctx, q2, map[string]bool{}, 500)
	if err != nil {
		t.Fatal(err)
	}
	var wantIn []string
	for _, e := range evs {
		if !containsStr(want, e.sql) {
			wantIn = append(wantIn, e.sql)
		}
	}
	if got := ccAskSQLs(in); !reflect.DeepEqual(got, ccSorted(wantIn)) {
		t.Fatalf("ask mesai içi\n got %v\nwant %v", got, ccSorted(wantIn))
	}
}

func TestConceptSensitiveGroupOnClickHouse(t *testing.T) {
	q := "Reads of card numbers in the last 30 days"
	env, seed := newConceptEnv(t, q)
	if err := NewSensitiveService(env.gm).EnsureBuiltinGroups(env.ctx); err != nil {
		t.Fatal(err)
	}
	pg := env.gm.getDB()
	var gid int64
	if err := pg.QueryRow(`SELECT group_id FROM qubesight_groups WHERE group_key='class.pci' AND category='sensitive'`).Scan(&gid); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`INSERT INTO qs_group_objects (group_id, db_name, obj, source, level, added_by, is_new, reviewed_by, reviewed_at) VALUES ($1,'appdb','cards','manual','critical','t',false,'t',NOW())`, gid); err != nil {
		t.Fatal(err)
	}
	pgEv := testEvent{db: "appdb", serverType: "POSTGRESQL", serverIP: "10.0.0.9", verb: "SELECT"}
	mk := func(db, objects, sql string) testEvent {
		e := pgEv
		e.db, e.objects, e.sql, e.ts, e.user = db, objects, sql, ccDayAt(3, 10), "u"
		return e
	}
	seed([]testEvent{
		mk("appdb", "public.cards", "SELECT * FROM public.cards"),             // member (the public. prefix is dropped in PostgreSQL)
		mk("appdb", "billing.x, cards", "SELECT x FROM billing.x JOIN cards"), // a member is in the list
		mk("appdb", "other", "SELECT * FROM other"),                           // not a member
		mk("otherdb", "cards", "SELECT * FROM cards"),                         // the same name in another database: does not match
		mk("appdb", "", "SELECT 1"),                                           // its object is not registered: does not match
	})
	want := ccSorted([]string{"SELECT * FROM public.cards", "SELECT x FROM billing.x JOIN cards"})
	res, err := env.s.ask(env.ctx, q, map[string]bool{}, 500)
	if err != nil {
		t.Fatal(err)
	}
	if ccFilter(res, "sensitive") == nil {
		t.Fatalf("hassas süzgeci yok: %+v / %+v", res.Plan.Filters, res.Unsupported)
	}
	if got := ccAskSQLs(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("ask hassas\n got %v\nwant %v", got, want)
	}
	if got := ccReportSQLs(env.reportRows(t, res.Report)); !reflect.DeepEqual(got, want) {
		t.Fatalf("rapor hassas (params %v)\n got %v\nwant %v", res.Report.Params, got, want)
	}
}

func TestConceptRowThresholdOnClickHouse(t *testing.T) {
	q := "Users who deleted more than 1,000 rows in the last 30 days"
	env, seed := newConceptEnv(t, q)
	base := testEvent{db: "crm", serverType: "ORACLE", serverIP: "10.0.0.5", verb: "DELETE", user: "u"}
	mk := func(aff, sql string) testEvent {
		e := base
		e.recordsAffected, e.sql, e.ts = aff, sql, ccDayAt(3, 10)
		return e
	}
	seed([]testEvent{
		mk("1500", "DELETE FROM a"), mk("1001", "DELETE FROM b"), mk("1000", "DELETE FROM c"), mk("99999", "DELETE FROM d"),
		mk("", "DELETE FROM e"), mk("abc", "DELETE FROM f"), mk("999", "DELETE FROM g"),
	})
	want := ccSorted([]string{"DELETE FROM a", "DELETE FROM b", "DELETE FROM d"})
	res, err := env.s.ask(env.ctx, q, map[string]bool{}, 500)
	if err != nil {
		t.Fatal(err)
	}
	if ccFilter(res, "rows") == nil {
		t.Fatalf("satır süzgeci yok: %+v / %+v", res.Plan.Filters, res.Unsupported)
	}
	if got := ccAskSQLs(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("ask satır eşiği\n got %v\nwant %v", got, want)
	}
	if got := ccReportSQLs(env.reportRows(t, res.Report)); !reflect.DeepEqual(got, want) {
		t.Fatalf("rapor satır eşiği (params %v)\n got %v\nwant %v", res.Report.Params, got, want)
	}
	// The builder conditions work with bound parameters (the returned_data_count column too).
	conn := env.gm.Repo.Conn
	for _, kind := range []string{rowKindReturned, rowKindAffected, rowKindAny} {
		cond, args, ok := askRowsCond(kind, 1001)
		if !ok {
			t.Fatal(kind)
		}
		var n uint64
		if err := conn.QueryRow(env.ctx, `SELECT count() FROM global_db_activity_logs WHERE `+cond, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if kind != rowKindReturned && n != 3 {
			t.Fatalf("%s: %d satır, beklenen 3", kind, n)
		}
	}
}

func TestConceptDormantAccountsOnClickHouse(t *testing.T) {
	q := "Activity of dormant accounts in the last 30 days"
	env, seed := newConceptEnv(t, q)
	base := testEvent{db: "crm", serverType: "ORACLE", serverIP: "10.0.0.5", verb: "SELECT"}
	var evs []testEvent
	add := func(user string, daysAgo int, sql string) {
		e := base
		e.user, e.ts, e.sql = user, ccDayAt(daysAgo, 11), sql
		evs = append(evs, e)
	}
	for _, d := range []int{2, 3, 4, 5, 6} {
		add("BUSY", d, "SELECT busy")
	}
	add("rare", 7, "SELECT rare")
	add("rare2", 8, "SELECT rare2 a")
	add("rare2", 9, "SELECT rare2 b")
	add("edge", 10, "SELECT edge")
	add("edge", 11, "SELECT edge")
	add("edge", 12, "SELECT edge")
	add("over", 13, "SELECT over")
	add("over", 14, "SELECT over")
	add("over", 15, "SELECT over")
	add("over", 16, "SELECT over")
	seed(evs)
	var want []string
	for _, e := range evs {
		if e.user != "BUSY" && e.user != "over" {
			want = append(want, e.sql)
		}
	}
	want = ccSorted(want)
	res, err := env.s.ask(env.ctx, q, map[string]bool{}, 500)
	if err != nil {
		t.Fatal(err)
	}
	if ccFilter(res, "dormant") == nil {
		t.Fatalf("uykuda süzgeci yok: %+v / %+v", res.Plan.Filters, res.Unsupported)
	}
	if got := ccAskSQLs(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("ask uykuda\n got %v\nwant %v", got, want)
	}
	if got := ccReportSQLs(env.reportRows(t, res.Report)); !reflect.DeepEqual(got, want) {
		t.Fatalf("rapor uykuda (params %v)\n got %v\nwant %v", res.Report.Params, got, want)
	}
}

func TestConceptFailedThenSuccessfulLoginOnClickHouse(t *testing.T) {
	q := "Failed logins followed by a successful login from the same client in the last 7 days"
	env, seed := newConceptEnv(t, q)
	base := testEvent{db: "crm", serverType: "ORACLE", serverIP: "10.0.0.5", reqType: "SESSION_CONNECT", verb: "CONNECT", user: "u"}
	login := func(ip, ts, ok, sid string) testEvent {
		e := base
		e.ip, e.ts, e.succeeded, e.sessionID, e.sql = ip, ts, ok, sid, "LOGIN"
		return e
	}
	t1 := func(min int) string {
		return time.Now().UTC().Add(-48*time.Hour + time.Duration(min)*time.Minute).Format("2006-01-02 15:04:05")
	}
	seed([]testEvent{
		login("10.9.0.1", t1(0), "FALSE", "s1"), login("10.9.0.1", t1(1), "FALSE", "s2"), login("10.9.0.1", t1(3), "TRUE", "s3"), // matches (3 rows)
		login("10.9.0.2", t1(0), "FALSE", "s4"), login("10.9.0.2", t1(2), "FALSE", "s5"), // failed only
		login("10.9.0.3", t1(0), "TRUE", "s6"), login("10.9.0.3", t1(2), "FALSE", "s7"), // successful first: not a sequence
		login("10.9.0.4", t1(0), "FALSE", "s8"), login("10.9.0.4", t1(30), "TRUE", "s9"), // outside 10 min
	})
	res, err := env.s.ask(env.ctx, q, map[string]bool{}, 500)
	if err != nil {
		t.Fatal(err)
	}
	if ccFilter(res, "sequence") == nil {
		t.Fatalf("dizi süzgeci yok: %+v / %+v", res.Plan.Filters, res.Unsupported)
	}
	askIPs := map[string]int{}
	for _, ev := range res.Events {
		askIPs[ev.ClientIP]++
	}
	wantIPs := map[string]int{"10.9.0.1": 3}
	if !reflect.DeepEqual(askIPs, wantIPs) {
		t.Fatalf("ask dizi istemcileri %v, beklenen %v", askIPs, wantIPs)
	}
	repIPs := map[string]int{}
	for _, r := range env.reportRows(t, res.Report) {
		repIPs[strings.TrimSpace(ccStr(r["Client IP"]))]++
	}
	if !reflect.DeepEqual(repIPs, wantIPs) {
		t.Fatalf("rapor dizi istemcileri %v (params %v), beklenen %v", repIPs, res.Report.Params, wantIPs)
	}
}
