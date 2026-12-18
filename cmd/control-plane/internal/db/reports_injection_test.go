// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// The report query (ExecuteReport) produces SQL from fields in the request body. The aggregation alias enters the SELECT list and the ORDER BY, the start/end time the condition, the search/filter text the LIKE pattern.
// On a real ClickHouse this test verifies (1) that legitimate requests work, (2) that malicious input in every field neither runs nor leaks rows. Negative control: the OLD search escape
// (single quote doubling only) returns all rows with the same payload.

func seedReportRows(t *testing.T, repo *ClickHouseRepo) {
	t.Helper()
	if err := repo.Conn.Exec(context.Background(), `INSERT INTO global_db_activity_logs (log_id, received_at, log_source, sql_timestamp, db_user, sql_query, request_type, source) VALUES
		(generateUUIDv4(), now64(3), 'x', now64(3) - INTERVAL 5 MINUTE, 'alice', 'SELECT 1', 'DB_SQL', 'restore:t'),
		(generateUUIDv4(), now64(3), 'x', now64(3) - INTERVAL 6 MINUTE, 'alice', 'SELECT 2', 'DB_SQL', 'restore:t'),
		(generateUUIDv4(), now64(3), 'x', now64(3) - INTERVAL 7 MINUTE, 'bob', 'DELETE FROM t', 'DB_SQL', 'restore:t')`); err != nil {
		t.Fatal(err)
	}
}

