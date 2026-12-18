// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// On a screen an "event" is a single measure: the execution count (sum(event_count)). Restored Guardium DB_ACCESS rows carry several executions in one record
// (event_count > 1). Previously the list and the title counted records (events + folded; folded only for QubeSight summary rows), the client / class / daily cards
// counted executions: lab 720 hours, restore:collector5 32,576 versus 34,288.
func seedAggregatedAccess(t *testing.T, gm *GuardiumManager) {
	t.Helper()
	conn := gm.Repo.Conn
	insertEvents(t, conn, []testEvent{
		{ts: "2026-10-01 10:05:00", user: "APP", verb: "SELECT", sql: "SELECT 1", db: "SALES", ip: "10.0.0.1", source: "live:x"},
		{ts: "2026-10-01 10:06:00", user: "APP", verb: "SELECT", sql: "SELECT 2", db: "SALES", ip: "10.0.0.1", source: "live:x", succeeded: "FALSE"},
		{ts: "2026-10-01 11:05:00", reqType: "DB_ACCESS", user: "BATCH", db: "SALES", ip: "10.0.0.2", source: "restore:collector5", eventCount: 5, objects: "T1"},
		{ts: "2026-10-01 11:06:00", reqType: "DB_ACCESS", user: "BATCH", db: "SALES", ip: "10.0.0.2", source: "restore:collector5", eventCount: 5, objects: "T1", succeeded: "FALSE"},
		{ts: "2026-10-02 11:05:00", reqType: "DB_ACCESS", user: "BATCH", db: "HR", ip: "10.0.0.3", source: "restore:collector5", eventCount: 5, objects: "T2"},
	})
}

const aggregatedAccessEvents = 2 + 3*5 // two SQL records + three DB_ACCESS records x 5 executions

func sumNC(rows []interface{}, key string) (n float64) {
	for _, r := range rows {
		n += r.(map[string]interface{})[key].(float64)
	}
	return
}

func TestAuditDashboardCountsOneMeasureForEvents(t *testing.T) {
	gm, _ := testGM(t)
	ctx := context.Background()
	seedAggregatedAccess(t, gm)
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	checkAuditMeasure(t, gm)
}

func checkAuditMeasure(t *testing.T, gm *GuardiumManager) {
	t.Helper()
	rg := dashRange{From: time.Unix(0, 0).UTC(), To: time.Now().UTC().Truncate(time.Hour).Add(time.Hour), Zone: "UTC"}
	d, err := gm.buildAuditDash(context.Background(), rg)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(d)
	var j map[string]interface{}
	_ = json.Unmarshal(b, &j)
	total := j["summary"].(map[string]interface{})["total_events"].(float64)
	if total != aggregatedAccessEvents {
		t.Fatalf("başlık olayı %v, beklenen %d (yürütme sayısı)", total, aggregatedAccessEvents)
	}
	for _, k := range []string{"top_users", "top_dbs", "by_source", "by_device", "top_clients", "sql_classes", "daily"} {
		if got := sumNC(j[k].([]interface{}), "count"); got != total {
			t.Fatalf("%s toplamı %v, başlıkla aynı ekranda %v olmalı (%s)", k, got, total, string(b))
		}
	}
}

// Days written by the old version (folded = 0) are rebuilt automatically after the update with a one-time scan.
func TestFoldedAllBackfillRebuildsDaysWrittenByTheOldRollup(t *testing.T) {
	e := newIntegrityEnv(t)
	seedAggregatedAccess(t, e.gm)
	e.refresh(t)
	checkAuditMeasure(t, e.gm)
	// Old version: folded was filled only in QubeSight summary rows; 0 for these rows.
	if err := e.raw.Exec(e.ctx, "ALTER TABLE dash_facts_hourly UPDATE folded = 0 WHERE 1 SETTINGS mutations_sync = 2"); err != nil {
		t.Fatal(err)
	}
	if err := e.raw.Exec(e.ctx, "INSERT INTO dash_meta (k, v) VALUES ('folded_all_v1', '0')"); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, "SELECT toUInt64(sum(folded)) FROM dash_facts_hourly"); n != 0 {
		t.Fatalf("başlangıç: folded 0 olmalı: %d", n)
	}
	e.refresh(t) // the scan marks the days, the repair of the same round rebuilds them
	if n := e.count(t, "SELECT toUInt64(sum(folded)) FROM dash_facts_hourly"); n != 12 {
		t.Fatalf("onarımdan sonra folded 3 x 4 = 12 olmalı: %d", n)
	}
	checkAuditMeasure(t, e.gm)
	if v := e.count(t, "SELECT toUInt64(v = '1') FROM dash_meta FINAL WHERE k = 'folded_all_v1'"); v != 1 {
		t.Fatalf("tarama tamamlandı işaretlenmeli: %d", v)
	}
	e.requireExact(t, "onarımdan sonra toplamlar")
}
