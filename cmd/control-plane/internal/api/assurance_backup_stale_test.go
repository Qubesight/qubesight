// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"os"
	"testing"
	"time"
)

// Interrupted (process died) "running" runs are closed as failed after staleRunAge; a new running run is not touched.
func TestBackupCloseStaleRuns(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	old, err := e.s.startRun(ctx, "postgres", "schedule", "system")
	if err != nil {
		t.Fatal(err)
	}
	e.advance(staleRunAge + time.Hour)
	fresh, err := e.s.startRun(ctx, "clickhouse", "manual", "tester")
	if err != nil {
		t.Fatal(err)
	}
	if n := e.s.closeStaleRuns(ctx); n != 1 {
		t.Fatalf("kapatılan koşu: %d (beklenen 1)", n)
	}
	r, err := e.s.GetRun(ctx, old)
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != "failed" || r.FinishedAt == nil || r.Error == "" || r.Detail["interrupted"] != true {
		t.Fatalf("eski koşu kapanmalı: %+v", r)
	}
	if f, _ := e.s.GetRun(ctx, fresh); f.Status != "running" || f.FinishedAt != nil {
		t.Fatalf("yeni koşu sürmeli: %+v", f)
	}
	// The second round changes nothing.
	if n := e.s.closeStaleRuns(ctx); n != 0 {
		t.Fatalf("tekrar: %d", n)
	}
	// The closed run counts as an "open failed run"; "Running" does not stay on the page.
	o, err := e.s.Overview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range o.Runs {
		if run.ID == old && run.Status != "failed" {
			t.Fatalf("genel bakışta eski koşu: %+v", run)
		}
	}
}

// A PostgreSQL run whose local file was deleted returns local_present=false (the Verify/Drill buttons are not shown).
func TestBackupRunsLocalPresent(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	if _, err := e.s.SetPassphrase(ctx, "uzun-ve-guvenli-yedek-parolasi", "", "tester"); err != nil {
		t.Fatal(err)
	}
	a, err := e.s.RunPostgres(ctx, "manual", "tester")
	if err != nil {
		t.Fatal(err)
	}
	e.advance(time.Hour)
	b, err := e.s.RunPostgres(ctx, "manual", "tester")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(joinPath(e.dir, a.FileName)); err != nil {
		t.Fatal(err)
	}
	o, err := e.s.Overview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int64]*bool{}
	for _, r := range o.Runs {
		got[r.ID] = r.LocalPresent
	}
	if got[a.ID] == nil || *got[a.ID] || got[b.ID] == nil || !*got[b.ID] {
		t.Fatalf("local_present: silinen %v, duran %v", got[a.ID], got[b.ID])
	}
	// The audit headlines describe the problem: a password was set, no backup location selected.
	for _, c := range o.Checks {
		if c.Key == "offsite" && (c.Status != "fail" || c.Title.TR != "Yedek yeri seçilmedi") {
			t.Fatalf("yedek yeri denetimi: %+v", c)
		}
	}
}
