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

	"github.com/qubesight/control-plane/internal/testutil"
)

// The single upper/lower case rule of the report text filters (report_fold.go): on real ClickHouse, table-driven.
// Rule: İ, I, ı -> i; the other letters to lowercase. In every case count == row count == expected set.

type foldRow struct {
	id                                     uint32
	sql, user, objects, clientIP, db, host string
}

var foldRows = []foldRow{
	{1, "SELECT * FROM İstanbul", "ALİ", "İstanbul", "192.0.2.1", "MERKEZ", "SRV-A"},
	{2, "select from istanbul", "ali", "istanbul", "192.0.2.2", "merkez", "srv-a"},
	{3, "FROM ISTANBUL", "ALI", "ISTANBUL", "192.0.2.3", "Merkez", "Srv-A"},
	{4, "from ıstanbul", "alı", "ıstanbul", "192.0.2.4", "MERKEZ", "srv-b"},
	{5, "Şişli ŞİŞLİ çağrı ÇAĞRI", "VELİ", "Şişli", "192.0.2.5", "ŞUBE", "srv-c"},
	{6, "şişli çağrı", "veli", "şişli", "192.0.2.6", "şube", "srv-c"},
	{7, "Öğrenci ÖĞRENCİ üye ÜYE", "ÖMER", "Öğrenci", "fe80::AB", "ÖĞR", "srv-d"},
	{8, "öğrenci üye", "ömer", "öğrenci", "fe80::ab", "öğr", "srv-d"},
	{9, "drop table orders", "Ahmet", "orders", "192.0.2.9", "ERP", "srv-e"},
	{10, "DROP TABLE Orders; select 1", "AHMET", "Orders", "192.0.2.10", "erp", "srv-e"},
	{11, "administrator information", "root", "x", "192.0.2.11", "ERP", "srv-e"},
	{12, "ADMİNİSTRATOR İNFORMATİON", "ROOT", "x", "192.0.2.12", "ERP", "srv-e"},
	{13, "x", "", "", "", "", ""},
}

