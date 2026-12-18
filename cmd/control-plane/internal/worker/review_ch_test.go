// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// Real ClickHouse (with the production schema: pipeline/clickhouse/init.sql): the additional_info column is written and queried end to end; on an old table without the column ingest continues with the old INSERT,
// and when the column is added later (ALTER at startup or the DBA package) it is used again at the next check.
func TestAdditionalInfoEndToEndOnClickHouse(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if !db.HasAdditionalInfoColumn(ctx, conn) {
		t.Fatal("üretim şeması additional_info sütununu içermeli (pipeline/clickhouse/init.sql)")
	}
	w := NewTestIngestionWorker(conn)
	w.refreshAdditionalInfoColumn(ctx, true)
	if !w.additionalInfo.Load() {
		t.Fatal("işçi sütunu bulmalı")
	}
	rl := reviewLog("SELECT 1", "ai_user")
	rl.RequestType = "GUARDIUM_ALERT"
	rl.SqlQuery = ""
	rl.AdditionalInfo = `{"alertqueryvalue":"15","description":"More than N failed logins"}`
	if err := w.FlushBatchForTest(ctx, []RawLog{rl}); err != nil {
		t.Fatalf("yazım: %v", err)
	}
	var got, val, desc, cat string
	if err := conn.QueryRow(ctx, `SELECT additional_info, JSONExtractString(additional_info, 'alertqueryvalue'), JSONExtractString(additional_info, 'description'), query_category
		FROM global_db_activity_logs WHERE db_user = 'ai_user'`).Scan(&got, &val, &desc, &cat); err != nil {
		t.Fatal(err)
	}
	if got != rl.AdditionalInfo || val != "15" || desc != "More than N failed logins" || cat != "ALERT" {
		t.Fatalf("additional_info=%q değer=%q açıklama=%q kategori=%q", got, val, desc, cat)
	}

	// old table: no column -> written with the old INSERT, the event is not lost
	if err := conn.Exec(ctx, `ALTER TABLE global_db_activity_logs DROP COLUMN additional_info`); err != nil {
		t.Fatal(err)
	}
	if db.HasAdditionalInfoColumn(ctx, conn) {
		t.Fatal("sütun kaldırılmış olmalı")
	}
	w.refreshAdditionalInfoColumn(ctx, true)
	if w.additionalInfo.Load() {
		t.Fatal("işçi sütunun yokluğunu görmeli")
	}
	legacy := reviewLog("SELECT 2", "legacy_user")
	legacy.AdditionalInfo = `{"x":"y"}`
	if err := w.FlushBatchForTest(ctx, []RawLog{legacy}); err != nil {
		t.Fatalf("sütunsuz tabloya eski INSERT: %v", err)
	}
	var n uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM global_db_activity_logs WHERE db_user = 'legacy_user'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("eski tabloda olay yazılmalı: n=%d err=%v", n, err)
	}
	// if the column disappears while the worker thinks it "exists" (stale flag): the rejected INSERT turns the flag off, the next attempt writes with the old INSERT
	w.additionalInfo.Store(true)
	stale := reviewLog("SELECT 3", "stale_user")
	if err := w.FlushBatchForTest(ctx, []RawLog{stale}); err == nil {
		t.Fatal("var olmayan sütuna INSERT hata vermeli")
	}
	if w.additionalInfo.Load() {
		t.Fatal("reddedilen INSERT bayrağı kapatmalı")
	}
	if err := w.FlushBatchForTest(ctx, []RawLog{stale}); err != nil {
		t.Fatalf("yeniden deneme eski INSERT'le yazmalı: %v", err)
	}

	// the column is added again (the startup ALTER): the worker uses it again at the next check
	if !db.EnsureAdditionalInfoColumn(ctx, conn) {
		t.Fatal("EnsureAdditionalInfoColumn sütunu eklemeli")
	}
	w.refreshAdditionalInfoColumn(ctx, true)
	if !w.additionalInfo.Load() {
		t.Fatal("işçi yeniden eklenen sütunu bulmalı")
	}
}
