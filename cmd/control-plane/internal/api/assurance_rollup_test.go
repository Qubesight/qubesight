// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// testGM sets up a manager with the production schema in a single-use ClickHouse database.
func testGM(t *testing.T) (*GuardiumManager, clickhouse.Conn) {
	t.Helper()
	conn := testutil.ClickHouse(t)
	gm := &GuardiumManager{Repo: &db.ClickHouseRepo{Conn: conn}}
	// The summary layer keeps state at process level; each test starts clean with its own database.
	dashTablesDone.Store(false)
	dashStatusVal.Store(dashStatus{})
	if err := gm.ensureFidelityColumns(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The test database has no restore mapping tables: the active verb/object expressions reduce to the raw columns.
	oldVerb, oldObj := guardiumEffectiveVerbExpr, guardiumEffectiveObjectsExpr
	guardiumEffectiveVerbExpr, guardiumEffectiveObjectsExpr = "verb", "objects"
	t.Cleanup(func() { guardiumEffectiveVerbExpr, guardiumEffectiveObjectsExpr = oldVerb, oldObj })
	return gm, conn
}

type testEvent struct {
	ts          string // sql_timestamp
	reqType     string
	user        string
	ip          string
	verb        string
	sql         string
	objects     string
	db          string
	serverType  string
	serverIP    string
	succeeded   string
	eventCount  int
	rule        string
	severity    string
	receivedAgo time.Duration
	receivedNow bool          // received_at = now (like a live stream)
	tsAgo       time.Duration // sql_timestamp = now - tsAgo (if ts is empty)
	source      string
	serverHost  string
	serverPort  string
	serviceName string
	// Session/detail fields (user mindmap tests); if empty the old defaults are kept.
	sessionID       string
	sessionStart    string
	sessionEnd      string
	program         string
	clientHost      string
	risk            uint8
	errText         string
	policy          string
	responseTime    string
	recordsAffected string
}

func insertEvents(t *testing.T, conn clickhouse.Conn, evs []testEvent) {
	t.Helper()
	ctx := context.Background()
	for i, e := range evs {
		if e.reqType == "" {
			e.reqType = "DB_SQL"
		}
		if e.eventCount == 0 {
			e.eventCount = 1
		}
		if e.succeeded == "" {
			e.succeeded = "TRUE"
		}
		if e.receivedAgo == 0 && !e.receivedNow {
			e.receivedAgo = 10 * time.Minute
		}
		ts := time.Now().UTC().Add(-e.tsAgo)
		if e.ts != "" {
			ts = parseTS(t, e.ts)
		}
		src := e.source
		if src == "" {
			src = "test"
		}
		sid := e.sessionID
		switch sid {
		case "":
			sid = fmt.Sprintf("s%d", i%3)
		case "-": // a truly empty session id (records with no session information)
			sid = ""
		}
		err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, client_ip, verb, sql_query, objects, db_name,
			server_type, server_ip, server_hostname, succeeded, event_count, rule_description, severity, source, session_id, server_port, service_name,
			session_start, session_end, program, client_hostname, risk_score, error, policy_name, response_time, records_affected)
			VALUES (generateUUIDv4(), now64(3) - toIntervalSecond(?), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			int(e.receivedAgo.Seconds()), ts, e.reqType, e.user, e.ip, e.verb, e.sql, e.objects, e.db, e.serverType, e.serverIP, e.serverHost, e.succeeded, uint32(e.eventCount),
			e.rule, e.severity, src, sid, e.serverPort, e.serviceName,
			e.sessionStart, e.sessionEnd, e.program, e.clientHost, e.risk, e.errText, e.policy, e.responseTime, e.recordsAffected)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func parseTS(t *testing.T, s string) time.Time {
	t.Helper()
	tm, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	return tm
}

func TestOpClassExpressionMapsRealVerbs(t *testing.T) {
	gm, conn := testGM(t)
	_ = gm
	ctx := context.Background()
	cases := map[string]string{
		"SELECT": "SELECT", "select": "SELECT", "WITH": "SELECT", "show": "SELECT", "find": "SELECT", "aggregate": "SELECT", "GET": "SELECT",
		"INSERT": "INSERT", "insert": "INSERT", "insertMany": "INSERT", "replace": "INSERT",
		"UPDATE": "UPDATE", "update": "UPDATE", "MERGE": "UPDATE", "findAndModify": "UPDATE",
		"DELETE": "DELETE", "delete": "DELETE", "remove": "DELETE", "deleteMany": "DELETE",
		"TRUNCATE": "TRUNCATE", "truncate": "TRUNCATE",
		"CREATE": "DDL", "create event session": "DDL", "ALTER": "DDL", "DROP": "DDL", "dropDatabase": "DDL", "createIndex": "DDL",
		"GRANT": "DCL", "revoke": "DCL", "createUser": "DCL", "dropUser": "DCL",
		"EXEC": "EXEC", "execute": "EXEC", "call": "EXEC", "sp_server_info": "EXEC",
		// v3: transaction control, session, stream and management commands are classified too; OTHER only for an empty verb/text.
		"SET": "SESSION", "use": "SESSION", "BEGIN": "TCL", "COMMIT": "TCL", "DECLARE": "PROC", "if": "PROC", "DBCC CHECKDB": "ADMIN", "__CB GET": "ADMIN",
		"SET PASSWORD": "DCL", "ALTER SESSION": "SESSION", "": "OTHER",
	}
	for verb, want := range cases {
		var got string
		q := fmt.Sprintf(`SELECT %s FROM (SELECT ? AS verb, '' AS sql_query)`, opClassExpr(opVerbExprNow()))
		if err := conn.QueryRow(ctx, q, verb).Scan(&got); err != nil {
			t.Fatalf("%q: %v", verb, err)
		}
		if got != want {
			t.Errorf("verb %q → %s, beklenen %s", verb, got, want)
		}
	}
	// If the verb is empty the first word of the SQL is used.
	for sql, want := range map[string]string{"  DELETE FROM cards": "DELETE", "\nselect 1": "SELECT", "/* c */ INSERT INTO t": "OTHER", "GRANT ALL ON x": "DCL"} {
		var got string
		if err := conn.QueryRow(ctx, fmt.Sprintf(`SELECT %s FROM (SELECT '' AS verb, ? AS sql_query)`, opClassExpr(opVerbExprNow())), sql).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("sql %q → %s, beklenen %s", sql, got, want)
		}
	}
	// If the producer's verb field is not an operation the first word of the command/SQL is used (MongoDB audit type authCheck, Azure SQL action
	// BATCH COMPLETED); if it is a known verb the verb wins.
	for _, c := range []struct{ verb, sql, want string }{
		{"authCheck", `insert crm.customers {"insert":"customers"}`, "INSERT"},
		{"authCheck", "delete crm.customers {}", "DELETE"},
		{"authCheck", "find crm.customers {}", "SELECT"},
		{"authCheck", `update crm.customers {"update":"customers"}`, "UPDATE"},
		{"authCheck", `setParameter {"auditAuthorizationSuccess":false}`, "ADMIN"},
		{"BATCH COMPLETED", "DELETE FROM customers WHERE id < 100", "DELETE"},
		{"RPC COMPLETED", "EXEC sp_who", "EXEC"},
		{"SELECT", "DELETE FROM customers", "SELECT"},
		{"hello", "admin.$cmd.hello({})", "SESSION"},
		{"hello", "", "SESSION"},
		{"q", "q", "EXEC"}, // bare name statement: a T-SQL procedure call
		{"", "sp_who2;", "EXEC"},
		{"authCheck", "", "OTHER"}, // producer type, no command: theoretical fallback
	} {
		var got string
		if err := conn.QueryRow(ctx, fmt.Sprintf(`SELECT %s FROM (SELECT ? AS verb, ? AS sql_query)`, opClassExpr(opVerbExprNow())), c.verb, c.sql).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("verb %q + sql %q → %s, beklenen %s", c.verb, c.sql, got, c.want)
		}
	}
	// Engine normalisation and asset identity.
	for st, want := range map[string]string{"MS SQL SERVER": "SQLSERVER", "MSSQL": "SQLSERVER", "POSTGRESQL": "POSTGRESQL", "POSTGRE": "POSTGRESQL", "MONGODB": "MONGODB", "COUCHBASE": "COUCHBASE", "MYSQL": "MYSQL", "ORACLE": "ORACLE", "HANA": "HANA", "CLICKHOUSE": "CLICKHOUSE", "": "UNKNOWN", "Teradata": "TERADATA"} {
		var got string
		if err := conn.QueryRow(ctx, fmt.Sprintf(`SELECT %s FROM (SELECT ? AS server_type)`, engineExpr), st).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("engine %q → %s, beklenen %s", st, got, want)
		}
	}
	for _, c := range []struct{ ip, host, src, want string }{{"10.0.0.5", "h", "s", "10.0.0.5"}, {"0.0.0.0", "dbhost", "s", "dbhost"}, {"", "", "restore:c1", "restore:c1"}, {"N/A", "N/A", "src", "src"},
		// A local address is not an identity (MongoDB audit line): falls back to the host name, and if that is absent to the source.
		{"127.0.0.1", "mongo-1", "filebeat:mongo-1", "mongo-1"}, {"::1", "", "filebeat:mongo-2", "filebeat:mongo-2"}, {"localhost", "h", "s", "h"}} {
		var got string
		if err := conn.QueryRow(ctx, fmt.Sprintf(`SELECT %s FROM (SELECT ? AS server_ip, ? AS server_hostname, ? AS source)`, assetExpr), c.ip, c.host, c.src).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("asset %+v → %s", c, got)
		}
	}
}

