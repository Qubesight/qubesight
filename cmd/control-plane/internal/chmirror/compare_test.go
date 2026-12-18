// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chmirror

import (
	"errors"
	"testing"
	"time"
)

func str(s string) *string { return &s }

func res(rows ...[]any) *Result {
	return &Result{Cols: []string{"a", "b"}, Types: []string{"String", "UInt64"}, Rows: rows}
}

func TestCompareVerdicts(t *testing.T) {
	r1 := []any{str("x"), uint64(1)}
	r2 := []any{str("y"), uint64(2)}
	cases := []struct {
		name, q string
		n, o    *Result
		want    string
	}{
		{"same", "SELECT a, b FROM t", res(r1, r2), res(r1, r2), "ok"},
		{"order without ORDER BY is not a difference", "SELECT a, b FROM t", res(r1, r2), res(r2, r1), "ok"},
		{"order with ORDER BY is reported", "SELECT a, b FROM t ORDER BY a", res(r1, r2), res(r2, r1), "order"},
		{"one row missing", "SELECT a, b FROM t", res(r1), res(r1, r2), "diff"},
		{"NULL against empty string", "SELECT a, b FROM t", res([]any{(*string)(nil), uint64(1)}), res([]any{str(""), uint64(1)}), "diff"},
		{"float last bits", "SELECT sum(f) FROM t", &Result{Cols: []string{"s"}, Types: []string{"Float64"}, Rows: [][]any{{float64Ptr(0.1 + 0.2)}}}, &Result{Cols: []string{"s"}, Types: []string{"Float64"}, Rows: [][]any{{float64Ptr(0.3)}}}, "ok"},
		{"time skew of a few ms", "SELECT t FROM x", &Result{Cols: []string{"t"}, Types: []string{"DateTime64(3)"}, Rows: [][]any{{timePtr(time.Date(2026, 1, 1, 10, 0, 0, 5e6, time.UTC))}}}, &Result{Cols: []string{"t"}, Types: []string{"DateTime64(3)"}, Rows: [][]any{{timePtr(time.Date(2026, 1, 1, 10, 0, 0, 9e6, time.UTC))}}}, "skew"},
		{"same instant, other offset", "SELECT t FROM x", &Result{Cols: []string{"t"}, Types: []string{"DateTime"}, Rows: [][]any{{timePtr(time.Date(2026, 1, 1, 13, 0, 0, 0, time.FixedZone("x", 3*3600)))}}}, &Result{Cols: []string{"t"}, Types: []string{"DateTime"}, Rows: [][]any{{timePtr(time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC))}}}, "diff"},
		{"column type changed", "SELECT a FROM t", &Result{Cols: []string{"a"}, Types: []string{"UInt32"}}, &Result{Cols: []string{"a"}, Types: []string{"UInt8"}}, "colsdiff"},
		{"error only on the new server", "SELECT 1", &Result{Err: errors.New("boom")}, res(), "err-only-new"},
		{"error only on the old server", "SELECT 1", res(), &Result{Err: errors.New("boom")}, "err-only-old"},
		{"truncated is not compared", "SELECT 1", &Result{Trunc: true}, res(r1), "trunc"},
	}
	for _, c := range cases {
		if got := Compare(c.q, c.n, c.o).Kind; got != c.want {
			t.Errorf("%s: verdict %q, want %q", c.name, got, c.want)
		}
	}
}

func float64Ptr(f float64) *float64  { return &f }
func timePtr(t time.Time) *time.Time { return &t }

func TestNormalizeAndFlags(t *testing.T) {
	a := Normalize("SELECT * FROM t WHERE a = 'x''y' AND b IN (1, 2, 3) AND c > 10.5")
	b := Normalize("select * from t where a = 'zz' and b in (4,5) and c > 7")
	if a == "" || Normalize("SELECT 1") != "SELECT ?" {
		t.Fatalf("normalize: %q", a)
	}
	if got := Normalize("SELECT x FROM t WHERE b IN (1,2,3)"); got != "SELECT x FROM t WHERE b IN (?)" {
		t.Fatalf("IN list: %q", got)
	}
	_ = b
	if !HasOrderBy("select 1\n order  by x") || HasOrderBy("select 1") {
		t.Fatal("order by detection")
	}
	if !Noisy("SELECT now()") || !Noisy("SELECT * FROM system.parts") || Noisy("SELECT a FROM t") {
		t.Fatal("noisy detection")
	}
}
