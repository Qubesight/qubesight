// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
	"github.com/qubesight/control-plane/internal/worker"
)

// The target settings in the PostgreSQL general settings, the benchmark history in ClickHouse (real databases).
func TestChBenchStore_SettingsAndHistoryRoundTrip(t *testing.T) {
	conn := testutil.ClickHouse(t)
	pg := testutil.Postgres(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	s := &chBenchStore{conn: conn, pg: func() *sql.DB { return pg }}
	for _, k := range []string{settingBenchmark, settingDisplayTimeZone} {
		if _, err := pg.Exec(`DELETE FROM system_settings WHERE key = $1`, k); err != nil {
			t.Fatal(err)
		}
	}

	// Empty start: neither settings nor history; the history table is created by itself.
	if kv, err := s.LoadSettings(ctx); err != nil || len(kv) != 0 {
		t.Fatalf("boş ayarlar: %v %v", kv, err)
	}
	if runs, err := s.History(ctx, 5); err != nil || len(runs) != 0 {
		t.Fatalf("boş geçmiş: %v %v", runs, err)
	}

	// The time zone is a separate general setting and does not mix with the benchmark settings.
	if _, err := pg.Exec(`INSERT INTO system_settings (key, value, updated_at) VALUES ($1, '"UTC"', NOW())`, settingDisplayTimeZone); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSettings(ctx, map[string]string{benchKeyTPS: "5000", benchKeyPath: "syslog", benchKeyProfile: "simple"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSettings(ctx, map[string]string{benchKeyTPS: "9000", benchKeyPath: "kafka", benchKeyProfile: "heavy"}); err != nil {
		t.Fatal(err)
	}
	kv, err := s.LoadSettings(ctx)
	if err != nil || len(kv) != 3 || kv[benchKeyTPS] != "9000" || kv[benchKeyPath] != "kafka" || kv[benchKeyProfile] != "heavy" {
		t.Fatalf("son kayıt kazanmalı: %v %v", kv, err)
	}
	v := resolveBenchSettings(kv)
	if v.ExpectedTPS != 9000 || v.IngestPath != "kafka" || v.SQLProfile != "heavy" || v.Sources["expected_tps"] != "saved" {
		t.Fatalf("çözümlenen ayarlar: %+v", v)
	}
	// A partial save keeps the other keys.
	if err := s.SaveSettings(ctx, map[string]string{benchKeyTPS: "7000"}); err != nil {
		t.Fatal(err)
	}
	if kv, _ := s.LoadSettings(ctx); kv[benchKeyTPS] != "7000" || kv[benchKeyPath] != "kafka" {
		t.Fatalf("kısmi kayıt birleştirilmeli: %v", kv)
	}
	gm := &GuardiumManager{}
	gm.SetDB(pg)
	if tz, err := gm.displayTimeZone(ctx); err != nil || tz != "UTC" {
		t.Fatalf("saat dilimi ayarı bozulmamalı: %q %v", tz, err)
	}

	// History: a row in the form the worker writes is read (from new to old).
	for i, id := range []string{"aaaa0001", "aaaa0002"} {
		started := time.Now().UTC().Add(time.Duration(i) * time.Minute)
		body, _ := json.Marshal(worker.BenchStatus{ID: id, State: worker.BenchStateDone, Results: []worker.BenchProfileResult{{Profile: "simple", TPSAvg: 8000 + float64(i)}}})
		if err := conn.Exec(ctx, "INSERT INTO qubesight_benchmark_runs (id, started_at, finished_at, state, requested_by, result) VALUES (?, ?, ?, 'done', 'admin', ?)", id, started, started, string(body)); err != nil {
			t.Fatal(err)
		}
	}
	runs, err := s.History(ctx, 5)
	if err != nil || len(runs) != 2 || runs[0].ID != "aaaa0002" || runs[1].ID != "aaaa0001" {
		t.Fatalf("geçmiş sırası: %+v %v", runs, err)
	}
	// The recommendation takes the last stored measurement.
	if m := measuredFromRuns(runs, "simple"); m == nil || m.RunID != "aaaa0002" || m.WorkerEPS != 8001 {
		t.Fatalf("son ölçüm: %+v", m)
	}
}
