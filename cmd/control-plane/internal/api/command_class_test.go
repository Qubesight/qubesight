// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/cmdclass"
)

// The command class and the operation class derive from the same verb table: MongoDB/Couchbase verbs are also classified, the command class is a
// coarse grouping of the operation class. Negative check: the old (v1) expression counted MongoDB find as OTHER.
func TestCommandClassUnifiedWithOperationClass(t *testing.T) {
	_, conn := testGM(t)
	ctx := context.Background()
	cases := []struct{ verb, sql, want string }{
		{"find", "", "SELECT"}, {"aggregate", "", "SELECT"}, {"getMore", "", "SELECT"}, {"listCollections", "", "SELECT"}, {"count", "", "SELECT"},
		{"insert", "", "DML"}, {"update", "", "DML"}, {"delete", "", "DML"}, {"findAndModify", "", "DML"}, {"remove", "", "DML"},
		{"lookupIn", "", "SELECT"}, {"mutateIn", "", "DML"}, {"upsert", "", "DML"}, {"GET", "", "SELECT"},
		{"createIndexes", "", "DDL"}, {"drop", "", "DDL"}, {"TRUNCATE", "", "DDL"}, {"createUser", "", "DCL"},
		{"SELECT", "", "SELECT"}, {"UNION", "", "SELECT"}, {"MERGE", "", "DML"}, {"create event session", "", "DDL"}, {"GRANT", "", "DCL"},
		{"COMMIT", "", "TCL"}, {"begin", "", "TCL"}, {"EXEC", "", "EXEC"}, {"sp_who", "", "EXEC"},
		{"authCheck", "find crm.customers {}", "SELECT"}, {"BATCH COMPLETED", "DELETE FROM t", "DML"},
		{"SET", "", "SESSION"}, {"hello", "", "SESSION"}, {"", "select 1", "SELECT"}, {"", "", ""},
	}
	for _, c := range cases {
		var cmd, op string
		q := fmt.Sprintf(`SELECT %s, %s FROM (SELECT ? AS verb, ? AS sql_query, 'test' AS source)`, commandClassExpr(), opClassExpr(opVerbExprNow()))
		if err := conn.QueryRow(ctx, q, c.verb, c.sql).Scan(&cmd, &op); err != nil {
			t.Fatalf("%+v: %v", c, err)
		}
		if cmd != c.want {
			t.Errorf("verb %q sql %q → komut sınıfı %q, beklenen %q", c.verb, c.sql, cmd, c.want)
		}
		// Consistency with the operation class (an empty verb is empty only in the command class, OTHER in the operation class).
		if c.want != "" && cmdclass.CommandClass(op) != cmd {
			t.Errorf("verb %q: işlem sınıfı %s (→ %s) ile komut sınıfı %s ayrıştı", c.verb, op, cmdclass.CommandClass(op), cmd)
		}
	}
	var legacy string
	if err := conn.QueryRow(ctx, fmt.Sprintf(`SELECT %s FROM (SELECT 'find' AS verb, '' AS sql_query, 'test' AS source)`, legacyCommandClassV1())).Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	if legacy != "OTHER" {
		t.Fatalf("negatif kontrol: eski ifade find → %q (OTHER beklenir)", legacy)
	}
}