func foldFixture(t *testing.T) (context.Context, func(where string, args []any) ([]uint32, uint64)) {
	t.Helper()
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	t.Cleanup(cancel)
	if err := conn.Exec(ctx, `CREATE TABLE fold_t (id UInt32, sql_query String, db_user LowCardinality(String), objects String, client_ip LowCardinality(String),
		db_name LowCardinality(String), host String, source String, construct_id String, server_ip String, analyzed_client_ip String, session_id String) ENGINE = Memory`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS guardium_object_lookup (device String, construct_id String, object_names Array(String)) ENGINE = Memory`); err != nil {
		t.Fatal(err)
	}
	for _, r := range foldRows {
		if err := conn.Exec(ctx, "INSERT INTO fold_t VALUES (?, ?, ?, ?, ?, ?, ?, '', '', '', '', '')", r.id, r.sql, r.user, r.objects, r.clientIP, r.db, r.host); err != nil {
			t.Fatal(err)
		}
	}
	return ctx, func(where string, args []any) ([]uint32, uint64) {
		t.Helper()
		rows, err := conn.Query(ctx, "SELECT id FROM fold_t WHERE "+where+" ORDER BY id", args...)
		if err != nil {
			t.Fatalf("%s: %v", where, err)
		}
		defer rows.Close()
		ids := []uint32{}
		for rows.Next() {
			var id uint32
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		var n uint64
		if err := conn.QueryRow(ctx, "SELECT count() FROM fold_t WHERE "+where, args...).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", where, err)
		}
		return ids, n
	}
}

func TestReportFilterIsCaseAndTurkishInsensitive(t *testing.T) {
	_, run := foldFixture(t)
	type c struct {
		name, col, val string
		want           []uint32
	}
	istanbul := []uint32{1, 2, 3, 4}
	cases := []c{
		// contains: every spelling is found from every spelling
		{"contains istanbul", "sql_query", "istanbul", istanbul},
		{"contains İSTANBUL", "sql_query", "İSTANBUL", istanbul},
		{"contains ISTANBUL", "sql_query", "ISTANBUL", istanbul},
		{"contains İstanbul", "sql_query", "İstanbul", istanbul},
		{"contains ıstanbul", "sql_query", "ıstanbul", istanbul},
		{"contains Istanbul", "sql_query", "Istanbul", istanbul},
		{"contains Ş", "sql_query", "şişli", []uint32{5, 6}},
		{"contains ŞİŞLİ", "sql_query", "ŞİŞLİ", []uint32{5, 6}},
		{"contains Ç", "sql_query", "ÇAĞRI", []uint32{5, 6}},
		{"contains ç", "sql_query", "çağrı", []uint32{5, 6}},
		{"contains Ğ", "sql_query", "ğr", []uint32{5, 6, 7, 8}},
		{"contains Ö", "sql_query", "öğrenci", []uint32{7, 8}},
		{"contains ÖĞRENCİ", "sql_query", "ÖĞRENCİ", []uint32{7, 8}},
		{"contains Ü", "sql_query", "ÜYE", []uint32{7, 8}},
		{"contains ü", "sql_query", "üye", []uint32{7, 8}},
		{"contains 3 i-letters (variants)", "sql_query", "administrator information", []uint32{11, 12}},
		{"contains many i-letters (regex path)", "sql_query", "ADMINISTRATOR INFORMATION", []uint32{11, 12}},
		{"contains 5 i-letters, prefilter", "sql_query", "İnformatıon", []uint32{11, 12}},
		{"contains wildcard", "sql_query", "%ISTAN%", istanbul},
		{"contains wildcard Turkish", "sql_query", "%şİŞl%", []uint32{5, 6}},
		{"contains percent after text", "sql_query", "drop%orders", []uint32{9, 10}},
		{"contains no hit", "sql_query", "izmir", []uint32{}},
		{"contains user column", "db_user", "ALI", []uint32{1, 2, 3, 4}},
		{"contains user ali", "db_user", "ali", []uint32{1, 2, 3, 4}},
		{"contains underscore is plain", "sql_query", "_stanbul", []uint32{}},
		// equals: the value stays the same, letter case does not matter
		{"eq user ALİ", "db_user", "=ALİ", []uint32{1, 2, 3, 4}},
		{"eq user ali", "db_user", "=ali", []uint32{1, 2, 3, 4}},
		{"eq user ALI", "db_user", "=ALI", []uint32{1, 2, 3, 4}},
		{"eq user alı", "db_user", "=alı", []uint32{1, 2, 3, 4}},
		{"eq user veli", "db_user", "=VELİ", []uint32{5, 6}},
		{"eq user ömer", "db_user", "=ÖMER", []uint32{7, 8}},
		{"eq user is whole value", "db_user", "=al", []uint32{}},
		{"eq db ŞUBE", "db_name", "=şube", []uint32{5, 6}},
		{"eq db Merkez", "db_name", "=MERKEZ", []uint32{1, 2, 3, 4}},
		{"eq ip letters", "client_ip", "=FE80::AB", []uint32{7, 8}},
		{"eq ip digits", "client_ip", "=192.0.2.1", []uint32{1}},
		{"eq starts", "db_name", "=mer%", []uint32{1, 2, 3, 4}},
		{"eq ends", "db_name", "=%UBE", []uint32{5, 6}},
		{"eq middle", "db_name", "=%ERK%", []uint32{1, 2, 3, 4}},
		{"eq like", "db_name", "=M%Z", []uint32{1, 2, 3, 4}},
		{"neq", "db_user", "!=ali", []uint32{5, 6, 7, 8, 9, 10, 11, 12, 13}},
		{"neq digits", "client_ip", "!=192.0.2.1", []uint32{2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13}},
		// regular expression: always insensitive
		{"regex istanbul", "sql_query", "~istanbul", istanbul},
		{"regex ISTANBUL", "sql_query", "~ISTANBUL", istanbul},
		{"regex (?i)", "sql_query", "~(?i)İstanbul", istanbul},
		{"regex class", "sql_query", "~[a-z]+stanbul", istanbul},
		{"regex negated class keeps ı İ out", "sql_query", "~from [^i]stanbul", []uint32{}},
		{"regex anchored", "sql_query", "~^from ISTANBUL$", []uint32{3, 4}},
		{"regex alternation", "sql_query", "~(şişli|öğrenci)", []uint32{5, 6, 7, 8}},
		{"regex drop word", "sql_query", `~\bDROP\s+TABLE\b`, []uint32{9, 10}},
		{"regex exact list", "db_user", "~^(ali|veli)$", []uint32{1, 2, 3, 4, 5, 6}},
		{"regex exact list (?i)", "db_user", "~(?i)^(ALİ|VELI)$", []uint32{1, 2, 3, 4, 5, 6}},
		{"regex nonempty", "db_user", "~.", []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}},
		{"regex prefix alt", "sql_query", "~(?i)^(DROP|SELECT)\\b", []uint32{1, 2, 9, 10}},
	}
	for _, c := range cases {
		op, operand := parseFilterValue(c.val)
		var clauses []string
		var args []interface{}
		appendColumnPredicate(&clauses, &args, c.col, op, operand, nil)
		if len(clauses) == 0 {
			t.Errorf("%s: no clause", c.name)
			continue
		}
		ids, n := run(strings.Join(clauses, " AND "), args)
		if !reflect.DeepEqual(ids, c.want) {
			t.Errorf("%s: %s %q -> %v, want %v", c.name, c.col, c.val, ids, c.want)
		}
		if int(n) != len(ids) {
			t.Errorf("%s: count %d != rows %d", c.name, n, len(ids))
		}
	}
}

func TestReportGroupMembersAreTurkishInsensitive(t *testing.T) {
	_, run := foldFixture(t)
	var clauses []string
	var args []interface{}
	appendColumnPredicate(&clauses, &args, "db_user", "ingroup", "", []string{"ALİ", "VELI", "öMER", "AH%"})
	ids, n := run(strings.Join(clauses, " AND "), args)
	if want := []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}; !reflect.DeepEqual(ids, want) || int(n) != len(ids) {
		t.Fatalf("ingroup %v (%d), want %v", ids, n, want)
	}
	clauses, args = nil, nil
	appendColumnPredicate(&clauses, &args, "db_user", "notin", "", []string{"ali"})
	ids, _ = run(strings.Join(clauses, " AND "), args)
	if want := []uint32{5, 6, 7, 8, 9, 10, 11, 12}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("notin %v, want %v", ids, want)
	}
}

func TestReportSearchWordsAndPhrases(t *testing.T) {
	_, run := foldFixture(t)
	cases := []struct {
		in   string
		want []uint32
	}{
		{"istanbul", []uint32{1, 2, 3, 4}},
		{"İSTANBUL", []uint32{1, 2, 3, 4}},
		{"ıstanbul", []uint32{1, 2, 3, 4}},
		{"drop orders", []uint32{9, 10}},  // unquoted: all words, order irrelevant
		{"orders drop", []uint32{9, 10}},  // order irrelevant
		{"drop table", []uint32{9, 10}},   // two words
		{`"drop table"`, []uint32{9, 10}}, // tam ifade
		{`"table drop"`, []uint32{}},      // exact phrase: order matters
		{`"DROP TABLE" orders`, []uint32{9, 10}},
		{`"drop orders"`, []uint32{}},        // "table" comes in between: not the exact phrase
		{"drop zzz", []uint32{}},             // if one word is missing no result
		{"ali merkez", []uint32{1, 2, 3, 4}}, // user + database name in different columns
		{"ALİ", []uint32{1, 2, 3, 4}},
		{"şişli çağrı", []uint32{5, 6}},
		{"ÖĞRENCİ üye", []uint32{7, 8}},
		{"user:ali", []uint32{1, 2, 3, 4}},
		{"user:ALİ", []uint32{1, 2, 3, 4}},
		{"user:al", []uint32{}},
		{"text:drop table", []uint32{9, 10}},
		{"192.0.2.1", []uint32{1}}, // IP: exact match (client_ip = ? etc.)
	}
	for _, c := range cases {
		pred, args := parseReportSearch(c.in).predicate(true)
		if pred == "" {
			t.Errorf("%q: empty predicate", c.in)
			continue
		}
		if strings.Count(pred, "?") != len(args) {
			t.Errorf("%q: placeholders %d != args %d", c.in, strings.Count(pred, "?"), len(args))
		}
		ids, n := run(pred, args)
		if !reflect.DeepEqual(ids, c.want) {
			t.Errorf("search %q -> %v, want %v", c.in, ids, c.want)
		}
		if int(n) != len(ids) {
			t.Errorf("search %q: count %d != rows %d", c.in, n, len(ids))
		}
	}
}

func TestSplitSearchTerms(t *testing.T) {
	for in, want := range map[string][]string{
		"login":                  {"login"},
		"  a   b  ":              {"a", "b"},
		`"login failed"`:         {"login failed"},
		`x "a  b" y`:             {"x", "a  b", "y"},
		`"unterminated foo`:      {"unterminated", "foo"},
		`""`:                     nil,
		`a "" b`:                 {"a", "b"},
		`"a" "b"`:                {"a", "b"},
		`1 2 3 4 5 6 7 8 9 10`:   {"1", "2", "3", "4", "5", "6", "7", "8"},
		`"  spaced phrase  "`:    {"spaced phrase"},
		"tab\tsep":               {"tab", "sep"},
		`SELECT "İstanbul" FROM`: {"SELECT", "İstanbul", "FROM"},
	} {
		if got := splitSearchTerms(in); !reflect.DeepEqual(got, want) && !(len(got) == 0 && len(want) == 0) {
			t.Errorf("splitSearchTerms(%q) = %q, want %q", in, got, want)
		}
	}
}

