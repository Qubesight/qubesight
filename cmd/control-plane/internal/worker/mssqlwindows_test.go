// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"strings"
	"testing"
)

// Real Windows records (2.0.115 lab, Windows Server 2019 tr-TR, SQL Server 2022 Always On): 15 rows written by the export job
// (testdata/mssql/export-windows-real.jsonl, 2 implicit rows) and 10 Winlogbeat 33205 envelopes (2 implicit). Host names are placeholders.
func winlogRealEnvelopes(t *testing.T) [][]byte {
	var env [][]byte
	for _, l := range readLines(t, "testdata/mssql/winlogbeat-envelope-real.jsonl") {
		env = append(env, []byte(l))
	}
	return env
}

func TestMSSQLWindowsExportRealFixture(t *testing.T) {
	tl := tallyMSSQL(t, exportEnvelopes(t, "testdata/mssql/export-windows-real.jsonl"))
	if tl.unparsed != 0 || tl.events != 13 || tl.ignored != 2 {
		t.Fatalf("events %d ignored %d unparsed %d", tl.events, tl.ignored, tl.unparsed)
	}
	for verb, n := range map[string]int{"LOGIN FAILED": 1, "LOGIN SUCCEEDED": 1, "DISCONNECT": 1, "INSERT": 3, "UPDATE": 1, "SELECT": 2, "EXECUTE": 1, "CREATE": 2, "ALTER": 1} {
		if tl.byVerb[verb] != n {
			t.Errorf("verb %s = %d, want %d (%v)", verb, tl.byVerb[verb], n, tl.byVerb)
		}
	}
	r, ok := findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.Verb == "LOGIN FAILED" })
	if !ok || r.SqlTimestamp != "2026-11-27 06:43:39.879" || r.RequestType != "SESSION_CONNECT" || r.QueryCategory != "AUTH" || r.Succeeded != "FALSE" || r.DbUser != "qs_app" ||
		r.ClientIp != "10.0.0.10" || r.ClientHostname != "client-host" || r.SourceProgram != "pytds" || r.ServerHostname != "SQLNODE1" ||
		r.Error != "Msg 18456, State 8, Login failed for user 'qs_app'. Reason: Password did not match that for the login provided." {
		t.Fatalf("failed login: %+v", r)
	}
	// the 9,041-character statement is complete (the export job merges the 4,000-character parts), Turkish text and line breaks survive
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return strings.HasPrefix(r.SqlQuery, "SELECT N'A1b2C3d4") })
	if !ok || len(r.SqlQuery) != 9041 || strings.Contains(r.AdditionalInfo, "truncated") || r.DbName != "qs_audit_test" || r.Objects != "dbo.t_S0" {
		t.Fatalf("long statement: len=%d %+v", len(r.SqlQuery), r.AdditionalInfo)
	}
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return strings.Contains(r.SqlQuery, "İstanbul") })
	if !ok || r.Verb != "INSERT" || !strings.Contains(r.SqlQuery, "çalışma") {
		t.Fatalf("turkish: %+v", r)
	}
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool {
		return strings.HasPrefix(r.SqlQuery, "INSERT dbo.t_S0(note,n) VALUES (N'satır1\nsatır2\r\n")
	})
	if !ok {
		t.Fatal("multi-line insert (CRLF kept) not found")
	}
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.Verb == "INSERT" && r.Succeeded == "FALSE" })
	if !ok || r.DbUser != "qs_ro" || r.Error == "" || r.RequestType != "DB_SQL" {
		t.Fatalf("denied insert: %+v", r)
	}
	// CREATE LOGIN: SQL Server masks the password itself
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return strings.HasPrefix(r.SqlQuery, "CREATE LOGIN") })
	if !ok || !strings.Contains(r.SqlQuery, "N'******'") || r.DbName != "master" {
		t.Fatalf("create login: %+v", r)
	}
	seen := map[string]bool{}
	for _, r := range tl.logs {
		if r.azureNative || r.awsRDSNative || r.Vendor != "Microsoft" || ignoredByBuiltin(&r) || seen[r.SequenceOrOffset] {
			t.Fatalf("label/identity: %+v", r)
		}
		seen[r.SequenceOrOffset] = true
	}
}

func TestMSSQLWindowsWinlogbeatRealEnvelopes(t *testing.T) {
	tl := tallyMSSQL(t, winlogRealEnvelopes(t))
	if tl.unparsed != 0 || tl.events != 8 || tl.ignored != 2 {
		t.Fatalf("events %d ignored %d unparsed %d", tl.events, tl.ignored, tl.unparsed)
	}
	for verb, n := range map[string]int{"LOGIN FAILED": 1, "LOGIN SUCCEEDED": 1, "DISCONNECT": 1, "INSERT": 3, "UPDATE": 1, "SELECT": 1} {
		if tl.byVerb[verb] != n {
			t.Errorf("verb %s = %d, want %d (%v)", verb, tl.byVerb[verb], n, tl.byVerb)
		}
	}
	r, ok := findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.Verb == "LOGIN FAILED" })
	if !ok || r.SqlTimestamp != "2026-11-27 07:31:24.315" || r.Succeeded != "FALSE" || r.QueryCategory != "AUTH" || r.ClientIp != "10.0.0.10" || r.SourceProgram != "pytds" ||
		r.ServerHostname != "SQLNODE1" || r.LogSource != "filebeat:SQLNODE1.corp.example" || !strings.Contains(r.Error, "Msg 18456, State 8") {
		t.Fatalf("failed login: %+v", r)
	}
	// SQL Server 2022 adds session_context / client_tls_version_name / external_policy_permissions_checked after host_name: they must not run into it
	for _, r := range tl.logs {
		if r.ClientHostname != "client-host" && r.ClientHostname != "" || strings.Contains(r.ClientHostname, "session_context") {
			t.Fatalf("client host name picked up the next key: %q", r.ClientHostname)
		}
	}
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.Verb == "LOGIN SUCCEEDED" })
	if !ok || r.ClientHostname != "" {
		t.Fatalf("successful login (empty host_name): %q", r.ClientHostname)
	}
	// Winlogbeat cuts a statement at 4,000 characters: the first part is stored and tagged
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return strings.HasPrefix(r.SqlQuery, "SELECT N'A1b2C3d4") })
	if !ok || len(r.SqlQuery) != 4000 || !strings.Contains(r.AdditionalInfo, `"qs_statement_truncated":"true"`) {
		t.Fatalf("truncated statement: len=%d %s", len(r.SqlQuery), r.AdditionalInfo)
	}
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return strings.Contains(r.SqlQuery, "İstanbul") })
	if !ok || r.Verb != "INSERT" || !strings.Contains(r.SqlQuery, "çalışma") || r.Objects != "dbo.t_F1" || r.DbName != "qs_audit_test" {
		t.Fatalf("turkish: %+v", r)
	}
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool {
		return strings.HasPrefix(r.SqlQuery, "INSERT dbo.t_F1(note,n) VALUES (N'satır1\nsatır2")
	})
	if !ok {
		t.Fatal("multi-line insert not found")
	}
	seen := map[string]bool{}
	for _, r := range tl.logs {
		if r.azureNative || r.Vendor != "Microsoft" || r.Product != "SQL Server" || seen[r.SequenceOrOffset] || ignoredByBuiltin(&r) {
			t.Fatalf("label/identity: %+v", r)
		}
		seen[r.SequenceOrOffset] = true
	}
}
