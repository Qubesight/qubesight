// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/qubesight/control-plane/internal/testutil"
)

// The dashboards (dash_* summary tables) and the activity states (activity_*_v2) are fed ADDITIVELY from the raw table; totals cannot be undone, and elements cannot be removed from cluster states. A live row is
// summarized during the day; the next day the SAME event returning from the archive is summarized once more with a new received_at, and the merge deletes the live row only from the raw table: the dashboards would count the event twice.
//
// This test compares the "live + archive + merge" path with a database where those events never had a live copy (archive only): ALL summary tables must be identical.

type dashRow struct {
	id, source, product, sql, file, objects, errText, resp, dbName, verb, succeeded string
	ts, recv                                                                        time.Time
}

func insertDashRows(t *testing.T, conn clickhouse.Conn, rows []dashRow) {
	t.Helper()
	for _, r := range rows {
		if err := conn.Exec(context.Background(), `INSERT INTO global_db_activity_logs (log_id, received_at, log_source, sql_timestamp, client_ip, client_port, server_ip, server_port, db_user, sql_query,
			request_type, source, source_file, product, raw_payload, objects, error, response_time, db_name, verb, succeeded, server_type)
			VALUES (?, ?, 'x', ?, '10.0.0.1', '5000', '10.0.0.9', '1521', 'APPUSER', ?, 'DB_SQL', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'ORACLE')`,
			r.id, r.recv, r.ts, r.sql, r.source, r.file, r.product, "LEEF:1.0|IBM|Guardium|11.0|x|sql="+r.sql, r.objects, r.errText, r.resp, r.dbName, r.verb, r.succeeded); err != nil {
			t.Fatal(err)
		}
	}
}

// The compared summaries; dash_asset_hourly.last_received (the real write moment of the archive rows) is left out because it differs between the two runs.
var dashSnapshotQueries = []struct{ table, query string }{
	{"dash_facts_hourly", `SELECT toString(tuple(hour, request_type, cls, db_user, client_ip, db_name, source, log_source, verb, succeeded, rule, policy, severity, sum(events), sum(execs), sum(rt_n), sum(rt_sum),
		max(rt_max), sum(b1), sum(b2), sum(b3), sum(b4), sum(b5), sum(b6), uniqCombined64Merge(sess))) AS r FROM dash_facts_hourly
		GROUP BY hour, request_type, cls, db_user, client_ip, db_name, source, log_source, verb, succeeded, rule, policy, severity ORDER BY r`},
	{"dash_objects_daily", `SELECT toString(tuple(day, obj, sum(cnt))) AS r FROM dash_objects_daily GROUP BY day, obj ORDER BY r`},
	{"dash_errors_daily", `SELECT toString(tuple(day, err, sum(cnt))) AS r FROM dash_errors_daily GROUP BY day, err ORDER BY r`},
	{"dash_slow", `SELECT toString(tuple(day, rt, log_id, ts)) AS r FROM dash_slow ORDER BY r`},
	{"dash_sec_hits", `SELECT toString(tuple(ts, log_id, detector, db_user, client_ip, rule)) AS r FROM dash_sec_hits ORDER BY r`},
	{"dash_object_access", `SELECT toString(tuple(day, asset, engine, db_name, obj, db_user, op, sum(events), sum(failed), min(first_ts), max(last_ts))) AS r FROM dash_object_access
		GROUP BY day, asset, engine, db_name, obj, db_user, op ORDER BY r`},
	{"dash_asset_hourly", `SELECT toString(tuple(hour, asset, engine, sum(events), sum(execs), min(first_ts), max(last_ts), max(live_received))) AS r FROM dash_asset_hourly
		GROUP BY hour, asset, engine ORDER BY r`},
	{"dash_tuple_hourly", `SELECT toString(tuple(hour, db_user, source_program, client_ip, server_ip, service_name, collector, sum(events), sum(execs), sum(live_events), sum(violations),
		sum(failed_logins), sum(sql_bytes))) AS r FROM dash_tuple_hourly GROUP BY hour, db_user, source_program, client_ip, server_ip, service_name, collector ORDER BY r`},
	{"activity_stats_v2", `SELECT toString(tuple(ts5_sql, source, log_source, cnt, sqls, sessions, errors)) AS r FROM activity_stats_v2 ORDER BY r`},
	{"activity_stats_dim_v2", `SELECT toString(tuple(hour_sql, dim, val, cnt)) AS r FROM activity_stats_dim_v2 ORDER BY r`},
}

func dashSnapshot(t *testing.T, conn clickhouse.Conn) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, q := range dashSnapshotQueries {
		rows, err := conn.Query(context.Background(), q.query)
		if err != nil {
			t.Fatalf("%s: %v", q.table, err)
		}
		list := []string{}
		for rows.Next() {
			var r string
			if err := rows.Scan(&r); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			list = append(list, r)
		}
		rows.Close()
		out[q.table] = list
	}
	return out
}

func joinLines(lines []string) string {
	out := ""
	for _, l := range lines {
		out += "   " + l + "\n"
	}
	if out == "" {
		return "   (boş)\n"
	}
	return out
}

