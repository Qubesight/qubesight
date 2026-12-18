// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// An existing installation (audit templates already applied) gets the sensitive-groups template; the legacy regex template is renamed
// (when the owner did not change it) and its saved filters and scheduled deliveries follow the new name. Running again changes nothing.
func TestEnsureSensitiveGroupTemplatesUpgrade(t *testing.T) {
	pg := testutil.Postgres(t)
	ctx := context.Background()
	c := NewReportCatalog(staticDBProvider{db: pg}, "")
	if _, err := pg.Exec(`INSERT INTO report_catalog_migrations (migration_key) VALUES ('audit_templates_v1') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	old, err := normalizeReportDefinition(ReportDefinition{Name: legacySensitiveReportOld, Category: catSQL, Description: legacySensitiveOldDesc, Columns: []string{"sql_timestamp"},
		TimeRange: "7d", Limit: 250, SavedParams: []GuardiumReportParamItem{p("request_type", sqlOnly), p("objects", sensitiveRE)}})
	if err != nil {
		t.Fatal(err)
	}
	tx, _ := pg.BeginTx(ctx, nil)
	if err := insertReportDefinition(ctx, tx, old, 0); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`INSERT INTO guardium_report_saved_params (report_name, param_key, param_value) VALUES ($1,'objects','x')`, legacySensitiveReportOld); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`INSERT INTO report_deliveries (name, report_name, window_kind, schedule) VALUES ('d',$1,'last_7d','{}'::jsonb)`, legacySensitiveReportOld); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := c.EnsureAuditTemplates(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if d, _ := c.Find(ctx, legacySensitiveReportOld); d != nil {
		t.Fatal("old-name template must be renamed")
	}
	d, _ := c.Find(ctx, legacySensitiveReportName)
	if d == nil || d.Name != legacySensitiveReportName { // 2.0.140: the old sample template left the seed (its description is not renewed); the merge with the survivor is in report_dedupe.go
		t.Fatalf("legacy renamed: %+v", d)
	}
	n, _ := c.Find(ctx, sensitiveGroupsReportName)
	if n == nil {
		t.Fatal("new template missing")
	}
	var obj string
	for _, sp := range n.SavedParams {
		if sp.Key == "objects" {
			obj = sp.Value
		}
	}
	if obj != "group:@sens.all" {
		t.Fatalf("new template objects filter %q", obj)
	}
	var cnt int
	_ = pg.QueryRow(`SELECT count(*) FROM guardium_report_saved_params WHERE report_name = $1`, legacySensitiveReportName).Scan(&cnt)
	var dn int
	_ = pg.QueryRow(`SELECT count(*) FROM report_deliveries WHERE report_name = $1`, legacySensitiveReportName).Scan(&dn)
	if cnt != 1 || dn != 1 {
		t.Fatalf("references must follow the rename: saved params %d deliveries %d", cnt, dn)
	}
}

// A legacy template the owner changed keeps its name (it is theirs now).
func TestEnsureSensitiveGroupTemplatesLeavesEditedLegacyAlone(t *testing.T) {
	pg := testutil.Postgres(t)
	ctx := context.Background()
	c := NewReportCatalog(staticDBProvider{db: pg}, "")
	_, _ = pg.Exec(`INSERT INTO report_catalog_migrations (migration_key) VALUES ('audit_templates_v1') ON CONFLICT DO NOTHING`)
	old, _ := normalizeReportDefinition(ReportDefinition{Name: legacySensitiveReportOld, Category: catSQL, Columns: []string{"sql_timestamp"}, TimeRange: "7d",
		SavedParams: []GuardiumReportParamItem{p("objects", "~(?i)my_tables")}})
	tx, _ := pg.BeginTx(ctx, nil)
	if err := insertReportDefinition(ctx, tx, old, 0); err != nil {
		t.Fatal(err)
	}
	_ = tx.Commit()
	if err := c.EnsureAuditTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	if d, _ := c.Find(ctx, legacySensitiveReportOld); d == nil {
		t.Fatal("an edited template must keep its name")
	}
}
