// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

const mysql80SlowBlock = "# Time: 2026-11-17T10:00:00.123456Z\n" +
	"# User@Host: app[app] @ ws1 [10.0.0.9]  Id:    25\n" +
	"# Query_time: 2.000213  Lock_time: 0.000010 Rows_sent: 1  Rows_examined: 1500\n" +
	"use sales;\n" +
	"SET timestamp=1794909600;\n" +
	"SELECT SLEEP(2), id FROM orders\n WHERE customer = 'x';"

// MariaDB / MySQL 5.6 format: the date is two fields, Rows_affected is present.
const mariaSlowBlock = "# Time: 261117 10:00:01\n" +
	"# User@Host: root[root] @ localhost []\n" +
	"# Query_time: 1.500000  Lock_time: 0.000000  Rows_sent: 0  Rows_examined: 10  Rows_affected: 3\n" +
	"SET timestamp=1794909601;\n" +
	"UPDATE t SET a = 1;"

func TestMySQLSlowBlockParse(t *testing.T) {
	r, ok := parseMySQLSlowBlock(mysql80SlowBlock)
	if !ok || r.metric == nil {
		t.Fatal("8.0 bloğu ayrışmadı")
	}
	m := r.metric
	if m.Kind != MetricMySQLSlow || m.DurationMs != 2000.213 || m.LockMs != 0.01 || m.RowsReturned != 1 || m.RowsExamined != 1500 || m.RowsAffected != -1 {
		t.Fatalf("ölçüler: %+v", m)
	}
	if r.DbUser != "app" || r.ClientHostname != "ws1" || r.ClientIp != "10.0.0.9" || r.SessionId != "25" || r.DbName != "sales" ||
		r.SqlTimestamp != "2026-11-17 10:00:00.123" || !strings.HasPrefix(m.SQLText, "SELECT SLEEP(2), id FROM orders") || strings.Contains(m.SQLText, "SET timestamp") {
		t.Fatalf("alanlar: %+v sql=%q", r, m.SQLText)
	}
	r2, ok := parseMySQLSlowBlock(mariaSlowBlock)
	if !ok || r2.metric.RowsAffected != 3 || r2.metric.DurationMs != 1500 || r2.SqlTimestamp != "2026-11-17 10:00:01.000" || r2.metric.SQLText != "UPDATE t SET a = 1;" || r2.DbUser != "root" {
		t.Fatalf("MariaDB bloğu: %+v %+v", r2, r2.metric)
	}
	for _, bad := range []string{"# Time: x\nSELECT 1", "SELECT 1", "# User@Host: a[a] @ [1.2.3.4]\n# Query_time: x Lock_time: y"} {
		if _, ok := parseMySQLSlowBlock(bad); ok {
			t.Fatalf("blok olmamalıydı: %q", bad)
		}
	}
}

func TestMySQLSlowViaCloudWatchAndFilebeat(t *testing.T) {
	raws, unparsed := decodeCloudWatchEvents([]any{map[string]any{"timestamp": float64(1794909600000), "message": mysql80SlowBlock}}, "/aws/rds/instance/qs-my/slowquery", "qs-my")
	if len(raws) != 1 || len(unparsed) != 0 || raws[0].metric == nil || raws[0].ServerHostname != "qs-my" {
		t.Fatalf("CloudWatch slowquery: %+v kuyruk=%d", raws, len(unparsed))
	}
	fb, ok := tryDecodeFilebeat(wrapEnvelopeJSON(mysql80SlowBlock))
	if !ok || fb.metric == nil || fb.ServerHostname != "dbowner.corp.example" || fb.Source != "filebeat:dbowner.corp.example" {
		t.Fatalf("Filebeat slow log: %+v", fb)
	}
}

