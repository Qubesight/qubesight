// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// Audit dashboard: the "Monitored DB" and "DB User" cards and the "Databases" / "DB Users" lists come from the same scope.
// On the lab (2026-10-23) the cards also counted session and error events (2 DB, 4 users) while the lists counted only SQL events (one row each);
// the "?" Guardium writes in place of an empty user was also counted as a user.
func TestAuditDashboardListsMatchSummaryCards(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	insertEvents(t, conn, []testEvent{
		{ts: "2026-10-01 10:05:00", user: "NT SERVICE\\SQLTELEMETRY$SQLEXPRESS", verb: "SELECT", sql: "SELECT 1", db: "MASTER"},
		{ts: "2026-10-01 10:06:00", reqType: "SESSION_CONNECT", user: "GUARDIUM_CAS", db: "GUARDIUM_AUDIT"},
		{ts: "2026-10-01 10:07:00", reqType: "SESSION_CONNECT", user: "NT SERVICE\\SQLTELEMETRY", db: "MASTER"},
		{ts: "2026-10-01 10:08:00", reqType: "EXCEPTION", user: "?", db: ""},
		{ts: "2026-10-01 10:09:00", reqType: "EXCEPTION", user: "N/A", db: "n/a"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	rg := dashRange{From: time.Unix(0, 0).UTC(), To: time.Now().UTC().Truncate(time.Hour).Add(time.Hour), Zone: "Europe/Istanbul"}
	d, err := gm.buildAuditDash(ctx, rg)
	if err != nil {
		t.Fatal(err)
	}
	sum := d["summary"].(map[string]interface{})
	dbs, users := d["top_dbs"].([]dashNameCount), d["top_users"].([]dashNameCount)
	if sum["active_dbs"].(uint64) != 2 || len(dbs) != 2 {
		t.Fatalf("veritabanı kartı %v, liste %+v (beklenen 2 / MASTER, GUARDIUM_AUDIT)", sum["active_dbs"], dbs)
	}
	if sum["active_users"].(uint64) != 3 || len(users) != 3 {
		t.Fatalf("kullanıcı kartı %v, liste %+v (beklenen 3; \"?\" ve \"N/A\" sayılmaz)", sum["active_users"], users)
	}
	for _, u := range users {
		if u.Name == "?" || u.Name == "N/A" {
			t.Fatalf("yer tutucu kullanıcı listede: %+v", users)
		}
	}
	if dbs[0].Name != "MASTER" || dbs[0].Count != 2 {
		t.Fatalf("en çok olaylı veritabanı: %+v", dbs)
	}
}

// The day x hour grid of the Optimization dashboard is in the display time zone: 21:30 UTC Thursday is Friday 00:30 in Istanbul.
func TestOptimizationHeatUsesDisplayTimeZone(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	insertEvents(t, conn, []testEvent{{ts: "2026-10-01 21:30:00", user: "ali", verb: "SELECT", sql: "SELECT 1", db: "crm"}})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	for zone, want := range map[string][2]int{"Europe/Istanbul": {5, 0}, "UTC": {4, 21}, "": {4, 21}} {
		rg := dashRange{From: time.Unix(0, 0).UTC(), To: time.Now().UTC().Truncate(time.Hour).Add(time.Hour), Zone: zone}
		d, err := gm.buildOptimizationDash(ctx, rg)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(d["heat"])
		var heat []struct{ Dow, Hour int }
		_ = json.Unmarshal(raw, &heat)
		if len(heat) != 1 || heat[0].Dow != want[0] || heat[0].Hour != want[1] {
			t.Fatalf("%q: %s, beklenen gün %d saat %d", zone, raw, want[0], want[1])
		}
	}
}
