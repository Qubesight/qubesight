// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"reflect"
	"testing"
)

// Guardium .135 comparison (2026-11-17, docs/testing/2.0.100/guardium-objects-verbs.md): the "SELECT ... INTO variable" targets in a PL/SQL block
// were counted as tables; an Oracle CREATE TABLE with column types was left without a table.
func TestFallbackTablesPLSQLIntoVariableIsNotATable(t *testing.T) {
	sql := `DECLARE is_cluster NUMBER; nval NUMBER; BEGIN SELECT COUNT(*) INTO is_cluster FROM gv$cell_state; SELECT value INTO nval FROM v$parameter WHERE name = 'x'; INSERT INTO audit_log VALUES (1); END;`
	_, tables, _, _ := ParseQuery(sql, "ORACLE")
	want := []string{"gv$cell_state", "v$parameter", "audit_log"}
	if !reflect.DeepEqual(tables, want) {
		t.Fatalf("tablolar %v, beklenen %v", tables, want)
	}
	// Outside a PL/SQL block the target of T-SQL "SELECT ... INTO new_table" is a table.
	_, tables, _, _ = ParseQuery(`SELECT * INTO archive_orders FROM [dbo].[orders] WITH (NOLOCK)`, "MS SQL SERVER")
	if !reflect.DeepEqual(tables, []string{"archive_orders", "dbo.orders"}) {
		t.Fatalf("T-SQL SELECT INTO: %v", tables)
	}
}

func TestOracleCreateTableWithNumberTypesKeepsTableName(t *testing.T) {
	cat, tables, _, _ := ParseQuery("create table Feriye (\nCID number (10),\nISIM varchar2(30)\n)", "ORACLE")
	if cat != "DDL" || !reflect.DeepEqual(tables, []string{"Feriye"}) {
		t.Fatalf("kategori %q tablolar %v", cat, tables)
	}
}
