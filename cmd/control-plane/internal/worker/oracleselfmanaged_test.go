// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/segmentio/kafka-go"
)

func oracleReset(t *testing.T) {
	t.Helper()
	oracleWriteSeen.Lock()
	oracleWriteSeen.m = map[string]time.Time{}
	oracleWriteSeen.Unlock()
	old := oracleNow
	oracleNow = func() time.Time { return time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { oracleNow = old })
}

type oracleTally struct {
	events, skipped, unknown int
	byType, byVerb           map[string]int
	logs                     []RawLog
}

func tallyOracleSyslog(t *testing.T, file string) oracleTally {
	t.Helper()
	oracleReset(t)
	tl := oracleTally{byType: map[string]int{}, byVerb: map[string]int{}}
	for _, l := range readLines(t, file) {
		raw, kind := parseOracleSyslog(l, "10.9.9.9")
		switch kind {
		case oracleEvent:
			tl.events++
			tl.byType[raw.RequestType]++
			tl.byVerb[raw.Verb]++
			tl.logs = append(tl.logs, raw)
		case oracleSkip:
			tl.skipped++
		default:
			tl.unknown++
		}
	}
	return tl
}

func tallyOracleExport(t *testing.T, file string) oracleTally {
	t.Helper()
	tl := oracleTally{byType: map[string]int{}, byVerb: map[string]int{}}
	for _, l := range readLines(t, file) {
		raw, ok := tryDecodeFilebeat(mssqlFilebeatLine(t, l))
		if !ok {
			t.Fatal("envelope")
		}
		switch {
		case raw.Ignored:
			tl.skipped++
		case !raw.IsParsed:
			tl.unknown++
		default:
			tl.events++
			tl.byType[raw.RequestType]++
			tl.byVerb[raw.Verb]++
			tl.logs = append(tl.logs, raw)
		}
	}
	return tl
}

// Output of a real Oracle AI Database 26ai Free (23.26.4.0.0): the workload produced 65 audit rows (8 successful + 4 failed logins [3 x ORA-01017, 1 x ORA-28000],
// 9 logouts, DDL/DML/privilege jobs); 4 implicit rows are not written (SELECT for UPDATE/DELETE/unauthorised DELETE, the SYS_C index for CREATE TABLE).
func checkOracleCounts(t *testing.T, tl oracleTally, label string) {
	t.Helper()
	if tl.unknown != 0 || tl.skipped != 4 || tl.events != 61 {
		t.Fatalf("%s: events %d skipped %d unknown %d", label, tl.events, tl.skipped, tl.unknown)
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
		if r.azureNative || r.awsRDSNative || r.Vendor != "Oracle" || r.ServerType != "ORACLE" || r.Product != "Oracle Database" {
			t.Fatalf("%s: labelled wrongly %+v", label, r)
		}
		if ignoredByBuiltin(&r) {
			t.Fatalf("%s: built-in cloud rule would drop a self-managed event: %+v", label, r)
		}
	}
	if succ != 8 || fail != 4 || tl.byType["SESSION_DISCONNECT"] != 9 || tl.byType["DB_SQL"] != 40 {
		t.Fatalf("%s: types %v succ=%d fail=%d", label, tl.byType, succ, fail)
	}
	want := map[string]int{"LOGON": 12, "DISCONNECT": 9, "INSERT": 5, "UPDATE": 1, "DELETE": 2, "SELECT": 5, "EXECUTE": 2, "GRANT": 5, "REVOKE": 2,
		"CREATE TABLE": 1, "ALTER TABLE": 1, "CREATE INDEX": 1, "CREATE PROCEDURE": 1, "DROP INDEX": 1, "DROP TABLE": 1, "DROP PROCEDURE": 1,
		"CREATE USER": 1, "ALTER USER": 3, "DROP USER": 1, "CREATE ROLE": 1, "DROP ROLE": 1,
		"CREATE AUDIT POLICY": 1, "DROP AUDIT POLICY": 1, "AUDIT": 1, "NOAUDIT": 1}
	for v, n := range want {
		if tl.byVerb[v] != n {
			t.Errorf("%s: verb %s = %d, want %d (all %v)", label, v, tl.byVerb[v], n, tl.byVerb)
		}
	}
}

