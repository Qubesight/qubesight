// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// 2.0.127: "Tüm Aktivite (Özet)" and "Oturum ve Bağlantılar" bring the Server Name column (CloudWatch sources have no server IP). On an existing installation
// only the old default column list is converted; a list the user changed is kept; the fix runs once.
func TestTemplateFixesServerColumn2127(t *testing.T) {
	pg := testutil.Postgres(t)
	ctx := context.Background()
	cat := NewReportCatalog(staticDBProvider{db: pg}, filepath.Join(t.TempDir(), "reports.json"))
	if err := cat.ImportLegacy(ctx); err != nil {
		t.Fatal(err)
	}
	if err := cat.EnsureStarterTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	set := func(name string, cols []string) {
		d, err := cat.Find(ctx, name)
		if err != nil || d == nil {
			t.Fatalf("%s: %v", name, err)
		}
		d.Columns = cols
		data, _ := json.Marshal(d)
		if _, err := pg.ExecContext(ctx, `UPDATE report_definitions SET definition = $1 WHERE name_key = $2`, data, reportNameKey(name)); err != nil {
			t.Fatal(err)
		}
	}
	set("Tüm Aktivite (Özet)", normTimeCols2127(templateOldServerCols2127["Tüm Aktivite (Özet)"])) // stored form: sql_timestamp
	if _, err := pg.ExecContext(ctx, `DELETE FROM report_catalog_migrations WHERE migration_key = $1`, templateFixKey2127); err != nil {
		t.Fatal(err)
	}
	n, err := cat.EnsureTemplateFixes2127(ctx)
	if err != nil || n != 1 {
		t.Fatalf("fix: %d %v", n, err)
	}
	all, _ := cat.Find(ctx, "Tüm Aktivite (Özet)")
	if !reflect.DeepEqual(all.Columns, normTimeCols2127(shippedStarterTemplates2138()[0].Columns)) || !slices.Contains(all.Columns, "server_hostname") {
		t.Fatalf("All Activity columns: %v", all.Columns)
	}
	// The user's own column list is kept (2.0.140: the second ready template "Oturum ve Bağlantılar" was merged into the survivor; the same rule is tested on this template).
	userCols := []string{"time", "db_user", "verb"}
	set("Tüm Aktivite (Özet)", userCols)
	if _, err := pg.ExecContext(ctx, `DELETE FROM report_catalog_migrations WHERE migration_key = $1`, templateFixKey2127); err != nil {
		t.Fatal(err)
	}
	if n, err := cat.EnsureTemplateFixes2127(ctx); err != nil || n != 0 {
		t.Fatalf("user list must not be fixed: %d %v", n, err)
	}
	if kept, _ := cat.Find(ctx, "Tüm Aktivite (Özet)"); !reflect.DeepEqual(kept.Columns, userCols) {
		t.Fatalf("user list must stay: %v", kept.Columns)
	}
	if n, _ := cat.EnsureTemplateFixes2127(ctx); n != 0 {
		t.Fatalf("must run once: %d", n)
	}
}
