// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/testutil"
)

// edgeStrings: values close to NULL, empty, whitespace, with line breaks, upper/lower case, Turkish İ/ı and multi-statement SQL.
var edgeStrings = []string{
	"", " ", "  ", "\t", "\n", "\r\n", "\f", " \n ", "a", " a ", "\na", "a\n", "SELECT 1", "select 1\nfrom t", "SELECT 1;\nUPDATE t SET a=1;",
	"DB_SQL", "db_sql", "Db_Sql", "DB_ACCESS", "DB_SQL\n", "\nDB_SQL", " DB_SQL", "DB_SQLX", "XDB_SQL", "DB_SQL|DB_ACCESS", "EXCEPTION",
	"LOGIN_FAILED", "TRUE", "FALSE", "PARTIAL", "false", "İNSERT", "ınsert", "INSERT", "é", "x y", "a-b", "a:b", "A_B", "(", "|",
}

// TestCheapRegexEquivalence: the compiled cheap condition gives the same row set as the old match() condition on every edge value.
func TestCheapRegexEquivalence(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := conn.Exec(ctx, "CREATE TABLE eq_t (id UInt32, s String, n Nullable(String), l LowCardinality(String)) ENGINE = Memory"); err != nil {
		t.Fatal(err)
	}
	for i, v := range edgeStrings {
		if err := conn.Exec(ctx, "INSERT INTO eq_t VALUES (?, ?, ?, ?)", uint32(i), v, v, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Exec(ctx, "INSERT INTO eq_t VALUES (1000, '', NULL, '')"); err != nil {
		t.Fatal(err)
	}
	patterns := []string{
		"^(DB_SQL|DB_ACCESS)$", "^(DB_SQL)$", "^DB_SQL$", "^(?:DB_SQL|EXCEPTION)$", "^(FALSE|PARTIAL)$", "^(TRUE|FALSE|PARTIAL|DB_SQL)$",
		"^(DB_SQL|DB_SQL)$", "^LOGIN_FAILED$", "^(a b|x y)$", "^(a-b|a:b)$", ".", `\S`,
		// out-of-scope forms stay on the old path and must still give the same result
		"(?i)^(db_sql|db_access)$", "^(DB_SQL|DB_ACCESS)", "DB_SQL", ".+", `\S+`, "^$", "^(INSERT|İNSERT)$",
	}
	for _, col := range []string{"s", "n", "l"} {
		for _, re := range patterns {
			cond, args, ok := compileCheapRegex(col, re)
			if !ok {
				continue
			}
			oldIDs := ids(t, conn, ctx, fmt.Sprintf("match(%s, ?)", col), []any{ciRegex(re)})
			newIDs := ids(t, conn, ctx, cond, args)
			if !reflect.DeepEqual(oldIDs, newIDs) {
				t.Errorf("%s ~ %q: eski %v, yeni %v (%s)", col, re, oldIDs, newIDs, cond)
			}
		}
	}
}

func ids(t *testing.T, conn driver.Conn, ctx context.Context, cond string, args []any) []uint32 {
	t.Helper()
	rows, err := conn.Query(ctx, "SELECT id FROM eq_t WHERE "+cond+" ORDER BY id", args...)
	if err != nil {
		t.Fatalf("%s: %v", cond, err)
	}
	defer rows.Close()
	out := []uint32{}
	for rows.Next() {
		var id uint32
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

// TestCompileCheapRegexShapes: which pattern enters the cheap path.
func TestCompileCheapRegexShapes(t *testing.T) {
	for re, in := range map[string]bool{
		"^(DB_SQL|DB_ACCESS)$": true, "^DB_SQL$": false, "^(a|a)$": false, "^(?:A|B)$": true, "(?i)^(a|b)$": true,
	} {
		got, _, ok := compileCheapRegex("s", re)
		// The pattern is case-insensitive: equality is on the folded column (report_fold.go).
		if !ok || strings.Contains(got, " IN (") != in || !strings.Contains(got, foldSQL("s")) {
			t.Errorf("%q: %q %v", re, got, ok)
		}
	}
	for _, re := range []string{"^(a|b)", "a|b", "^(a|)$", "^(a.b)$", `^(a\.b)$`, ".+", "^$", ".*", `\S+`, `\S`} {
		if _, _, ok := compileCheapRegex("s", re); ok {
			t.Errorf("%q ucuz yola girmemeliydi", re)
		}
	}
	_ = strings.TrimSpace
}
