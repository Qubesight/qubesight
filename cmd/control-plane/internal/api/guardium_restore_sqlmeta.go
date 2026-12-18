// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/worker"
)

// SQL metadata in restore rows (query_category, affected_tables, affected_columns, objects).
//
// The live path passes every event through worker.ParseQuery: query_category (DQL_SELECT/DML_MODIFY/DDL/TCL...), the affected tables and columns and,
// if the source gives no object, objects = tables. The restore path never did this: the 2026-11-17 lab measurement showed, in restore DB_SQL rows,
// query_category 0%, affected_tables 3.2%, objects 7.8% (live: 100% / 98.5% / 98.3%). When Guardium's archive exports GDM_CONSTRUCT/GDM_OBJECT/
// GDM_SENTENCE empty (collector1, AGG_EXPORT error), the object information was lost entirely; command groups, DML/DDL reports and
// table rules did not see the restore data.
//
// Rule (same as the live path): query_category and affected_columns always come from the SQL text; affected_tables and objects come from Guardium's own object
// information if present, otherwise from the tables parsed out of the SQL text. For an object from parsing, object_type stays empty (the Guardium type is
// unknown) - this also shows that the source is not Guardium. Accuracy (against Guardium .135 live GDM_OBJECT, 304 SQL / 3,943 executions):
// the table set matches exactly at 91.9% weighted by executions; see docs/testing/2.0.100/guardium-objects-verbs.md.

// parsedSQLMeta is the parse result of one SQL text.
type parsedSQLMeta struct {
	category string
	tables   []string
	columns  []string
}

// parseRestoreSQL calls the live path's parser. It produces nothing for empty text (event without a command; the category stays empty).
func parseRestoreSQL(sql, serverType string) parsedSQLMeta {
	if strings.TrimSpace(sql) == "" {
		return parsedSQLMeta{}
	}
	cat, tables, cols, _ := worker.ParseQuery(sql, serverType)
	return parsedSQLMeta{category: cat, tables: tables, columns: cols}
}

// sqlMetaCache prevents re-parsing the same text within a batch (in Full SQL the same statement occurs thousands of times).
type sqlMetaCache map[string]parsedSQLMeta

func (m sqlMetaCache) get(sql, serverType string) parsedSQLMeta {
	key := serverType + "\x00" + sql
	if v, ok := m[key]; ok {
		return v
	}
	v := parseRestoreSQL(sql, serverType)
	m[key] = v
	return v
}

// applyParsedSQLMeta applies the parsed tables to the candidate and the table list when there is no Guardium object information; it does not touch a Guardium value if one exists.
// The returned value is the list to be written to the affected_tables column.
func applyParsedSQLMeta(c *IngestRecordCandidate, guardiumTables []string, pm parsedSQLMeta) []string {
	tables := guardiumTables
	if len(tables) == 0 && len(pm.tables) > 0 {
		tables = append([]string(nil), pm.tables...)
	}
	if strings.TrimSpace(c.Objects) == "" && len(pm.tables) > 0 {
		c.Objects = strings.Join(pm.tables, ",")
	}
	return tables
}

// sqlMetaMap is the parse result of the distinct SQL texts in an archive file's derivation query (keyed by ClickHouse cityHash64).
// It is used with indexOf/arrayElement inside INSERT ... SELECT: derivation completes in a single write, with no later rewrite (and no dashboard double count).
type sqlMetaMap struct {
	hashes []uint64
	metas  []parsedSQLMeta
}

// sqlMetaMaxDistinct is the limit of distinct texts parsed in a single file; if exceeded, the columns are not derived (the nightly verification catches the coverage gap).
const sqlMetaMaxDistinct = 50000

const sqlMetaSep = "\x1f"

