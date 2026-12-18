// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/lifecycle"
)

// seedReportCount puts a completed exact count and an execute result into the cache.
func seedReportCount(t *testing.T, key string, count uint64) {
	t.Helper()
	if got, err := exactReportCounts.get(context.Background(), key, func() (uint64, error) { return count, nil }); err != nil || got != count {
		t.Fatalf("sayım önbelleğe konamadı: %d %v", got, err)
	}
	if got, ok := exactReportCounts.peek(key); !ok || got != count {
		t.Fatalf("önbellekteki sayım okunamadı: %d %v", got, ok)
	}
	putCachedReportExec("exec|"+key, []byte(`{"total_count":1}`))
}

// After a bulk change the count in the cache, the execute result, the running count job and a previously persisted snapshot are not used.
func TestInvalidateReportExecCacheDropsCountsJobsAndSnapshots(t *testing.T) {
	const key = "sql_timestamp >= ? AND source = ?[\"2026-10-01 00:00:00\",\"invalidate-unit\"]"
	seedReportCount(t, key, 42)

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	if err := reportCountJobs.start(key, func() error { <-release; return nil }); err != nil {
		t.Fatal(err)
	}
	if running, _ := reportCountJobs.status(key); !running {
		t.Fatal("sayım işi sürüyor görünmeli")
	}
	gen := reportCountJobs.currentGeneration()
	countedBefore := time.Now() // earlier tests may also have invalidated: only what counts as "after this" can be used
	if !reportCountSnapshotUsable(countedBefore) {
		t.Fatal("geçersiz kılmadan önce sayılmış anlık görüntü kullanılabilmeli")
	}

	InvalidateReportExecCache()

	if got, ok := exactReportCounts.peek(key); ok {
		t.Fatalf("eski sayım düşmeliydi: %d", got)
	}
	if _, ok := getCachedReportExec("exec|" + key); ok {
		t.Fatal("eski execute sonucu düşmeliydi")
	}
	if running, _ := reportCountJobs.status(key); running {
		t.Fatal("süren sayım işi unutulmalı (yeni istek yeni sayım başlatır)")
	}
	if reportCountJobs.currentGeneration() == gen {
		t.Fatal("kuşak artmalı: eski veriyle başlamış iş sonucunu yazmamalı")
	}
	if reportCountSnapshotUsable(countedBefore) {
		t.Fatal("geçersiz kılmadan önce kalıcı yazılmış anlık görüntü kullanılmamalı")
	}
	if !reportCountSnapshotUsable(time.Now().Add(time.Second)) {
		t.Fatal("sonradan sayılmış anlık görüntü kullanılabilmeli")
	}
}

// Real ClickHouse: when the retention period deletes a month, the report count in the cache for that month drops.
func TestLifecycleDropInvalidatesCachedReportCount(t *testing.T) {
	s, gm, _ := lifecycleFixture(t)
	ctx := context.Background()
	setDisk(s, 40, 0)
	const key = "sql_timestamp >= ? AND sql_timestamp < ?[\"2026-06-01 00:00:00\",\"2026-11-01 00:00:00\"]"
	seedReportCount(t, key, 1000)

	if _, err := s.Cycle(ctx); err != nil { // unlimited retention: no delete, the cache stays
		t.Fatal(err)
	}
	if got, ok := exactReportCounts.peek(key); !ok || got != 1000 {
		t.Fatalf("silme olmadan sayım kalmalı: %d %v", got, ok)
	}

	useAction(t, s, lifecycle.ActionPauseNew, 90) // June drops
	res, err := s.Cycle(ctx)
	if err != nil || len(res.Deleted) == 0 {
		t.Fatalf("Haziran silinmeli: %+v %v", res.Deleted, err)
	}
	if got := monthsOf(t, gm, "global_db_activity_logs"); got != "202607,202608,202610" {
		t.Fatalf("yalnız Haziran silinmeli: %s", got)
	}
	if got, ok := exactReportCounts.peek(key); ok {
		t.Fatalf("silinen ayın satırlarını içeren sayım önbellekte kalmamalı: %d", got)
	}
	if _, ok := getCachedReportExec("exec|" + key); ok {
		t.Fatal("silme sonrası execute önbelleği düşmeliydi")
	}
}
