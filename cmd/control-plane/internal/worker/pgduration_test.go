// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import "testing"

// PostgreSQL duration lines (S3): a CloudWatch line with the RDS prefix and a line with the Azure default prefix are marked as measurements; they are not counted as events.
func TestPgDurationLinesBecomeMetrics(t *testing.T) {
	_ = takeDrops()
	t.Cleanup(func() { _ = takeDrops() })
	raws, unparsed := decodeCloudWatchEvents([]any{
		map[string]any{"timestamp": float64(1794316194000), "message": `2026-11-10 13:21:15 UTC:172.31.71.77(41760):qsapp@sales:[2930]:LOG:  duration: 1532.118 ms  statement: SELECT * FROM orders WHERE id = 42`},
		map[string]any{"timestamp": float64(1794316194000), "message": `2026-11-10 13:21:16 UTC:172.31.71.77(41760):qsapp@sales:[2930]:LOG:  duration: 0.420 ms  execute <unnamed>: SELECT 1`},
		map[string]any{"timestamp": float64(1794316194000), "message": `2026-11-10 13:21:17 UTC:172.31.71.77(41760):qsapp@sales:[2930]:LOG:  duration: 12.000 ms`},
	}, "/aws/rds/instance/qs-pg/postgresql", "")
	if len(raws) != 3 || len(unparsed) != 0 {
		t.Fatalf("olay %d, kuyruk %d", len(raws), len(unparsed))
	}
	want := []struct {
		dur        float64
		phase, sql string
	}{{1532.118, "statement", "SELECT * FROM orders WHERE id = 42"}, {0.42, "execute", "SELECT 1"}, {12, "duration_only", ""}}
	for i, w := range want {
		r := raws[i]
		if r.metric == nil || r.metric.Kind != MetricPGDuration || r.metric.DurationMs != w.dur || r.metric.PlanSummary != w.phase || r.metric.SQLText != w.sql {
			t.Fatalf("%d: ölçüm yanlış: %+v metric=%+v", i, r, r.metric)
		}
		if r.SessionId != "2930" || r.DbUser != "qsapp" || r.DbName != "sales" || r.ClientIp != "172.31.71.77" {
			t.Fatalf("%d: oturum bilgisi: %+v", i, r)
		}
	}

	evs := decodeAzure(t, azPG(`2026-11-10 19:00:05 UTC-6730ab12.1f4-LOG:  duration: 2001.5 ms  statement: select pg_sleep(2)`, "LOG"))
	if len(evs) != 1 || evs[0].metric == nil || evs[0].metric.DurationMs != 2001.5 || evs[0].SessionId != "6730ab12.1f4" || evs[0].metric.SQLText != "select pg_sleep(2)" {
		t.Fatalf("Azure varsayılan önek süre satırı: %+v", evs)
	}
}

// Lines that do not look like a duration are not measurements (a fake "duration" text, a missing unit).
func TestPgDurationRejects(t *testing.T) {
	for _, body := range []string{"duration: x ms", "duration: 12 s", "durations: 1 ms", "statement: SELECT 1", "duration: 99999999999999 ms"} {
		var r RawLog
		if pgDurationMetric(&r, body) {
			t.Fatalf("ölçüm olmamalıydı: %q", body)
		}
	}
}
