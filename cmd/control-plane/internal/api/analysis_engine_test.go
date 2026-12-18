// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"
	"time"
)

// Pattern summary: history is filled once, live data enters with the materialized view; non-SQL rows are separated. The tables of the removed embedding
// index (2.0.80) are dropped when the schema is set up.
func TestAnalysisTemplateSummaryAndBackfillOnce(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	s := NewAnalysisService(&Assurance{GM: gm})
	// Tables left over from the old version.
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS qs_sql_templates (template_hash UInt64, template String, model LowCardinality(String), embedding Array(Float32), indexed_at DateTime64(3)) ENGINE = ReplacingMergeTree(indexed_at) ORDER BY template_hash`,
		`CREATE TABLE IF NOT EXISTS qs_analysis_runtime (k String, updated_at DateTime64(3)) ENGINE = ReplacingMergeTree(updated_at) ORDER BY k`,
	} {
		if err := conn.Exec(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	// History written BEFORE the materialized view: enters the summary only through the one-time fill.
	insertEvents(t, conn, []testEvent{
		{reqType: "DB_SQL", user: "ROOT", verb: "SELECT", sql: "SELECT * FROM maas WHERE id = 5", tsAgo: 48 * time.Hour, receivedAgo: 48 * time.Hour},
	})
	if err := s.ensureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	var legacy uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM system.tables WHERE database = currentDatabase() AND name IN ('qs_sql_templates', 'qs_analysis_runtime')`).Scan(&legacy); err != nil || legacy != 0 {
		t.Fatalf("eski embedding tabloları silinmedi: %d (%v)", legacy, err)
	}
	insertEvents(t, conn, []testEvent{
		{reqType: "DB_SQL", user: "ROOT", verb: "SELECT", sql: "SELECT * FROM maas WHERE id = 7", receivedNow: true},
		{reqType: "DB_SQL", user: "APP", verb: "UPDATE", sql: "UPDATE maas SET tutar = 10 WHERE id = 3", receivedNow: true},
		{reqType: "EXCEPTION", user: "APP", verb: "UPDATE", sql: "UPDATE maas SET tutar = 11 WHERE id = 4", receivedNow: true},
		{reqType: "DB_SQL", user: "CB", verb: "__CB GET", sql: "__CB GET /pools/default?uuid=abc", receivedNow: true},
		{reqType: "GUARDIUM_ACTIVITY", user: "admin", verb: "", sql: "Daily Oracle Activities", receivedNow: true},
		{reqType: "SESSION_CONNECT", user: "ROOT", sql: "", receivedNow: true},
	})
	s.tick(ctx)
	// Patterns: SELECT maas (history + live combined), UPDATE maas (SQL + error), __CB GET. GUARDIUM_ACTIVITY and session rows do not enter the summary.
	var all, sqlOnly uint64
	if err := conn.QueryRow(ctx, `SELECT count(), countIf(`+sqlTemplateIsSQL+`) FROM (`+sqlTemplateView+`)`).Scan(&all, &sqlOnly); err != nil || all != 3 || sqlOnly != 2 {
		t.Fatalf("kalıp özeti: toplam=%d sql=%d (%v), beklenen 3/2", all, sqlOnly, err)
	}
	var events, errs uint64
	if err := conn.QueryRow(ctx, `SELECT sql_events, errors FROM (`+sqlTemplateView+`) WHERE verb = 'SELECT'`).Scan(&events, &errs); err != nil || events != 2 || errs != 0 {
		t.Fatalf("SELECT kalıbı: olay=%d hata=%d (%v); geçmiş ve canlı birlikte 2 olmalı", events, errs, err)
	}
	if err := conn.QueryRow(ctx, `SELECT errors FROM (`+sqlTemplateView+`) WHERE verb = 'UPDATE'`).Scan(&errs); err != nil || errs != 1 {
		t.Fatalf("UPDATE kalıbının hatası: %d (%v)", errs, err)
	}
	// Second round: the history is not refilled, the counts do not change.
	s.tick(ctx)
	if err := conn.QueryRow(ctx, `SELECT sql_events FROM (`+sqlTemplateView+`) WHERE verb = 'SELECT'`).Scan(&events); err != nil || events != 2 {
		t.Fatalf("ikinci turdan sonra SELECT olay sayısı %d (%v), beklenen 2", events, err)
	}
	var marks uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM activity_migrations WHERE name = ?`, sqlTemplateBackfill).Scan(&marks); err != nil || marks != 1 {
		t.Fatalf("geçmiş doldurma %d kez yapıldı (%v), beklenen 1", marks, err)
	}
}
