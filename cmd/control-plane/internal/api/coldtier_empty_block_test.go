// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// The violation of rows added later to a block transferred empty (days = '{}') stays only in that block's record: since `merged_days @> '{}'` is always true
// the "block whose day was merged" filter was hiding it (list, count, alarm, approval count). The violation of a full block whose day was merged is still tracked in the day check.
func TestColdTierEmptyBlockViolationIsVisible(t *testing.T) {
	pg := testutil.Postgres(t)
	gm := &GuardiumManager{}
	gm.SetDB(pg)
	s := NewColdTierService(&Assurance{GM: gm})
	ctx := context.Background()
	blk := time.Date(2026, 12, 3, 19, 20, 0, 0, time.UTC)
	viol := func(day string, extra int) string {
		return `{"kind":"blk","block_start":"` + blk.Format(time.RFC3339) + `","missing":0,"modified":0,"extra":` + itoa(extra) + `,"samples":[]}`
	}
	// 1) a block transferred with no rows, 4 rows added later
	if _, err := pg.ExecContext(ctx, `INSERT INTO cold_blocks (block_start, kind, rows, days, status, violation) VALUES ($1, 'blk', 0, '{}', 'violation', $2::jsonb)`, blk, viol("", 4)); err != nil {
		t.Fatal(err)
	}
	// 2) a full block whose day was merged: its violation is tracked in the day check, it does not appear a second time in the block list
	if _, err := pg.ExecContext(ctx, `INSERT INTO cold_blocks (block_start, kind, rows, days, merged_days, status, violation) VALUES ($1, 'blk', 5, '{20261015}', '{20261015}', 'violation', $2::jsonb)`,
		blk.Add(-24*time.Hour), viol("20261015", 2)); err != nil {
		t.Fatal(err)
	}
	vs, err := s.Violations(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 || vs[0].Extra != 4 || !vs[0].Completable {
		t.Fatalf("boş bloğun ihlali tek ve tamamlanabilir görünmeli: %+v", vs)
	}
	if li := s.lateInfo(ctx); li.AwaitingAck != 1 {
		t.Fatalf("onay bekleyen sayısı 1 olmalı: %+v", li)
	}
	// The count of violating blocks that prevent dropping from the hot tier uses the same condition.
	var n int
	if err := pg.QueryRowContext(ctx, `SELECT count(*) FROM cold_blocks WHERE `+coldBlockViolationOpen).Scan(&n); err != nil || n != 1 {
		t.Fatalf("açık blok ihlali sayısı: %d %v", n, err)
	}
}