func TestOracleSyslogReal5424(t *testing.T) {
	tl := tallyOracleSyslog(t, "testdata/oracle/syslog-5424.log")
	checkOracleCounts(t, tl, "5424")
	// failed login with the real record: ORA-01017, no SQL, time from the RFC 5424 header
	r, ok := findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.DbUser == "MALLORY" })
	if !ok || r.RequestType != "SESSION_CONNECT" || r.QueryCategory != "AUTH" || r.Succeeded != "FALSE" || !strings.HasPrefix(r.Error, "ORA-01017") ||
		r.Verb != "LOGON" || r.SqlQuery != "" || r.ServerHostname != "db1.example.com" || r.LogSource != "syslog:10.9.9.9" || !strings.HasPrefix(r.SqlTimestamp, "2026-11-26 18:51:") {
		t.Fatalf("failed login: %+v", r)
	}
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.DbUser == "WL_RO" && r.Verb == "LOGON" && r.Succeeded == "FALSE" })
	if !ok || !strings.HasPrefix(r.Error, "ORA-28000") {
		t.Fatalf("locked: %+v", r)
	}
	// permission denied statement (RETCODE 2004)
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.DbUser == "WL_RO" && r.Verb == "INSERT" })
	if !ok || r.Succeeded != "FALSE" || !strings.HasPrefix(r.Error, "ORA-02004") || r.Objects != "WL_OWNER.WL_EVENTS" || r.QueryCategory != "DML_MODIFY" || r.RequestType != "DB_SQL" {
		t.Fatalf("denied insert: %+v", r)
	}
	// DDL carries a category from the action even though the record has no SQL
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.Verb == "CREATE TABLE" })
	if !ok || r.QueryCategory != "DDL" || r.Objects != "WL_OWNER.WL_EVENTS" || r.DbUser != "WL_OWNER" || r.SessionId == "" {
		t.Fatalf("create table: %+v", r)
	}
	// logoff
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.RequestType == "SESSION_DISCONNECT" })
	if !ok || r.SessionEnd == "" || r.Verb != "DISCONNECT" {
		t.Fatalf("logoff: %+v", r)
	}
	// signatures are unique
	seen := map[string]bool{}
	for _, r := range tl.logs {
		if seen[r.Signature] {
			t.Fatalf("duplicate signature %q", r.RawPayload)
		}
		seen[r.Signature] = true
	}
}

func TestOracleSyslogReal3164(t *testing.T) {
	tl := tallyOracleSyslog(t, "testdata/oracle/syslog-3164.log")
	checkOracleCounts(t, tl, "3164")
	// RFC 3164 has no year/zone: UTC and the current year (2026 here) are used
	r, ok := findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.DbUser == "MALLORY" })
	if !ok || !strings.HasPrefix(r.SqlTimestamp, "2026-11-26 18:51:") || r.ServerHostname != "db1.example.com" {
		t.Fatalf("3164 header: %+v", r)
	}
}

