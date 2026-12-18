// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package noisefp

import (
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	cases := []struct{ in, want string }{
		{"SELECT * FROM t WHERE id = 42", "select * from t where id = ?"},
		{"select *   from T\n where id=7 -- yorum\n", "select * from t where id=?"},
		{"SELECT a FROM t WHERE n IN (1, 2, 3)", "select a from t where n in (?)"},
		{"SELECT a FROM t WHERE n IN ( 'x' ,'y')", "select a from t where n in ( ?)"},
		{"UPDATE t SET name = N'Ali' WHERE id = 0x1F", "update t set name = ? where id = ?"},
		{"SELECT 'it''s', 1.5e10, .5 FROM t1", "select ? from t1"},
		{"SELECT * FROM t WHERE a = $1 AND b = :name AND c = @p1 AND d = ?", "select * from t where a = ? and b = ? and c = ? and d = ?"},
		{"SELECT @@version", "select @@version"},
		{`SELECT "Col1" FROM [dbo].[Tab2] /* x */ WHERE c2 = 5`, `select "col1" from [dbo].[tab2] where c2 = ?`},
		{"SELECT x::text FROM t", "select x::text from t"},
	}
	for _, c := range cases {
		if got := Normalize(c.in); got != c.want {
			t.Errorf("Normalize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestOfStableAcrossLiterals(t *testing.T) {
	a := Of("SELECT * FROM orders WHERE customer_id = 1001 AND status = 'NEW'")
	b := Of("select *  from orders where customer_id=1001 and status='NEW'")
	c := Of("SELECT * FROM orders WHERE customer_id = 7 AND status = 'DONE'")
	if a != c {
		t.Fatalf("aynı kalıp farklı iz verdi: %s vs %s", a, c)
	}
	if a == b { // whitespace difference around "=": the pattern text differs (kept simple on purpose), but both values are valid
		t.Logf("boşluk farkı da aynı izi verdi")
	}
	if !Valid(a) || Of("") != "" || Of("  -- sadece yorum") != "" {
		t.Fatalf("biçim: %q", a)
	}
	if Of("SELECT * FROM orders WHERE id = 1") == Of("SELECT * FROM invoices WHERE id = 1") {
		t.Fatal("farklı tablolar aynı izi verdi")
	}
}

func TestNormalizeBoundedAndLongLists(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("SELECT * FROM t WHERE id IN (")
	for i := 0; i < 20000; i++ {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString("12345")
	}
	sb.WriteString(")")
	got := Normalize(sb.String())
	if !strings.HasPrefix(got, "select * from t where id in (?") || len(got) > 64 {
		t.Fatalf("uzun liste katlanmadı: %q", got[:min(80, len(got))])
	}
}

func BenchmarkOf(b *testing.B) {
	q := "SELECT o.id, o.total, c.name FROM orders o JOIN customers c ON c.id = o.customer_id WHERE o.created_at > '2026-11-01' AND o.status IN ('NEW','PAID') AND c.region = 42"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = Of(q)
	}
}

// The client's ";" terminator is not part of the pattern (DAS writes psql's ";"): the same statement with and without ";" gives the same fingerprint.
func TestTrailingSemicolonIsNotPartOfThePattern(t *testing.T) {
	a, b, c := Of("SELECT * FROM t_burst WHERE id = 1"), Of("SELECT * FROM t_burst WHERE id = 7;"), Of("select * from t_burst where id = 9 ;  ")
	if a == "" || a != b || a != c {
		t.Fatalf("fingerprints differ: %s %s %s", a, b, c)
	}
	if Normalize("SELECT 'a;' ;") != "select ?" {
		t.Fatalf("normalize: %q", Normalize("SELECT 'a;' ;"))
	}
	if OfLegacy("SELECT 1") != "" || OfLegacy("SELECT 1;") == "" || OfLegacy("SELECT 1;") == Of("SELECT 1;") {
		t.Fatal("legacy fingerprint")
	}
}