// v3 (9 November, "no command should be left outside"): every verb that fell into OTHER in the lab (dash_facts_hourly, DB_SQL/DB_ACCESS) falls into a class;
// BEGIN/ROLLBACK is TCL. Each row: read time (ClickHouse command class + operation class), prefilter (the report's command_class filter must not
// miss a candidate row), write time (the worker's query_category, the same table) and negative check (the v2 expression counted this row as OTHER).
func TestCommandClassV3ClassifiesEveryObservedCommand(t *testing.T) {
	_, conn := testGM(t)
	ctx := context.Background()
	cases := []struct{ verb, sql, want, v2 string }{
		// TCL
		{"BEGIN", "BEGIN READ ONLY", "TCL", "TCL"}, {"ROLLBACK", "ROLLBACK", "TCL", "TCL"}, {"", "BEGIN TRAN", "TCL", "TCL"},
		{"", "START TRANSACTION", "TCL", "TCL"}, {"SAVEPOINT", "", "TCL", "TCL"}, {"RELEASE", "RELEASE SAVEPOINT a", "TCL", "OTHER"},
		{"commitTransaction", "", "TCL", "OTHER"}, {"", "SET TRANSACTION ISOLATION LEVEL READ COMMITTED", "TCL", "OTHER"},
		{"BATCH COMPLETED", "COMMIT", "TCL", "OTHER"},
		// SESSION
		{"SET", "SET NOCOUNT ON", "SESSION", "OTHER"}, {"set", "", "SESSION", "OTHER"}, {"SET NAMES", "SET NAMES utf8mb4", "SESSION", "OTHER"},
		{"use", "use [master]", "SESSION", "OTHER"}, {"USE DATABASE", "", "SESSION", "OTHER"}, {"hello", "", "SESSION", "OTHER"},
		{"isMaster", "", "SESSION", "OTHER"}, {"ismaster", "", "SESSION", "OTHER"}, {"ping", "", "SESSION", "OTHER"},
		{"saslStart", "", "SESSION", "OTHER"}, {"saslContinue", "", "SESSION", "OTHER"}, {"endSessions", "", "SESSION", "OTHER"},
		{"whatsmyuri", "", "SESSION", "OTHER"}, {"connectionStatus", "", "SESSION", "OTHER"}, {"SESSION_STARTED", "SESSION_STARTED", "SESSION", "OTHER"},
		{"revert", "revert;", "SESSION", "OTHER"}, {"ALTER SESSION", "alter session set nls_date_format = 'YYYY'", "SESSION", "DDL"},
		{"The specified bucket was selected", "select bucket", "SESSION", "SELECT"},
		{`ADMIN.$CMD.FIND({'ISMASTER':1,'HELLOOK':TRUE,'CLIENT':{'APPLICATION':{'NAME':'MONGOSH`, "", "SESSION", "OTHER"},
		// PROC
		{"if", "if serverproperty(?) = ? begin exec sp_executesql N'x' end", "PROC", "OTHER"}, {"IF", "", "PROC", "OTHER"}, {"If", "", "PROC", "OTHER"},
		{"DECLARE", "DECLARE @x int", "PROC", "OTHER"}, {"declare", "declare l_schema varchar2(10); begin null; end;", "PROC", "OTHER"},
		{"WHILE", "", "PROC", "OTHER"}, {"DO, BEGIN, IF, SELECT, CREATE ROLE", "DO $$ BEGIN IF NOT EXISTS (SELECT 1) THEN CREATE ROLE x; END IF; END $$", "PROC", "OTHER"},
		{"", "BEGIN TRY SELECT 1 END TRY", "PROC", "TCL"}, {"", "if exists (select 1) print 'x'", "PROC", "OTHER"},
		// ADMIN
		{"__CB GET", "__CB GET /_prometheusMetricsHigh?timeout=10000", "ADMIN", "OTHER"}, {"__CB", "__CB GET /_prometheusMetricsHigh", "ADMIN", "OTHER"},
		{"__CB POST", "", "ADMIN", "OTHER"}, {"__CB PUT", "", "ADMIN", "OTHER"},
		{"Request to fetch eventing function stats", "Fetch Stats", "ADMIN", "OTHER"}, {"Request to fetch eventing functions", "List Function", "ADMIN", "OTHER"},
		{"LIST", "List Function", "ADMIN", "OTHER"}, {"DBCC TRACESTATUS", "DBCC TRACESTATUS(-1)", "ADMIN", "OTHER"},
		{"BACKUP DATABASE", "", "ADMIN", "OTHER"}, {"STARTUP", "STARTUP", "ADMIN", "OTHER"}, {"FLUSH", "FLUSH PRIVILEGES", "ADMIN", "OTHER"},
		{"ANALYZE", "ANALYZE", "ADMIN", "OTHER"}, {"INSTALL PLUGIN", "", "ADMIN", "OTHER"}, {"", "VACUUM ANALYZE t", "ADMIN", "OTHER"},
		{"", "CHECKPOINT", "ADMIN", "OTHER"}, {"", "KILL 53", "ADMIN", "OTHER"}, {"", "ALTER SYSTEM SET x = 1", "ADMIN", "DDL"},
		{"dbStats", "", "ADMIN", "OTHER"}, {"usersInfo", "", "ADMIN", "OTHER"}, {"rolesInfo", "", "ADMIN", "OTHER"}, {"buildInfo", "", "ADMIN", "OTHER"},
		{"buildinfo", "", "ADMIN", "OTHER"}, {"getParameter", "", "ADMIN", "OTHER"}, {"collStats", "", "ADMIN", "OTHER"}, {"atlasVersion", "", "ADMIN", "OTHER"},
		{"getLog", "", "ADMIN", "OTHER"}, {"getCmdLineOpts", "", "ADMIN", "OTHER"}, {"replSetGetStatus", "", "ADMIN", "OTHER"}, {"hostInfo", "", "ADMIN", "OTHER"},
		{"top", "admin.$cmd.top({'top':1})", "ADMIN", "OTHER"},
		// DCL / EXEC
		{"SET PASSWORD", "SET PASSWORD FOR x = 'y'", "DCL", "OTHER"},
		{"[Alexdb]", "[Alexdb].[sys].sp_schemata_rowset  '',''", "EXEC", "OTHER"}, {"[sys]", "[sys].sp_provider_types_100_rowset  null,null", "EXEC", "OTHER"},
		{"q", "q", "EXEC", "OTHER"},
		// Unchanged ones
		{"COPY", "COPY public.actor FROM stdin", "DML", "DML"}, {"SHOW", "show listen_addresses", "SELECT", "SELECT"},
		{"CREATE DATABASE", "CREATE DATABASE pagila", "DDL", "DDL"}, {"COMMENT", "COMMENT ON TABLE x IS NULL", "DDL", "DDL"},
	}
	q := fmt.Sprintf(`SELECT %s, %s, %s FROM (SELECT ? AS verb, ? AS sql_query, 'test' AS source)`, commandClassExpr(), opClassExpr(opVerbExprNow()), legacyCommandClassV2())
	for _, c := range cases {
		var cmd, op, v2 string
		if err := conn.QueryRow(ctx, q, c.verb, c.sql).Scan(&cmd, &op, &v2); err != nil {
			t.Fatalf("%+v: %v", c, err)
		}
		if cmd != c.want {
			t.Errorf("verb %q sql %q → komut sınıfı %q, beklenen %q", c.verb, c.sql, cmd, c.want)
		}
		if cmdclass.CommandClass(op) != cmd {
			t.Errorf("verb %q: işlem sınıfı %s komut sınıfı %s ile ayrıştı", c.verb, op, cmd)
		}
		if v2 != c.v2 {
			t.Errorf("negatif kontrol: v2 ifadesi verb %q sql %q → %q, beklenen %q", c.verb, c.sql, v2, c.v2)
		}
		// The cheap prefilter of the report's command_class filter must pass this row as a candidate.
		pf, pa := commandClassPrefilter("verb", []string{c.want})
		if pf == "" {
			t.Fatalf("%s sınıfı için ön süzgeç yok", c.want)
		}
		var pass uint8
		if err := conn.QueryRow(ctx, `SELECT `+pf+` FROM (SELECT ? AS verb, ? AS sql_query, 1 AS meta_resolved, 'test' AS source, '' AS construct_id, '' AS objects)`, append(pa, c.verb, c.sql)...).Scan(&pass); err != nil {
			t.Fatalf("ön süzgeç %+v: %v", c, err)
		}
		if pass != 1 {
			t.Errorf("ön süzgeç verb %q sql %q satırını %s sınıfından eliyor", c.verb, c.sql, c.want)
		}
		// Write time: the worker classifies the start of the text from the same table (the verb, otherwise the SQL).
		goClass := cmdclass.CommandClass(cmdclass.OpClass(c.verb))
		if goClass == "" {
			goClass = cmdclass.CommandClass(cmdclass.SQLOpClass(c.sql))
		}
		if goClass != c.want {
			t.Errorf("Go sınıflaması verb %q sql %q → %q, beklenen %q", c.verb, c.sql, goClass, c.want)
		}
	}
}