func TestOracleExportReal(t *testing.T) {
	tl := tallyOracleExport(t, "testdata/oracle/export-main.jsonl")
	checkOracleCounts(t, tl, "export")
	sys := tallyOracleSyslog(t, "testdata/oracle/syslog-5424.log")
	for v, n := range sys.byVerb {
		if tl.byVerb[v] != n {
			t.Errorf("verb %s export=%d syslog=%d", v, tl.byVerb[v], n)
		}
	}
	for _, r := range tl.logs {
		if r.ServerHostname != "db1.example.com" || r.LogSource != "filebeat:db1.example.com" || r.Signature == "" || !strings.HasPrefix(r.SqlTimestamp, "2026-11-26 18:5") {
			t.Fatalf("identity: %+v", r)
		}
	}
	// failed login: client address from AUTHENTICATION_TYPE, program, OS user, host
	r, ok := findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.DbUser == "MALLORY" })
	if !ok || r.ClientIp != "192.0.2.20" || r.ClientPort == "" || r.ClientHostname != "evil-host" || r.OsUser != "oracle" || !strings.HasPrefix(r.SourceProgram, "sqlplus@") ||
		r.Succeeded != "FALSE" || !strings.HasPrefix(r.Error, "ORA-01017") || r.RequestType != "SESSION_CONNECT" || r.SqlQuery != "" || r.DbName != "FREEPDB1" {
		t.Fatalf("export failed login: %+v", r)
	}
	// Turkish text + quotes, trailing NUL removed
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return strings.Contains(r.SqlQuery, "Şişli") })
	if !ok || !strings.Contains(r.SqlQuery, `'Şişli ''quoted'' "x" İstanbul çğıöşü'`) || r.Verb != "INSERT" || r.DbUser != "WL_APP" || r.Objects != "WL_OWNER.WL_EVENTS" || strings.ContainsRune(r.SqlQuery, 0) {
		t.Fatalf("turkish: %+v", r)
	}
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return strings.HasPrefix(r.SqlQuery, "select id,\n") })
	if !ok || r.Verb != "SELECT" || !strings.Contains(r.SqlQuery, "order  by id") {
		t.Fatalf("multiline: %+v", r)
	}
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool {
		return strings.HasPrefix(r.SqlQuery, "select count(*) from wl_owner.wl_events where id in (")
	})
	if !ok || len(r.SqlQuery) < 9400 || !strings.HasSuffix(r.SqlQuery, "2099\n)") || strings.Contains(r.AdditionalInfo, "truncated") {
		t.Fatalf("long statement: len=%d", len(r.SqlQuery))
	}
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.DbUser == "WL_RO" && r.Verb == "DELETE" })
	if !ok || r.Succeeded != "FALSE" || !strings.HasPrefix(r.Error, "ORA-02004") || r.ClientHostname != "report-host" {
		t.Fatalf("denied delete: %+v", r)
	}
	// exactly one event for each of UPDATE and DELETE (the implicit SELECT is dropped); the policy name travels in additional info
	r, ok = findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.Verb == "UPDATE" })
	if !ok || !strings.Contains(r.AdditionalInfo, `"unified_audit_policies":"QS_DML_POL"`) {
		t.Fatalf("update: %+v", r)
	}
	// session id keeps all 20 digits
	if r.SessionId == "" || len(r.SessionId) < 19 {
		t.Fatalf("session id %q", r.SessionId)
	}
}

func TestOracleTraditionalDocumentedFormat(t *testing.T) {
	oracleReset(t)
	for _, f := range []string{"testdata/oracle/traditional-documented.log", "testdata/oracle/traditional-documented-5424.log"} {
		lines := readLines(t, f)
		var logs []RawLog
		for _, l := range lines {
			raw, kind := parseOracleSyslog(l, "")
			if kind != oracleEvent {
				t.Fatalf("%s: not recognised: %.100s", f, l)
			}
			logs = append(logs, raw)
		}
		if len(logs) != 6 {
			t.Fatal(len(logs))
		}
		if logs[0].Verb != "LOGON" || logs[0].Succeeded != "TRUE" || logs[0].DbUser != "/" || logs[0].OsUser != "oracle" || logs[0].ClientWrkstn != "pts/0" || !strings.Contains(logs[0].AdditionalInfo, "SYSDBA") {
			t.Errorf("%s connect: %+v", f, logs[0])
		}
		if logs[1].RequestType != "SESSION_CONNECT" || logs[1].Succeeded != "FALSE" || !strings.HasPrefix(logs[1].Error, "ORA-01017") || logs[1].DbUser != "SCOTT" {
			t.Errorf("%s failed: %+v", f, logs[1])
		}
		if logs[2].Verb != "DROP" || logs[2].SqlQuery != "DROP TABLE hr.audit_demo PURGE" || logs[2].RequestType != "DB_SQL" || logs[2].Succeeded != "TRUE" {
			t.Errorf("%s drop: %+v", f, logs[2])
		}
		if logs[3].Verb != "SELECT" || logs[3].Succeeded != "FALSE" || !strings.HasPrefix(logs[3].Error, "ORA-01031") {
			t.Errorf("%s select: %+v", f, logs[3])
		}
		if logs[4].RequestType != "SESSION_DISCONNECT" {
			t.Errorf("%s logoff: %+v", f, logs[4])
		}
		if logs[5].SqlQuery != "UPDATE hr.t SET n='Şişli İstanbul' WHERE id=1" || logs[5].Verb != "UPDATE" {
			t.Errorf("%s turkish: %+v", f, logs[5])
		}
		if !strings.HasPrefix(logs[0].SqlTimestamp, "2026-11-26 18:50:01") || logs[0].ServerHostname != "db1.example.com" {
			t.Errorf("%s time/host: %+v", f, logs[0])
		}
	}
}

