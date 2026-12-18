// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// Day memo (report_count_memo.go): the memo path and the direct count give the same number in EVERY case: first count, hit, late insert, re-proven day,
// cut day, young day and filter varieties. Direct count = FINAL count in the table with the same condition.
func TestReportCountMemoMatchesDirect(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	day := func(n int, hm string) string {
		return time.Now().UTC().AddDate(0, 0, -n).Format("2006-01-02") + " " + hm + ":00"
	}
	var evs []testEvent
	for _, d := range []int{40, 39, 30, 20, 12, 5, 3} {
		evs = append(evs,
			testEvent{ts: day(d, "08:00"), user: "ALİ", ip: "192.0.2.1", verb: "SELECT", sql: "SELECT * FROM İstanbul", eventCount: 2},
			testEvent{ts: day(d, "09:30"), user: "veli", ip: "192.0.2.2", verb: "UPDATE", sql: "UPDATE t SET a = 1"},
			testEvent{ts: day(d, "23:59"), user: "ÖMER", ip: "192.0.2.3", verb: "DELETE", sql: "delete from ISTANBUL"},
		)
	}
	evs = append(evs, testEvent{ts: day(0, "00:01"), user: "ALİ", ip: "192.0.2.1", verb: "SELECT", sql: "SELECT young"}) // young day: always live
	insertEvents(t, conn, evs)
	// The memo key holds the part signature of the month partitions (part names, rows, newest modification time): a background merge between two counts
	// changes it and the second count legitimately recounts the days (the test failed 2 of 5 runs for that reason in both builds). Merges are stopped for the
	// table of this test only (the database is dropped with the test); an insert still changes the signature, which the late-insert step below relies on.
	if err := conn.Exec(ctx, "SYSTEM STOP MERGES global_db_activity_logs"); err != nil {
		t.Fatal(err)
	}

	from := time.Now().UTC().AddDate(0, 0, -45).Format("2006-01-02 15:04:05")
	to := time.Now().UTC().Format("2006-01-02 15:04:05")
	allDays := map[string]bool{}
	for d := 46; d >= 0; d-- {
		allDays[time.Now().UTC().AddDate(0, 0, -d).Format("20060102")] = true
	}
	mkctx := func(tableDays map[string]bool, cutoff time.Time) context.Context {
		p := &coldPrune{hotDays: allDays, hotCond: dayRangesCond(allDays), coldDays: allDays, blockDays: map[string]bool{}}
		if !cutoff.IsZero() { // those newer than the cut in the hot branch, older ones in the cold branch; the cut day in both
			p.hotDays, p.coldDays = map[string]bool{}, map[string]bool{}
			for d := range allDays {
				if dt, _ := time.Parse("20060102", d); !dt.Before(cutoff) {
					p.hotDays[d] = true
				}
				if dt, _ := time.Parse("20060102", d); !dt.After(cutoff) {
					p.coldDays[d] = true
				}
			}
			p.hotCond = dayRangesCond(p.hotDays)
		}
		c := context.WithValue(ctx, coldDaysKey{}, p)
		if !cutoff.IsZero() {
			c = context.WithValue(c, srcAcctKey{}, &sourceAcct{dec: &tableDecision{days: tableDays, cutoff: cutoff}})
		}
		return c
	}
	type fc struct {
		name, col, val string
	}
	filters := []fc{
		{"none", "", ""},
		{"turkish contains", "sql_query", "istanbul"},
		{"turkish contains upper", "sql_query", "İSTANBUL"},
		{"user eq folded", "db_user", "=ali"},
		{"regex", "sql_query", "~(select|delete)"},
		{"ip", "client_ip", "192.0.2.2"},
	}
	whereFor := func(f fc) (string, []any, string) {
		clauses := []string{"sql_timestamp >= toDateTime64(?, 3) AND sql_timestamp <= toDateTime64(?, 3)"}
		args := []any{from, to}
		if f.col != "" {
			op, operand := parseFilterValue(f.val)
			appendColumnPredicate(&clauses, &args, f.col, op, operand, nil)
		}
		w := strings.Join(clauses, " AND ")
		return w, args, reportCountScopeKey(w, args)
	}
	direct := func(w string, args []any) uint64 {
		t.Helper()
		var n uint64
		if err := conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs FINAL WHERE "+w, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	memo := func(rc context.Context, f fc) (uint64, bool) {
		t.Helper()
		w, args, key := whereFor(f)
		n, used, err := gm.memoizedExactCount(ctx, rc, w, args, key, from, to)
		if err != nil {
			t.Fatalf("%s: %v", f.name, err)
		}
		return n, used
	}
	check := func(label string, rc context.Context, wantHits, wantMisses bool) {
		t.Helper()
		for _, f := range filters {
			w, args, _ := whereFor(f)
			h0, m0 := countMemoHits.Load(), countMemoMisses.Load()
			got, used := memo(rc, f)
			if !used {
				t.Fatalf("%s/%s: bellek uygulanmadı", label, f.name)
			}
			if want := direct(w, args); got != want {
				t.Errorf("%s/%s: bellek yolu %d, doğrudan %d", label, f.name, got, want)
			}
			if h := countMemoHits.Load() - h0; wantHits && h == 0 {
				t.Errorf("%s/%s: isabet beklenirdi", label, f.name)
			}
			if m := countMemoMisses.Load() - m0; wantMisses && m == 0 {
				t.Errorf("%s/%s: ıskalama beklenirdi", label, f.name)
			} else if !wantMisses && m != 0 {
				t.Errorf("%s/%s: %d gün yeniden sayıldı, hiç beklenmezdi", label, f.name, m)
			}
		}
	}
	hot := mkctx(nil, time.Time{})
	check("ilk sayım", hot, false, true)
	check("ikinci sayım (bellek)", hot, true, false)

	// Late insert: a new row to an old day; that month's part signature changes, the count is redone and includes the new row.
	insertEvents(t, conn, []testEvent{{ts: day(20, "12:00"), user: "ALİ", ip: "192.0.2.2", verb: "SELECT", sql: "SELECT late İstanbul", receivedNow: true}})
	check("geç ekleme sonrası", hot, false, true)
	check("geç ekleme sonrası ikinci", hot, true, false)

	// Cut day and days proven from the table: days older than the cut enter the memo only if proven.
	cut := time.Now().UTC().AddDate(0, 0, -15)
	cut = time.Date(cut.Year(), cut.Month(), cut.Day(), 0, 0, 0, 0, time.UTC)
	proven := map[string]bool{}
	for _, d := range []int{40, 39, 30, 20} {
		proven[time.Now().UTC().AddDate(0, 0, -d).Format("20060102")] = true
	}
	cold := mkctx(proven, cut)
	check("kesim + kanıtlı günler", cold, false, true)
	check("kesim + kanıtlı günler ikinci", cold, true, false)

	// A day's proof is invalidated (not in tableDecision.days): the day is not read from the memo, it is counted directly; the result is still the same.
	delete(proven, time.Now().UTC().AddDate(0, 0, -30).Format("20060102"))
	d0 := countMemoDirectDays.Load()
	check("kanıtı geçersiz gün", mkctx(proven, cut), true, false)
	if countMemoDirectDays.Load() == d0 {
		t.Error("kanıtsız gün doğrudan sayılmalıydı")
	}
	// Re-proven, the data meanwhile did not change: the memo is valid (hit); if the data changed it is recounted.
	proven[time.Now().UTC().AddDate(0, 0, -30).Format("20060102")] = true
	check("yeniden kanıtlanan gün", mkctx(proven, cut), true, false)
	insertEvents(t, conn, []testEvent{{ts: day(30, "13:00"), user: "veli", ip: "192.0.2.2", verb: "UPDATE", sql: "UPDATE reproved", receivedNow: true}})
	check("yeniden kanıtlanmadan önce veri değişti", mkctx(proven, cut), false, true)

	// Off switch and unsafe condition: the memo is not applied.
	t.Setenv("QUBESIGHT_COUNT_MEMO", "0")
	if _, used := memo(hot, filters[0]); used {
		t.Error("kapatma anahtarı açıkken bellek kullanılmamalı")
	}
	t.Setenv("QUBESIGHT_COUNT_MEMO", "")
	if _, used, _ := gm.memoizedExactCount(ctx, hot, "x IN (SELECT 1)", nil, "k", from, to); used {
		t.Error("alt sorgulu koşulda bellek kullanılmamalı")
	}
}

