// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"
)

func readLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

// envelope: Filebeat envelope (the export row is inside message).
func mssqlFilebeatLine(t *testing.T, line string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"@metadata": map[string]any{"beat": "filebeat"}, "agent": map[string]any{"type": "filebeat", "name": "db1"},
		"input": map[string]any{"type": "filestream"}, "host": map[string]any{"name": "db1.example.com", "ip": []string{"192.0.2.10"}},
		"message": line,
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type mssqlTally struct {
	events, ignored, unparsed int
	byType                    map[string]int
	byVerb                    map[string]int
	logs                      []RawLog
}

func tallyMSSQL(t *testing.T, envelopes [][]byte) mssqlTally {
	t.Helper()
	tl := mssqlTally{byType: map[string]int{}, byVerb: map[string]int{}}
	for _, e := range envelopes {
		raw, ok := tryDecodeFilebeat(e)
		if !ok {
			t.Fatalf("envelope not accepted: %.120s", e)
		}
		switch {
		case raw.Ignored:
			tl.ignored++
		case !raw.IsParsed:
			tl.unparsed++
		default:
			tl.events++
			tl.byType[raw.RequestType]++
			tl.byVerb[raw.Verb]++
			tl.logs = append(tl.logs, raw)
		}
	}
	return tl
}

func exportEnvelopes(t *testing.T, file string) [][]byte {
	var out [][]byte
	for _, l := range readLines(t, file) {
		out = append(out, mssqlFilebeatLine(t, l))
	}
	return out
}

// 61 rows the export job produced from the audit file of a real SQL Server 2022 (16.0.4325.4, Developer, Linux). Workload (docs/testing/2.0.114):
// 6 successful + 3 failed logins, 7 logouts (one a session opened before auditing was enabled), DDL/DML/privilege jobs; 5 implicit rows are not written.
func TestMSSQLExportRealFixture(t *testing.T) {
	tl := tallyMSSQL(t, exportEnvelopes(t, "testdata/mssql/export-main.jsonl"))
	if tl.unparsed != 0 {
		t.Fatalf("unparsed %d", tl.unparsed)
	}
	if tl.ignored != 5 || tl.events != 56 {
		t.Fatalf("events %d ignored %d (want 56/5)", tl.events, tl.ignored)
	}
	succ, fail := 0, 0
	for _, r := range tl.logs {
		if r.RequestType == "SESSION_CONNECT" {
			if r.Succeeded == "TRUE" {
				succ++
			} else if r.Succeeded == "FALSE" {
				fail++
			}
		}
	}
	if succ != 6 || fail != 3 || tl.byType["SESSION_DISCONNECT"] != 7 || tl.byType["DB_SQL"] != 40 {
		t.Fatalf("types %v succ=%d fail=%d", tl.byType, succ, fail)
	}
	for verb, n := range map[string]int{"LOGIN SUCCEEDED": 6, "LOGIN FAILED": 3, "DISCONNECT": 7, "INSERT": 5, "UPDATE": 1, "DELETE": 2, "EXECUTE": 2, "GRANT": 3, "REVOKE": 1, "DROP": 1,
		"ALTER": 1 + 5 + 2 + 2, "CREATE": 9, "SELECT": 5, "AUDIT SESSION CHANGED": 1} {
		if tl.byVerb[verb] != n {
			t.Errorf("verb %s = %d, want %d (all: %v)", verb, tl.byVerb[verb], n, tl.byVerb)
		}
	}
	for _, r := range tl.logs {
		if r.azureNative || r.awsRDSNative || r.Vendor != "Microsoft" || r.Product != "SQL Server" || r.ServerType != "MS SQL SERVER" || r.DbProtocol != "tds" {
			t.Fatalf("labelled wrongly: %+v", r)
		}
		if r.ServerHostname != "db1.example.com" || r.LogSource != "filebeat:db1.example.com" || r.Signature == "" || !strings.HasPrefix(r.SqlTimestamp, "2026-11-26 18:3") {
			t.Fatalf("identity/time: %q %q %q", r.ServerHostname, r.LogSource, r.SqlTimestamp)
		}
		if ignoredByBuiltin(&r) {
			t.Fatalf("built-in Azure rule would drop a self-managed event: %+v", r)
		}
	}
	// signatures are unique per row
	seen := map[string]bool{}
	for _, r := range tl.logs {
		if seen[r.Signature] {
			t.Fatalf("duplicate signature for %q %q", r.Verb, r.SqlQuery)
		}
		seen[r.Signature] = true
	}
}

func findMSSQLEvent(logs []RawLog, f func(RawLog) bool) (RawLog, bool) {
	for _, r := range logs {
		if f(r) {
			return r, true
		}
	}
	return RawLog{}, false
}

func TestMSSQLExportFields(t *testing.T) {
	tl := tallyMSSQL(t, exportEnvelopes(t, "testdata/mssql/export-main.jsonl"))
	// failed login: wrong password
	r, ok := findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.Verb == "LOGIN FAILED" && r.DbUser == "qs_app" })
	if !ok || r.RequestType != "SESSION_CONNECT" || r.QueryCategory != "AUTH" || r.Succeeded != "FALSE" || r.SqlQuery != "" || r.ClientIp != "192.0.2.20" ||
		r.ClientHostname != "wl-client" || r.SourceProgram != "SQLCMD" ||
		!strings.Contains(r.Error, "Msg 18456") || !strings.Contains(r.Error, "State 8") || !strings.Contains(r.Error, "Password did not match") {
		t.Fatalf("failed login: %+v", r)
	}
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.Verb == "LOGIN FAILED" && r.DbUser == "mallory" })
	if !ok || !strings.Contains(r.Error, "Could not find a login") || r.ClientHostname != "evil-host" {
		t.Fatalf("unknown login: %+v", r)
	}
	// successful login: the connection SET preamble is not SQL
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.Verb == "LOGIN SUCCEEDED" && r.DbUser == "qs_app" })
	if !ok || r.SqlQuery != "" || r.Succeeded != "TRUE" || r.RequestType != "SESSION_CONNECT" || r.ClientHostname != "wl-client" {
		t.Fatalf("login: %+v", r)
	}
	// logout
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.Verb == "DISCONNECT" || r.RequestType == "SESSION_DISCONNECT" })
	if !ok || r.SqlQuery != "" || r.SessionEnd == "" {
		t.Fatalf("logout: %+v", r)
	}
	// Turkish text and quotes survive
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return strings.Contains(r.SqlQuery, "Şişli") })
	if !ok || !strings.Contains(r.SqlQuery, `''quoted'' "x" İstanbul çğıöşü`) || r.Verb != "INSERT" || r.DbName != "qs_wl" || r.Objects != "dbo.wl_events" || r.DbUser != "qs_app" {
		t.Fatalf("turkish insert: %+v", r)
	}
	// multi-line statement
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return strings.HasPrefix(r.SqlQuery, "SELECT id,\n") })
	if !ok || r.Verb != "SELECT" || !strings.Contains(r.SqlQuery, "ORDER  BY id") {
		t.Fatalf("multiline: %+v", r)
	}
	// > 8 KiB statement arrives merged (export job) and is complete
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool {
		return strings.HasPrefix(r.SqlQuery, "SELECT COUNT(*) FROM dbo.wl_events WHERE id IN (1,")
	})
	if !ok || len(r.SqlQuery) != 9438 || !strings.HasSuffix(r.SqlQuery, ",2098,2099)") || strings.Contains(r.AdditionalInfo, "truncated") {
		t.Fatalf("long statement: len=%d ok=%v", len(r.SqlQuery), ok)
	}
	// permission denied: succeeded FALSE on a statement, error text present
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.Verb == "INSERT" && r.Succeeded == "FALSE" })
	if !ok || r.DbUser != "qs_ro" || r.Error == "" || r.RequestType != "DB_SQL" || r.ClientHostname != "report-host" {
		t.Fatalf("denied insert: %+v", r)
	}
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.Verb == "EXECUTE" && r.Succeeded == "FALSE" })
	if !ok || r.Objects != "dbo.wl_proc" {
		t.Fatalf("denied exec: %+v", r)
	}
	// role change: target principal kept
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool {
		return r.Verb == "ALTER" && strings.Contains(r.SqlQuery, "processadmin") && strings.Contains(r.SqlQuery, "ADD MEMBER")
	})
	if !ok || !strings.Contains(r.AdditionalInfo, `"target_server_principal":"qs_ro"`) || r.DbName != "master" {
		t.Fatalf("role: %+v", r)
	}
	// DDL: create table keeps ONE row (the implicit schema ALTER is dropped)
	n := 0
	for _, r := range tl.logs {
		if strings.HasPrefix(r.SqlQuery, "CREATE TABLE dbo.wl_events") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("CREATE TABLE rows = %d", n)
	}
	// UPDATE/DELETE statements: one event each
	for _, st := range []string{"UPDATE dbo.wl_events", "DELETE FROM dbo.wl_events WHERE id = 3"} {
		n := 0
		for _, r := range tl.logs {
			if strings.HasPrefix(r.SqlQuery, st) && r.Succeeded == "TRUE" {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("%q rows = %d", st, n)
		}
	}
	// GRANT with object: sensitive-table alerts need the object
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.Verb == "GRANT" && r.Objects == "dbo.wl_events" })
	if !ok {
		t.Fatal("grant")
	}
	var verbs []string
	for v := range tl.byVerb {
		verbs = append(verbs, v)
	}
	sort.Strings(verbs)
	t.Logf("verbs: %v", verbs)
}