// loadSQLMeta reads and parses the distinct SQL texts in the `from` (FROM ... WHERE ...) set. sqlExpr is the sql_query expression in the derivation query.
func (gm *GuardiumManager) loadSQLMeta(ctx context.Context, sqlExpr, serverTypeExpr, from string) (*sqlMetaMap, error) {
	if serverTypeExpr == "" {
		serverTypeExpr = "''"
	}
	q := "SELECT cityHash64(" + sqlExpr + ") AS h, any(" + sqlExpr + ") AS q, any(" + serverTypeExpr + ") AS st\n" + from +
		"\nGROUP BY h LIMIT " + strconv.Itoa(sqlMetaMaxDistinct+1)
	rows, err := gm.Repo.Conn.Query(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("farklı SQL metinleri okunamadı: %w", err)
	}
	defer rows.Close()
	m := &sqlMetaMap{}
	for rows.Next() {
		var h uint64
		var sql, st string
		if err := rows.Scan(&h, &sql, &st); err != nil {
			return nil, err
		}
		if strings.TrimSpace(sql) == "" {
			continue
		}
		m.hashes = append(m.hashes, h)
		m.metas = append(m.metas, parseRestoreSQL(sql, st))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(m.hashes) > sqlMetaMaxDistinct {
		return nil, fmt.Errorf("dosyada %d'den fazla farklı SQL metni var; SQL üst verisi türetilmedi", sqlMetaMaxDistinct)
	}
	return m, nil
}

// sqlMetaContext raises the query size limits so that a derivation query containing large array constants can be parsed.
func sqlMetaContext(ctx context.Context) context.Context {
	return chmem.WithSettings(ctx, clickhouse.Settings{"max_query_size": 256 << 20, "max_ast_elements": 5_000_000, "max_expanded_ast_elements": 5_000_000})
}

func chStringArray(vals []string) string {
	var b strings.Builder
	b.WriteString("[")
	for i, v := range vals {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString("'")
		b.WriteString(escapeCH(v))
		b.WriteString("'")
	}
	b.WriteString("]")
	return b.String()
}

// cols are the column expressions to be added to the derivation query. guardTablesExpr/guardObjectsExpr are Guardium's object information ("" = none);
// if filled they are preserved, if empty the parsed tables are written.
func (m *sqlMetaMap) cols(sqlExpr, guardTablesExpr, guardObjectsExpr string) []derivedCol {
	if m == nil || len(m.hashes) == 0 {
		return nil
	}
	hs := make([]string, len(m.hashes))
	cats := make([]string, len(m.metas))
	tabs := make([]string, len(m.metas))
	colsJ := make([]string, len(m.metas))
	for i, h := range m.hashes {
		hs[i] = strconv.FormatUint(h, 10)
		cats[i] = m.metas[i].category
		tabs[i] = strings.Join(m.metas[i].tables, sqlMetaSep)
		colsJ[i] = strings.Join(m.metas[i].columns, sqlMetaSep)
	}
	idx := "(indexOf(CAST([" + strings.Join(hs, ",") + "] AS Array(UInt64)), cityHash64(" + sqlExpr + ")) AS _qs_sqlmeta_i)"
	split := func(arr string) string {
		return "arrayFilter(x -> x != '', splitByChar('\\x1F', arrayElement(" + arr + ", _qs_sqlmeta_i)))"
	}
	parsedTables := split(chStringArray(tabs))
	out := []derivedCol{
		{"query_category", "arrayElement(" + chStringArray(cats) + ", " + idx + ")"},
		{"affected_columns", split(chStringArray(colsJ))},
	}
	tablesExpr := parsedTables
	if guardTablesExpr != "" {
		tablesExpr = "if(notEmpty(" + guardTablesExpr + "), " + guardTablesExpr + ", " + parsedTables + ")"
	}
	out = append(out, derivedCol{"affected_tables", tablesExpr})
	objExpr := "arrayStringConcat(" + parsedTables + ", ',')"
	if guardObjectsExpr != "" {
		objExpr = "if(" + guardObjectsExpr + " != '', " + guardObjectsExpr + ", " + objExpr + ")"
	}
	out = append(out, derivedCol{"objects", objExpr})
	return out
}

// withCols replaces same-named expressions in the existing column list and adds the missing ones.
func withCols(cols []derivedCol, extra []derivedCol) []derivedCol {
	for _, e := range extra {
		replaced := false
		for i := range cols {
			if cols[i].col == e.col {
				cols[i] = e
				replaced = true
				break
			}
		}
		if !replaced {
			cols = append(cols, e)
		}
	}
	return cols
}

// sqlMetaColsFor prepares the SQL metadata columns of a derivation step; on a read error it logs and returns nil (derivation still happens).
func (gm *GuardiumManager) sqlMetaColsFor(ctx context.Context, fileName, step, sqlExpr, serverTypeExpr, from, guardTablesExpr, guardObjectsExpr string) []derivedCol {
	m, err := gm.loadSQLMeta(ctx, sqlExpr, serverTypeExpr, from)
	if err != nil {
		log.Printf("[restore-derive] %s: %s SQL metadata: %v", fileName, step, err)
		return nil
	}
	return m.cols(sqlExpr, guardTablesExpr, guardObjectsExpr)
}
