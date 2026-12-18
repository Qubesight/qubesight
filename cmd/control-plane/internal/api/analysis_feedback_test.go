// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/testutil"
)

// False positive: the marked signal (only that user/application or that pattern for everyone) is not counted again on the dashboard card and in the list;
// when undone it comes back immediately. Only the administrator and the analyst mark; every marking and undo is written to the audit record.
func TestSignalFalsePositiveIsExcludedAndReversible(t *testing.T) {
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	ctx := context.Background()
	asr := &Assurance{GM: gm, Audit: NewAuditService(func() *sql.DB { return pg })}
	s := NewAnalysisService(asr)
	asr.Analysis = s
	if err := s.ensureSchema(ctx); err != nil {
		t.Fatal(err)
	}

	ruleID := ""
	for _, r := range builtinThreatRules() {
		if r.Enabled {
			ruleID = r.ID
			break
		}
	}
	now := time.Now().UTC()
	batch, err := conn.PrepareBatch(ctx, `INSERT INTO `+threatSignals+` (kind, rule_id, entity_kind, entity, template_hash, severity, score, distance, nearest_hash, first_seen, last_seen, events, detected_at, updated_at)`)
	if err != nil {
		t.Fatal(err)
	}
	add := func(kind, rule, entity string, hash uint64) {
		if err := batch.Append(kind, rule, "user", entity, hash, "high", float32(0.5), float32(0), uint64(0), now.Add(-2*time.Hour), now.Add(-time.Hour), uint64(2), now, now); err != nil {
			t.Fatal(err)
		}
	}
	add(signalNewTemplate, "", "alice", 11) // alice's pattern: false positive only for alice
	add(signalNewTemplate, "", "bob", 11)   // bob's same pattern: continues to be counted
	add(signalRule, ruleID, "alice", 22)    // rule hit: false positive for everyone
	add(signalRule, ruleID, "carol", 22)
	add(signalRule, ruleID, "carol", 23) // another pattern: counted
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	asr.registerSignalRoutes(mux, func(h http.HandlerFunc) http.HandlerFunc { return h })
	asr.registerFeedbackRoutes(mux, func(h http.HandlerFunc) http.HandlerFunc { return h })
	do := func(role auth.Role, method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var rd *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		} else {
			rd = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rd)
		req = req.WithContext(auth.ContextWithAuditMark(auth.ContextWithUser(req.Context(), &auth.User{Username: "u-" + string(role), Role: role})))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	summary := func() map[string]uint64 {
		t.Helper()
		rec := do(auth.RoleAuditor, "GET", "/api/v1/analysis/signals?summary=1&hours=24", nil)
		var out struct {
			ByKind map[string]uint64 `json:"by_kind"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("özet: %d %s", rec.Code, rec.Body.String())
		}
		return out.ByKind
	}
	if got := summary(); got[signalNewTemplate] != 2 || got[signalRule] != 3 {
		t.Fatalf("başlangıç: %v", got)
	}
	// Silencing a pattern detection for everyone is open only to the administrator; a very long entity name is rejected.
	if rec := do(auth.RoleAnalyst, "POST", "/api/v1/analysis/feedback", map[string]any{"kind": signalDetector, "rule_id": "xss", "template_hash": "33", "scope": "all"}); rec.Code != http.StatusForbidden {
		t.Fatalf("analist tespiti herkes için susturmamalı: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(auth.RoleAnalyst, "POST", "/api/v1/analysis/feedback", map[string]any{"kind": signalNewTemplate, "entity_kind": "user", "entity": strings.Repeat("a", feedbackMaxEntity+1), "template_hash": "11"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("uzun varlık adı: %d", rec.Code)
	}
	// A DBA cannot mark; invalid inputs are rejected.
	if rec := do(auth.RoleDBA, "POST", "/api/v1/analysis/feedback", map[string]any{"kind": signalNewTemplate, "entity_kind": "user", "entity": "alice", "template_hash": "11"}); rec.Code != http.StatusForbidden {
		t.Fatalf("dba: %d", rec.Code)
	}
	for _, bad := range []map[string]any{
		{"kind": "x", "entity_kind": "user", "entity": "alice", "template_hash": "11"},
		{"kind": signalRule, "entity_kind": "user", "entity": "alice", "template_hash": "22"},                      // no rule id
		{"kind": signalNewTemplate, "entity_kind": "user", "entity": "alice", "template_hash": "11; DROP TABLE x"}, // summary is not a number
		{"kind": signalNewTemplate, "template_hash": "11"},                                                         // scope entity, no entity
	} {
		if rec := do(auth.RoleAnalyst, "POST", "/api/v1/analysis/feedback", bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("geçersiz %v: %d %s", bad, rec.Code, rec.Body.String())
		}
	}
	rec := do(auth.RoleAnalyst, "POST", "/api/v1/analysis/feedback", map[string]any{"kind": signalNewTemplate, "entity_kind": "user", "entity": "alice", "template_hash": "11", "template": "SELECT ?", "note": "bakım betiği"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("alice: %d %s", rec.Code, rec.Body.String())
	}
	var alice SignalFeedback
	_ = json.Unmarshal(rec.Body.Bytes(), &alice)
	if rec := do(auth.RoleAdmin, "POST", "/api/v1/analysis/feedback", map[string]any{"kind": signalRule, "rule_id": ruleID, "entity_kind": "user", "entity": "alice", "template_hash": "22", "scope": "all"}); rec.Code != http.StatusCreated {
		t.Fatalf("kural, herkes: %d %s", rec.Code, rec.Body.String())
	}
	if got := summary(); got[signalNewTemplate] != 1 || got[signalRule] != 1 {
		t.Fatalf("yanlış pozitiflerden sonra (bob'un kalıbı ve carol'ın başka kalıbı kalmalı): %v", got)
	}
	rec = do(auth.RoleAuditor, "GET", "/api/v1/analysis/signals?hours=24&kind="+signalNewTemplate, nil)
	var list struct {
		Signals []ThreatSignal `json:"signals"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list.Signals) != 1 || list.Signals[0].Entity != "bob" {
		t.Fatalf("liste: %+v", list.Signals)
	}
	// Liste ve geri alma.
	rec = do(auth.RoleAuditor, "GET", "/api/v1/analysis/feedback", nil)
	var fl struct {
		Feedback []SignalFeedback `json:"feedback"`
	}
	if json.Unmarshal(rec.Body.Bytes(), &fl) != nil || len(fl.Feedback) != 2 {
		t.Fatalf("istisna listesi: %s", rec.Body.String())
	}
	if rec := do(auth.RoleAnalyst, "DELETE", fmt.Sprintf("/api/v1/analysis/feedback/%d", alice.ID), nil); rec.Code != 200 {
		t.Fatalf("geri al: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(auth.RoleAnalyst, "DELETE", fmt.Sprintf("/api/v1/analysis/feedback/%d", alice.ID), nil); rec.Code != http.StatusNotFound {
		t.Fatalf("ikinci geri alma: %d", rec.Code)
	}
	if got := summary(); got[signalNewTemplate] != 2 || got[signalRule] != 1 {
		t.Fatalf("geri almadan sonra: %v", got)
	}
	rows, err := pg.QueryContext(ctx, `SELECT action || ':' || actor FROM audit_events WHERE action IN ('threat_signal_false_positive', 'threat_signal_false_positive_removed') ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var actions []string
	for rows.Next() {
		var a string
		_ = rows.Scan(&a)
		actions = append(actions, a)
	}
	if len(actions) != 3 || actions[0] != "threat_signal_false_positive:u-analyst" || actions[2] != "threat_signal_false_positive_removed:u-analyst" {
		t.Fatalf("denetim kayıtları: %v", actions)
	}
}