// BATCH_COMPLETED_GROUP: every batch writes an extra BATCH COMPLETED row; it is written as an event, the verb is the first word of the SQL (guide: do not enable this group together with the statement
// level rows).
func TestMSSQLBatchCompletedRows(t *testing.T) {
	tl := tallyMSSQL(t, exportEnvelopes(t, "testdata/mssql/export-bc.jsonl"))
	if tl.unparsed != 0 {
		t.Fatal("unparsed")
	}
	r, ok := findMSSQLEvent(tl.logs, func(r RawLog) bool { return strings.HasPrefix(r.SqlQuery, "INSERT dbo.bc_t VALUES (1);\nSELECT i") })
	if !ok || r.Verb != "INSERT" || r.RuleDescription != "BATCH COMPLETED" || r.RequestType != "DB_SQL" {
		t.Fatalf("batch row: %+v", r)
	}
}

func TestMSSQLRecognitionIsStrict(t *testing.T) {
	neg := []string{
		// other engines' / sources' JSON
		`{"atype":"authenticate","ts":{"$date":"2026-11-26T10:00:00.000+00:00"},"local":{"ip":"1.1.1.1","port":27017},"remote":{"ip":"2.2.2.2","port":1},"users":[],"param":{},"result":0}`,
		`{"real_userid":{"user":"bob","domain":"local"},"timestamp":"2026-11-26T10:00:00.000Z","name":"x"}`,
		`{"category":"SQLSecurityAuditEvents","time":"2026-11-26T10:00:00Z","properties":{"action_id":"LGIS","server_principal_name":"a","event_time":"2026-11-26T10:00:00","sequence_number":1,"audit_file_offset":1}}`,
		`{"action_id":"LGIS","event_time":"2026-11-26T10:00:00"}`, // too few keys
		`{"event_time":"x","sequence_number":1,"server_principal_name":"a","file_name":"f"}`,
		`{"LEEF":"1.0","action_id":"x"}`,
		`2026-11-26 15:25:10 UTC:127.0.0.1(51234):qs_app@wldb:[4242]:LOG:  connection authorized: user=qs_app database=wldb`,
		`<14>Nov 26 10:00:00 host Oracle Unified Audit[123]: LENGTH: '10' TYPE:"4"`,
		`random text audit_schema_version:1`,
	}
	for _, l := range neg {
		raw, ok := tryDecodeFilebeat(mssqlFilebeatLine(t, l))
		if !ok {
			t.Fatalf("envelope: %s", l)
		}
		if raw.IsParsed && raw.ServerType == "MS SQL SERVER" || raw.Ignored && strings.HasPrefix(l, "{\"action_id") {
			t.Errorf("recognised as SQL Server: %.100s -> %+v", l, raw)
		}
	}
	// A Filebeat envelope must never reach the Winlogbeat branch, and a bad timestamp is not an event.
	bad := `{"event_time":"yesterday","sequence_number":1,"action_id":"LGIS","server_principal_name":"a","file_name":"f","audit_file_offset":1}`
	raw, _ := tryDecodeFilebeat(mssqlFilebeatLine(t, bad))
	if raw.IsParsed {
		t.Errorf("bad time parsed: %+v", raw)
	}
}

