// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 2.0.140 lab round 5 / F1: the template digest holds no SQL events without SQL text (sqlTemplateCond: sql_query is not empty); the dashboard facts and the report count them.
// "who ran GRANT last?" answered 2,479 from the digest while the report said 2,567 (88 GRANTs had no text). The fast path answers only when its total equals the facts total
// of the same filter; otherwise the scan (same definition as the report) answers.
func TestAssistantOpAnswerEqualsReportWhenDigestMissesTextlessEvents(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	an := NewAnalysisService(&Assurance{GM: gm})
	if err := an.ensureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	day := 24 * time.Hour
	insertEvents(t, conn, []testEvent{
		{user: "DBA1", verb: "GRANT", sql: "GRANT SELECT ON a TO u1", tsAgo: 5 * day, receivedAgo: time.Hour},
		{user: "DBA1", verb: "GRANT", sql: "GRANT SELECT ON b TO u2", tsAgo: 4 * day, receivedAgo: time.Hour},
		{user: "DBA2", verb: "GRANT", sql: "GRANT INSERT ON c TO u3", tsAgo: 3 * day, receivedAgo: time.Hour},
		// GRANTs without SQL text (like Oracle SYS records): the digest never sees them, the report counts them.
		{user: "SYS", verb: "GRANT", sql: "", tsAgo: 2 * day, receivedAgo: time.Hour},
		{user: "SYS", verb: "GRANT", sql: "", tsAgo: 2*day - time.Minute, receivedAgo: time.Hour},
		{user: "SYS", verb: "GRANT", sql: "", tsAgo: day, receivedAgo: time.Hour},
		{user: "DBA1", verb: "TRUNCATE", sql: "TRUNCATE TABLE x", tsAgo: day, receivedAgo: time.Hour},
	})
	if err := an.ensureBackfill(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	grant := emptyPlan()
	grant.Operations, grant.Answer = []string{"grant"}, "last"
	trunc := emptyPlan()
	trunc.Operations, trunc.Answer = []string{"truncate"}, "count"
	llm := &fakeLLM{plans: map[string]assistantPlan{"en son kim GRANT çalıştırdı?": grant, "kaç truncate": trunc}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	s := NewAssistantService(&Assurance{GM: gm})

	res, err := s.ask(ctx, "en son kim GRANT çalıştırdı?", map[string]bool{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 6 {
		t.Fatalf("GRANT cevabı %d (özet=%v), rapor ile aynı olmalı: 6 (3 metinli + 3 metinsiz)", res.Total, res.Summary)
	}
	if res.Summary {
		t.Fatalf("özet eksik (3 metinsiz GRANT) ama cevap özetten verildi")
	}
	// A fully covered verb keeps the fast path: digest and facts give the same total.
	res, err = s.ask(ctx, "kaç truncate", map[string]bool{}, 50)
	if err != nil || !res.Summary || res.Total != 1 {
		t.Fatalf("kapsanan fiil: özet=%v toplam=%d (%v), özetten 1 beklenir", res.Summary, res.Total, err)
	}
}

// F2: when the user has other events but none of the filtered operation, the answer does not say "no activity by the user" (the user EXISTS); it names the filter,
// and no "look further back?" offer is made when no matching event exists in the whole retention; it is made when an older matching event exists.
func TestAssistantNoMatchForExistingUserNamesTheFilterAndOffersOlderOnlyWhenItCanExist(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	an := NewAnalysisService(&Assurance{GM: gm})
	if err := an.ensureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().AddDate(0, 0, -500).Format("2006-01-02 15:04:05")
	day := 24 * time.Hour
	insertEvents(t, conn, []testEvent{
		{ts: old, user: "ROOT", verb: "SELECT", sql: "SELECT 1 FROM eski", receivedAgo: time.Hour},
		{tsAgo: 3 * day, user: "ROOT", verb: "SELECT", sql: "SELECT 2 FROM yeni", receivedAgo: time.Hour},
		{tsAgo: 2 * day, user: "ROOT", verb: "UPDATE", sql: "UPDATE t SET a = 1", receivedAgo: time.Hour},
		{tsAgo: 2 * day, user: "MEHMET", verb: "DROP", sql: "DROP TABLE baska", receivedAgo: time.Hour},
		// MEHMET also has a DROP TABLE 500 days ago: looking further back makes sense.
		{ts: old, user: "MEHMET", verb: "DROP", sql: "DROP TABLE cok_eski", receivedAgo: time.Hour},
	})
	if err := an.ensureBackfill(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	rootDrop := emptyPlan()
	rootDrop.Users, rootDrop.SQLContains, rootDrop.Answer = []string{"ROOT"}, []string{"DROP TABLE"}, "when"
	mehmetDrop := emptyPlan()
	mehmetDrop.Users, mehmetDrop.SQLContains, mehmetDrop.Answer = []string{"MEHMET"}, []string{"DROP TABLE"}, "when"
	mehmetDrop2 := mehmetDrop
	llm := &fakeLLM{plans: map[string]assistantPlan{"ROOT drop table": rootDrop, "MEHMET drop table": mehmetDrop2}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	s := NewAssistantService(&Assurance{GM: gm})

	res, err := s.ask(ctx, "ROOT drop table", map[string]bool{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 0 {
		t.Fatalf("ROOT'un DROP TABLE'ı yok, toplam %d", res.Total)
	}
	if res.OlderAvailable {
		t.Fatalf("ROOT'un hiçbir dönemde DROP TABLE'ı yok: 'daha eskisine bakayım mı?' önerilmemeli: %+v", res.Answer)
	}
	if !strings.Contains(res.Answer.TR, "ROOT") || !strings.Contains(res.Answer.TR, "DROP TABLE") || !strings.Contains(res.Answer.EN, "DROP TABLE") ||
		strings.Contains(res.Answer.TR, "Daha eskisine") || strings.Contains(res.Answer.EN, "further back") {
		t.Fatalf("cevap süzgeci söylemeli, eski öneri olmamalı: %+v", res.Answer)
	}
	if strings.Contains(res.Answer.TR, "kullanıcısının işlemi yok") {
		t.Fatalf("kullanıcının başka işlemleri var, 'işlemi yok' denmemeli: %q", res.Answer.TR)
	}

	// A user with an old DROP TABLE (and one inside the last year too; the question window is 1 year, not 0 like ROOT): looking outside the window is offered:
	// no match in the window means offer the older period. (MEHMET also has an event inside the year: total 1, no offer.)
	res, err = s.ask(ctx, "MEHMET drop table", map[string]bool{}, 50)
	if err != nil || res.Total != 1 || res.OlderAvailable {
		t.Fatalf("MEHMET: toplam=%d older=%v (%v)", res.Total, res.OlderAvailable, err)
	}
}

// An older event EXISTS, none in the last year: the answer names the filter and offers older data (starting at the day of the oldest matching event).
func TestAssistantOffersOlderWhenAMatchingOlderEventExists(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	an := NewAnalysisService(&Assurance{GM: gm})
	if err := an.ensureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().AddDate(0, 0, -500).Format("2006-01-02 15:04:05")
	insertEvents(t, conn, []testEvent{
		{ts: old, user: "AYSE", verb: "DROP", sql: "DROP TABLE cok_eski", receivedAgo: time.Hour},
		{tsAgo: 24 * time.Hour, user: "AYSE", verb: "SELECT", sql: "SELECT 1", receivedAgo: time.Hour},
	})
	if err := an.ensureBackfill(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	p := emptyPlan()
	p.Users, p.SQLContains, p.Answer = []string{"AYSE"}, []string{"DROP TABLE"}, "when"
	llm := &fakeLLM{plans: map[string]assistantPlan{"AYSE drop table": p}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	s := NewAssistantService(&Assurance{GM: gm})
	res, err := s.ask(ctx, "AYSE drop table", map[string]bool{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 0 || !res.OlderAvailable || res.OlderFrom == nil || !strings.Contains(res.Answer.TR, "DROP TABLE") || !strings.Contains(res.Answer.TR, "Daha eskisine") ||
		!strings.Contains(res.Answer.EN, "DROP TABLE") {
		t.Fatalf("eski öneri: toplam=%d older=%v from=%v cevap=%+v", res.Total, res.OlderAvailable, res.OlderFrom, res.Answer)
	}
}
