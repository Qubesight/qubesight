// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// In a cluster the built-in scheduler of two workers (or the scheduler service) runs the same environment only once a day.
func TestClaimRestoreScheduleOncePerDay(t *testing.T) {
	pg := testutil.Postgres(t)
	gm := &GuardiumManager{}
	gm.SetDB(pg)
	ctx := context.Background()
	if err := gm.saveRestoreSchedule(ctx, "env-1", true, 3, 0, "daily", nil, 0); err != nil {
		t.Fatal(err)
	}
	if !gm.claimRestoreSchedule(ctx, "env-1", "2026-10-21") {
		t.Fatal("ilk sahiplenme başarılı olmalı")
	}
	if gm.claimRestoreSchedule(ctx, "env-1", "2026-10-21") {
		t.Fatal("ikinci worker aynı turu sahiplenmemeli")
	}
	// The round completed (today was marked): it does not run again the same day even after 5 minutes.
	if _, err := pg.ExecContext(ctx, `UPDATE scheduled_jobs SET last_checked_date = '2026-10-21', last_dispatched_at = NOW() - INTERVAL '10 minutes' WHERE task_key = $1`, restoreScheduleKey("env-1")); err != nil {
		t.Fatal(err)
	}
	if gm.claimRestoreSchedule(ctx, "env-1", "2026-10-21") {
		t.Fatal("tamamlanan gün yeniden sahiplenilmemeli")
	}
	if !gm.claimRestoreSchedule(ctx, "env-1", "2026-10-22") {
		t.Fatal("ertesi gün sahiplenilmeli")
	}
	if gm.claimRestoreSchedule(ctx, "env-yok", "2026-10-22") {
		t.Fatal("zamanlaması olmayan ortam sahiplenilmemeli")
	}
}
