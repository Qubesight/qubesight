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

// False positive in a detection category (XSS): alice's pattern drops only for alice (two records of the same pattern with different values), bob's same
// pattern and alice's other pattern continue to be counted. If the same pattern arrives again it is not counted but not lost: when the mark is undone the old ones and
// the newly arrived return, no duplicate hit forms. Behaviour detection (volume) cannot be marked.
func TestDetectorFalsePositiveMovesHitsAndRestores(t *testing.T) {
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	ctx := context.Background()
	ensureRestoreColumnsForTest(t, conn)
	asr := &Assurance{GM: gm, Audit: NewAuditService(func() *sql.DB { return pg })}
	asr.Analysis = NewAnalysisService(asr)
	// later: a record taken after the summary cursor (the cursor advances to the latest ingest time in the first round; since the summary job holds back the last few seconds
	// it is 5 minutes ago, not "now").
	xss := func(user, ts, sqlText string, later bool) testEvent {
		e := testEvent{ts: ts, reqType: "DB_SQL", user: user, ip: "10.0.0.1", verb: "SELECT", sql: sqlText, objects: "dual", db: "d", serverType: "ORACLE", serverIP: "10.0.0.9"}
		if later {
			e.receivedAgo = 5 * time.Minute
		}
		return e
	}
	insertEvents(t, conn, []testEvent{
		xss("alice", "2026-10-01 10:00:01", "SELECT '<script>alert(1)</script>' FROM dual", false),
		xss("alice", "2026-10-01 10:00:02", "SELECT '<script>alert(2)</script>' FROM dual", false),
		xss("bob", "2026-10-01 10:00:03", "SELECT '<script>alert(3)</script>' FROM dual", false),
		xss("alice", "2026-10-01 10:00:04", "SELECT * FROM t WHERE x = 'javascript:alert(document.cookie)'", false),
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	asr.registerFeedbackRoutes(mux, func(h http.HandlerFunc) http.HandlerFunc { return h })
	do := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(b))
		req = req.WithContext(auth.ContextWithAuditMark(auth.ContextWithUser(req.Context(), &auth.User{Username: "u-analyst", Role: auth.RoleAnalyst})))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	const win = "&from=2026-10-01T00:00:00Z&to=2026-10-02T00:00:00Z"
	groups := func() (uint64, []secGroupRow) {
		t.Helper()
		rec := httptest.NewRecorder()
		gm.SecurityEventsHandler(rec, httptest.NewRequest("GET", "/api/v1/analytics/dash/events?key=xss&group=1"+win, nil))
		var out struct {
			Total  uint64        `json:"total"`
			Groups []secGroupRow `json:"groups"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body.String())
		}
		return out.Total, out.Groups
	}
	total, gs := groups()
	if total != 4 {
		t.Fatalf("başlangıç XSS: %d", total)
	}
	var aliceScript secGroupRow
	for _, g := range gs {
		if g.User == "alice" && strings.Contains(g.SQL, "<script>") {
			aliceScript = g
		}
	}
	if aliceScript.QueryHash == "" {
		t.Fatalf("alice'in <script> grubu ve kalıp özeti: %+v", gs)
	}
	// Behaviour detection cannot be marked.
	if rec := do("POST", "/api/v1/analysis/feedback", map[string]any{"kind": signalDetector, "rule_id": "dos", "entity": "alice", "template_hash": aliceScript.QueryHash}); rec.Code != http.StatusBadRequest {
		t.Fatalf("davranış tespiti: %d %s", rec.Code, rec.Body.String())
	}
	rec := do("POST", "/api/v1/analysis/feedback", map[string]any{"kind": signalDetector, "rule_id": "xss", "entity": "alice", "template_hash": aliceScript.QueryHash, "template": aliceScript.SQL})
	var fb SignalFeedback
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &fb) != nil || fb.HitsMoved != 2 {
		t.Fatalf("işaretleme: %d %s", rec.Code, rec.Body.String())
	}
	if total, _ = groups(); total != 2 {
		t.Fatalf("işaretten sonra (bob'un kaydı ve alice'in başka kalıbı kalmalı): %d", total)
	}
	// The same pattern arrives again: not counted, written to the side table.
	insertEvents(t, conn, []testEvent{xss("alice", "2026-10-01 11:00:00", "SELECT '<script>alert(99)</script>' FROM dual", true)})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	if total, _ = groups(); total != 2 {
		t.Fatalf("aynı kalıp yeniden gelince: %d", total)
	}
	var side uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM qs_sec_hits_suppressed WHERE fb_id = ?`, fb.ID).Scan(&side); err != nil || side != 3 {
		t.Fatalf("yan tablo: %d %v", side, err)
	}
	// Undo: all three hits return, no duplicates.
	if rec := do("DELETE", fmt.Sprintf("/api/v1/analysis/feedback/%d", fb.ID), nil); rec.Code != 200 {
		t.Fatalf("geri al: %d %s", rec.Code, rec.Body.String())
	}
	if total, _ = groups(); total != 5 {
		t.Fatalf("geri almadan sonra: %d (beklenen 5)", total)
	}
	var n, distinct uint64
	if err := conn.QueryRow(ctx, `SELECT count(), uniqExact(log_id) FROM dash_sec_hits WHERE detector = 'xss'`).Scan(&n, &distinct); err != nil || n != distinct {
		t.Fatalf("mükerrer isabet: %d/%d %v", n, distinct, err)
	}
	if err := conn.QueryRow(ctx, `SELECT count() FROM qs_sec_hits_suppressed WHERE fb_id = ?`, fb.ID).Scan(&side); err != nil || side != 0 {
		t.Fatalf("yan tablo temizlenmeli: %d %v", side, err)
	}
}