func TestAzureMySQLSlowLogs(t *testing.T) {
	rec := `{"time":"2026-11-17T10:00:00.000Z","resourceId":"` + azMyRid + `","category":"MySqlSlowLogs","operationName":"LogEvent",` +
		`"properties":{"query_time_d":3.25,"lock_time_d":0.001,"rows_sent_d":7,"rows_examined_d":99000,"thread_id_d":812,"sql_text_s":"select * from big",` +
		`"host_s":"10.1.2.3","db_s":"shop","user_host_s":"app[app] @  [10.1.2.3]","start_time_t":"2026-11-17T09:59:56.750Z"}}`
	evs := decodeAzure(t, rec)
	if len(evs) != 1 || evs[0].metric == nil {
		t.Fatalf("MySqlSlowLogs ayrışmadı: %+v", evs)
	}
	e := evs[0]
	if e.metric.DurationMs != 3250 || e.metric.RowsReturned != 7 || e.metric.RowsExamined != 99000 || e.SessionId != "812" || e.DbName != "shop" ||
		e.DbUser != "app" || e.ClientIp != "10.1.2.3" || e.ServerHostname != "qs-my" || e.metric.SQLText != "select * from big" || e.RawPayload == "" {
		t.Fatalf("alanlar: %+v %+v", e, e.metric)
	}
}

const mongoSlowSample = `{"t":{"$date":"2026-11-17T10:00:00.123+00:00"},"s":"I","c":"COMMAND","id":51803,"ctx":"conn123","msg":"Slow query",` +
	`"attr":{"type":"command","ns":"sales.orders","appName":"app1","command":{"find":"orders","filter":{"x":1}},"planSummary":"COLLSCAN",` +
	`"keysExamined":0,"docsExamined":5000,"nreturned":12,"durationMillis":150,"remote":"10.0.0.9:51234"}}`

func TestMongoSlowQueryViaFilebeat(t *testing.T) {
	r, ok := tryDecodeFilebeat(wrapEnvelope(mongoSlowSample))
	if !ok || !r.IsParsed || r.metric == nil {
		t.Fatalf("Slow query ayrışmadı: %+v", r)
	}
	m := r.metric
	if m.Kind != MetricMongoSlow || m.DurationMs != 150 || m.RowsReturned != 12 || m.RowsExamined != 5000 || m.KeysExamined != 0 || m.PlanSummary != "COLLSCAN" {
		t.Fatalf("ölçüler: %+v", m)
	}
	if r.SessionId != "123" || r.ClientIp != "10.0.0.9" || r.DbName != "sales" || r.Objects != "orders" || r.SourceProgram != "app1" || r.SqlTimestamp != "2026-11-17 10:00:00.123" {
		t.Fatalf("alanlar: %+v", r)
	}
	// An audit line (atype) is still an event.
	if a, ok := tryDecodeFilebeat(wrapEnvelope(mongoInsertAudit)); !ok || a.metric != nil || !a.IsParsed {
		t.Fatalf("denetim satırı ölçüm olmamalı: %+v", a)
	}
}