// ciRegex: every i-letter in the pattern becomes [iIıİ], escapes and classes are not broken.
func TestCIRegexRewrite(t *testing.T) {
	for in, want := range map[string]string{
		"istanbul":       "(?i)[iIıİ]stanbul",
		`\bDROP\s+TABLE`: `(?i)\bDROP\s+TABLE`,
		"[a-z]+":         "(?i)[a-zıİ]+",
		"[^i]":           "(?i)[^iıİ]",
		"[xyz]":          "(?i)[xyz]",
		`\x{130}`:        `(?i)\x{130}`,
		"a|b":            "(?i)a|b",
		"[[:alpha:]]":    "(?i)[[:alpha:]]",
		"[A-H]":          "(?i)[A-H]",
		"[a-h]":          "(?i)[a-h]",
		"(?i)ISTANBUL":   "(?i)(?i)[iIıİ]STANBUL",
		`\i`:             `(?i)\i`,
	} {
		if got := ciRegex(in); got != want {
			t.Errorf("ciRegex(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTermVariants(t *testing.T) {
	v, k, ok := termVariants("select")
	if !ok || k != 0 || !reflect.DeepEqual(v, []string{"select"}) {
		t.Fatalf("no i: %v %d %v", v, k, ok)
	}
	v, k, ok = termVariants("İstanbul")
	if !ok || k != 1 || !reflect.DeepEqual(v, []string{"istanbul", "ıstanbul", "İstanbul"}) {
		t.Fatalf("one i: %v %d %v", v, k, ok)
	}
	if _, k, ok = termVariants("iiiii"); ok || k != 5 {
		t.Fatalf("five i: ok=%v k=%d", ok, k)
	}
	if v, _, _ = termVariants("iii"); len(v) != 27 {
		t.Fatalf("three i: %d variants", len(v))
	}
	_ = fmt.Sprint
}
