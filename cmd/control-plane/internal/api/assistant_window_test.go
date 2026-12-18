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

// The relative range "In the last 24 hours ..." is built from the question even if the model skips it; the answer and "Open in report" give the same range and the same counts. 2.0.95 lab
// (MCP ask_activity): the question stayed without time because the hour unit was not recognised, the answer counted 23.6 million events from the whole history (from the summary path) and the
// report opened from 2020-01-01.
func TestAssistantRelativeWindowMatchesReport(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	hour := time.Hour
	insertEvents(t, conn, []testEvent{
		{user: "ALI", verb: "SELECT", sql: "SELECT 1", db: "ik", tsAgo: 1 * hour, receivedNow: true},
		{user: "ALI", verb: "UPDATE", sql: "UPDATE maas SET a=1", db: "ik", tsAgo: 5 * hour, receivedNow: true},
		{user: "ALI", verb: "SELECT", sql: "SELECT 2", db: "ik", tsAgo: 20 * hour, receivedNow: true},
		{user: "VELI", verb: "SELECT", sql: "SELECT 3", db: "crm", tsAgo: 2 * hour, receivedNow: true},
		// Outside the window: if the whole history were counted VELI would be the most.
		{user: "VELI", reqType: "DB_ACCESS", eventCount: 5, verb: "SELECT", objects: "personel", db: "crm", tsAgo: 26 * hour, receivedNow: true},
		{user: "VELI", verb: "DELETE", sql: "DELETE FROM t", db: "crm", tsAgo: 72 * hour, receivedNow: true},
		// A login is not an SQL execution (the report's SQL Activity template does not count it either).
		{user: "ALI", reqType: "SESSION_CONNECT", verb: "", sql: "", db: "", tsAgo: 3 * hour, receivedNow: true},
	})
	// Even if the dashboard summary is full (a "most" question without filters reads the whole history from the summary) a question with a time is scanned.
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	q := "Son 24 saatte en çok sorgu çalıştıran kullanıcı kim?"
	modelPlan := emptyPlan()
	modelPlan.Answer, modelPlan.GroupBy = "top", "user" // the small model skipped the time (the plan on the lab)
	qEN := "Who ran the most queries in the last 24 hours?"
	llm := &fakeLLM{plans: map[string]assistantPlan{q: modelPlan, qEN: modelPlan}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	s := NewAssistantService(&Assurance{GM: gm})

	for _, question := range []string{q, qEN} {
		before := time.Now()
		res, err := s.ask(ctx, question, map[string]bool{}, 25)
		if err != nil {
			t.Fatal(err)
		}
		if res.Summary || !hasTimeFilter(res.Plan) || res.Report == nil {
			t.Fatalf("%s: zaman süzgeci yok ya da özetten: özet=%v süzgeçler=%+v rapor=%+v", question, res.Summary, res.Plan.Filters, res.Report)
		}
		// Report range = the last 24 hours (truncated to the second, end now).
		if d := before.Add(-24 * time.Hour).Sub(res.Report.From); d < -3*time.Second || d > 3*time.Second {
			t.Fatalf("%s: rapor başlangıcı %s, beklenen ≈ %s", question, res.Report.From, before.Add(-24*time.Hour))
		}
		if d := before.Sub(res.Report.To); d < -3*time.Second || d > 3*time.Second {
			t.Fatalf("%s: rapor bitişi %s, beklenen ≈ şimdi", question, res.Report.To)
		}
		var got []string
		for _, b := range res.ByGroup {
			got = append(got, b.Key+"="+jsonNum(b.Count))
		}
		if strings.Join(got, ",") != "ALI=3,VELI=1" || res.Report.GroupBy != "user" || res.Report.Name != askRepAllSQL {
			t.Fatalf("%s: cevap %v (rapor %+v)", question, got, res.Report)
		}
		// "Open in report": with the same range the report's count mode gives the same rows (both ends included, truncated to the second).
		from := res.Report.From.UTC().Format("2006-01-02 15:04:05")
		to := res.Report.To.UTC().Format("2006-01-02 15:04:05")
		w := httptest.NewRecorder()
		gm.respondAggregateReport(w, ctx, GuardiumReportExecuteRequest{ReportName: askRepAllSQL}, "user",
			"sql_timestamp >= toDateTime64(?, 3) AND sql_timestamp <= toDateTime64(?, 3) AND request_type IN ('DB_SQL','DB_ACCESS')",
			[]any{from, to}, nil, false, from, to, 50, 1, time.Now())
		var body struct {
			Columns []string         `json:"columns"`
			Data    []map[string]any `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Columns) == 0 {
			t.Fatalf("rapor yanıtı: %v %s", err, w.Body.String())
		}
		var rep []string
		for _, r := range body.Data {
			rep = append(rep, r[body.Columns[0]].(string)+"="+r["Event Count"].(string))
		}
		if strings.Join(rep, ",") != strings.Join(got, ",") {
			t.Fatalf("%s: rapor %v | cevap %v", question, rep, got)
		}
	}
}

// An explicit ISO range ("...T21:00Z - ...T21:00Z", "+03:00") is applied exactly in the answer and in "Open in report": not rounded to the day, not shifted by the display
// time zone. 2.0.96 lab (MCP ask_activity): only the date part was read, the report started a day before the requested start.
func TestAssistantExplicitInstantRangeMatchesReport(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	// Range: 30 hours ago ... 6 hours ago (truncated to the minute, UTC).
	nowUTC := time.Now().UTC()
	from := nowUTC.Add(-30 * time.Hour).Truncate(time.Minute)
	to := nowUTC.Add(-6 * time.Hour).Truncate(time.Minute)
	ago := func(at time.Time) time.Duration { return time.Now().UTC().Sub(at) }
	insertEvents(t, conn, []testEvent{
		{user: "ALI", verb: "SELECT", sql: "SELECT 1", tsAgo: ago(from.Add(time.Minute)), receivedNow: true},
		{user: "ALI", verb: "SELECT", sql: "SELECT 2", tsAgo: ago(to.Add(-time.Minute)), receivedNow: true},
		{user: "VELI", verb: "SELECT", sql: "SELECT 3", tsAgo: ago(from.Add(10 * time.Hour)), receivedNow: true},
		// Just outside the boundaries: day rounding or a time zone shift would bring these inside.
		{user: "VELI", verb: "SELECT", sql: "SELECT 4", tsAgo: ago(from.Add(-30 * time.Minute)), receivedNow: true},
		{user: "VELI", verb: "SELECT", sql: "SELECT 5", tsAgo: ago(from.Add(-3 * time.Hour)), receivedNow: true},
		{user: "VELI", verb: "SELECT", sql: "SELECT 6", tsAgo: ago(to.Add(30 * time.Minute)), receivedNow: true},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	ist := time.FixedZone("+03", 3*3600)
	questions := []string{
		from.Format("2006-01-02T15:04Z") + " – " + to.Format("2006-01-02T15:04Z") + " arasında en çok sorgu çalıştıran kullanıcı kim?",
		"Who ran the most queries between " + from.In(ist).Format("2006-01-02T15:04:05-07:00") + " and " + to.In(ist).Format("2006-01-02T15:04:05-07:00") + "?",
	}
	plans := map[string]assistantPlan{}
	for _, q := range questions {
		p := emptyPlan()
		// The model gave the range as a day (wrong): the rule replaces it.
		p.Answer, p.GroupBy, p.From, p.To = "top", "user", from.Format("2006-01-02"), to.Format("2006-01-02")
		plans[q] = p
	}
	llm := &fakeLLM{plans: plans}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	s := NewAssistantService(&Assurance{GM: gm})
	for _, q := range questions {
		res, err := s.ask(ctx, q, map[string]bool{}, 25)
		if err != nil {
			t.Fatal(err)
		}
		if res.Report == nil || !res.Report.From.Equal(from) || !res.Report.To.Equal(to) {
			t.Fatalf("%s: rapor %+v, beklenen %s – %s", q, res.Report, from, to)
		}
		var got []string
		for _, b := range res.ByGroup {
			got = append(got, b.Key+"="+jsonNum(b.Count))
		}
		if strings.Join(got, ",") != "ALI=2,VELI=1" || res.Total != 3 {
			t.Fatalf("%s: cevap %v toplam %d", q, got, res.Total)
		}
		f, tt := from.Format("2006-01-02 15:04:05"), to.Format("2006-01-02 15:04:05")
		w := httptest.NewRecorder()
		gm.respondAggregateReport(w, ctx, GuardiumReportExecuteRequest{ReportName: askRepAllSQL}, "user",
			"sql_timestamp >= toDateTime64(?, 3) AND sql_timestamp <= toDateTime64(?, 3) AND request_type IN ('DB_SQL','DB_ACCESS')",
			[]any{f, tt}, nil, false, f, tt, 50, 1, time.Now())
		var body struct {
			Columns []string         `json:"columns"`
			Data    []map[string]any `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Columns) == 0 {
			t.Fatalf("rapor yanıtı: %v %s", err, w.Body.String())
		}
		var rep []string
		for _, r := range body.Data {
			rep = append(rep, r[body.Columns[0]].(string)+"="+r["Event Count"].(string))
		}
		if strings.Join(rep, ",") != strings.Join(got, ",") {
			t.Fatalf("%s: rapor %v | cevap %v", q, rep, got)
		}
	}
}
