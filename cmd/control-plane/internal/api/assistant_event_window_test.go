// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"
	"time"
)

// Lab 2.0.140 round 9 (R9-3): the "how many INSERT in the last year" answer waited for its newest-events list, whose second round read the two busiest days
// together (1.0 M rows, 2.2-3.0 s on the 2-CPU node) although the newest day alone held the events. The windows are now sized by the facts' day totals.

func TestAskEventWindowEndKeepsHeavyDaysApart(t *testing.T) {
	days := []string{"20261203", "20261127", "20261126", "20261125", "20261124"}
	totals := map[string]uint64{"20261203": 20_112, "20261127": 482_202, "20261126": 526_000, "20261125": 3_000, "20261124": 2_000}
	// round 1: one day; round 2 asks for two days: the two heavy days are not read together any more.
	if got := askEventWindowEnd(days, 0, 1, totals); got != 1 {
		t.Fatalf("round 1 end %d, want 1", got)
	}
	if got := askEventWindowEnd(days, 1, 2, totals); got != 2 {
		t.Fatalf("round 2 end %d, want 2 (11-27 alone: 482,202 rows, adding 11-26 would read 1.0 M rows)", got)
	}
	// 11-26 alone is over the bound: it is its own window, never an empty one, and the small days after it are not added to it.
	if got := askEventWindowEnd(days, 2, 4, totals); got != 3 {
		t.Fatalf("round 3 end %d, want 3", got)
	}
	// Unknown totals: the old doubling is kept.
	if got := askEventWindowEnd(days, 1, 2, nil); got != 3 {
		t.Fatalf("without totals the window is two days, got end %d", got)
	}
	// Small days still share a window.
	small := map[string]uint64{"20261203": 10, "20261127": 10, "20261126": 10, "20261125": 10, "20261124": 10}
	if got := askEventWindowEnd(days, 1, 4, small); got != 5 {
		t.Fatalf("small days must share a window, end %d", got)
	}
}

// With a lowered bound every busy day becomes its own window: the answer (total, breakdowns, event list) is the same, the statements are smaller.
func TestAskEventListSameWithSmallWindows(t *testing.T) {
	svc, ask, plans := opFactsSeed(t, false)
	ctx := context.Background()
	conn := svc.a.GM.Repo.Conn
	p := emptyPlan()
	p.Operations, p.Answer = []string{"insert"}, "count"
	plans["count-insert-windows"] = p
	run := func(bound uint64) (askResult, int) {
		old := askEventWindowRows
		askEventWindowRows = bound
		defer func() { askEventWindowRows = old }()
		if err := conn.Exec(ctx, "SYSTEM FLUSH LOGS"); err != nil {
			t.Fatal(err)
		}
		start := time.Now().UTC().Add(-time.Second)
		res := ask("count-insert-windows", true)
		if err := conn.Exec(ctx, "SYSTEM FLUSH LOGS"); err != nil {
			t.Fatal(err)
		}
		var n uint64
		if err := conn.QueryRow(ctx, `SELECT count() FROM system.query_log WHERE type = 'QueryFinish' AND event_time >= ? AND startsWith(query, 'SELECT sql_timestamp, db_user')
			AND position(query, 'global_db_activity_logs') > 0`, start).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return res, int(n)
	}
	wide, wideQ := run(1 << 40)
	narrow, narrowQ := run(1)
	if wide.Total == 0 || len(wide.Events) == 0 {
		t.Fatalf("seed gave no answer: %d total, %d events", wide.Total, len(wide.Events))
	}
	if opView(wide) != opView(narrow) {
		t.Fatalf("the answer differs with small windows:\nwide   %s\nnarrow %s", opView(wide), opView(narrow))
	}
	if narrowQ < wideQ {
		t.Fatalf("narrow windows issued fewer event statements (%d) than wide ones (%d)", narrowQ, wideQ)
	}
	t.Logf("event statements: wide %d, narrow %d", wideQ, narrowQ)
}