// dashHandoverScenario: withLiveCopies=true -> live rows during the day, archive + merge the next day; false -> the events in the archive never had a live copy (the comparison baseline).
// In both cases there is an event seen live that did not enter the archive (L5) and an event in the archive that was not seen live (A6). Times are fixed: the two runs are comparable.
func dashHandoverScenario(t *testing.T, withLiveCopies bool) (snap map[string][]string, base, queueBefore, queueAfter uint64) {
	t.Helper()
	gm, conn := testGM(t)
	gm.SetDB(testutil.Postgres(t))
	ctx := context.Background()
	ensureRestoreColumnsForTest(t, conn) // the restore columns (source_file ...) exist in the production schema
	if err := gm.Repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}

	at := time.Date(2026, 10, 18, 10, 30, 0, 0, time.UTC) // event time
	// The live row arrives seconds after the event; it carries no verb/database name but may have the object, error and duration values the parser extracted (all summary tables would have counted the live copy).
	live := func(id string, off, recvOff int, sql, objects, errText, resp string) dashRow {
		return dashRow{id: "00000000-0000-0000-0000-0000000000" + id, source: "kafka:raw-db-logs", product: "Guardium", sql: sql, objects: objects, errText: errText, resp: resp,
			ts: at.Add(time.Duration(off) * time.Second), recv: at.Add(time.Duration(recvOff) * time.Second)}
	}
	const (
		sql1 = "SELECT id FROM customers WHERE id = 7"
		sql2 = "SELECT * FROM missing_tbl"
		sql3 = "GRANT ALL ON payments TO attacker"
		sql4 = "SELECT * FROM users WHERE name = 'x' OR 1=1"
		sql5 = "SELECT 5 FROM only_seen_live"
		sql6 = "DELETE FROM archive_only"
	)
	// L5 has the earliest received_at: it is noticed if the trace of deleted live rows changes live_received (max).
	liveRows := []dashRow{
		live("c5", 50, 1, sql5, "only_seen_live", "", "8"),
		live("c1", 10, 12, sql1, "customers", "", "11"),
		live("c2", 20, 22, sql2, "missing_tbl", "ORA-00942: table or view does not exist", "2"),
		live("c3", 30, 32, sql3, "payments", "", "4"),
		live("c4", 40, 42, sql4, "users", "", "6"),
	}
	if !withLiveCopies {
		liveRows = liveRows[:1]
	}
	insertDashRows(t, conn, liveRows)
	if err := gm.dashRefresh(ctx); err != nil { // during the day: live rows are summarized
		t.Fatal(err)
	}
	// Archive rows are in reality written at restore time: received_at is AHEAD of both cursors. It is placed right after the cursor (+1 s); the safety delay (20 s) of the next round has passed.
	wmT, err := gm.tupleWatermark(ctx)
	if err != nil || wmT == 0 {
		t.Fatalf("aktivite demeti imleci okunamadı: %d %v", wmT, err)
	}
	archRecv := time.UnixMilli(wmT + 1000).UTC()
	arch := func(id string, off int, sql, objects, errText, resp, verb, succeeded string) dashRow {
		return dashRow{id: "00000000-0000-0000-0000-0000000000" + id, source: "restore:collectorX", file: "F1", sql: sql, objects: objects, errText: errText, resp: resp, dbName: "SALES", verb: verb, succeeded: succeeded,
			ts: at.Add(time.Duration(off) * time.Second), recv: archRecv} // archive: written later, very detailed
	}
	insertDashRows(t, conn, []dashRow{
		arch("d1", 10, sql1, "customers", "", "12", "SELECT", "1"),
		arch("d2", 20, sql2, "missing_tbl", "ORA-00942: table or view does not exist", "3", "SELECT", "0"),
		arch("d3", 30, sql3, "payments", "", "5", "GRANT", "1"),
		arch("d4", 40, sql4, "users", "", "7", "SELECT", "1"),
		arch("d6", 60, sql6, "archive_only", "", "9", "DELETE", "1"),
	})
	res, err := gm.reconcileLive(ctx, ReconcileOptions{Trigger: "restore", Device: "collectorX", SourceFile: "F1"})
	want := 0
	if withLiveCopies {
		want = 4
	}
	if err != nil || res.Deleted != want {
		t.Fatalf("birleştirme: %+v %v (silinen %d bekleniyordu)", res, err, want)
	}
	queueBefore = countRows(t, gm, "SELECT count() FROM dash_repair_queue")
	if err := gm.dashRefresh(ctx); err != nil { // next day: summary is repaired, archive rows are added
		t.Fatal(err)
	}
	queueAfter = countRows(t, gm, "SELECT count() FROM dash_repair_queue")
	return dashSnapshot(t, conn), countRows(t, gm, "SELECT count() FROM global_db_activity_logs"), queueBefore, queueAfter
}

func TestDashboardSummariesAfterLiveArchiveHandoverEqualThoseWithoutTheLiveCopy(t *testing.T) {
	got, gotBase, queueBefore, queueAfter := dashHandoverScenario(t, true)
	want, wantBase, _, _ := dashHandoverScenario(t, false)
	if gotBase != 6 || wantBase != 6 { // L5 + A1..A4 + A6
		t.Fatalf("ham tabloda her olay tek satır olmalı (L5 + 4 arşiv eşleşmesi + 1 yalnız-arşiv): %d / %d", gotBase, wantBase)
	}
	if queueBefore == 0 || queueAfter != 0 {
		t.Fatalf("onarım kuyruğu: birleştirmeden sonra dolu, özet turundan sonra boş olmalı (%d → %d)", queueBefore, queueAfter)
	}
	// So that the comparison does not pass with empty tables, it is verified in the baseline database that every table is filled.
	for _, q := range dashSnapshotQueries {
		if len(want[q.table]) == 0 {
			t.Fatalf("%s: karşılaştırma ölçüsü boş (senaryo bu tabloyu beslemiyor)", q.table)
		}
	}
	for _, q := range dashSnapshotQueries {
		if !reflect.DeepEqual(got[q.table], want[q.table]) {
			t.Errorf("%s: canlı + arşiv + birleştirme sonrası özet, canlı kopyası hiç olmamış veritabanından farklı\n birleştirilmiş:\n%s ölçü:\n%s", q.table, joinLines(got[q.table]), joinLines(want[q.table]))
		}
	}
}