func TestExecuteReportRefusesInjectionThroughAliasSearchFilterAndTime(t *testing.T) {
	repo := &ClickHouseRepo{Conn: testutil.ClickHouse(t)}
	seedReportRows(t, repo)
	ctx := context.Background()

	// 1) A legitimate aggregated report (the alias is used with backticks, sorting by the alias).
	var ok ReportQuery
	ok.IsAggregated = true
	ok.Columns = []string{"db_user"}
	ok.GroupBy = []string{"db_user"}
	ok.Aggregations = append(ok.Aggregations, struct {
		Func  string `json:"func"`
		Alias string `json:"alias"`
	}{Func: "COUNT", Alias: "toplam"})
	ok.Sort.Column, ok.Sort.Order = "toplam", "DESC"
	ok.TimeRange = "1h"
	res, err := repo.ExecuteReport(ctx, ok)
	if err != nil || len(res.Data) != 2 {
		t.Fatalf("meşru toplamalı rapor: %v (%d satır, 2 grup beklenirdi)", err, func() int {
			if res == nil {
				return -1
			}
			return len(res.Data)
		}())
	}
	if first := res.Data[0]["db_user"]; first != "alice" {
		t.Errorf("takma ada göre azalan sıralama bozuldu: ilk grup %v", first)
	}

	// 2) Malicious aliases (would enter the SELECT list/ORDER BY) are rejected; when aggregation is off (IsAggregated=false) they cannot be used as a sort column either.
	for _, alias := range []string{"`x`,(SELECT/**/sleep(3))", "n, (SELECT 1)", "a b", "a`b", "1abc", strings.Repeat("a", 65), ""} {
		for _, aggregated := range []bool{true, false} {
			var q ReportQuery
			q.IsAggregated = aggregated
			q.GroupBy = []string{"db_user"}
			q.Aggregations = append(q.Aggregations, struct {
				Func  string `json:"func"`
				Alias string `json:"alias"`
			}{Func: "COUNT", Alias: alias})
			q.Sort.Column = alias
			q.TimeRange = "1h"
			if _, err := repo.ExecuteReport(ctx, q); err == nil || !strings.Contains(err.Error(), "invalid aggregation alias") {
				t.Errorf("takma ad %q (toplamalı=%v) reddedilmeli, hata: %v", alias, aggregated, err)
			}
		}
	}

	// 3) Search and filter text: the "\'" sequence cannot escape the quote and break the statement. No row must match (with the old escape all rows would return).
	for _, payload := range []string{`\') OR 1=1 --`, `x\' OR \'1\'=\'1`, `%\') OR true OR (sql_query ILIKE \'`} {
		var q ReportQuery
		q.Columns = []string{"db_user", "sql_query"}
		q.TimeRange = "1h"
		q.Search = payload
		if res, err := repo.ExecuteReport(ctx, q); err == nil && len(res.Data) != 0 {
			t.Errorf("arama %q: %d satır döndü (0 olmalı)", payload, len(res.Data))
		}
		q.Search = ""
		q.Filters = map[string]string{"db_user": payload}
		if res, err := repo.ExecuteReport(ctx, q); err == nil && len(res.Data) != 0 {
			t.Errorf("süzgeç %q: %d satır döndü (0 olmalı)", payload, len(res.Data))
		}
	}
	// A legitimate search works.
	var q ReportQuery
	q.Columns = []string{"db_user", "sql_query"}
	q.TimeRange = "1h"
	q.Search = "DELETE"
	if res, err := repo.ExecuteReport(ctx, q); err != nil || len(res.Data) != 1 {
		t.Fatalf("meşru arama: %v", err)
	}

	// Negative control: the old search escape (quote doubling only) returns all rows with the same payload on a real ClickHouse; if this does not pass the verification above proves nothing.
	legacySearch := strings.ReplaceAll(`\') OR 1=1 --`, "'", "''")
	legacy := fmt.Sprintf("SELECT db_user FROM global_db_activity_logs WHERE sql_timestamp >= now() - INTERVAL 1 HOUR AND (sql_query ILIKE '%%%s%%' OR db_user ILIKE '%%%s%%')", legacySearch, legacySearch)
	rows, err := repo.Conn.Query(ctx, legacy)
	if err != nil {
		t.Fatalf("olumsuz kontrol: eski sorgu çalışmalıydı: %v", err)
	}
	n := 0
	for rows.Next() {
		n++
	}
	rows.Close()
	if n != 3 {
		t.Fatalf("olumsuz kontrol: eski arama kaçışı tüm satırları döndürmeliydi (yük etkisiz: %d satır)", n)
	}

	// 4) The start/end time can only be ISO-8601.
	for _, bad := range []string{"x') OR 1=1 --", "2026-01-01' OR '1'='1", "yesterday", "2026-13-45T99:99"} {
		var q ReportQuery
		q.Columns = []string{"db_user"}
		q.StartTime, q.EndTime = bad, "2026-12-31T23:59:59"
		if bad == "2026-13-45T99:99" {
			continue // formally valid (semantic validation is left to ClickHouse); together with the good forms below only digits/separators enter the query
		}
		if _, err := repo.ExecuteReport(ctx, q); err == nil || !strings.Contains(err.Error(), "invalid start_time") {
			t.Errorf("başlangıç zamanı %q reddedilmeli, hata: %v", bad, err)
		}
	}
	for _, good := range []string{"2026-01-01T00:00:00", "2026-01-01 00:00:00", "2026-01-01T00:00:00.123Z", "2026-01-01T00:00:00+03:00", "2026-01-01"} {
		var q ReportQuery
		q.Columns = []string{"db_user"}
		q.StartTime, q.EndTime = good, "2030-01-01T00:00:00"
		if _, err := repo.ExecuteReport(ctx, q); err != nil {
			t.Errorf("geçerli zaman %q reddedildi: %v", good, err)
		}
	}
}

func TestChLiteralEscapesEveryCharacterThatCanLeaveAClickHouseString(t *testing.T) {
	cases := map[string]string{
		`plain`:     `plain`,
		`it's`:      `it\'s`,
		`a\b`:       `a\\b`,
		`\')`:       `\\\')`,
		"l1\nl2":    `l1\nl2`,
		"c\rd":      `c\rd`,
		"nul\x00x":  `nul\0x`,
		`%_wild`:    `%_wild`, // LIKE wildcard characters are preserved (search semantics)
		`'; DROP--`: `\'; DROP--`,
	}
	for in, want := range cases {
		if got := chLiteral(in); got != want {
			t.Errorf("chLiteral(%q) = %q, beklenen %q", in, got, want)
		}
	}
}