// End to end (real CH): while off no measurement is written and no event is written either (it is counted); while on it is written; on redelivery a single row;
// when the rate limit is exceeded the excess is counted.
func TestFlushMetricsOnClickHouse(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := conn.Exec(ctx, `CREATE TABLE activity_migrations (name String, completed_at DateTime64(3)) ENGINE = ReplacingMergeTree(completed_at) ORDER BY name`); err != nil {
		t.Fatal(err)
	}
	if !db.EnsureSessionMetricTables(ctx, conn) {
		t.Fatal("tablolar kurulamadı")
	}
	_ = takeDrops()
	t.Cleanup(func() { _ = takeDrops(); SetSlowlogSettings(SlowlogSettings{}) })
	metricTable.mu.Lock()
	metricTable.ok, metricTable.checkedAt = false, time.Time{}
	metricTable.mu.Unlock()

	w := NewTestIngestionWorker(conn)
	mk := func() []RawLog {
		a, _ := tryDecodeFilebeat(wrapEnvelopeJSON(mysql80SlowBlock))
		b, _ := tryDecodeFilebeat(wrapEnvelope(mongoSlowSample))
		return []RawLog{a, b}
	}
	count := func() (n uint64) {
		if err := conn.QueryRow(ctx, "SELECT count() FROM statement_metrics_v1 FINAL").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return
	}
	events := func() (n uint64) {
		if err := conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return
	}

	SetSlowlogSettings(SlowlogSettings{})
	if err := w.FlushBatchForTest(ctx, mk()); err != nil {
		t.Fatal(err)
	}
	if count() != 0 || events() != 0 {
		t.Fatalf("kapalıyken ölçüm %d, olay %d (0 beklenir)", count(), events())
	}
	if dropsFor(DropKindSlowlog, "mysql_slow:off") != 1 || dropsFor(DropKindSlowlog, "mongo_slow:off") != 1 {
		t.Fatal("kapalıyken atılanlar sayılmalı")
	}

	SetSlowlogSettings(SlowlogSettings{MySQLSlow: true, MongoSlow: true})
	for i := 0; i < 2; i++ { // ikinci tur: yeniden teslim
		if err := w.FlushBatchForTest(ctx, mk()); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(); n != 2 {
		t.Fatalf("açıkken ölçüm %d, beklenen 2 (yeniden teslim tekil)", n)
	}
	if events() != 0 {
		t.Fatal("ölçüm olay tablosuna girmemeli")
	}
	var dur float64
	var rows int64
	var qh string
	if err := conn.QueryRow(ctx, "SELECT duration_ms, rows_examined, query_hash FROM statement_metrics_v1 FINAL WHERE kind = 'mysql_slow'").Scan(&dur, &rows, &qh); err != nil {
		t.Fatal(err)
	}
	if dur != 2000.213 || rows != 1500 || qh == "" {
		t.Fatalf("satır: %v %v %q", dur, rows, qh)
	}

	// Rate limit: 1 per second.
	SetSlowlogSettings(SlowlogSettings{MySQLSlow: true, RatePerSec: 1})
	metricLimit.mu.Lock()
	metricLimit.sec, metricLimit.n = 0, map[string]int{}
	metricLimit.mu.Unlock()
	var burst []RawLog
	for i := 0; i < 5; i++ {
		r, _ := parseMySQLSlowBlock(strings.Replace(mysql80SlowBlock, "Id:    25", "Id:    "+string(rune('a'+i)), 1))
		burst = append(burst, r)
	}
	if err := w.FlushBatchForTest(ctx, burst); err != nil {
		t.Fatal(err)
	}
	if dropsFor(DropKindSlowlog, "mysql_slow:rate") < 3 {
		t.Fatalf("hız sınırı aşımı sayılmalı: %d", dropsFor(DropKindSlowlog, "mysql_slow:rate"))
	}
}

// wrapEnvelopeJSON: a Filebeat envelope with correct JSON escaping for a multi-line message (wrapEnvelope's escaping does not cover newlines).
func wrapEnvelopeJSON(message string) []byte {
	b, _ := json.Marshal(message)
	return []byte(strings.Replace(string(wrapEnvelope("X")), `"message":"X"`, `"message":`+string(b), 1))
}

func TestStripMongoCommandNoise(t *testing.T) {
	in := `{"find":"orders","filter":{"x":1,"lsid":"keep-nested"},"lsid":{"id":{"$uuid":"abc"}},"$clusterTime":{"clusterTime":1},"$db":"sales","maxTimeMS":10,"limit":5}`
	got := stripMongoCommandNoise(json.RawMessage(in))
	want := `{"find":"orders","filter":{"x":1,"lsid":"keep-nested"},"limit":5}`
	if got != want {
		t.Fatalf("got %s want %s", got, want)
	}
	if bad := stripMongoCommandNoise(json.RawMessage(`[1,2]`)); bad != `[1,2]` {
		t.Fatalf("non-object must pass through: %s", bad)
	}
}
