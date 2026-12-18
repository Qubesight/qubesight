// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// testdata/clickhouse/audit-export.jsonl: REAL output of tools/audit-export/clickhouse/qs-clickhouse-audit-export.sh against ClickHouse 26.8.48.11 (LTS)
// after a deterministic workload (docs/testing/2.0.114/clickhouse-self-managed.md). Composition: 35 query_log rows (33 QueryFinish + 2
// ExceptionBeforeStart) = 27 statements + 8 noise (4 server AsyncInsertFlush, 4 server monitoring probes); 17 session_log rows (7 LoginSuccess,
// 7 Logout, 3 LoginFailure).

func TestClickHouseAuditFixture(t *testing.T) {
	lines := mysqlFixture(t, "../clickhouse/audit-export.jsonl")
	tl := tallyMySQL(t, len(lines), func(i int) (RawLog, pgServerKind) { return parseClickHouseAuditRow(lines[i], nil) })
	for _, r := range tl.raws {
		if r.ServerType != "CLICKHOUSE" || r.Vendor != "ClickHouse" {
			t.Fatalf("identity %+v", r)
		}
	}
	if tl.events != 44 || tl.skips != 8 || tl.unknown != 0 || tl.byType["DB_SQL"] != 27 || tl.byType["SESSION_CONNECT"] != 10 || tl.failedLogins != 3 || tl.byType["SESSION_DISCONNECT"] != 7 || tl.failedStmts != 2 || tl.assumed != 0 {
		t.Fatalf("events %d skips %d unknown %d types %v failed %d/%d", tl.events, tl.skips, tl.unknown, tl.byType, tl.failedLogins, tl.failedStmts)
	}
	nope := find(tl, func(r RawLog) bool { return r.SqlQuery == "SELECT * FROM wl.nope;" })
	if nope == nil || nope.Succeeded != "FALSE" || !strings.HasPrefix(nope.Error, "60: ") || !strings.Contains(nope.Error, "UNKNOWN_TABLE") || nope.DbUser != "qs_app" || nope.ClientIp != "192.0.2.10" || nope.Verb != "SELECT" || nope.QueryCategory != "DQL_SELECT" {
		t.Fatalf("unknown table: %+v", nope)
	}
	den := find(tl, func(r RawLog) bool { return r.SqlQuery == "SELECT * FROM system.users;" })
	if den == nil || den.Succeeded != "FALSE" || !strings.HasPrefix(den.Error, "497: ") || !strings.Contains(den.Error, "ACCESS_DENIED") {
		t.Fatalf("denied: %+v", den)
	}
	ins := find(tl, func(r RawLog) bool { return strings.HasPrefix(r.SqlQuery, "INSERT INTO wl.events (id, note) VALUES") })
	if ins == nil || ins.Verb != "INSERT" || ins.QueryCategory != "DML_MODIFY" || ins.Objects != "wl.events" || len(ins.AffectedTables) != 1 || ins.RecordsAffected != "1" || ins.Succeeded != "TRUE" || ins.DbName != "default" && ins.DbName != "" {
		t.Fatalf("insert: %+v", ins)
	}
	if upd := find(tl, func(r RawLog) bool { return strings.HasPrefix(r.SqlQuery, "ALTER TABLE wl.events UPDATE") }); upd == nil || upd.QueryCategory != "DML_MODIFY" || upd.Verb != "ALTER" {
		t.Fatalf("mutation: %+v", upd)
	}
	if add := find(tl, func(r RawLog) bool { return strings.Contains(r.SqlQuery, "ADD COLUMN") }); add == nil || add.QueryCategory != "DDL" {
		t.Fatalf("alter: %+v", add)
	}
	if g := find(tl, func(r RawLog) bool { return strings.HasPrefix(r.SqlQuery, "GRANT SELECT, INSERT") }); g == nil || g.QueryCategory != "DCL" || g.Verb != "GRANT" || g.DbUser != "default" || g.ClientIp != "127.0.0.1" {
		t.Fatalf("grant: %+v", g)
	}
	if c := find(tl, func(r RawLog) bool { return strings.HasPrefix(r.SqlQuery, "CREATE TABLE wl.events") }); c == nil || c.QueryCategory != "DDL" || c.Objects != "wl.events" {
		t.Fatalf("create table: %+v", c)
	}
	ml := find(tl, func(r RawLog) bool { return strings.HasPrefix(r.SqlQuery, "INSERT INTO wl.events\n (id, note)") })
	if ml == nil || ml.SqlQuery != "INSERT INTO wl.events\n (id, note)\n VALUES\n " {
		t.Fatalf("multi-line: %+v", ml)
	}
	tr := find(tl, func(r RawLog) bool { return strings.Contains(r.SqlQuery, "Şişli") })
	if tr == nil || tr.SqlQuery != `INSERT INTO wl.events SELECT 5, 'Şişli Çağlayan "çift" \'tek\' ters';` || tr.Objects != "wl.events" {
		t.Fatalf("turkish: %+v", tr)
	}
	big := find(tl, func(r RawLog) bool { return len(r.SqlQuery) > 9000 })
	if big == nil || big.AdditionalInfo != "" {
		t.Fatal("9 KB statement missing")
	}
	http := find(tl, func(r RawLog) bool { return r.SqlQuery == "SELECT 'via http' AS src" })
	if http == nil || http.NetworkProtocol != "HTTP" || http.ClientIp != "192.0.2.10" || http.Objects != "system.one" {
		t.Fatalf("http: %+v", http)
	}
	// session rows
	fl := find(tl, func(r RawLog) bool { return r.Verb == "FAILED_CONNECT" && r.DbUser == "nobody" })
	if fl == nil || fl.RequestType != "SESSION_CONNECT" || fl.QueryCategory != "AUTH" || fl.Succeeded != "FALSE" || !strings.Contains(fl.Error, "Authentication failed") || fl.ClientIp != "192.0.2.10" || fl.SessionId == "" || fl.NetworkProtocol != "TCP" {
		t.Fatalf("failed login: %+v", fl)
	}
	lo := find(tl, func(r RawLog) bool {
		return r.Verb == "DISCONNECT" && r.DbUser == "qs_app" && r.NetworkProtocol == "HTTP"
	})
	if lo == nil || lo.RequestType != "SESSION_DISCONNECT" || lo.QueryCategory != "AUTH" {
		t.Fatalf("logout: %+v", lo)
	}
	if !strings.HasPrefix(tl.raws[0].SqlTimestamp, "2026-11-26 18:") && !strings.HasPrefix(tl.raws[0].SqlTimestamp, "2026-11-26 19:") {
		t.Fatalf("time %s", tl.raws[0].SqlTimestamp)
	}
	// Where ParseQuery (MySQL grammar) disagrees with the row's own classification, the row wins; report agreement for the record.
	agree, total := 0, 0
	for _, r := range tl.raws {
		if r.RequestType != "DB_SQL" {
			continue
		}
		cat, _, _, _ := ParseQuery(r.SqlQuery, "MYSQL")
		total++
		if cat == r.QueryCategory {
			agree++
		} else {
			t.Logf("ParseQuery %q vs row-derived %q: %.60s", cat, r.QueryCategory, strings.ReplaceAll(r.SqlQuery, "\n", " "))
		}
	}
	t.Logf("ParseQuery agrees on %d of %d statements", agree, total)
}