func TestOracleRecognitionIsStrict(t *testing.T) {
	oracleReset(t)
	good := readLines(t, "testdata/oracle/syslog-3164.log")[3]
	neg := []string{
		// truncated record (rsyslog maxMessageSize), wrong LENGTH, missing fields, other formats
		good[:len(good)-40],
		strings.Replace(good, "LENGTH: '", "LENGTH: '9", 1),
		strings.Replace(good, `ACTION:"1"`, `ACTIONX:"1"`, 1),
		strings.Replace(good, `ACTION:"`, `ACTION:"x`, 1),
		// other engines / sources
		`2026-11-26 15:25:10 UTC:127.0.0.1(51234):qs_app@wldb:[4242]:LOG:  connection authorized: user=qs_app database=wldb`,
		`2026-11-26 15:25:10.123 UTC [4242] LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>`,
		`{"atype":"authenticate","ts":{"$date":"2026-11-26T10:00:00.000+00:00"},"local":{"ip":"1.1.1.1","port":27017},"remote":{"ip":"2.2.2.2","port":1},"users":[],"param":{},"result":0}`,
		`{"real_userid":{"user":"bob","domain":"local"},"timestamp":"2026-11-26T10:00:00.000Z"}`,
		`LEEF:2.0|IBM|Guardium|11.5|Unified Audit|x=1`,
		`<14>Nov 26 10:00:00 host sshd[12]: Accepted password for root from 1.2.3.4 port 22 ssh2`,
		`<134>1 2026-11-26T18:51:50+00:00 host app - - - Unified Audit finished`,
		`<134>Nov 26 18:51:50 db1 Oracle Unified Audit[5]: LENGTH: '5' hello`,
		`<134>Nov 26 18:51:50 db1 Oracle Audit[5]: LENGTH : '5' ACTION :[3] 'abc' DATABASE USER:[1] 'x'`,
		`<134>Nov 26 18:51:50 db1 Oracle Audit[5]: LENGTH : '5' ACTION :[3] 'abc' DATABASE USER:[1] 'x' PRIVILEGE :[0] '' CLIENT USER:[1] 'o' CLIENT TERMINAL:[0] '' STATUS:[1] 'x'`,
		`{"msg":"Unified Audit","SESSIONID":1}`,
		`{"action_id":"LGIS","event_time":"2026-11-26T10:00:00","sequence_number":1,"server_principal_name":"a","file_name":"f","audit_file_offset":1}`,
	}
	for _, l := range neg {
		if raw, kind := parseOracleSyslog(l, "p"); kind != oracleUnknown {
			t.Errorf("recognised: %.120s -> %+v", l, raw)
		}
		if raw, ok := tryDecodeFilebeat(mssqlFilebeatLine(t, l)); !ok || (raw.IsParsed && raw.ServerType == "ORACLE") || raw.Ignored && !strings.Contains(l, "action_id") && strings.HasPrefix(l, "{") {
			t.Errorf("filebeat recognised: %.120s -> %+v", l, raw)
		}
	}
	// export JSON of another engine / bad time must not become an Oracle event
	for _, l := range []string{
		`{"EVENT_TIMESTAMP_UTC":"yesterday","ACTION_NAME":"LOGON","SESSIONID":1,"ENTRY_ID":1,"DBUSERNAME":"X"}`,
		`{"EVENT_TIMESTAMP_UTC":"2026-11-26T10:00:00.000000","ACTION_NAME":"","SESSIONID":1,"ENTRY_ID":1,"DBUSERNAME":"X"}`,
		`{"EVENT_TIMESTAMP_UTC":"2026-11-26T10:00:00.000000","SESSIONID":1,"ENTRY_ID":1}`,
	} {
		if raw, _ := tryDecodeFilebeat(mssqlFilebeatLine(t, l)); raw.IsParsed {
			t.Errorf("parsed: %s", l)
		}
	}
}