// Archive branch: days older than the cut and unproven in the table are read from archive files; the token is the cold_days signature. With the same signature the memo hits;
// when the day's archive record changes (new batch / digest) only that day is recounted. (In the test environment there is no source rewriter: rows are read from the table;
// what is tested is the memo logic and the token.)
func TestReportCountMemoArchiveArm(t *testing.T) {
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.DB = pg
	ctx := context.Background()
	day := func(n int, hm string) string {
		return time.Now().UTC().AddDate(0, 0, -n).Format("2006-01-02") + " " + hm + ":00"
	}
	dkey := func(n int) string { return time.Now().UTC().AddDate(0, 0, -n).Format("20060102") }
	var evs []testEvent
	for _, d := range []int{30, 20, 5} {
		evs = append(evs, testEvent{ts: day(d, "08:00"), user: "ALİ", ip: "192.0.2.1", verb: "SELECT", sql: "SELECT 1"},
			testEvent{ts: day(d, "09:00"), user: "veli", ip: "192.0.2.2", verb: "UPDATE", sql: "UPDATE t"})
	}
	insertEvents(t, conn, evs)
	for _, d := range []int{30, 20} {
		if _, err := pg.ExecContext(ctx, `INSERT INTO cold_days (day, batch, data_key, rows, digest) VALUES ($1, 1, 'k', 2, '2:1:1') ON CONFLICT (day, batch) DO UPDATE SET digest = '2:1:1'`, dkey(d)); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = pg.ExecContext(ctx, `DELETE FROM cold_days WHERE day = ANY($1)`, "{"+dkey(30)+","+dkey(20)+"}")
	})
	from := time.Now().UTC().AddDate(0, 0, -45).Format("2006-01-02 15:04:05")
	to := time.Now().UTC().Format("2006-01-02 15:04:05")
	cut := time.Now().UTC().AddDate(0, 0, -10)
	cut = time.Date(cut.Year(), cut.Month(), cut.Day(), 0, 0, 0, 0, time.UTC)
	hot, cold := map[string]bool{}, map[string]bool{}
	for d := 46; d >= 0; d-- {
		k := dkey(d)
		if dt, _ := time.Parse("20060102", k); !dt.Before(cut) {
			hot[k] = true
		}
		if dt, _ := time.Parse("20060102", k); !dt.After(cut) {
			cold[k] = true
		}
	}
	rc := context.WithValue(ctx, coldDaysKey{}, &coldPrune{hotDays: hot, coldDays: cold, hotCond: dayRangesCond(hot), blockDays: map[string]bool{}})
	rc = context.WithValue(rc, srcAcctKey{}, &sourceAcct{dec: &tableDecision{days: map[string]bool{}, cutoff: cut}})
	where := "sql_timestamp >= toDateTime64(?, 3) AND sql_timestamp <= toDateTime64(?, 3)"
	args := []any{from, to}
	run := func() (uint64, int64, int64) {
		t.Helper()
		h0, m0 := countMemoHits.Load(), countMemoMisses.Load()
		n, used, err := gm.memoizedExactCount(ctx, rc, where, args, reportCountScopeKey(where, args), from, to)
		if err != nil || !used {
			t.Fatalf("used=%v err=%v", used, err)
		}
		return n, countMemoHits.Load() - h0, countMemoMisses.Load() - m0
	}
	var want uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs FINAL WHERE "+where, args...).Scan(&want); err != nil {
		t.Fatal(err)
	}
	n1, _, m1 := run() // archive days + days in the hot branch (those without rows also sit in the memo as 0)
	if n1 != want || m1 < 2 {
		t.Fatalf("first: %d (want %d), %d recounted days (want at least the 2 archive days)", n1, want, m1)
	}
	if n, h, m := run(); n != want || h != m1 || m != 0 {
		t.Fatalf("second: %d (want %d), hits %d (want %d) misses %d", n, want, h, m1, m)
	}
	// A day's archive record changes (new batch): only that day is recounted.
	if _, err := pg.ExecContext(ctx, `INSERT INTO cold_days (day, batch, data_key, rows, digest) VALUES ($1, 2, 'k2', 1, '1:2:2')`, dkey(30)); err != nil {
		t.Fatal(err)
	}
	if n, h, m := run(); n != want || h != m1-1 || m != 1 {
		t.Fatalf("after a new archive batch: %d (want %d), hits %d misses %d (want %d/1)", n, want, h, m, m1-1)
	}
}