func TestMSSQLWinlogbeat(t *testing.T) {
	var env [][]byte
	for _, l := range readLines(t, "testdata/mssql/winlog-main.jsonl") {
		env = append(env, []byte(l))
	}
	tl := tallyMSSQL(t, env)
	// 65 envelopes: 61 audit rows with the long statement split into 3 (63), 2 non-audit Windows events.
	// ignored = 5 implicit + 2 continuation parts + 2 non-audit events
	if tl.unparsed != 0 || tl.ignored != 9 || tl.events != 56 {
		t.Fatalf("events %d ignored %d unparsed %d", tl.events, tl.ignored, tl.unparsed)
	}
	exp := tallyMSSQL(t, exportEnvelopes(t, "testdata/mssql/export-main.jsonl"))
	for k, v := range exp.byVerb {
		if tl.byVerb[k] != v {
			t.Errorf("verb %s winlog=%d export=%d", k, tl.byVerb[k], v)
		}
	}
	r, ok := findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.Verb == "LOGIN FAILED" && r.DbUser == "qs_app" })
	if !ok || r.RequestType != "SESSION_CONNECT" || r.Succeeded != "FALSE" || r.ClientIp != "192.0.2.20" || !strings.Contains(r.Error, "Msg 18456") ||
		r.ServerHostname != "db1.example.com" || r.LogSource != "filebeat:winsql01.example.com" || r.Vendor != "Microsoft" || r.azureNative {
		t.Fatalf("winlog failed login: %+v", r)
	}
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return strings.Contains(r.SqlQuery, "Şişli") })
	if !ok || r.Verb != "INSERT" {
		t.Fatalf("winlog turkish: %+v", r)
	}
	// first part of the long statement is stored and flagged
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool {
		return strings.HasPrefix(r.SqlQuery, "SELECT COUNT(*) FROM dbo.wl_events WHERE id IN (1,")
	})
	if !ok || len(r.SqlQuery) != 4000 || !strings.Contains(r.AdditionalInfo, `"qs_statement_truncated":"true"`) {
		t.Fatalf("winlog long: len=%d %s", len(r.SqlQuery), r.AdditionalInfo)
	}
}

