// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// TestReportPredicateBench: does NOT RUN in CI (with QS_REPORT_BENCH=1). On a fixture with a wide sql_query, the count query times of the old and new filter conditions
// (best of 3 runs, FINAL, cold cache ignored). The row count is QS_REPORT_BENCH_ROWS (default 500000).
//
//	QS_REPORT_BENCH=1 go test ./internal/api -run TestReportPredicateBench -v -timeout 30m
func TestReportPredicateBench(t *testing.T) {
	if os.Getenv("QS_REPORT_BENCH") != "1" {
		t.Skip("QS_REPORT_BENCH=1 ile çalışır")
	}
	n := 500000
	if v := os.Getenv("QS_REPORT_BENCH_ROWS"); v != "" {
		fmt.Sscan(v, &n)
	}
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	gm := &GuardiumManager{Repo: &db.ClickHouseRepo{Conn: conn}}
	applyCommandOverrides(nil)
	if err := gm.ensureGuardiumObjectLookup(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.ensureGuardiumSentenceLookup(ctx); err != nil {
		t.Fatal(err)
	}
	ins := fmt.Sprintf(`INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, verb, sql_query, objects, succeeded, error, source, db_user)
		SELECT generateUUIDv4(), now64(3), toDateTime64('2026-11-01 00:00:00', 3) + intDiv(number, 20),
		  multiIf(number %% 10 < 7, 'DB_SQL', number %% 10 = 7, 'DB_ACCESS', number %% 10 = 8, 'SESSION_CONNECT', 'EXCEPTION'),
		  arrayElement(['SELECT','INSERT','UPDATE','DELETE','CREATE','DROP','GRANT','EXEC','COMMIT','SET'], number %% 10 + 1),
		  concat('SELECT ', toString(rand()), ' FROM t', repeat(concat(toString(rand()), ','), 80)),
		  if(number %% 3 = 0, concat('obj', toString(number %% 50)), ''),
		  if(number %% 25 = 0, 'FALSE', 'TRUE'), if(number %% 40 = 0, 'ORA-00001', ''), 'live', concat('u', toString(number %% 30))
		FROM numbers(%d)`, n)
	if err := conn.Exec(ctx, ins); err != nil {
		t.Fatal(err)
	}
	var wide uint64
	_ = conn.QueryRow(ctx, "SELECT intDiv(sum(length(sql_query)), count()) FROM global_db_activity_logs").Scan(&wide)
	timeIt := func(cond string, args ...any) (time.Duration, uint64) {
		best, cnt := time.Hour, uint64(0)
		for i := 0; i < 3; i++ {
			s := time.Now()
			if err := conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs FINAL WHERE "+cond, args...).Scan(&cnt); err != nil {
				t.Fatalf("%.200v", err)
			}
			if d := time.Since(s); d < best {
				best = d
			}
		}
		return best, cnt
	}
	type c struct {
		name, old, new string
		oa, na         []any
	}
	oc, oa := reportOutcomeCond("failed")
	cheap, ca, _ := compileCheapRegex("request_type", "^(DB_SQL|DB_ACCESS)$")
	cases := []c{
		{"request_type ~^(DB_SQL|DB_ACCESS)$ (IN)", "match(request_type, ?)", cheap, []any{"^(DB_SQL|DB_ACCESS)$"}, ca},
		{"outcome=failed", oc, "is_failed = 1", oa, nil},
		{"sql_query ~\\S", "match(sql_query, '\\\\S')", "has_sql = 1", nil, nil},
		{"objects ~.", "match(" + guardiumEffectiveObjectsExpr + ", '.')", "has_object = 1", nil, nil},
		{"command_class =DDL", "(" + commandClassExpr() + ") = 'DDL'", "command_class = 'DDL'", nil, nil},
	}
	t.Logf("satır %d, ortalama sql_query %d bayt", n, wide)
	t.Logf("%-42s %12s %12s %12s", "filtre", "eski", "yeni(geri doldurma yok)", "yeni(doldurulmuş)")
	oldD := make([]time.Duration, len(cases))
	oldN := make([]uint64, len(cases))
	for i, k := range cases[:] {
		oldD[i], oldN[i] = timeIt(k.old, k.oa...)
	}
	if !EnsureFlagColumns(ctx, conn) {
		t.Fatal("ensure")
	}
	noFill := make([]time.Duration, len(cases))
	for i, k := range cases {
		d, cnt := timeIt(k.new, k.na...)
		noFill[i] = d
		if cnt != oldN[i] {
			t.Errorf("%s: eski %d yeni %d", k.name, oldN[i], cnt)
		}
	}
	for _, col := range []string{"has_sql", "has_object", "is_failed", "command_class"} {
		if err := conn.Exec(ctx, "ALTER TABLE global_db_activity_logs MATERIALIZE COLUMN "+col+" SETTINGS mutations_sync = 2"); err != nil {
			t.Fatal(err)
		}
	}
	for i, k := range cases {
		d, cnt := timeIt(k.new, k.na...)
		if cnt != oldN[i] {
			t.Errorf("%s: eski %d yeni %d", k.name, oldN[i], cnt)
		}
		t.Logf("%-42s %12v %12v %12v   (%d satır)", k.name, oldD[i].Round(time.Millisecond), noFill[i].Round(time.Millisecond), d.Round(time.Millisecond), cnt)
	}
}