func TestClickHouseAuditRowEdgeCases(t *testing.T) {
	base := func(typ, extra string) string {
		return `{"hostname":"db1.example.com","type":"` + typ + `","event_time_microseconds":1795718360212818,"query_id":"q-1","initial_query_id":"q-1","is_initial_query":1,"user":"qs_app","initial_user":"qs_app","address":"::ffff:192.0.2.10","port":5000,"current_database":"wl","query":"SELECT 1","query_kind":"Select","databases":[],"tables":[],"exception_code":0,"exception":"","read_rows":0,"written_rows":0,"result_rows":1,"query_duration_ms":3,"interface":1,"client_hostname":"app1","client_name":"x","log_comment":""` + extra + `}`
	}
	if r, k := parseClickHouseAuditRow(base("QueryFinish", ""), nil); k != pgServerEvent || r.ClientIp != "192.0.2.10" || r.ResponseTime != "3" || r.ReturnedDataCount != "1" || r.ServerHostname != "db1.example.com" || r.SqlTimestamp != "2026-11-26 18:39:20.212" {
		t.Fatalf("finish: %v %+v", k, r)
	}
	// QueryStart: noise (the finish row is the single event)
	if _, k := parseClickHouseAuditRow(base("QueryStart", ""), nil); k != pgServerSkip {
		t.Fatalf("start kind %v", k)
	}
	// ExceptionWhileProcessing: failed statement with error
	w := strings.Replace(strings.Replace(base("ExceptionWhileProcessing", ""), `"exception_code":0,"exception":""`, `"exception_code":241,"exception":"Code: 241. DB::Exception: Memory limit exceeded (MEMORY_LIMIT_EXCEEDED)"`, 1), `"SELECT 1"`, `"SELECT x"`, 1)
	if r, k := parseClickHouseAuditRow(w, nil); k != pgServerEvent || r.Succeeded != "FALSE" || !strings.HasPrefix(r.Error, "241: Code: 241") {
		t.Fatalf("while processing: %v %+v", k, r)
	}
	// noise classes
	for name, line := range map[string]string{
		"export job":      strings.Replace(base("QueryFinish", ""), `"log_comment":""`, `"log_comment":"qs-audit-export"`, 1),
		"distributed sub": strings.Replace(base("QueryFinish", ""), `"is_initial_query":1`, `"is_initial_query":0`, 1),
		"initial id":      strings.Replace(base("QueryFinish", ""), `"initial_query_id":"q-1"`, `"initial_query_id":"other"`, 1),
		"async flush":     strings.Replace(base("QueryFinish", ""), `"query_kind":"Select"`, `"query_kind":"AsyncInsertFlush"`, 1),
		"probe":           strings.Replace(base("QueryFinish", ""), `"SELECT 1"`, `"SELECT 100, sum(queue_size), max(absolute_delay) FROM system.replicas WHERE database = currentDatabase();"`, 1),
	} {
		if _, k := parseClickHouseAuditRow(line, nil); k != pgServerSkip {
			t.Errorf("%s: kind %v", name, k)
		}
	}
	// A real user reading system tables is NOT noise.
	if _, k := parseClickHouseAuditRow(strings.Replace(base("QueryFinish", ""), `"SELECT 1"`, `"SELECT * FROM system.users"`, 1), nil); k != pgServerEvent {
		t.Fatal("user query on system.* must be stored")
	}
	// Zoneless text time: zone from transport, else UTC flagged; epoch strings accepted.
	txt := strings.Replace(base("QueryFinish", ""), `"event_time_microseconds":1795718360212818`, `"event_time_microseconds":"2026-11-26 21:39:20.212818"`, 1)
	if r, k := parseClickHouseAuditRow(txt, istanbul); k != pgServerEvent || r.SqlTimestamp != "2026-11-26 18:39:20.212" || r.AdditionalInfo != "" {
		t.Fatalf("text time with zone: %v %+v", k, r)
	}
	if r, k := parseClickHouseAuditRow(txt, nil); k != pgServerEvent || r.SqlTimestamp != "2026-11-26 21:39:20.212" || !strings.Contains(r.AdditionalInfo, "qs_time_assumed_utc") {
		t.Fatalf("text time no zone: %v %+v", k, r)
	}
	if r, k := parseClickHouseAuditRow(strings.Replace(base("QueryFinish", ""), `1795718360212818`, `"1795718360212818"`, 1), nil); k != pgServerEvent || r.SqlTimestamp != "2026-11-26 18:39:20.212" {
		t.Fatalf("quoted epoch: %v %+v", k, r)
	}
	// session row with null user (unknown login attempt)
	s := `{"hostname":"h","type":"LoginFailure","event_time_microseconds":1795718360212818,"auth_id":"2a1c0c7e-0000-4000-8000-000000000001","session_id":"","user":null,"client_address":"::ffff:192.0.2.10","client_port":4000,"interface":"TCP","client_hostname":"","failure_reason":"x: Authentication failed"}`
	if r, k := parseClickHouseAuditRow(s, nil); k != pgServerEvent || r.Succeeded != "FALSE" || r.DbUser != "" || r.Verb != "FAILED_CONNECT" {
		t.Fatalf("null user: %v %+v", k, r)
	}
	// strictness: other JSON / other engines / truncated / unknown types
	for _, l := range []string{
		"", `{"event_time_microseconds":1}`, `{"query_id":"x","auth_id":"y","event_time_microseconds":1,"type":"QueryFinish"}`,
		base("SomethingNew", ""), strings.Replace(base("QueryFinish", ""), `"query":"SELECT 1",`, "", 1), strings.Replace(base("QueryFinish", ""), `"user":"qs_app"`, `"usr":"x"`, 1),
		strings.Replace(base("QueryFinish", ""), `1795718360212818`, `12`, 1), base("QueryFinish", "")[:150],
		mongoInsertAudit, couchbaseSelectAudit, `{"audit_record":{"name":"Query","timestamp":"2026-11-26T18:25:17Z","sqltext":"select 1"}}`,
		`LEEF:1.0|IBM|Guardium|11|x|dbUser=a`, `2026-11-26 15:25:10.123 UTC [4242] LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>`,
		`{"type":"LoginSuccess","auth_id":"a","event_time_microseconds":1795718360212818,"user":"x","extra":`, /* truncated */
	} {
		if r, k := parseClickHouseAuditRow(l, nil); k != pgServerUnknown {
			t.Errorf("must stay unrecognised: %.80q -> %v %+v", l, k, r.Verb)
		}
	}
}

