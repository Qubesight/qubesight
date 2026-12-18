// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"
	"time"
)

func TestBackupStoreUnreachableClassifier(t *testing.T) {
	for _, e := range []string{"dial tcp: lookup minio: no such host", "Put \"http://minio:9000\": i/o timeout", "arşive ulaşılamıyor (x)", "connection refused"} {
		if !backupStoreUnreachable(e) {
			t.Errorf("ulaşılamıyor sayılmalı: %q", e)
		}
	}
	for _, e := range []string{"disk dolu", "yedek parolası yok", ""} {
		if backupStoreUnreachable(e) {
			t.Errorf("ulaşılamıyor sayılmamalı: %q", e)
		}
	}
}

// If a scheduled backup fails because the store is unreachable it is retried every hour, after the first success the retry ends and no double backup is taken.
func TestScheduledBackupRetriesHourlyWhileStoreUnreachable(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	e.clock = time.Now().UTC().Truncate(24 * time.Hour).Add(2*time.Hour + 30*time.Minute)
	// The 02:30 scheduled backup failed because it could not reach the store (the record is written directly).
	if _, err := e.pg.Exec(`INSERT INTO backup_runs (kind, trigger, started_at, finished_at, status, error) VALUES ('postgres', 'schedule', $1, $1, 'failed', 'dial tcp: lookup minio: no such host')`, e.clock); err != nil {
		t.Fatal(err)
	}
	count := func() (n int) {
		_ = e.pg.QueryRow(`SELECT count(*) FROM backup_runs WHERE kind = 'postgres' AND trigger = 'schedule'`).Scan(&n)
		return
	}
	e.advance(30 * time.Minute)
	e.s.Tick(ctx)
	if n := count(); n != 1 {
		t.Fatalf("bir saat dolmadan yeniden deneme yok: %d koşu", n)
	}
	e.advance(31 * time.Minute) // 03:31
	e.s.Tick(ctx)
	runs, _ := e.s.Runs(ctx, "postgres", 10)
	if len(runs) != 2 || runs[0].Status != "success" {
		t.Fatalf("saatlik yeniden deneme başarılı olmalı: %+v", runs)
	}
	// After the success: no new backup in the following hours (no double backup).
	for i := 0; i < 3; i++ {
		e.advance(61 * time.Minute)
		e.s.Tick(ctx)
	}
	if n := count(); n != 2 {
		t.Fatalf("başarıdan sonra yeniden deneme sürdü: %d koşu", n)
	}
	// No retry on an error other than unreachability.
	if _, err := e.pg.Exec(`INSERT INTO backup_runs (kind, trigger, started_at, finished_at, status, error) VALUES ('postgres', 'schedule', $1, $1, 'failed', 'yedek parolası yok')`, e.clock); err != nil {
		t.Fatal(err)
	}
	e.advance(2 * time.Hour)
	e.s.Tick(ctx)
	if n := count(); n != 3 {
		t.Fatalf("ulaşılamama dışı hata saatlik yeniden denenmemeli: %d", n)
	}
}
