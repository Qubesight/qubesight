// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 2.0.140 lab round 7, finding F1: an archive day that holds repeated versions of the same key (a Guardium restore that ran twice and was exported before the
// replacing merge: lab 2026-09-07, 6,456,264 archive rows, 6,452,814 distinct keys, facts 6,452,814) was never "exact", because PruneDays compared the facts
// with the RAW archive row count. Every operation-filtered one-year question and the report count read that day raw with FINAL. The rule now compares the facts
// with the distinct-key count the day verification recorded (cold_day_verification), so such a day is exact exactly when the facts equal the deduplicated truth.

// exactDayEnv: an archived day (partition dropped from the hot table, so only the immutable files hold it) with the key id1 archived TWICE (two versions, same
// dimensions) and the key id2 once: 3 archive rows, 2 distinct keys. The facts table is filled by the caller.
type exactDayEnv struct {
	e        coldEnv
	day      string
	from, to time.Time
}

func newExactDayEnv(t *testing.T) exactDayEnv {
	t.Helper()
	month := time.Now().UTC().AddDate(0, -3, 0)
	old := time.Date(month.Year(), month.Month(), 10, 8, 0, 0, 0, time.UTC)
	e := newColdEnv(t, old.Add(72*time.Hour))
	conn := e.gm.Repo.Conn
	id1, id2 := "00000000-0000-0000-0000-0000000000c1", "00000000-0000-0000-0000-0000000000c2"
	_ = conn.Exec(e.ctx, "SYSTEM STOP MERGES global_db_activity_logs")
	t.Cleanup(func() { _ = conn.Exec(context.Background(), "SYSTEM START MERGES global_db_activity_logs") })
	e.insert(t, id1, "syslog", "Oracle", "ALI", "SELECT * FROM B", old, old.Add(time.Minute))
	e.insert(t, id1, "syslog", "Oracle", "ALI", "SELECT * FROM B", old, old.Add(2*time.Minute)) // repeated version of the same key
	e.insert(t, id2, "syslog", "Oracle", "VELI", "SELECT 2", old.Add(time.Second), old.Add(2*time.Minute))
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	part := old.Format("200601")
	if err := conn.Exec(e.ctx, "ALTER TABLE global_db_activity_logs DROP PARTITION ?", part); err != nil {
		t.Fatal(err)
	}
	e.s.NoteHotDrop(e.ctx, part)
	if err := e.gm.dashRefresh(e.ctx); err != nil { // creates the rollup tables
		t.Fatal(err)
	}
	dayStart := time.Date(old.Year(), old.Month(), old.Day(), 0, 0, 0, 0, time.UTC)
	return exactDayEnv{e: e, day: old.Format("20060102"), from: dayStart, to: dayStart.Add(24 * time.Hour)}
}

// setFacts replaces the facts of the day: one row per user with the given event counts.
func (x exactDayEnv) setFacts(t *testing.T, ali, veli int) {
	t.Helper()
	conn := x.e.gm.Repo.Conn
	if err := conn.Exec(x.e.ctx, "TRUNCATE TABLE IF EXISTS dash_facts_hourly"); err != nil {
		t.Fatal(err)
	}
	hour := x.from.Add(8 * time.Hour)
	for u, n := range map[string]int{"ALI": ali, "VELI": veli} {
		if n == 0 {
			continue
		}
		if err := conn.Exec(x.e.ctx, `INSERT INTO dash_facts_hourly (hour, request_type, db_user, source, events) VALUES (?, 'DB_SQL', ?, 'syslog', ?)`, hour, u, n); err != nil {
			t.Fatal(err)
		}
	}
}

func (x exactDayEnv) exact(t *testing.T) bool {
	t.Helper()
	p, ok := x.e.s.PruneDays(x.e.ctx, x.from, x.to, nil, nil)
	if !ok {
		t.Fatal("PruneDays did not answer")
	}
	return p.exact[x.day]
}