func TestClickHouseAuditFilebeat(t *testing.T) {
	_ = takeDrops()
	lines := mysqlFixture(t, "../clickhouse/audit-export.jsonl")
	var parsed, ignored int
	seen := map[string]bool{}
	for _, l := range lines {
		raw, ok := tryDecodeFilebeat(wrapEnvelopeJSON(l))
		if !ok {
			t.Fatal("envelope")
		}
		switch {
		case raw.Ignored:
			ignored++
		case raw.IsParsed:
			parsed++
			if raw.Source != "filebeat:dbowner.corp.example" || raw.ServerHostname != "db1.example.com" || raw.Signature == "" || seen[raw.Signature] {
				t.Fatalf("event %+v", raw)
			}
			seen[raw.Signature] = true
		default:
			t.Fatalf("unrecognised: %.100s", l)
		}
	}
	if parsed != 44 || ignored != 8 {
		t.Fatalf("parsed %d ignored %d", parsed, ignored)
	}
	if n := dropsFor(DropKindBuiltin, "clickhouse_server_log"); n != 8 || dropsFor(DropKindBuiltin, "mysql_server_log") != 0 {
		t.Fatalf("noise counted under %d", n)
	}
	// Row repeated by the export job after a crash: identical line -> identical signature (stored once).
	a, _ := tryDecodeFilebeat(wrapEnvelopeJSON(lines[10]))
	b, _ := tryDecodeFilebeat(wrapEnvelopeJSON(lines[10]))
	if a.Signature != b.Signature {
		t.Fatal("signature not stable")
	}
	_ = takeDrops()
	var m map[string]any
	_ = json.Unmarshal([]byte(lines[0]), &m)
}

