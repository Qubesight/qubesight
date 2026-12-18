// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPruneDecisionKeepsUnverifiedDays(t *testing.T) {
	archived := map[string]uint64{"20240101": 10, "20240102": 5, "20240103": 7, "20240104": 3, "20240105": 0}
	totals := map[string]uint64{"20240101": 10, "20240102": 5, "20240103": 9, "20240105": 0} // 03: summary more, 04: not in the summary
	match := map[string]bool{"20240102": true}
	got, unsure := pruneDecision(archived, totals, match)
	want := map[string]bool{"20240102": true, "20240103": true, "20240104": true}
	if len(got) != len(want) || unsure != 2 {
		t.Fatalf("okunacak: %v (doğrulanamayan %d)", got, unsure)
	}
	for d := range want {
		if !got[d] {
			t.Fatalf("%s okunmalı: %v", d, got)
		}
	}
}

func TestFactsPredMapping(t *testing.T) {
	// User, client, database, success: the same column in the summary.
	for _, c := range []struct{ k, col, op, v, want string }{
		{"dbuser", "db_user", "eq", "ROOT", "toString(db_user)"},
		{"clientip", "client_ip", "contains", "10.0", "toString(client_ip)"},
		{"dbname", "db_name", "eq", "MASTER", "toString(db_name)"},
		{"succeeded", "succeeded", "eq", "FALSE", "toString(succeeded)"},
	} {
		cond, args, ok := factsPred(c.k, c.col, c.op, c.v, nil)
		if !ok || !strings.Contains(cond, c.want) || len(args) == 0 {
			t.Errorf("%s: %q %v %v", c.k, cond, args, ok)
		}
	}
	// Operation class: rows that are not SQL remain candidates.
	cond, _, ok := factsPred("commandclass", "", "eq", "DDL", nil)
	if !ok || !strings.Contains(cond, "toString(cls)") || !strings.Contains(cond, "request_type NOT IN ('DB_SQL','DB_ACCESS')") {
		t.Fatalf("işlem sınıfı: %q", cond)
	}
	// Request type: the derived LOGIN_FAILED is also tested as EXCEPTION.
	cond, args, ok := factsPred("requesttype", "request_type", "eq", "EXCEPTION", nil)
	if !ok || !strings.Contains(cond, "if(request_type = 'LOGIN_FAILED', 'EXCEPTION'") || len(args) != 2 {
		t.Fatalf("istek türü: %q %v", cond, args)
	}
	// Filters that have no exact counterpart in the summary do not take part in pruning.
	for _, k := range [][2]string{{"verb", "verb"}, {"sql", "sql_query"}, {"objects", "objects"}, {"servertype", "server_type"}, {"error", "error"}} {
		if _, _, ok := factsPred(k[0], k[1], "contains", "x", nil); ok {
			t.Errorf("%s budamaya katılmamalı", k[0])
		}
	}
}

func TestDayRangesCondMergesAdjacentDays(t *testing.T) {
	got := dayRangesCond(map[string]bool{"20260103": true, "20260101": true, "20260102": true, "20260110": true})
	want := "((sql_timestamp >= toDateTime64('2026-01-01 00:00:00', 3, 'UTC') AND sql_timestamp < toDateTime64('2026-01-04 00:00:00', 3, 'UTC')) OR " +
		"(sql_timestamp >= toDateTime64('2026-01-10 00:00:00', 3, 'UTC') AND sql_timestamp < toDateTime64('2026-01-11 00:00:00', 3, 'UTC')))"
	if got != want {
		t.Fatalf("aralıklar:\n%s\nbeklenen:\n%s", got, want)
	}
	if dayRangesCond(nil) != "0" {
		t.Fatal("boş küme hiç satır okumamalı")
	}
}