func TestMSSQLWinTextParsing(t *testing.T) {
	msg := "Audit event: event_time:2026-11-26 10:11:12.1234567\r\nsequence_number:1\r\naction_id:SL  \r\nsucceeded:true\r\nsession_id:55\r\nclass_type:U \r\n" +
		"server_principal_name:app\r\nserver_instance_name:SQL01\\PROD\r\ndatabase_name:sales\r\nschema_name:dbo\r\nobject_name:orders\r\n" +
		"statement:SELECT *\r\nFROM dbo.orders\r\nWHERE note = 'a: b'\r\nadditional_information:\r\nuser_defined_information:\r\n"
	var raw RawLog
	if k := mapMSSQLWinlog(msg, "winhost", &raw); k != mssqlEvent {
		t.Fatalf("kind %v", k)
	}
	if raw.SqlTimestamp != "2026-11-26 10:11:12.123" || raw.SqlQuery != "SELECT *\nFROM dbo.orders\nWHERE note = 'a: b'" || raw.ServerHostname != "SQL01\\PROD" || raw.Objects != "dbo.orders" || raw.Verb != "SELECT" {
		t.Fatalf("%+v", raw)
	}
	for _, bad := range []string{"", "hello", "Audit event: nothing here", "event_time:2026-11-26 10:11:12\naction_id:LGIS", "audit_schema_version:1\nevent_time:bad\nsequence_number:1\naction_id:LGIS"} {
		var r RawLog
		if k := mapMSSQLWinlog(bad, "h", &r); k != mssqlUnknown {
			t.Errorf("%q kind %v", bad, k)
		}
	}
}

// ignoredByBuiltin: does one of the built-in (cloud) ignore rules filter out the event?
func ignoredByBuiltin(r *RawLog) bool {
	for _, b := range builtinIngestRules {
		if b.Match(r) {
			return true
		}
	}
	return false
}
