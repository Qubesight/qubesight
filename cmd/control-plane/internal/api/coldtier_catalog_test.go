// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/coldtier"
)

func TestColdManifestKeyParsing(t *testing.T) {
	b := time.Date(2026, 10, 24, 7, 10, 0, 0, time.UTC)
	if k, got, ok := parseBlockManifestKey(coldtier.ManifestKey(b, coldtier.KindFinal)); !ok || k != coldtier.KindFinal || !got.Equal(b) {
		t.Fatalf("blok manifest anahtarı: %s %v %v", k, got, ok)
	}
	if d, n, ok := parseDailyManifestKey(coldtier.DailyManifestKey("20261021", 2)); !ok || d != "20261021" || n != 2 {
		t.Fatalf("günlük manifest anahtarı: %s %d %v", d, n, ok)
	}
	for _, bad := range []string{"manifests/v1/2026/10/24/x-1.json", "manifests/v1/2026/10/24/blk-abc.json", "manifests/v1/daily/2026/13/40/day-1.json", "manifests/v1/daily/2026/10/24/day-0.json"} {
		if _, _, ok := parseBlockManifestKey(bad); ok && !strings.Contains(bad, "daily") {
			t.Fatalf("geçersiz blok anahtarı kabul edildi: %s", bad)
		}
		if _, _, ok := parseDailyManifestKey(bad); ok {
			t.Fatalf("geçersiz günlük anahtar kabul edildi: %s", bad)
		}
	}
	if cols := manifestColumns([]string{"log_id:String", "received_at:DateTime64(3)"}); len(cols) != 2 || cols[1].Type != "DateTime64(3)" {
		t.Fatalf("sütunlar: %+v", cols)
	}
}

// Return from disaster: the PostgreSQL backup was taken before the blocks and daily files (no catalog records); the catalog is rebuilt exactly from the manifests in the
// locked store and the file list that reports/restore read returns to its former state. A second run adds nothing.
func TestColdTierCatalogCatchUpRebuildsRecordsFromTheStore(t *testing.T) {
	month := time.Now().UTC().AddDate(0, -3, 0)
	old := time.Date(month.Year(), month.Month(), 10, 8, 0, 0, 0, time.UTC)
	e := newColdEnv(t, old.Add(72*time.Hour))
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "A", "SELECT * FROM B", old, old.Add(time.Minute))
	e.insert(t, uuid.NewString(), "kafka:raw-db-logs", "Guardium", "G", "SELECT 1", old.Add(2*time.Second), old.Add(3*time.Minute))
	e.insert(t, uuid.NewString(), "filebeat", "MongoDB", "M", "db.x.find({})", old.Add(20*time.Minute), old.Add(25*time.Minute))
	day2 := old.Add(30 * time.Hour) // the next day: not final yet, only the block file
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "A", "SELECT * FROM D", day2, day2.Add(time.Minute))
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	if run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil || run.Violations != 0 {
		t.Fatalf("doğrulama: %+v %v", run, err)
	}
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	day, d2 := old.Format("20060102"), day2.Format("20060102")
	snapshot := func() string {
		var blocks, days []string
		if err := e.s.db().QueryRowContext(e.ctx, `SELECT array_agg(kind || '|' || (extract(epoch FROM block_start)*1000)::bigint || '|' || rows || '|' || array_to_string(days, ',') || '|' || digest
			|| '|' || array_to_string(merged_days, ',') || '|' || manifest_key || '|' || (columns::text <> '[]') ORDER BY block_start, kind) FROM cold_blocks WHERE rows > 0`).Scan(pq.Array(&blocks)); err != nil {
			t.Fatal(err)
		}
		if err := e.s.db().QueryRowContext(e.ctx, `SELECT coalesce(array_agg(day || '|' || batch || '|' || data_key || '|' || rows || '|' || digest || '|' || jsonb_array_length(sources) ORDER BY day, batch), '{}')
			FROM cold_days`).Scan(pq.Array(&days)); err != nil {
			t.Fatal(err)
		}
		return strings.Join(blocks, "\n") + "\n--\n" + strings.Join(days, "\n")
	}
	want := snapshot()
	if !strings.Contains(want, day+"|1|") || !strings.Contains(want, "|"+d2+"|") {
		t.Fatalf("hazırlık: birleşmiş gün ve birleşmemiş ikinci gün bloğu olmalı:\n%s", want)
	}
	wantFiles, err := e.s.coldDayFiles(e.ctx, day, d2, nil)
	if err != nil {
		t.Fatal(err)
	}

	// As if an old backup was restored: the catalog is empty, the files are in the store.
	if _, err := e.s.db().ExecContext(e.ctx, `DELETE FROM cold_blocks; DELETE FROM cold_days; DELETE FROM cold_day_checks`); err != nil {
		t.Fatal(err)
	}
	if files, _ := e.s.coldDayFiles(e.ctx, day, d2, nil); len(files) != 0 {
		t.Fatalf("katalog boşken dosya görünmemeli: %v", files)
	}
	rep, err := e.s.CatalogCatchUp(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocks != 4 || rep.BlockRows != 4 || rep.Days != 1 || rep.DayRows != 3 || rep.Unreadable != 0 || rep.Purged != 0 {
		t.Fatalf("rapor: %+v", rep)
	}
	if got := snapshot(); got != want {
		t.Fatalf("yeniden kurulan katalog farklı:\n--- beklenen\n%s\n--- olan\n%s", want, got)
	}
	gotFiles, err := e.s.coldDayFiles(e.ctx, day, d2, nil)
	if err != nil || strings.Join(gotFiles, " ") != strings.Join(wantFiles, " ") {
		t.Fatalf("okunan dosyalar: %v (beklenen %v) %v", gotFiles, wantFiles, err)
	}
	var pending int
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_day_checks WHERE day = $1 AND status = 'pending'`, day).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("gün denetimi yeniden yapılmalı: %d %v", pending, err)
	}
	if run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil || run.Violations != 0 || run.Error != "" {
		t.Fatalf("yeniden kurulan kayıtlar doğrulanmalı: %+v %v", run, err)
	}
	if rep, err := e.s.CatalogCatchUp(e.ctx); err != nil || rep.Blocks != 0 || rep.Days != 0 {
		t.Fatalf("ikinci çalıştırma bir şey eklememeli: %+v %v", rep, err)
	}
}
