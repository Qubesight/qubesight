// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"

	"github.com/qubesight/control-plane/internal/lifecycle"
)

// While another control-plane copy (blue/green patch or cluster node) holds the lock, disk protection does not run on this copy: if two copies at the same time
// did "delete the oldest", an extra month could be deleted. When the lock is released the round runs normally.
func TestLifecycleCycleRunsInOnlyOneReplica(t *testing.T) {
	s, gm, _ := lifecycleFixture(t)
	ctx := context.Background()
	useAction(t, s, lifecycle.ActionFreeOldest, 0)
	setDisk(s, 91, 0)
	other, ok, err := clusterTryLock(ctx, gm.getDB(), lockLifecycle) // the other copy
	if err != nil || !ok {
		t.Fatalf("kilit: %v %v", ok, err)
	}
	res, err := s.Cycle(ctx)
	if err != nil || res.Skipped == "" || len(res.Deleted) != 0 {
		t.Fatalf("diğer kopya turdayken bu kopya hiçbir şey silmemeli: %+v %v", res, err)
	}
	if got := monthsOf(t, gm, "global_db_activity_logs"); got != allMonths {
		t.Fatalf("veri değişmemeli: %s", got)
	}
	other()
	res, err = s.Cycle(ctx)
	if err != nil || res.Skipped != "" || len(res.Deleted) == 0 {
		t.Fatalf("kilit bırakılınca tur çalışmalı: %+v %v", res, err)
	}
}

// The scheduled backup is also single-copy: while the lock is held by another, Tick takes no backup.
func TestBackupTickRunsInOnlyOneReplica(t *testing.T) {
	e := newDREnv(t)
	ctx := context.Background()
	other, ok, err := clusterTryLock(ctx, e.pg, lockBackupTick)
	if err != nil || !ok {
		t.Fatalf("kilit: %v %v", ok, err)
	}
	e.a.Backup.Tick(ctx)
	if runs, _ := e.a.Backup.Runs(ctx, "postgres", 10); len(runs) != 0 {
		t.Fatalf("diğer kopya kilidi tutarken yedek alınmamalı: %d koşu", len(runs))
	}
	other()
	e.a.Backup.Tick(ctx)
	if runs, _ := e.a.Backup.Runs(ctx, "postgres", 10); len(runs) != 1 {
		t.Fatalf("kilit bırakılınca planlı yedek alınmalı: %d koşu", len(runs))
	}
}