func TestOracleTransportHeaders(t *testing.T) {
	oracleReset(t)
	body := `Unified Audit[7]: LENGTH: '151' TYPE:"4" DBID:"1" SESID:"2" CLIENTID:"" ENTRYID:"1" STMTID:"1" DBUSER:"U" CURUSER:"U" ACTION:"100" RETCODE:"0" SCHEMA:"" OBJNAME:"" PDB_GUID:"" `
	// fix declared length to the real one
	rest := body[strings.Index(body, "TYPE:"):]
	body = strings.Replace(body, "LENGTH: '151'", "LENGTH: '"+strconv.Itoa(len(rest))+"'", 1)
	cases := map[string]string{
		"5424 offset":      `<134>1 2026-11-26T21:05:00.250+03:00 hostA Oracle - - -  ` + body,
		"3164":             `<134>Nov 26 18:05:00 hostA Oracle ` + body,
		"3164 no pri":      `Nov 26 18:05:00 hostA Oracle ` + body,
		"rfc3339 3164":     `<134>2026-11-26T18:05:00.250Z hostA Oracle ` + body,
		"trailing trimmed": `<134>Nov 26 18:05:00 hostA Oracle ` + strings.TrimRight(body, " "),
		"rsyslog escaped":  `<134>Nov 26 18:05:00 hostA Oracle ` + body,
	}
	for name, l := range cases {
		raw, kind := parseOracleSyslog(l, "")
		if kind != oracleEvent || raw.ServerHostname != "hostA" || !strings.HasPrefix(raw.SqlTimestamp, "2026-11-26 18:05:00") && !strings.HasPrefix(raw.SqlTimestamp, "2026-11-26 18:05:00") {
			t.Errorf("%s: kind=%v %+v", name, kind, raw)
		}
	}
	// +03:00 offset is honoured (21:05 local = 18:05 UTC)
	raw, _ := parseOracleSyslog(cases["5424 offset"], "")
	if raw.SqlTimestamp != "2026-11-26 18:05:00.250" {
		t.Errorf("offset: %s", raw.SqlTimestamp)
	}
	// December record read in January belongs to the previous year
	oracleNow = func() time.Time { return time.Date(2027, 1, 2, 0, 5, 0, 0, time.UTC) }
	raw, _ = parseOracleSyslog(`<134>Dec 31 23:59:00 hostA Oracle `+body, "")
	if !strings.HasPrefix(raw.SqlTimestamp, "2026-12-31 23:59:00") {
		t.Errorf("year rollover: %s", raw.SqlTimestamp)
	}
	// server name falls back to the connection peer when the header names none
	raw, kind := parseOracleSyslog(`<134>1 2026-11-26T18:05:00Z - Oracle - - -  `+body, "10.1.2.3")
	if kind != oracleEvent || raw.ServerHostname != "10.1.2.3" {
		t.Errorf("peer fallback: %+v", raw)
	}
}

// On the syslog path (Vector is_parsed=false) the Oracle record is parsed live; the implicit row is counted and dropped; other syslog stays in the queue.
func TestAppendDecodedParsesOracleSyslog(t *testing.T) {
	oracleReset(t)
	w := &IngestionWorker{filebeatEnabled: true, isolated: true}
	mk := func(payload string) kafka.Message {
		b, _ := json.Marshal(map[string]any{"host": "172.31.14.5", "is_parsed": false, "db_user": "unknown", "raw_payload": payload})
		return kafka.Message{Topic: "raw-db-logs", Value: b, Offset: 5}
	}
	lines := readLines(t, "testdata/oracle/syslog-5424.log")
	ev, ign := 0, 0
	for _, l := range lines {
		batch := w.appendDecoded(nil, mk(l))
		if len(batch) != 1 {
			t.Fatalf("batch %d", len(batch))
		}
		switch {
		case batch[0].Ignored:
			ign++
		case batch[0].IsParsed && batch[0].ServerType == "ORACLE":
			ev++
			if batch[0].LogSource != "syslog:172.31.14.5" {
				t.Fatalf("source %q", batch[0].LogSource)
			}
		default:
			t.Fatalf("not parsed: %+v", batch[0])
		}
	}
	if ev != 61 || ign != 4 {
		t.Fatalf("events %d ignored %d", ev, ign)
	}
	batch := w.appendDecoded(nil, mk(`<134>1 2026-11-26T15:44:12Z h qs-tls-check - - - hello`))
	if len(batch) != 1 || batch[0].IsParsed {
		t.Fatalf("other syslog must stay quarantined: %+v", batch)
	}
	// PostgreSQL is still handled by its own parser
	batch = w.appendDecoded(nil, mk(`<134>1 2026-11-26T15:44:12Z pghost postgres 1 - - `+smAudit))
	if len(batch) != 1 || !batch[0].IsParsed || batch[0].ServerType == "ORACLE" {
		t.Fatalf("postgres: %+v", batch)
	}
}