// E3 (lab E2E): the export job started as the guide says (no state yet, nothing to export) must persist its start cursor, otherwise every run starts at "now"
// again and a row older than the horizon is never exported. Also E19: spool files of a killed run are removed.
func TestClickHouseExportJobPersistsStartCursor(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	dir := t.TempDir()
	stub := filepath.Join(dir, "stubclient.sh")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "batch.OLD123"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	script, _ := filepath.Abs("../../../../tools/audit-export/clickhouse/qs-clickhouse-audit-export.sh")
	run := func() {
		cmd := exec.Command(bash, script)
		cmd.Env = append(os.Environ(), "QS_CH_CLIENT="+stub, "QS_STATE_DIR="+state, "QS_OUT_FILE="+filepath.Join(dir, "out.jsonl"), "QS_CH_USER=qs_audit")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("job failed: %v\n%s", err, out)
		}
	}
	run()
	var first [2]string
	for i, n := range []string{"query_log.cursor", "session_log.cursor"} {
		b, err := os.ReadFile(filepath.Join(state, n))
		if err != nil || strings.TrimSpace(string(b)) == "" {
			t.Fatalf("%s not persisted on the first (empty) run: %v", n, err)
		}
		first[i] = string(b)
	}
	if _, err := os.Stat(filepath.Join(state, "batch.OLD123")); err == nil {
		t.Errorf("spool file of a killed run must be removed")
	}
	run() // a later empty run keeps the original start
	for i, n := range []string{"query_log.cursor", "session_log.cursor"} {
		b, _ := os.ReadFile(filepath.Join(state, n))
		if string(b) != first[i] {
			t.Errorf("%s moved on an empty run: %q -> %q", n, first[i], b)
		}
	}
}