// Every word of the table falls into the same class in ClickHouse (read time) and in Go (write time): the patterns of the two layers cannot diverge.
func TestCommandClassTableAgreesBetweenClickHouseAndGo(t *testing.T) {
	_, conn := testGM(t)
	ctx := context.Background()
	var words []string
	for _, r := range cmdclass.Rules {
		words = append(words, r.Words...)
		for _, p := range r.Prefixes {
			words = append(words, p+"X")
		}
	}
	rows, err := conn.Query(ctx, `SELECT w, `+opClassOf(opClassesNow(), "upper(w)")+` FROM (SELECT arrayJoin(?) AS w)`, words)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var w, ch string
		if err := rows.Scan(&w, &ch); err != nil {
			t.Fatal(err)
		}
		n++
		if g := cmdclass.OpClass(w); g != ch || ch == "OTHER" {
			t.Errorf("%q: ClickHouse %s, Go %s", w, ch, g)
		}
		if lw := strings.ToLower(w); cmdclass.OpClass(lw) != ch {
			t.Errorf("%q küçük harfle: Go %s", lw, cmdclass.OpClass(lw))
		}
	}
	if n != len(words) {
		t.Fatalf("%d/%d sözcük", n, len(words))
	}
}

// The v2 summaries (BEGIN/SET/IF/__CB... OTHER) are repaired once on the move to v3: the home page and the Audit dashboard show the new classes, a day
// whose class does not change is not written to the queue; an access row without command text counts as "no command text" (NONE), not "Other".
func TestCommandClassBackfillV2ToV3(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	if err := gm.Repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	insertEvents(t, conn, []testEvent{
		{tsAgo: 2 * time.Hour, user: "app", db: "pg", verb: "BEGIN", sql: "BEGIN READ ONLY"},
		{tsAgo: 2 * time.Hour, user: "app", db: "pg", verb: "SET", sql: "SET application_name = 'x'"},
		{tsAgo: 2 * time.Hour, user: "app", db: "ms", verb: "if", sql: "if exists (select 1) select 2"},
		{tsAgo: 2 * time.Hour, user: "app", db: "cb", verb: "__CB GET", sql: "__CB GET /_prometheusMetricsHigh", serverType: "COUCHBASE"},
		{tsAgo: 2 * time.Hour, reqType: "DB_ACCESS", user: "app", db: "ms", verb: "", sql: ""},
		{ts: "2026-01-05 10:00:00", user: "app", db: "pg", verb: "SELECT", sql: "SELECT 1"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	// The state v2 left behind: v2 class in the summaries, the v2 marker exists, the v3 marker does not.
	if err := conn.Exec(ctx, "TRUNCATE TABLE dash_facts_hourly"); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, strings.Replace(dashFactsSQL("1 = 1"), commandClassExpr(), legacyCommandClassV2(), 1)); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, "ALTER TABLE dash_meta DELETE WHERE k = ? SETTINGS mutations_sync = 2", commandClassVersion); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, "INSERT INTO dash_meta (k, v) VALUES (?, '1')", commandClassVersionV2); err != nil {
		t.Fatal(err)
	}
	homeClasses := func() map[string]uint64 {
		gm.Repo.InvalidateDashCache()
		dashCacheClear()
		homePostureCache.Lock()
		homePostureCache.m = nil
		homePostureCache.Unlock()
		rec := httptest.NewRecorder()
		gm.HomePostureHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/analytics/home-posture?hours=24", nil))
		var p homePosture
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatalf("%v: %s", err, rec.Body.String())
		}
		out := map[string]uint64{}
		for _, c := range p.Classes {
			out[c.Class] = c.Count
		}
		return out
	}
	if c := homeClasses(); c["OTHER"] != 3 || c["TCL"] != 1 {
		t.Fatalf("ön koşul: v2 özetleri SET/IF/__CB'yi OTHER sayar: %v", c)
	}
	wm, _, err := gm.dashCheckpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := gm.commandClassBackfill(ctx, wm); err != nil {
		t.Fatal(err)
	}
	var marked, oldDay uint64
	_ = conn.QueryRow(ctx, "SELECT count(), countIf(day = toDate('2026-01-05')) FROM dash_repair_queue WHERE reason = ?", commandClassVersion).Scan(&marked, &oldDay)
	if marked != 1 || oldDay != 0 {
		t.Fatalf("onarım kuyruğu: %d gün (beklenen 1), değişmeyen gün işaretli: %d", marked, oldDay)
	}
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	if c := homeClasses(); c["OTHER"] != 0 || c["TCL"] != 1 || c["SESSION"] != 1 || c["PROC"] != 1 || c["ADMIN"] != 1 {
		t.Fatalf("onarımdan sonra ana sayfa sınıfları %v", c)
	}
	rg := dashRange{From: time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Hour), To: time.Now().UTC().Truncate(time.Hour).Add(time.Hour)}
	d, err := gm.buildAuditDash(ctx, rg)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(d["sql_classes"])
	for _, want := range []string{`"key":"TCL"`, `"key":"SESSION"`, `"key":"PROC"`, `"key":"ADMIN"`, `"class":"Erişim (komut metni yok)","key":"NONE"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("Denetim panosu sınıfları %s içinde %s yok", b, want)
		}
	}
	if strings.Contains(string(b), `"key":"OTHER"`) {
		t.Errorf("Denetim panosunda OTHER kaldı: %s", b)
	}
	// The marker is persistent.
	if err := gm.commandClassBackfill(ctx, wm); err != nil {
		t.Fatal(err)
	}
	var queued uint64
	_ = conn.QueryRow(ctx, "SELECT count() FROM dash_repair_queue").Scan(&queued)
	if queued != 0 {
		t.Fatalf("işaret sonrası kuyruk %d (beklenen 0)", queued)
	}
}

// The command class expression appears twice in the reports as filter + column, and in the repair condition together with the old expression: it must stay small
// even with the restore's long effective verb expression (ClickHouse max_query_size 256 KiB). The verb expression appears once in the text.
func TestCommandClassExpressionStaysSmall(t *testing.T) {
	old := guardiumEffectiveVerbExpr
	guardiumEffectiveVerbExpr = "if(meta_resolved = 1, verb, " + legacyEffectiveVerbExpr + ")"
	t.Cleanup(func() { guardiumEffectiveVerbExpr = old })
	if n := strings.Count(commandClassExpr(), legacyEffectiveVerbExpr); n != 1 {
		t.Fatalf("etkin fiil ifadesi %d kez geçiyor (1 beklenir)", n)
	}
	if n := len(commandClassExpr()); n > 12000 {
		t.Fatalf("komut sınıfı ifadesi %d karakter", n)
	}
	for _, fromV2 := range []bool{true, false} {
		if n := len(commandClassChangedCond(fromV2)); n > 40000 {
			t.Fatalf("onarım koşulu (v2'den: %v) %d karakter", fromV2, n)
		}
	}
}

// Days summarised with the old definition are repaired once: the home page and the Audit dashboard count MongoDB find events as SELECT; a day whose class
// does not change (containing only SQL SELECT) is not written to the repair queue.
func TestCommandClassBackfillRebuildsChangedDaysOnce(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	if err := gm.Repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	insertEvents(t, conn, []testEvent{
		{tsAgo: 2 * time.Hour, user: "app", db: "crm", verb: "find", sql: `find crm.customers {"filter":{}}`, serverType: "MONGODB"},
		{tsAgo: 2 * time.Hour, user: "app", db: "crm", verb: "aggregate", sql: `aggregate crm.orders {}`, serverType: "MONGODB"},
		{ts: "2026-01-05 10:00:00", user: "app", db: "pg", verb: "SELECT", sql: "SELECT 1"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	// The state the old version left behind: v1 class in the summaries, no version marker.
	if err := conn.Exec(ctx, "TRUNCATE TABLE dash_facts_hourly"); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, strings.Replace(dashFactsSQL("1 = 1"), commandClassExpr(), legacyCommandClassV1(), 1)); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, "ALTER TABLE dash_meta DELETE WHERE k = ? SETTINGS mutations_sync = 2", commandClassVersion); err != nil {
		t.Fatal(err)
	}
	homeClasses := func() map[string]uint64 {
		gm.Repo.InvalidateDashCache()
		dashCacheClear()
		homePostureCache.Lock()
		homePostureCache.m = nil
		homePostureCache.Unlock()
		rec := httptest.NewRecorder()
		gm.HomePostureHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/analytics/home-posture?hours=24", nil))
		var p homePosture
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatalf("%v: %s", err, rec.Body.String())
		}
		out := map[string]uint64{}
		for _, c := range p.Classes {
			out[c.Class] = c.Count
		}
		return out
	}
	rg := dashRange{From: time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Hour), To: time.Now().UTC().Truncate(time.Hour).Add(time.Hour)}
	auditDQL := func() uint64 {
		d, err := gm.buildAuditDash(ctx, rg)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(d["sql_classes"])
		var cl []struct {
			Class string `json:"class"`
			Count uint64 `json:"count"`
		}
		_ = json.Unmarshal(b, &cl)
		for _, c := range cl {
			if c.Class == "DQL (Sorgu/Okuma)" {
				return c.Count
			}
		}
		return 0
	}
	if c := homeClasses(); c["OTHER"] != 2 || c["SELECT"] != 0 {
		t.Fatalf("ön koşul: eski özetler MongoDB fiillerini OTHER sayar: %v", c)
	}
	// Only the days whose class changes are marked.
	wm, _, err := gm.dashCheckpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := gm.commandClassBackfill(ctx, wm); err != nil {
		t.Fatal(err)
	}
	var marked, oldDay uint64
	_ = conn.QueryRow(ctx, "SELECT count(), countIf(day = toDate('2026-01-05')) FROM dash_repair_queue WHERE reason = ?", commandClassVersion).Scan(&marked, &oldDay)
	if marked != 1 || oldDay != 0 {
		t.Fatalf("onarım kuyruğu: %d gün (beklenen 1), değişmeyen gün işaretli: %d", marked, oldDay)
	}
	if err := gm.dashRefresh(ctx); err != nil { // rebuilds the queued day from the raw table
		t.Fatal(err)
	}
	if c := homeClasses(); c["SELECT"] != 2 || c["OTHER"] != 0 {
		t.Fatalf("onarımdan sonra ana sayfa sınıfları %v (beklenen SELECT=2)", c)
	}
	if n := auditDQL(); n != 2 {
		t.Fatalf("Denetim panosu DQL %d (beklenen 2)", n)
	}
	// The marker is persistent: the second round does not mark again.
	if err := gm.commandClassBackfill(ctx, wm); err != nil {
		t.Fatal(err)
	}
	var queued uint64
	_ = conn.QueryRow(ctx, "SELECT count() FROM dash_repair_queue").Scan(&queued)
	if queued != 0 {
		t.Fatalf("işaret sonrası kuyruk %d (beklenen 0)", queued)
	}
}
