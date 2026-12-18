// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"
	"time"
)

// If "when did X last do an operation?" and count questions are empty in the default last 1 year (2.0.99, user decision): the answer says "No ... operation in the last 1
// year. Shall I look further back?", gives the suggested range of older data (start of the first day -> start of the window - 1 s); a hint for MCP/AI.
// When confirmed the same question is asked with an explicit range: the user's question is answered from the hourly dashboard summary, "Open in report" is in the same range.
func TestAssistantOfferOlderThanAYear(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	an := NewAnalysisService(&Assurance{GM: gm})
	if err := an.ensureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	// The old events are at 00:30 and 01:30 UTC of the day on every run: the first activity hour coincides with the start of the suggested range (start of day).
	// Previously the hour was taken from "now"; the test only saw this boundary when it ran at 00:xx UTC and caught that the report started 1 s before the range
	// (2.0.139: 06 Dec 03:37 TRT). Fixed so that the boundary is always tried.
	day := time.Now().UTC().AddDate(0, 0, -420)
	old := time.Date(day.Year(), day.Month(), day.Day(), 0, 30, 0, 0, time.UTC)
	insertEvents(t, conn, []testEvent{
		{ts: old.Format("2006-01-02 15:04:05"), user: "ESKI_KULLANICI", verb: "SELECT", sql: "SELECT ad FROM musteri", db: "demo"},
		{ts: old.Add(time.Hour).Format("2006-01-02 15:04:05"), user: "ESKI_KULLANICI", verb: "TRUNCATE", sql: "TRUNCATE TABLE gecici", db: "demo"},
		{ts: time.Now().UTC().AddDate(0, 0, -2).Format("2006-01-02 15:04:05"), user: "YENI", verb: "SELECT", sql: "SELECT 1", db: "demo"},
	})
	if err := an.ensureBackfill(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	last := emptyPlan()
	last.Users, last.Answer = []string{"ESKI_KULLANICI"}, "last"
	trunc := emptyPlan()
	trunc.Operations, trunc.Answer = []string{"truncate"}, "count"
	none := emptyPlan()
	none.Users, none.Answer = []string{"YENI"}, "last"
	llm := &fakeLLM{plans: map[string]assistantPlan{"ESKI_KULLANICI en son ne zaman işlem yapmış?": last, "kaç truncate yapılmış": trunc, "YENI en son": none}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	s := NewAssistantService(&Assurance{GM: gm})

	// 1) The last activity is older than 1 year: 0 events + suggestion.
	res, err := s.ask(ctx, "ESKI_KULLANICI en son ne zaman işlem yapmış?", map[string]bool{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 0 || !res.OlderAvailable || res.OlderFrom == nil || res.OlderTo == nil {
		t.Fatalf("öneri yok: toplam=%d older=%v", res.Total, res.OlderAvailable)
	}
	if !strings.Contains(res.Answer.TR, "Daha eskisine bakayım mı?") || !strings.Contains(res.Answer.TR, "kullanıcısının işlemi yok") ||
		!strings.Contains(res.Answer.EN, "Shall I look further back?") || !strings.Contains(res.OlderHint, "from=") {
		t.Fatalf("cevap/ipucu: %+v / %s", res.Answer, res.OlderHint)
	}
	wantFrom := time.Date(old.Year(), old.Month(), old.Day(), 0, 0, 0, 0, time.UTC)
	var winFrom time.Time
	for _, f := range res.Plan.Filters {
		if f.Key == "time" && f.auto {
			winFrom = f.from
		}
	}
	if !res.OlderFrom.Equal(wantFrom) || !res.OlderTo.Equal(winFrom.Add(-time.Second)) {
		t.Fatalf("önerilen aralık %s – %s, beklenen %s – %s", res.OlderFrom, res.OlderTo, wantFrom, winFrom.Add(-time.Second))
	}

	// 2) Confirmation: the same question with the suggested range -> from the dashboard summary, the last activity is found, the report is in the same range.
	wctx := context.WithValue(ctx, askWindowKey{}, askWindow{From: *res.OlderFrom, To: *res.OlderTo})
	res2, err := s.ask(wctx, "ESKI_KULLANICI en son ne zaman işlem yapmış?", map[string]bool{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Total != 2 || !res2.Summary || res2.OlderAvailable || len(res2.Events) == 0 {
		t.Fatalf("eski aralık: toplam=%d özet=%v older=%v olay=%d", res2.Total, res2.Summary, res2.OlderAvailable, len(res2.Events))
	}
	if res2.Report == nil || res2.Report.From.Before(*res.OlderFrom) || res2.Report.To.After(*res.OlderTo) {
		t.Fatalf("rapor aralığı önerilen aralığın içinde olmalı: %+v", res2.Report)
	}

	// 3) A count question (without a user): a general suggestion.
	res3, err := s.ask(ctx, "kaç truncate yapılmış", map[string]bool{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if res3.Total != 0 || !res3.OlderAvailable || !strings.Contains(res3.Answer.TR, "bu süzgeçlerle eşleşen işlem yok") {
		t.Fatalf("sayı sorusu: toplam=%d older=%v cevap=%s", res3.Total, res3.OlderAvailable, res3.Answer.TR)
	}
	wctx3 := context.WithValue(ctx, askWindowKey{}, askWindow{From: *res3.OlderFrom, To: *res3.OlderTo})
	if r, err := s.ask(wctx3, "kaç truncate yapılmış", map[string]bool{}, 50); err != nil || r.Total != 1 {
		t.Fatalf("sayı sorusu eski aralık: %d %v", r.Total, err)
	}

	// 4) A question that has a result gets no suggestion.
	if r, err := s.ask(ctx, "YENI en son", map[string]bool{}, 50); err != nil || r.OlderAvailable || r.Total == 0 {
		t.Fatalf("sonuçlu soru: %+v %v", r.OlderAvailable, err)
	}
}
