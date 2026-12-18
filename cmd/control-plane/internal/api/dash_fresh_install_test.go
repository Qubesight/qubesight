// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// On a freshly installed stack nothing has created the Guardium sentence lookup tables yet (only a restore or a report
// does), but the dashboards' rollup classifies commands with joinGet() on them. ClickHouse rejects the whole query when a
// table is missing, so the dashboards stayed on "loading" forever until somebody happened to run a report. testGM hides
// this on purpose (it swaps the verb expression for the raw column), so this test uses the production expressions on an
// empty database.
func TestDashboardsWorkOnAFreshInstallWithoutAnyRestoreOrReport(t *testing.T) {
	conn := testutil.ClickHouse(t)
	gm := &GuardiumManager{Repo: &db.ClickHouseRepo{Conn: conn}}
	ctx := context.Background()
	dashTablesDone.Store(false)
	dashStatusVal.Store(dashStatus{})
	if err := gm.ensureFidelityColumns(ctx); err != nil {
		t.Fatal(err)
	}
	insertEvents(t, conn, []testEvent{
		{ts: "2026-10-01 10:05:00", user: "ali", verb: "SELECT", sql: "SELECT 1", db: "crm", serverType: "MSSQL", serverIP: "10.0.0.1"},
		{ts: "2026-10-01 10:06:00", user: "ali", verb: "DELETE", sql: "DELETE FROM customers WHERE id=1", objects: "customers", db: "crm", serverType: "MSSQL", serverIP: "10.0.0.1"},
	})
	var exists uint64
	_ = conn.QueryRow(ctx, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 'guardium_sentence_global_join'").Scan(&exists)
	if exists != 0 {
		t.Fatal("precondition: the fresh database must not have the sentence lookup tables yet")
	}

	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatalf("the rollup must work on a fresh install: %v", err)
	}
	_ = conn.QueryRow(ctx, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 'guardium_sentence_global_join'").Scan(&exists)
	if exists != 1 {
		t.Fatal("the rollup must create the lookup tables its SQL needs")
	}

	// the dashboards themselves answer, and report the rollup as healthy
	for _, typ := range []string{"security", "optimization", "audit"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/analytics/dash?type="+typ+"&hours=0", nil).WithContext(ctx)
		gm.AnalyticsDashboardHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s dashboard: %d %s", typ, rec.Code, rec.Body.String())
		}
		var body struct {
			Rollup struct {
				Ready bool   `json:"ready"`
				Error string `json:"error"`
			} `json:"rollup"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Rollup.Error != "" || !body.Rollup.Ready {
			t.Fatalf("%s dashboard: rollup not healthy: %+v", typ, body.Rollup)
		}
	}
}
