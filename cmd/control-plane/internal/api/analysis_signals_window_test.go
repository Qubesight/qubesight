// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// The detection category cards of Dashboards > Security count signals in the dashboard's window: new behaviour if its first sighting is inside
// the window; a rule hit if its activity intersects the window. On the lab, with 24 hours selected, old signals were also listed (2.0.74).
// The list is paged; the summary (summary=1) returns only the counts; those whose severity is "info" are not counted.
func TestSignalsFollowTheDashboardWindow(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	asr := &Assurance{GM: gm}
	s := NewAnalysisService(asr)
	asr.Analysis = s
	if err := s.ensureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	rules := builtinThreatRules()
	ruleID := ""
	for _, r := range rules {
		if r.Enabled {
			ruleID = r.ID
			break
		}
	}
	if ruleID == "" {
		t.Fatal("açık yerleşik kural yok")
	}
	now := time.Now().UTC()
	h := time.Hour
	batch, err := conn.PrepareBatch(ctx, `INSERT INTO `+threatSignals+` (kind, rule_id, entity_kind, entity, template_hash, severity, score, distance, nearest_hash, first_seen, last_seen, events, detected_at, updated_at)`)
	if err != nil {
		t.Fatal(err)
	}
	add := func(kind, rule, entity string, hash uint64, sev string, first, last time.Time) {
		if err := batch.Append(kind, rule, "user", entity, hash, sev, float32(0.5), float32(0), uint64(0), first, last, uint64(3), first, now); err != nil {
			t.Fatal(err)
		}
	}
	add(signalNewTemplate, "", "u-new-inside", 1, "medium", now.Add(-3*h), now.Add(-h))            // inside
	add(signalNewTemplate, "", "u-new-old", 2, "high", now.Add(-72*h), now.Add(-2*h))              // new in the past, also running today: not counted
	add(signalNewTemplate, "", "u-new-info", 3, "info", now.Add(-2*h), now.Add(-h))                // info: not counted
	add(signalRule, ruleID, "u-rule-active", 4, "high", now.Add(-200*h), now.Add(-30*time.Minute)) // eski ama pencerede etkin
	add(signalRule, ruleID, "u-rule-stale", 5, "high", now.Add(-300*h), now.Add(-200*h))           // no activity in the 7-day window either
	add(signalRule, ruleID, "u-rule-new", 6, "low", now.Add(-5*h), now.Add(-4*h))                  // inside
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
	type resp struct {
		Signals []ThreatSignal    `json:"signals"`
		ByKind  map[string]uint64 `json:"by_kind"`
		Total   uint64            `json:"total"`
	}
	mux := http.NewServeMux()
	asr.registerSignalRoutes(mux, func(h http.HandlerFunc) http.HandlerFunc { return h })
	get := func(q string) resp {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/v1/analysis/signals?"+q, nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "admin", Role: auth.RoleAdmin}))
		mux.ServeHTTP(rec, req)
		var out resp
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("%s: %d %s", q, rec.Code, rec.Body.String())
		}
		return out
	}
	sum := get("summary=1&hours=24")
	if sum.ByKind[signalNewTemplate] != 1 || sum.ByKind[signalRule] != 2 || sum.Total != 3 || sum.Signals != nil {
		t.Fatalf("24 saat özeti: %+v", sum)
	}
	list := get("hours=24&kind=" + signalNewTemplate)
	if len(list.Signals) != 1 || list.Signals[0].Entity != "u-new-inside" || list.Total != 1 {
		t.Fatalf("yeni davranış 24 saat: %+v", list)
	}
	rule := get("hours=24&kind=" + signalRule + "&limit=1")
	if len(rule.Signals) != 1 || rule.Total != 2 || rule.Signals[0].Entity != "u-rule-active" {
		t.Fatalf("kural isabeti 24 saat, 1. sayfa: %+v", rule)
	}
	page2 := get("hours=24&kind=" + signalRule + "&limit=1&offset=1")
	if len(page2.Signals) != 1 || page2.Signals[0].Entity != "u-rule-new" {
		t.Fatalf("kural isabeti 2. sayfa: %+v", page2)
	}
	// 7 days: what was new in the past is also inside; a rule hit with no activity in the window is still outside.
	week := get("summary=1&hours=168")
	if week.ByKind[signalNewTemplate] != 2 || week.ByKind[signalRule] != 2 {
		t.Fatalf("7 gün özeti: %+v", week)
	}
	// If no window is given the old behaviour (last 30 days): all.
	all := get("summary=1")
	if all.ByKind[signalNewTemplate] != 2 || all.ByKind[signalRule] != 3 {
		t.Fatalf("pencere yok: %+v", all)
	}
}