// Hot-tier pruning on a real ClickHouse: only the days the filter matches are read, the result is the same as without pruning; a late
// row arriving after the summary breaks the day's equality and that day is read (no row is lost).
func TestReportPruneHotDaysKeepsEveryRow(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	a := NewAssurance(gm)
	day := func(n int) string { return time.Now().UTC().AddDate(0, 0, -n).Format("2006-01-02") + " 10:00:00" }
	insertEvents(t, conn, []testEvent{
		{ts: day(12), user: "ALI", verb: "DROP TABLE", sql: "DROP TABLE a1", db: "crm"},
		{ts: day(12), user: "ALI", verb: "DROP TABLE", sql: "DROP TABLE a2", db: "crm"},
		{ts: day(11), user: "VELI", verb: "SELECT", sql: "SELECT 1", db: "crm"},
		{ts: day(10), user: "ALI", verb: "SELECT", sql: "SELECT 2", db: "crm"},
		{ts: day(10), user: "VELI", verb: "SELECT", sql: "SELECT 3", db: "crm"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	from, to := time.Now().UTC().AddDate(0, 0, -20), time.Now().UTC()
	fromStr, toStr := from.Format("2006-01-02 15:04:05"), to.Format("2006-01-02 15:04:05")
	conds, args := []string{"toString(db_user) = ?"}, []any{"ALI"}
	count := func(user string) uint64 {
		t.Helper()
		pctx := gm.withColdRange(gm.withColdPrune(ctx, fromStr, toStr, conds, args), fromStr, toStr)
		q := "SELECT count() FROM global_db_activity_logs FINAL WHERE sql_timestamp >= toDateTime64(?, 3) AND sql_timestamp <= toDateTime64(?, 3) AND db_user = ?"
		var n uint64
		if err := conn.QueryRow(pctx, coldSQL(pctx, q), fromStr, toStr, user).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if coldUsed(pctx) {
			t.Fatal("arşiv kapalıyken soğuk kaynak kullanılmış sayılmamalı")
		}
		return n
	}
	p, ok := a.ColdTier.PruneDays(ctx, from, to, conds, args)
	key := func(n int) string { return strings.ReplaceAll(day(n)[:10], "-", "") }
	if !ok || p.coldDays != nil || p.hotCond != dayRangesCond(map[string]bool{key(12): true, key(10): true}) {
		t.Fatalf("budama: %+v %v", p, ok)
	}
	if n := count("ALI"); n != 3 {
		t.Fatalf("ALI budamayla %d olay, beklenen 3", n)
	}
	// After the summary, ALI's late row on day 11: the day cannot be verified, it is read.
	insertEvents(t, conn, []testEvent{{ts: day(11), user: "ALI", verb: "SELECT", sql: "SELECT late", db: "crm", receivedNow: true}})
	if n := count("ALI"); n != 4 {
		t.Fatalf("geç satırla ALI %d olay, beklenen 4 (geç gün okunmalı)", n)
	}
}

// In question-answering the operation-type filter prunes days with the dashboard summary's command class: only the days the class appears on are read, the result
// is the same as without pruning; the day of a late row arriving after the summary cannot be verified and is read.
func TestAskOpFilterPrunesDays(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	a := NewAssurance(gm)
	day := func(n int) string { return time.Now().UTC().AddDate(0, 0, -n).Format("2006-01-02") + " 10:00:00" }
	insertEvents(t, conn, []testEvent{
		{ts: day(12), user: "ALI", verb: "UPDATE", sql: "UPDATE salary SET a = 1", db: "crm"},
		{ts: day(11), user: "VELI", verb: "SELECT", sql: "SELECT 1", db: "crm"},
		{ts: day(10), user: "ALI", verb: "SELECT", sql: "SELECT 2", db: "crm"},
		// A non-SQL row (a session login) does not break day pruning: the answer counts only SQL executions.
		{ts: day(9), reqType: "SESSION_CONNECT", user: "ALI", ip: "10.0.0.1", succeeded: "TRUE"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	from, to := time.Now().UTC().AddDate(0, 0, -20), time.Now().UTC()
	fc, fa := askOpFactsCond([]string{"UPDATE"})
	p, ok := a.ColdTier.PruneDays(ctx, from, to, []string{fc}, fa)
	key := func(n int) string { return strings.ReplaceAll(day(n)[:10], "-", "") }
	if !ok || p.hotCond != dayRangesCond(map[string]bool{key(12): true}) {
		t.Fatalf("işlem türü budaması: %+v %v", p, ok)
	}
	plan := emptyPlan()
	plan.Operations, plan.From, plan.To = []string{"update"}, from.Format("2006-01-02"), to.AddDate(0, 0, 1).Format("2006-01-02")
	q := plan.From + " ile " + plan.To + " arasında yapılan UPDATE'ler"
	llm := &fakeLLM{plans: map[string]assistantPlan{q: plan}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	total := func() uint64 {
		t.Helper()
		res, err := NewAssistantService(a).ask(ctx, q, map[string]bool{}, 25)
		if err != nil {
			t.Fatal(err)
		}
		return res.Total
	}
	if n := total(); n != 1 {
		t.Fatalf("budamayla %d UPDATE, beklenen 1", n)
	}
	insertEvents(t, conn, []testEvent{{ts: day(11), user: "ALI", verb: "UPDATE", sql: "UPDATE salary SET a = 2", db: "crm", receivedNow: true}})
	if n := total(); n != 2 {
		t.Fatalf("geç satırla %d UPDATE, beklenen 2 (geç gün okunmalı)", n)
	}
}

// User Activity Summary: the counts computed from the dashboard summary are the same as those computed from the raw table (first/last seen at hour precision).
func TestUserSummaryFromFactsMatchesRaw(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	day := func(n int, hm string) string {
		return time.Now().UTC().AddDate(0, 0, -n).Format("2006-01-02") + " " + hm + ":00"
	}
	insertEvents(t, conn, []testEvent{
		{ts: day(40, "10:00"), reqType: "SESSION_CONNECT", user: "ALI", ip: "10.0.0.1", succeeded: "TRUE"},
		{ts: day(40, "10:01"), reqType: "SESSION_CONNECT", user: "ALI", ip: "10.0.0.2", succeeded: "FALSE"},
		{ts: day(40, "10:02"), user: "ALI", ip: "10.0.0.1", verb: "SELECT", sql: "SELECT 1", eventCount: 3},
		{ts: day(20, "11:00"), user: "ALI", ip: "10.0.0.1", verb: "DROP TABLE", sql: "DROP TABLE x", succeeded: "FALSE"},
		{ts: day(20, "11:05"), user: "VELI", ip: "10.0.0.9", verb: "INSERT", sql: "INSERT INTO t VALUES (1)", eventCount: 2},
		{ts: day(5, "09:00"), reqType: "EXCEPTION", user: "VELI", ip: "10.0.0.9", sql: "boom"},
		{ts: day(5, "09:01"), reqType: "POLICY_VIOLATION", user: "VELI", ip: "10.0.0.9", sql: "INSERT INTO t VALUES (1)", rule: "r1"},
		{ts: day(5, "09:02"), reqType: "GUARDIUM_LOGIN", user: "cli", ip: "10.0.0.5"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	fromStr := time.Now().UTC().AddDate(0, 0, -60).Format("2006-01-02 15:04:05")
	toStr := time.Now().UTC().Format("2006-01-02 15:04:05")
	def := &ReportDefinition{Name: askRepUserSum, Summary: "user"}
	req := GuardiumReportExecuteRequest{ReportName: askRepUserSum}
	decode := func(rec *httptest.ResponseRecorder) map[string]map[string]any {
		var out struct {
			Data   []map[string]any `json:"data"`
			Notice string           `json:"notice"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("yanıt: %s", rec.Body.String())
		}
		m := map[string]map[string]any{}
		for _, r := range out.Data {
			m[fmt.Sprint(r["DB User Name"])] = r
		}
		return m
	}
	fast := httptest.NewRecorder()
	if !gm.respondSummaryFromFacts(fast, ctx, req, def, nil, nil, fromStr, toStr, 250, 1, time.Now()) {
		t.Fatal("uzun aralıkta özet yolu kullanılmalı")
	}
	if !strings.Contains(fast.Body.String(), `"notice"`) {
		t.Fatal("saat hassasiyeti bildirilmeli")
	}
	slow := httptest.NewRecorder()
	gm.respondSummaryReport(slow, ctx, req, def, "sql_timestamp >= toDateTime64(?, 3) AND sql_timestamp <= toDateTime64(?, 3)", []interface{}{fromStr, toStr}, fromStr, toStr, 250, 1, time.Now())
	f, s := decode(fast), decode(slow)
	if len(f) != 2 || len(s) != 2 {
		t.Fatalf("kullanıcılar: özet %v / ham %v", f, s)
	}
	for u, sr := range s {
		fr := f[u]
		for col, v := range sr {
			if col == "First Seen" || col == "Last Seen" {
				continue
			}
			if fmt.Sprint(fr[col]) != fmt.Sprint(v) {
				t.Errorf("%s %s: özet %v, ham %v", u, col, fr[col], v)
			}
		}
	}
	// If the summary is not current (the cursor is behind the raw table: rows not yet processed) it is computed from the raw table.
	insertEvents(t, conn, []testEvent{{ts: day(1, "08:00"), user: "ALI", verb: "SELECT", sql: "SELECT 9", receivedAgo: -time.Hour}})
	if gm.respondSummaryFromFacts(httptest.NewRecorder(), ctx, req, def, nil, nil, fromStr, toStr, 250, 1, time.Now()) {
		t.Fatal("özet güncel değilken ham tablodan hesaplanmalı")
	}
	// The summary path is not used on a short range (minutes/seconds are needed).
	short := time.Now().UTC().AddDate(0, 0, -7).Format("2006-01-02 15:04:05")
	if gm.respondSummaryFromFacts(httptest.NewRecorder(), ctx, req, def, nil, nil, short, toStr, 250, 1, time.Now()) {
		t.Fatal("kısa aralık ham tablodan hesaplanmalı")
	}
}

// The summary path of question-answering: if all the filters are in the summary the total and distributions come from the full days the summary holds, the remaining days (the ends, today,
// a day on which a late row arrived after the summary) are read from the raw table. The answer is exactly the same as a raw read: the total, distributions, period, newest and first event,
// the "most" list.
func TestAskFactsPathMatchesRawRead(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	a := NewAssurance(gm)
	day := func(n int, hm string) string {
		return time.Now().UTC().AddDate(0, 0, -n).Format("2006-01-02") + " " + hm + ":00"
	}
	insertEvents(t, conn, []testEvent{
		{ts: day(30, "08:00"), user: "ALI", ip: "10.0.0.1", verb: "SELECT", sql: "SELECT 1", db: "crm", eventCount: 3, serverIP: "10.9.0.1", program: "sqlplus", serverType: "ORACLE"},
		{ts: day(30, "09:30"), user: "VELI", ip: "10.0.0.1", verb: "UPDATE", sql: "UPDATE t SET a = 1", db: "crm", serverIP: "10.9.0.2", program: "toad", serverType: "MSSQL"},
		{ts: day(20, "11:00"), user: "ALI", ip: "10.0.0.1", verb: "DELETE", sql: "DELETE FROM t", db: "hr", succeeded: "FALSE", serverIP: "10.9.0.1", program: "sqlplus", serverType: "ORACLE"},
		{ts: day(20, "11:05"), user: "AYSE", ip: "10.0.0.2", verb: "INSERT", sql: "INSERT INTO t VALUES (1)", db: "hr", serverIP: "10.9.0.1", program: "dbeaver"},
		{ts: day(12, "23:59"), user: "ALI", ip: "10.0.0.1", verb: "SELECT", sql: "SELECT 2", db: "crm", eventCount: 2, serverIP: "10.9.0.2", program: "toad", serverType: "MSSQL"},
		{ts: day(5, "00:10"), user: "AYSE", ip: "10.0.0.1", verb: "SELECT", sql: "SELECT 3", db: "hr", serverIP: "10.9.0.1", program: "sqlplus", serverType: "ORACLE"},
		{ts: day(5, "00:20"), reqType: "SESSION_CONNECT", user: "ALI", ip: "10.0.0.1", succeeded: "TRUE"},
		{ts: day(1, "10:00"), user: "ALI", ip: "10.0.0.1", verb: "SELECT", sql: "SELECT 4", db: "crm"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	from, to := time.Now().UTC().AddDate(0, 0, -40), time.Now().UTC().AddDate(0, 0, 1)
	listQ := "10.0.0.1 istemcisinden gelen sorgular"
	topQ := "10.0.0.1 istemcisinden en çok sorgu yapan kullanıcılar"
	timedQ := "10.0.0.1 istemcisinden son 25 günde gelen sorgular"
	serverQ := "10.9.0.1 sunucusundaki sorgular"
	progQ := "en çok sorgu yapan programlar"
	engineQ := "ORACLE veritabanlarına en çok sorgu yapan sunucular"
	mk := func(group, answer string, fromS, toS string) assistantPlan {
		p := emptyPlan()
		p.Clients, p.GroupBy, p.Answer, p.From, p.To = []string{"10.0.0.1"}, group, answer, fromS, toS
		return p
	}
	sp := emptyPlan()
	sp.Servers, sp.Answer, sp.From, sp.To = []string{"10.9.0.1"}, "list", from.Format("2006-01-02"), to.Format("2006-01-02")
	pp := emptyPlan()
	pp.GroupBy, pp.Answer, pp.From, pp.To = "program", "top", from.Format("2006-01-02"), to.Format("2006-01-02")
	ep := emptyPlan()
	ep.Engines, ep.GroupBy, ep.Answer, ep.From, ep.To = []string{"ORACLE"}, "server", "top", from.Format("2006-01-02"), to.Format("2006-01-02")
	llm := &fakeLLM{plans: map[string]assistantPlan{
		listQ:   mk("", "list", from.Format("2006-01-02"), to.Format("2006-01-02")),
		topQ:    mk("user", "top", from.Format("2006-01-02"), to.Format("2006-01-02")),
		timedQ:  mk("", "list", time.Now().UTC().AddDate(0, 0, -25).Format("2006-01-02"), to.Format("2006-01-02")),
		serverQ: sp,
		progQ:   pp,
		engineQ: ep,
	}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	svc := NewAssistantService(a)
	ask := func(q string, facts bool) askResult {
		t.Helper()
		askFactsEnabled = facts
		defer func() { askFactsEnabled = true }()
		res, err := svc.ask(ctx, q, map[string]bool{}, 3)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	same := func(q string, wantFacts bool) askResult {
		t.Helper()
		f, r := ask(q, true), ask(q, false)
		if wantFacts && f.factsDays == 0 {
			t.Fatalf("%s: özet yolu kullanılmadı", q)
		}
		if r.factsDays != 0 {
			t.Fatalf("%s: kapalıyken özet yolu kullanıldı", q)
		}
		type view struct {
			Total                    uint64
			ByVerb, ByUser, ByPeriod []askBucket
			ByGroup                  []askBucket
			Period                   string
			Events                   []AskEvent
			First                    *AskEvent
		}
		fv := view{f.Total, f.ByVerb, f.ByUser, f.ByPeriod, f.ByGroup, f.Period, f.Events, f.First}
		rv := view{r.Total, r.ByVerb, r.ByUser, r.ByPeriod, r.ByGroup, r.Period, r.Events, r.First}
		fj, _ := json.Marshal(fv)
		rj, _ := json.Marshal(rv)
		if string(fj) != string(rj) {
			t.Fatalf("%s: özet yolu ham okumadan farklı\nözet: %s\nham:  %s", q, fj, rj)
		}
		return f
	}
	if r := same(listQ, true); r.Total != 6 || len(r.Events) != 3 || r.First == nil || r.First.User != "ALI" {
		t.Fatalf("liste: toplam %d, %d olay, ilk %+v", r.Total, len(r.Events), r.First)
	}
	if r := same(topQ, true); r.Total != 9 || len(r.ByGroup) == 0 || r.ByGroup[0].Key != "ALI" || r.ByGroup[0].Count != 7 {
		t.Fatalf("en çok: toplam %d, %+v", r.Total, r.ByGroup)
	}
	same(timedQ, true)
	// Dimension summary: server filter, program group, engine filter + server group.
	if r := same(serverQ, true); r.Total != 4 {
		t.Fatalf("sunucu: toplam %d, beklenen 4", r.Total)
	}
	if r := same(progQ, true); len(r.ByGroup) == 0 || r.ByGroup[0].Key != "sqlplus" || r.ByGroup[0].Count != 5 {
		t.Fatalf("program: %+v", r.ByGroup)
	}
	if r := same(engineQ, true); len(r.ByGroup) != 1 || r.ByGroup[0].Key != "10.9.0.1" || r.ByGroup[0].Count != 5 {
		t.Fatalf("motor + sunucu: %+v", r.ByGroup)
	}
	// The dimension summary is deleted and filled: days that do not match are rebuilt from scratch, the answer does not change.
	if err := conn.Exec(ctx, "TRUNCATE TABLE dash_dims_hourly"); err != nil {
		t.Fatal(err)
	}
	if r := ask(serverQ, true); r.factsDays != 0 {
		t.Fatalf("boyut özeti boşken özet yolu kullanılmamalı (%d gün)", r.factsDays)
	}
	dimsBackfillTried = map[string]time.Time{}
	gm.dimsBackfillRound(ctx, &dashRound{})
	if days, err := gm.dimsMismatchDays(ctx); err != nil || len(days) != 0 {
		t.Fatalf("doldurmadan sonra tutmayan günler: %v %v", days, err)
	}
	same(serverQ, true)
	same(progQ, true)
	// A late row on day 20 after the summary: the day does not match the summary, it is read raw; the total stays the same as the raw read.
	insertEvents(t, conn, []testEvent{{ts: day(20, "12:00"), user: "VELI", ip: "10.0.0.1", verb: "SELECT", sql: "SELECT late", db: "crm", receivedNow: true}})
	if r := same(listQ, true); r.Total != 7 {
		t.Fatalf("geç satırla toplam %d, beklenen 7", r.Total)
	}
}

// The hot tier's day counts are cached per month partition: not recounted unless the partition's parts change; an insert and a delete refresh the count,
// a second version of the same event (the same key) is counted once in the FINAL count.
func TestHotDayCountsFollowParts(t *testing.T) {
	_, conn := testGM(t)
	ctx := context.Background()
	day := func(n int) string { return time.Now().UTC().AddDate(0, 0, -n).Format("2006-01-02") + " 10:00:00" }
	key := func(n int) string { return strings.ReplaceAll(day(n)[:10], "-", "") }
	insertEvents(t, conn, []testEvent{
		{ts: day(40), user: "ALI", verb: "SELECT", sql: "SELECT 1"},
		{ts: day(40), user: "ALI", verb: "SELECT", sql: "SELECT 2"},
		{ts: day(3), user: "VELI", verb: "SELECT", sql: "SELECT 3"},
	})
	from, to := time.Now().UTC().AddDate(0, 0, -60).Truncate(24*time.Hour), time.Now().UTC().AddDate(0, 0, 1).Truncate(24*time.Hour)
	counts := func() map[string]uint64 {
		t.Helper()
		m, err := hotDayCounts(ctx, conn, from, to)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	if m := counts(); m[key(40)] != 2 || m[key(3)] != 1 {
		t.Fatalf("ilk sayım: %v", m)
	}
	month := time.Now().UTC().AddDate(0, 0, -40).Format("200601")
	hotMonthCache.Lock()
	sig := hotMonthCache.m[month].sig
	hotMonthCache.Unlock()
	if m := counts(); m[key(40)] != 2 {
		t.Fatalf("ikinci okuma: %v", m)
	}
	hotMonthCache.Lock()
	same := hotMonthCache.m[month].sig == sig
	hotMonthCache.Unlock()
	if !same {
		t.Fatal("parçalar değişmeden imza değişmemeli")
	}
	// A second version of the same event (the same key): the FINAL count does not change, the signature does.
	if err := conn.Exec(ctx, "INSERT INTO global_db_activity_logs SELECT * FROM global_db_activity_logs WHERE sql_query = 'SELECT 1'"); err != nil {
		t.Fatal(err)
	}
	if m := counts(); m[key(40)] != 2 {
		t.Fatalf("ikinci sürümle: %v (FINAL bir kez saymalı)", m)
	}
	// A late row into an old month: recounted.
	insertEvents(t, conn, []testEvent{{ts: day(40), user: "ALI", verb: "SELECT", sql: "SELECT late", receivedNow: true}})
	if m := counts(); m[key(40)] != 3 {
		t.Fatalf("geç satırla: %v", m)
	}
	// A delete (mutation) produces a new part: recounted.
	if err := conn.Exec(ctx, "ALTER TABLE global_db_activity_logs DELETE WHERE sql_query = 'SELECT 2' SETTINGS mutations_sync = 2"); err != nil {
		t.Fatal(err)
	}
	if m := counts(); m[key(40)] != 2 {
		t.Fatalf("silmeden sonra: %v", m)
	}
}

// The report's full count from the summary path: the full days the summary holds from the summary, the remaining days from the raw table; the result is the same as the raw count (no filter,
// user, client, SQL only, after a late row).
func TestReportCountFromFactsMatchesRaw(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	NewAssurance(gm)
	day := func(n int, hm string) string {
		return time.Now().UTC().AddDate(0, 0, -n).Format("2006-01-02") + " " + hm + ":00"
	}
	insertEvents(t, conn, []testEvent{
		{ts: day(30, "08:00"), user: "ALI", ip: "10.0.0.1", verb: "SELECT", sql: "SELECT 1", eventCount: 3},
		{ts: day(30, "09:30"), user: "VELI", ip: "10.0.0.1", verb: "UPDATE", sql: "UPDATE t SET a = 1"},
		{ts: day(20, "11:00"), user: "ALI", ip: "10.0.0.2", verb: "DELETE", sql: "DELETE FROM t"},
		{ts: day(12, "23:59"), reqType: "SESSION_CONNECT", user: "ALI", ip: "10.0.0.1", succeeded: "TRUE"},
		{ts: day(5, "00:10"), reqType: "GUARDIUM_LOGIN", user: "cli", ip: "10.0.0.5"},
		{ts: day(1, "10:00"), user: "ALI", ip: "10.0.0.1", verb: "SELECT", sql: "SELECT 4"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	fromStr := time.Now().UTC().AddDate(0, 0, -40).Format("2006-01-02 15:04:05")
	toStr := time.Now().UTC().Format("2006-01-02 15:04:05")
	type c struct {
		name        string
		where       []string
		args        []any
		exact, cond []string
		exactArgs   []any
	}
	cases := []c{
		{name: "süzgeçsiz"},
		{name: "kullanıcı", where: []string{"db_user = ?"}, args: []any{"ALI"}, exact: []string{"toString(db_user) = ?"}, exactArgs: []any{"ALI"}},
		{name: "istemci + SQL", where: []string{"client_ip = ?", "match(toString(request_type), ?)"}, args: []any{"10.0.0.1", "^(DB_SQL|DB_ACCESS)$"},
			exact: []string{"toString(client_ip) = ?", "request_type IN ('DB_SQL','DB_ACCESS')"}, exactArgs: []any{"10.0.0.1"}},
	}
	check := func(cs c) {
		t.Helper()
		where := append([]string{"sql_timestamp >= toDateTime64(?, 3) AND sql_timestamp <= toDateTime64(?, 3)"}, cs.where...)
		args := append([]any{fromStr, toStr}, cs.args...)
		whereSQL := strings.Join(where, " AND ")
		pctx := gm.withColdRange(gm.withColdPrune(ctx, fromStr, toStr, cs.exact, cs.exactArgs), fromStr, toStr)
		got, ok, _ := gm.factsHybridCount(pctx, whereSQL, args, cs.exact, cs.exactArgs, fromStr, toStr)
		if !ok {
			t.Fatalf("%s: özet yolu uygulanmadı", cs.name)
		}
		var want uint64
		if err := conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs FINAL WHERE "+whereSQL, args...).Scan(&want); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s: özet yolu %d, ham sayım %d", cs.name, got, want)
		}
	}
	for _, cs := range cases {
		check(cs)
	}
	insertEvents(t, conn, []testEvent{{ts: day(20, "12:00"), user: "ALI", ip: "10.0.0.1", verb: "SELECT", sql: "SELECT late", receivedNow: true}})
	for _, cs := range cases {
		check(cs)
	}
	// Only the SQL form of the request type is exact.
	if _, _, ok := factsExactPred("requesttype", "regex", "^(DB_SQL|DB_ACCESS)$", nil); !ok {
		t.Fatal("yalnız SQL istek türü özette birebir olmalı")
	}
	if _, _, ok := factsExactPred("requesttype", "eq", "EXCEPTION", nil); ok {
		t.Fatal("EXCEPTION özette türetilmiş LOGIN_FAILED olabilir: birebir sayılmamalı")
	}
}