// On the filebeat-db-logs topic Winlogbeat and Filebeat envelopes are accepted, other envelopes are not.
func TestFilebeatTopicAcceptsWinlogbeatEnvelope(t *testing.T) {
	w := &IngestionWorker{filebeatEnabled: true, isolated: true}
	lines := readLines(t, "testdata/mssql/winlog-main.jsonl")
	batch := w.appendDecoded(nil, kafka.Message{Topic: filebeatKafkaTopic, Value: []byte(lines[3])})
	if len(batch) != 1 || !batch[0].IsParsed || batch[0].ServerType != "MS SQL SERVER" {
		t.Fatalf("winlogbeat envelope: %+v", batch)
	}
	batch = w.appendDecoded(nil, kafka.Message{Topic: filebeatKafkaTopic, Value: []byte(`{"message":"x","agent":{"type":"packetbeat"}}`)})
	if len(batch) != 1 || batch[0].IsParsed {
		t.Fatalf("unknown beat must stay quarantined: %+v", batch)
	}
}

// Real records that rsyslog forwards over TCP (omfwd, RSYSLOG_SyslogProtocol23Format): the raw message at the receiver.
func TestOracleSyslogForwardedOverTCP(t *testing.T) {
	oracleReset(t)
	n := 0
	for _, l := range readLines(t, "testdata/oracle/syslog-5424-forwarded-tcp.log") {
		raw, kind := parseOracleSyslog(l, "")
		if kind != oracleEvent || raw.ServerHostname != "db1.example.com" || raw.DbUser != "WL_RO" {
			t.Fatalf("%.100s -> %v %+v", l, kind, raw)
		}
		n++
	}
	if n < 2 {
		t.Fatalf("lines %d", n)
	}
}

// E11 (lab E2E, RFC 3164 from a +03:00 database): the zone-less header time was read as UTC, so events were stored 3 h in the future. The record carries no time
// of its own; a header time that lies in the future is shifted back by the zone offset (nearest 15 min) and tagged; real lab line shape.
func TestOracleSyslog3164ZoneFromFuture(t *testing.T) {
	old := oracleNow
	t.Cleanup(func() { oracleNow = old })
	body := strings.SplitN(readLines(t, "testdata/oracle/syslog-3164.log")[0], "Oracle ", 2)[1]
	// the database host (+03:00) writes 23:28:07 local = 20:28:07 UTC; the worker reads it 2 s later
	oracleNow = func() time.Time { return time.Date(2026, 11, 26, 20, 28, 9, 0, time.UTC) }
	raw, kind := parseOracleSyslog(`<134>Nov 26 23:28:07 db1.example.com Oracle `+body, "192.0.2.9")
	if kind != oracleEvent || !strings.HasPrefix(raw.SqlTimestamp, "2026-11-26 20:28:07") {
		t.Fatalf("future 3164 time not corrected: %v %q", kind, raw.SqlTimestamp)
	}
	if !strings.Contains(raw.AdditionalInfo, `"qs_time_zone_assumed":"true"`) {
		t.Errorf("shift must be tagged: %q", raw.AdditionalInfo)
	}
	// a +05:30 database
	oracleNow = func() time.Time { return time.Date(2026, 11, 26, 20, 28, 9, 0, time.UTC) }
	raw, _ = parseOracleSyslog(`<134>Nov 27 01:58:07 db1.example.com Oracle `+body, "")
	if !strings.HasPrefix(raw.SqlTimestamp, "2026-11-26 20:28:07") {
		t.Errorf("+05:30: %q", raw.SqlTimestamp)
	}
	// a time in the past (UTC host, or delayed delivery) and a small clock skew stay as they are, untagged
	for _, l := range []string{`<134>Nov 26 20:20:00 h Oracle `, `<134>Nov 26 20:30:00 h Oracle `} {
		raw, _ = parseOracleSyslog(l+body, "")
		if !strings.HasPrefix(raw.SqlTimestamp, "2026-11-26 20:") || strings.Contains(raw.AdditionalInfo, "qs_time_zone_assumed") {
			t.Errorf("%q: %q %q", l, raw.SqlTimestamp, raw.AdditionalInfo)
		}
	}
	// RFC 5424 / RFC 3339 times carry their own offset: never touched
	oracleNow = func() time.Time { return time.Date(2026, 11, 26, 17, 0, 0, 0, time.UTC) }
	raw, _ = parseOracleSyslog(`<134>1 2026-11-26T23:28:07+03:00 db1.example.com Oracle - - -  `+body, "")
	if !strings.HasPrefix(raw.SqlTimestamp, "2026-11-26 20:28:07") || strings.Contains(raw.AdditionalInfo, "qs_time_zone_assumed") {
		t.Errorf("5424 must be untouched: %q", raw.SqlTimestamp)
	}
}