func TestArchiveDayWithRepeatedVersionsIsExactWhenFactsEqualDistinctKeys(t *testing.T) {
	x := newExactDayEnv(t)
	e := x.e
	var fileRows int64
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT coalesce(sum(rows),0) FROM cold_days WHERE day = $1`, x.day).Scan(&fileRows); err != nil || fileRows != 3 {
		t.Fatalf("expected 3 archive rows (one key twice), got %d %v", fileRows, err)
	}
	x.setFacts(t, 1, 1) // facts = FINAL = 2 distinct keys

	// Without a verification record the day is not proven: not exact, exactly as before (the day verification has not run yet).
	if x.exact(t) {
		t.Fatal("a day with repeated versions and no verification record must not be exact")
	}
	if err := e.s.VerifyDay(e.ctx, x.day); err != nil {
		t.Fatal(err)
	}
	var keys int64
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT distinct_keys FROM cold_day_verification WHERE day = $1`, x.day).Scan(&keys); err != nil || keys != 2 {
		t.Fatalf("verification record: distinct keys %d %v", keys, err)
	}
	// 1. facts == distinct keys (2), archive rows 3: exact now (old code: never exact, the raw archive row count was compared).
	if !x.exact(t) {
		t.Fatal("a verified day whose facts equal the distinct keys must be exact")
	}

	// The count of the report comes from the facts for that day and equals the FINAL truth (answer = report count), for no filter and for a user filter.
	fromStr, toStr := x.from.Format("2006-01-02 15:04:05"), x.to.Format("2006-01-02 15:04:05")
	for _, cs := range []struct {
		name  string
		where []string
		args  []any
		exact []string
		want  uint64
	}{
		{name: "no filter", want: 2},
		{name: "user ALI", where: []string{"db_user = ?"}, args: []any{"ALI"}, exact: []string{"toString(db_user) = ?"}, want: 1},
	} {
		where := append([]string{"sql_timestamp >= toDateTime64(?, 3) AND sql_timestamp <= toDateTime64(?, 3)"}, cs.where...)
		args := append([]any{fromStr, toStr}, cs.args...)
		exactArgs := cs.args
		pctx := e.gm.withColdRange(e.gm.withColdPrune(e.ctx, fromStr, toStr, cs.exact, exactArgs), fromStr, toStr)
		p, _ := pctx.Value(coldDaysKey{}).(*coldPrune)
		if p == nil || !p.exact[x.day] {
			t.Fatalf("%s: the day is not exact in the request's prune", cs.name)
		}
		got, ok, _ := e.gm.factsHybridCount(pctx, strings.Join(where, " AND "), args, cs.exact, exactArgs, fromStr, toStr)
		if !ok {
			t.Fatalf("%s: the facts path did not apply", cs.name)
		}
		// the truth: the report's own raw read of the archive (deduplicated by key)
		var truth uint64
		q := "SELECT count() FROM global_db_activity_logs FINAL WHERE " + strings.Join(where, " AND ")
		raw := e.gm.withColdRange(e.ctx, fromStr, toStr)
		if err := e.gm.Repo.Conn.QueryRow(raw, coldSQL(raw, q), args...).Scan(&truth); err != nil {
			t.Fatal(err)
		}
		if got != cs.want || truth != cs.want {
			t.Fatalf("%s: facts path %d, raw FINAL truth %d, want %d", cs.name, got, truth, cs.want)
		}
	}

	// 2. A day that is genuinely wrong stays NOT exact: facts 5 against 2 distinct keys ...
	x.setFacts(t, 4, 1)
	if x.exact(t) {
		t.Fatal("facts 5 against 2 distinct keys must not be exact")
	}
	// ... and facts that counted the repeated version too (3 = the raw archive row count, but FINAL is 2): the old rule called this exact (3 == 3), which
	// would answer 3 where the report says 2. The record knows the day has repeated versions, so it is not exact.
	x.setFacts(t, 2, 1)
	if x.exact(t) {
		t.Fatal("facts that counted the repeated version (3) while the distinct truth is 2 must not be exact")
	}
	// ... and facts that are too small.
	x.setFacts(t, 1, 0)
	if x.exact(t) {
		t.Fatal("facts 1 against 2 distinct keys must not be exact")
	}

	// 3. The record is only trusted while the archive record is unchanged (a new batch / digest changes the signature) ...
	x.setFacts(t, 1, 1)
	if !x.exact(t) {
		t.Fatal("exact again with matching facts")
	}
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_days SET digest = digest || 'x' WHERE day = $1`, x.day); err != nil {
		t.Fatal(err)
	}
	if x.exact(t) {
		t.Fatal("a changed archive record must invalidate the verification: not exact")
	}
	// ... and not when the versions disagree in a facts dimension.
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_days SET digest = regexp_replace(digest, 'x$', '') WHERE day = $1`, x.day); err != nil {
		t.Fatal(err)
	}
	if !x.exact(t) {
		t.Fatal("record valid again with the original digest")
	}
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_day_verification SET dims_agree = false WHERE day = $1`, x.day); err != nil {
		t.Fatal(err)
	}
	if x.exact(t) {
		t.Fatal("versions that disagree in a dimension: not exact")
	}
}