func TestRollupBuildsObjectAccessAndAssetTables(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	insertEvents(t, conn, []testEvent{
		{ts: "2026-10-01 10:05:00", user: "ali", verb: "DELETE", sql: "DELETE FROM customers WHERE id=1", objects: "customers", db: "crm", serverType: "MS SQL SERVER", serverIP: "10.0.0.1"},
		{ts: "2026-10-01 10:20:00", user: "ali", verb: "DELETE", sql: "DELETE FROM customers WHERE id=2", objects: "customers", db: "crm", serverType: "MSSQL", serverIP: "10.0.0.1", eventCount: 5},
		{ts: "2026-10-01 10:25:00", user: "veli", verb: "SELECT", sql: "SELECT * FROM customers c JOIN orders o", objects: "customers, orders", db: "crm", serverType: "MSSQL", serverIP: "10.0.0.1", succeeded: "FALSE"},
		{ts: "2026-10-01 11:00:00", user: "ayse", verb: "insert", sql: "insert into payments", objects: "payments", db: "pay", serverType: "POSTGRE", serverIP: "10.0.0.2"},
		{ts: "2026-10-01 11:10:00", user: "admin", verb: "GRANT", sql: "GRANT ALL ON payments TO x", objects: "payments", db: "pay", serverType: "POSTGRESQL", serverIP: "10.0.0.2"},
		{ts: "2026-10-01 11:30:00", user: "mongo", verb: "dropDatabase", sql: "", objects: "inventory", db: "shop", serverType: "MONGODB", serverIP: "10.0.0.3"},
		{ts: "2026-10-01 11:40:00", reqType: "SESSION_CONNECT", user: "bob", serverType: "MONGODB", serverIP: "10.0.0.3"},
		{ts: "2026-10-01 12:00:00", reqType: "GUARDIUM_LOGIN", user: "cli", serverType: "GUARDIUM", serverIP: "N/A"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	type row struct {
		asset, engine, db, obj, user, op string
		events, failed                   uint64
	}
	rows, err := conn.Query(ctx, `SELECT asset, engine, db_name, obj, db_user, op, sum(events), sum(failed) FROM dash_object_access GROUP BY asset, engine, db_name, obj, db_user, op ORDER BY obj, db_user, op`)
	if err != nil {
		t.Fatal(err)
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.asset, &r.engine, &r.db, &r.obj, &r.user, &r.op, &r.events, &r.failed); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	rows.Close()
	want := []row{
		{"10.0.0.1", "SQLSERVER", "crm", "customers", "ali", "DELETE", 6, 0},  // two rows: 1 + 5 executions (MSSQL and MS SQL SERVER are the same engine)
		{"10.0.0.1", "SQLSERVER", "crm", "customers", "veli", "SELECT", 1, 1}, // failed read
		{"10.0.0.3", "MONGODB", "shop", "inventory", "mongo", "DDL", 1, 0},
		{"10.0.0.1", "SQLSERVER", "crm", "orders", "veli", "SELECT", 1, 1}, // "customers, orders" is split in two
		{"10.0.0.2", "POSTGRESQL", "pay", "payments", "admin", "DCL", 1, 0},
		{"10.0.0.2", "POSTGRESQL", "pay", "payments", "ayse", "INSERT", 1, 0},
	}
	if len(got) != len(want) {
		t.Fatalf("satır sayısı %d, beklenen %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("satır %d: %+v, beklenen %+v", i, got[i], want[i])
		}
	}
	// Asset hourly summary: Guardium self-audit excluded, session rows included.
	arows, err := conn.Query(ctx, `SELECT asset, engine, sum(events) FROM dash_asset_hourly GROUP BY asset, engine ORDER BY asset`)
	if err != nil {
		t.Fatal(err)
	}
	var assets []string
	for arows.Next() {
		var a, e string
		var n uint64
		_ = arows.Scan(&a, &e, &n)
		assets = append(assets, fmt.Sprintf("%s/%s/%d", a, e, n))
	}
	arows.Close()
	if strings.Join(assets, ",") != "10.0.0.1/SQLSERVER/3,10.0.0.2/POSTGRESQL/2,10.0.0.3/MONGODB/2" {
		t.Fatalf("varlıklar: %v", assets)
	}
	// Second round: when there is no new data the summaries do not change (no double counting).
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	var total uint64
	_ = conn.QueryRow(ctx, `SELECT sum(events) FROM dash_object_access`).Scan(&total)
	if total != 6+1+1+1+1+1 {
		t.Fatalf("tekrar işleme sayıyı değiştirdi: %d", total)
	}
}

func TestAssuranceBackfillFillsNewTablesFromHistory(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	insertEvents(t, conn, []testEvent{
		{ts: "2026-09-01 10:00:00", user: "ali", verb: "DELETE", objects: "customers", db: "crm", serverType: "MSSQL", serverIP: "10.0.0.1"},
		{ts: "2026-09-02 10:00:00", user: "ali", verb: "INSERT", objects: "customers", db: "crm", serverType: "MSSQL", serverIP: "10.0.0.1"},
	})
	// Old installation: the checkpoint exists but the new tables are empty. First build everything with a normal round, then empty the new tables.
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tbl := range []string{"dash_object_access", "dash_asset_hourly", "dash_meta"} {
		if err := conn.Exec(ctx, "TRUNCATE TABLE "+tbl); err != nil {
			t.Fatal(err)
		}
	}
	var wm int64
	_ = conn.QueryRow(ctx, "SELECT watermark FROM dash_checkpoint FINAL ORDER BY updated DESC LIMIT 1").Scan(&wm)
	if err := gm.assuranceBackfill(ctx, wm); err != nil {
		t.Fatal(err)
	}
	var n uint64
	_ = conn.QueryRow(ctx, `SELECT sum(events) FROM dash_object_access`).Scan(&n)
	if n != 2 {
		t.Fatalf("geriye dönük doldurma: %d", n)
	}
	// The second call adds nothing because of the flag.
	if err := gm.assuranceBackfill(ctx, wm); err != nil {
		t.Fatal(err)
	}
	_ = conn.QueryRow(ctx, `SELECT sum(events) FROM dash_object_access`).Scan(&n)
	if n != 2 {
		t.Fatalf("bayrak tekrar doldurmayı engellemeli: %d", n)
	}
}
