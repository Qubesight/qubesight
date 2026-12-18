// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// verbGuardTestEnv: the test database has no sentence mapping table, so the effective verb is the stored verb or, when that is empty, the first SQL word.
func verbGuardTestEnv(t *testing.T) (*GuardiumManager, driver.Conn) {
	t.Helper()
	gm, conn := testGM(t)
	ensureRestoreColumnsForTest(t, conn)
	old := guardiumEffectiveVerbExpr
	guardiumEffectiveVerbExpr = "if(meta_resolved = 1 AND toString(verb) != '', verb, if(notEmpty(verb), verb, if(notEmpty(sql_query), upper(splitByChar(' ', trimLeft(sql_query))[1]), '')))"
	t.Cleanup(func() { guardiumEffectiveVerbExpr = old })
	return gm, conn
}

func verbGuardInsertPredicates() (string, []any, string, []any) {
	g := verbFactsGuard{}
	g.effCond, g.effArgs, _ = factsExactMatch("toString("+guardiumEffectiveVerbExpr+")", "regex", `^(INSERT)\b`, nil)
	g.storedCond, g.storedArgs, _ = factsExactMatch("toString(verb)", "regex", `^(INSERT)\b`, nil)
	return g.effCond, g.effArgs, g.storedCond, g.storedArgs
}

// verbGuardProbes counts the probe statements that finished in this test's database (deltas are compared: the container clock is not the test clock).
func verbGuardProbes(t *testing.T, gm *GuardiumManager) uint64 {
	t.Helper()
	ctx := context.Background()
	if err := gm.Repo.Conn.Exec(ctx, "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	var n uint64
	if err := gm.Repo.Conn.QueryRow(ctx, `SELECT count() FROM system.query_log WHERE type = 'QueryFinish' AND log_comment = ? AND current_database = currentDatabase()`,
		verbGuardProbeComment).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Old code: every call read the restore rows (8 calls = 8 probe statements). Now concurrent callers share one probe and later callers of an unchanged table
// read none.
func TestVerbGuardParallelCallsRunOneProbeStatement(t *testing.T) {
	gm, conn := verbGuardTestEnv(t)
	insertEvents(t, conn, opFactsEvents(false))
	eff, effA, st, stA := verbGuardInsertPredicates()
	start := verbGuardProbes(t, gm)
	var wg sync.WaitGroup
	res := make([]bool, 8)
	for i := range res {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res[i] = gm.verbFactsSafe(context.Background(), eff, effA, st, stA)
		}(i)
	}
	wg.Wait()
	for i, r := range res {
		if !r {
			t.Fatalf("call %d: no restore row differs, the guard must say safe", i)
		}
	}
	// a later call, table unchanged: no new statement
	if !gm.verbFactsSafe(context.Background(), eff, effA, st, stA) {
		t.Fatal("unchanged table: safe")
	}
	if n := verbGuardProbes(t, gm) - start; n != 1 {
		t.Fatalf("%d probe statements for 9 calls on an unchanged table, want 1", n)
	}
}

// A restore row with a differing effective verb makes the next call decline at once: through the product path (epoch bump) and through a write the
// product did not announce (parts fingerprint of an old partition).
func TestVerbGuardNewDifferingRestoreRowInvalidatesAtOnce(t *testing.T) {
	gm, conn := verbGuardTestEnv(t)
	insertEvents(t, conn, opFactsEvents(false))
	eff, effA, st, stA := verbGuardInsertPredicates()
	ctx := context.Background()
	if !gm.verbFactsSafe(ctx, eff, effA, st, stA) {
		t.Fatal("seed has no differing restore row: safe")
	}
	// (1) not announced: a restore row dated four months ago (old partition), empty stored verb, effective verb INSERT
	old := time.Now().UTC().AddDate(0, -4, 0).Format("2006-01-02") + " 10:10:00"
	insertEvents(t, conn, []testEvent{{ts: old, user: "ALI", db: "crm", verb: "", sql: "INSERT INTO t VALUES (7)", source: "restore:devX", receivedAgo: time.Hour}})
	if gm.verbFactsSafe(ctx, eff, effA, st, stA) {
		t.Fatal("a new restore row whose effective verb differs from the stored one must be noticed at once (old answer served from the cache)")
	}
	// the decline itself is remembered: the same state does not probe again
	before := verbGuardProbes(t, gm)
	if gm.verbFactsSafe(ctx, eff, effA, st, stA) {
		t.Fatal("still unsafe")
	}
	if n := verbGuardProbes(t, gm) - before; n != 0 {
		t.Fatalf("unchanged state probed %d times", n)
	}
	// (2) announced by the product (current month, no new old-partition part): the epoch bump alone must invalidate
	if err := conn.Exec(ctx, "ALTER TABLE global_db_activity_logs DELETE WHERE source = 'restore:devX' SETTINGS mutations_sync = 2"); err != nil {
		t.Fatal(err)
	}
	if !gm.verbFactsSafe(ctx, eff, effA, st, stA) {
		t.Fatal("the differing row was deleted: safe again")
	}
	insertEvents(t, conn, []testEvent{{tsAgo: time.Minute, user: "ALI", db: "crm", verb: "", sql: "INSERT INTO t VALUES (8)", source: "restore:devY", receivedNow: true}})
	InvalidateReportExecCache()
	if gm.verbFactsSafe(ctx, eff, effA, st, stA) {
		t.Fatal("epoch bump after a current-month restore row: must decline")
	}
}

// A read error is never remembered: the next call probes again.
func TestVerbGuardFailureIsNotRemembered(t *testing.T) {
	gm, _ := testGM(t)
	calls := 0
	probe := func(context.Context) (bool, error) {
		calls++
		if calls == 1 {
			return true, context.DeadlineExceeded
		}
		return true, nil
	}
	if gm.verbFactsSafeCached(context.Background(), "a", nil, "b", nil, probe) {
		t.Fatal("a failed probe answers not safe")
	}
	if !gm.verbFactsSafeCached(context.Background(), "a", nil, "b", nil, probe) || calls != 2 {
		t.Fatalf("the failure must not be cached (calls %d)", calls)
	}
}

// 2.0.140 small9 C (lab F5): a new question and the count of its "Open in report" each ran their own 7.6 M row probe because the two built the same
// predicate with different arguments (the report wraps the operand in ciRegex: "(?i)(?i)..."). Now both use one predicate: one probe for both.
func TestVerbGuardQuestionAndItsReportCountShareOneProbe(t *testing.T) {
	gm, _, count := reportCountEnv(t, true)
	// the effective verb expression of the report env is the product's; the probes are counted from here on
	start := verbGuardProbes(t, gm)
	s := NewAssistantService(&Assurance{GM: gm})
	_, _, re, ok := askOpFactsExact([]string{"INSERT"})
	if !ok || re == "" {
		t.Fatalf("no verb pattern for INSERT: %q %v", re, ok)
	}
	now := time.Now().UTC()
	from, to := now.AddDate(-1, 0, 0).Format(time.RFC3339), now.Format(time.RFC3339)
	reportCountKeepCache = true
	t.Cleanup(func() { reportCountKeepCache = false })
	s.opVerbsSafe(context.Background(), re)
	count(opParams("insert"), from, to, true) // the report count behind "Open in report"
	count(opParams("insert"), from, to, true) // and again (second open): still no new probe
	if n := verbGuardProbes(t, gm) - start; n != 1 {
		t.Fatalf("%d probe statements for one question and its report count, want 1", n)
	}
}
