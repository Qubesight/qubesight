// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
)

// Lab 2.0.140 round 9: the Access and Activity "Sessions" card showed 36 (distinct session ids) while its list added up to 69 (per user): SQL Server reuses
// session ids for different people. A session is the pair (session id, user); the card is the sum of the per-user counts, so the list adds up to it.
func TestSessionsCardEqualsItsListWhenSessionIdsAreReused(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	ts := "2026-10-01 14:00:00"
	insertEvents(t, conn, []testEvent{
		// ids 55 and 56 are used by two people each, 57 by one, 58 by an unknown user: 3 distinct ids for ALI, VELI, ... = 6 pairs, 4 distinct ids
		{ts: ts, user: "ALI", verb: "SELECT", sql: "SELECT 1", sessionID: "55", db: "crm"},
		{ts: ts, user: "VELI", verb: "SELECT", sql: "SELECT 2", sessionID: "55", db: "crm"},
		{ts: ts, user: "ALI", verb: "SELECT", sql: "SELECT 3", sessionID: "56", db: "crm"},
		{ts: ts, user: "VELI", verb: "SELECT", sql: "SELECT 4", sessionID: "56", db: "crm"},
		{ts: ts, user: "VELI", verb: "SELECT", sql: "SELECT 5", sessionID: "57", db: "crm"},
		{ts: ts, user: "", verb: "SELECT", sql: "SELECT 6", sessionID: "58", db: "crm"},
		// the same pair again in the same window is still one session
		{ts: "2026-10-01 15:00:00", user: "ALI", verb: "SELECT", sql: "SELECT 7", sessionID: "55", db: "crm"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	rg := dashRange{From: parseTS(t, "2026-10-01 12:00:00"), To: parseTS(t, "2026-10-01 18:00:00"), Custom: true}
	d, err := gm.buildAuditDash(ctx, rg)
	if err != nil {
		t.Fatal(err)
	}
	summary, _ := d["summary"].(map[string]interface{})
	var card uint64
	if v, ok := summary["sessions"].(uint64); ok {
		card = v
	}
	rec := httptest.NewRecorder()
	gm.DashListHandler(rec, httptest.NewRequest("GET", "/api/v1/analytics/dash/list?list=sessions&from=2026-10-01T12:00:00Z&to=2026-10-01T18:00:00Z", nil))
	var p struct {
		Items []dashNameCount `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || rec.Code != 200 {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	var sum uint64
	for _, it := range p.Items {
		sum += it.Count
	}
	if sum != 6 {
		t.Fatalf("list adds up to %d (%+v), want 6 pairs", sum, p.Items)
	}
	if card != sum {
		t.Fatalf("card %d, list %d (%+v): the card must equal the list (old definition: distinct ids = 4)", card, sum, p.Items)
	}
}
