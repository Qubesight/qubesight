// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"testing"
)

// FB3 / FC1 (2.0.139): the alerts list stopped at 200 rows with no total. The list pages on the server: total is the whole filtered set,
// pages are disjoint and in the screen's order (status, severity, newest), and "Resolved (24 h)" filters on the server like its tile.
func TestListAlertsPagesWithTotal(t *testing.T) {
	env := newAlertEnv(t)
	ctx := context.Background()
	ins := func(i int, status, sev, resolvedAgo string) {
		t.Helper()
		resolved := "NULL"
		if resolvedAgo != "" {
			resolved = "NOW() - interval '" + resolvedAgo + "'"
		}
		if _, err := env.pg.Exec(fmt.Sprintf(`INSERT INTO alerts (rule_id, rule_name, category, fingerprint, severity, title, status, first_seen, last_seen, resolved_at)
			VALUES ('pg-r', 'pg-r', 'authentication', $1, $2, $1, $3, NOW() - interval '3 days', NOW() - make_interval(mins => $4::int), %s)`, resolved),
			fmt.Sprintf("fp-%03d", i), sev, status, i); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 150; i++ {
		ins(i, "resolved", "high", "2 hours")
	}
	for i := 150; i < 250; i++ {
		ins(i, "resolved", "medium", "3 days")
	}
	ins(250, "open", "low", "")
	ins(251, "open", "critical", "")
	ins(252, "acknowledged", "high", "")

	seen := map[int64]bool{}
	var order []Alert
	for off := 0; ; off += 100 {
		page, total, err := env.eng.ListAlerts(ctx, AlertFilter{Category: "authentication", Limit: 100, Offset: off})
		if err != nil {
			t.Fatal(err)
		}
		if total != 253 {
			t.Fatalf("total %d, want 253", total)
		}
		if len(page) == 0 {
			break
		}
		for _, a := range page {
			if seen[a.ID] {
				t.Fatalf("alert %d on two pages", a.ID)
			}
			seen[a.ID] = true
			order = append(order, a)
		}
	}
	if len(seen) != 253 {
		t.Fatalf("pages cover %d of 253", len(seen))
	}
	if order[0].Severity != "critical" || order[1].Severity != "low" || order[2].Status != "acknowledged" || order[3].Severity != "high" || order[252].Severity != "medium" {
		t.Fatalf("order: %s/%s %s/%s %s %s %s", order[0].Status, order[0].Severity, order[1].Status, order[1].Severity, order[2].Status, order[3].Severity, order[252].Severity)
	}

	_, total, err := env.eng.ListAlerts(ctx, AlertFilter{Category: "authentication", Status: []string{"resolved"}, ResolvedHours: 24, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	st, err := env.eng.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if total != 150 || st.Resolved24h != 150 {
		t.Fatalf("resolved 24 h: list %d tile %d, want 150", total, st.Resolved24h)
	}
}
