// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"github.com/qubesight/control-plane/internal/capabilities"
	"strings"
	"testing"
)

// The payloads in this file are the producers' DOCUMENTED formats (Azure SQL audit fields, CloudWatch Logs -> Kinesis gzip envelope,
// MariaDB audit plugin and pgaudit lines); not field names invented by a developer. Sources are at the top of cloudaudit.go and rdsaudit.go.

func azureBatchRecord(session any, extra map[string]any) map[string]any {
	props := map[string]any{
		"event_time": "2026-10-17 07:00:01.1234567", "sequence_number": 1, "action_id": "BCM", "action_name": "BATCH COMPLETED", "succeeded": "true",
		"is_column_permission": false, "session_id": session, "server_principal_id": 270, "database_principal_id": 1, "object_id": 0, "class_type": "DB",
		"session_server_principal_name": "alice", "server_principal_name": "alice", "database_principal_name": "dbo", "server_instance_name": "qs-sqlsrv",
		"database_name": "salesdb", "schema_name": "dbo", "object_name": "customers", "statement": "SELECT TOP 5 * FROM dbo.customers WHERE region = 'EU'",
		"application_name": "Microsoft SQL Server Management Studio - Query", "client_ip": "10.1.2.3", "host_name": "WS-ALICE", "duration_milliseconds": 12, "response_rows": 5,
		"affected_rows": 0, "audit_schema_version": 1, "data_sensitivity_information": "",
	}
	for k, v := range extra {
		props[k] = v
	}
	return map[string]any{
		"LogicalServerName": "qs-sqlsrv", "SubscriptionId": "00000000-0000-0000-0000-000000000001", "ResourceGroup": "rg-audit",
		"time": "2026-10-17T07:00:01.2000000Z", "resourceId": "/SUBSCRIPTIONS/00000000-0000-0000-0000-000000000001/RESOURCEGROUPS/RG-AUDIT/PROVIDERS/MICROSOFT.SQL/SERVERS/QS-SQLSRV/DATABASES/SALESDB",
		"category": "SQLSecurityAuditEvents", "operationName": "AuditEvent", "properties": props,
	}
}

func envelope(recs ...map[string]any) []byte {
	arr := make([]any, len(recs))
	for i, r := range recs {
		arr[i] = r
	}
	b, _ := json.Marshal(map[string]any{"records": arr})
	return b
}

func TestAzureSQLAuditBatchWithNumericFieldsIsParsed(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	evs, ok := decodeEventHubPayload(envelope(azureBatchRecord(55, nil)))
	if !ok || len(evs) != 1 {
		t.Fatalf("gerçek biçimli Azure SQL kaydı (sayısal session_id) çözülmeli: ok=%v n=%d", ok, len(evs))
	}
	e := evs[0]
	want := map[string]string{
		"DbUser": e.DbUser, "DbName": e.DbName, "SqlQuery": e.SqlQuery, "ClientIp": e.ClientIp, "ClientHostname": e.ClientHostname, "SourceProgram": e.SourceProgram,
		"ServerHostname": e.ServerHostname, "SessionId": e.SessionId, "RecordsAffected": e.RecordsAffected, "ReturnedDataCount": e.ReturnedDataCount, "Succeeded": e.Succeeded,
		"Verb": e.Verb, "ServerType": e.ServerType, "SqlTimestamp": e.SqlTimestamp, "Objects": e.Objects, "RuleDescription": e.RuleDescription, "CurrentDbUser": e.CurrentDbUser,
	}
	exp := map[string]string{
		"DbUser": "alice", "DbName": "salesdb", "SqlQuery": "SELECT TOP 5 * FROM dbo.customers WHERE region = 'EU'", "ClientIp": "10.1.2.3", "ClientHostname": "WS-ALICE",
		"SourceProgram": "Microsoft SQL Server Management Studio - Query", "ServerHostname": "qs-sqlsrv", "SessionId": "55", "RecordsAffected": "0", "ReturnedDataCount": "5",
		"Succeeded": "TRUE", "Verb": "SELECT", "ServerType": "AZURE SQL", "SqlTimestamp": "2026-10-17 07:00:01.123", "Objects": "dbo.customers", "RuleDescription": "BATCH COMPLETED", "CurrentDbUser": "dbo",
	}
	for k, w := range exp {
		if want[k] != w {
			t.Errorf("%s = %q, beklenen %q", k, want[k], w)
		}
	}
	if !e.IsParsed || e.RawPayload == "" || e.RequestType != "" {
		t.Errorf("IsParsed/RawPayload/RequestType: %v %q %q (istek türü SQL varsa flushBatch'te DB_SQL olur)", e.IsParsed, e.RawPayload, e.RequestType)
	}
	if _, err := RawLogToEnvelope(&e); err != nil {
		t.Errorf("olay zamanı çözülebilmeli (karantinaya gitmemeli): %v", err)
	}
}

func TestAzureSQLAuditAuthenticationEvents(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	ok1 := azureBatchRecord(61, map[string]any{"action_id": "DAGS", "action_name": "DATABASE AUTHENTICATION SUCCEEDED", "statement": "", "succeeded": "true", "object_name": "", "schema_name": ""})
	bad := azureBatchRecord(62, map[string]any{"action_id": "DAGF", "action_name": "DATABASE AUTHENTICATION FAILED", "statement": "", "succeeded": "false", "server_principal_name": "mallory", "session_server_principal_name": "mallory", "client_ip": "203.0.113.9", "object_name": "", "schema_name": ""})
	evs, ok := decodeEventHubPayload(envelope(ok1, bad))
	if !ok || len(evs) != 2 {
		t.Fatalf("n=%d ok=%v", len(evs), ok)
	}
	for i, wantOK := range []bool{true, false} {
		e := evs[i]
		if e.RequestType != "SESSION_CONNECT" || e.QueryCategory != "AUTH" || e.SqlQuery != "" {
			t.Errorf("oturum açma olayı %d: %+v", i, e)
		}
		if got := e.Succeeded == "TRUE"; got != wantOK {
			t.Errorf("olay %d succeeded=%q", i, e.Succeeded)
		}
	}
	if evs[1].DbUser != "mallory" || evs[1].ClientIp != "203.0.113.9" || evs[1].Error == "" {
		t.Errorf("başarısız giriş ayrıntıları: %+v", evs[1])
	}
	// If "succeeded" is not written, the action ID (DAGF = failed) decides.
	noFlag := azureBatchRecord(63, map[string]any{"action_id": "DAGF", "action_name": "DATABASE AUTHENTICATION FAILED", "statement": ""})
	delete(noFlag["properties"].(map[string]any), "succeeded")
	if evs, _ := decodeEventHubPayload(envelope(noFlag)); len(evs) != 1 || evs[0].Succeeded != "FALSE" {
		t.Errorf("eylem kimliğinden başarısızlık: %+v", evs)
	}
}

func TestAzureSQLAuditTypeSuffixedAndFlattenedFields(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	// Log Analytics/AzureDiagnostics flattening: fields at the top level, with _s/_d/_t suffixes.
	rec := map[string]any{
		"time": "2026-10-17T07:00:02.0000000Z", "category": "SQLSecurityAuditEvents", "LogicalServerName_s": "qs-sqlsrv",
		"event_time_t": "2026-10-17T07:00:01.5Z", "action_name_s": "BATCH COMPLETED", "succeeded_s": "false", "session_id_d": 77, "server_principal_name_s": "bob",
		"database_name_s": "hr", "statement_s": "DELETE FROM dbo.salary WHERE id < 100", "client_ip_s": "10.5.5.5", "application_name_s": "sqlcmd", "affected_rows_d": 40,
	}
	evs, ok := decodeEventHubPayload(envelope(rec))
	if !ok || len(evs) != 1 {
		t.Fatalf("sonekli alanlar çözülmeli: ok=%v n=%d", ok, len(evs))
	}
	e := evs[0]
	if e.DbUser != "bob" || e.DbName != "hr" || e.SessionId != "77" || e.Verb != "DELETE" || e.Succeeded != "FALSE" || e.RecordsAffected != "40" || e.SourceProgram != "sqlcmd" ||
		e.SqlTimestamp != "2026-10-17 07:00:01.500" {
		t.Errorf("eşleme: %+v", e)
	}
}

func TestAzureSQLAuditSingleRecordWithoutEnvelopeAndStandardShapesStillWork(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	b, _ := json.Marshal(azureBatchRecord(9, nil))
	if evs, ok := decodeEventHubPayload(b); !ok || len(evs) != 1 || evs[0].DbUser != "alice" {
		t.Errorf("zarfsız tek Azure kaydı: %v %+v", ok, evs)
	}
	// Formats with QubeSight field names and mixed types (a numeric field is not an error).
	if evs, ok := decodeEventHubPayload([]byte(`[{"db_user":"u1","sql_query":"SELECT 1","client_port":5432,"records_affected":3}]`)); !ok || len(evs) != 1 || evs[0].ClientPort != "5432" || evs[0].RecordsAffected != "3" {
		t.Errorf("standart dizi + sayısal alan: %v %+v", ok, evs)
	}
	if evs, ok := decodeEventHubPayload([]byte(`{"records":[{"DB_USER":"u2","SQL_QUERY":"SELECT 2"}]}`)); !ok || len(evs) != 1 || evs[0].DbUser != "u2" {
		t.Errorf("anahtarlarda büyük/küçük harf ayrımı yok (encoding/json gibi): %v %+v", ok, evs)
	}
}

func TestEventHubInvalidRecordsAreQuarantinedNotDropped(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	good := azureBatchRecord(1, nil)
	evs, ok := decodeEventHubPayload(envelope(good, map[string]any{"foo": "bar"}, map[string]any{}))
	if !ok || len(evs) != 3 {
		t.Fatalf("üç kayıt (1 geçerli + 2 geçersiz) dönmeli: %v %d", ok, len(evs))
	}
	if !evs[0].IsParsed || evs[1].IsParsed || evs[2].IsParsed || evs[1].Error == "" || evs[1].RawPayload == "" {
		t.Errorf("geçersizler karantina işaretli olmalı: %+v", evs)
	}
	for _, bad := range []string{`not json`, ``, `   `, `{"records":[]}`, `{"a":1} {"b":2}`, `"just a string"`, `42`} {
		if got, ok := decodeEventHubPayload([]byte(bad)); ok {
			t.Errorf("%q çözülmemeli: %+v", bad, got)
		}
	}
}

// ---- AWS: CloudWatch Logs subscription envelope (gzip), RDS audit lines ----

func cwEnvelope(logGroup string, messages ...string) []byte {
	events := make([]any, len(messages))
	for i, m := range messages {
		events[i] = map[string]any{"id": "3817230000000000000000000000000000000000000000000000000" + string(rune('0'+i)), "timestamp": 1792220401000 + int64(i)*1000, "message": m}
	}
	b, _ := json.Marshal(map[string]any{"messageType": "DATA_MESSAGE", "owner": "123456789012", "logGroup": logGroup, "logStream": "orders-db", "subscriptionFilters": []string{"qs-to-kinesis"}, "logEvents": events})
	return b
}

func gz(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	w.Close()
	return buf.Bytes()
}

func TestKinesisCloudWatchGzipEnvelopeJSONMessage(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	inner := `{"db_user":"app","sql_query":"INSERT INTO orders VALUES (1)","verb":"INSERT","db_name":"shop","client_ip":"10.0.0.7"}`
	evs, unh, ok := decodeKinesisRecord(gz(t, cwEnvelope("/aws/rds/instance/orders-db/audit", inner)), "k")
	if !ok || len(evs) != 1 || len(unh) != 0 {
		t.Fatalf("gzip'li zarf: ok=%v evs=%d unh=%d", ok, len(evs), len(unh))
	}
	if evs[0].DbUser != "app" || evs[0].LogSource != "/aws/rds/instance/orders-db/audit" || !evs[0].IsParsed {
		t.Errorf("%+v", evs[0])
	}
	// If the message has no time, CloudWatch's event time is used (not silently the current time).
	if evs[0].SqlTimestamp != "2026-10-17 07:00:01.000" {
		t.Errorf("CloudWatch olay zamanı: %q", evs[0].SqlTimestamp)
	}
	if _, err := RawLogToEnvelope(&evs[0]); err != nil {
		t.Errorf("zaman çözülebilmeli: %v", err)
	}
}

func TestKinesisControlMessageIsSkippedAndCorruptOrOversizedGzipIsVisible(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	ctrl := `{"messageType":"CONTROL_MESSAGE","owner":"CloudwatchLogs","logGroup":"","logStream":"","subscriptionFilters":[],"logEvents":[{"id":"","timestamp":1792220401000,"message":"CWL CONTROL MESSAGE: Checking health of destination Kinesis stream."}]}`
	for _, payload := range [][]byte{[]byte(ctrl), gz(t, []byte(ctrl))} {
		if evs, unh, ok := decodeKinesisRecord(payload, "k"); !ok || len(evs) != 0 || len(unh) != 0 {
			t.Errorf("kontrol iletisi olay/ham satır üretmemeli: %v %d %d", ok, len(evs), len(unh))
		}
	}
	corrupt := gz(t, []byte(strings.Repeat("x", 100)))[:20]
	if evs, unh, ok := decodeKinesisRecord(corrupt, "k"); !ok || len(evs) != 0 || len(unh) != 1 || !strings.Contains(unh[0], "gzip açılamadı") {
		t.Errorf("bozuk gzip görünür olmalı: %v %v %v", ok, evs, unh)
	}
	bomb := gz(t, bytes.Repeat([]byte{'a'}, maxInflatedRecordBytes+1024))
	if _, unh, ok := decodeKinesisRecord(bomb, "k"); !ok || len(unh) != 1 || !strings.Contains(unh[0], "sınırını aşıyor") {
		t.Errorf("gzip bombası reddedilmeli: %v %v", ok, unh)
	}
}

func TestRDSMariaDBAuditLines(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	lines := []string{
		`20261017 07:00:01,ip-10-0-1-100,admin,10.0.1.55,23,2561,QUERY,sales,'SELECT * FROM customers WHERE id=1',0`,
		`20261017 07:00:02,ip-10-0-1-100,app,10.0.1.56:54312,24,2562,QUERY,sales,'INSERT INTO orders (a, b) VALUES (\'x,y\', 2)',0`,
		`20261017 07:00:03,ip-10-0-1-100,mallory,203.0.113.9,25,0,FAILED_CONNECT,,,1045`,
		`20261017 07:00:04,ip-10-0-1-100,app,10.0.1.56,26,0,CONNECT,sales,TLSv1.3,0`,
		`20261017 07:00:05,ip-10-0-1-100,app,localhost,27,2563,QUERY,sales,'SELECT 1\nFROM dual',1064`,
		`20261017 07:00:06,ip-10-0-1-100,app,10.0.1.56,28,2564,READ,sales,customers,`,
		`20261017 07:00:07,ip-10-0-1-100,app,10.0.1.56,28,2564,DISCONNECT,,,0`,
	}
	evs, unh, ok := decodeKinesisRecord(gz(t, cwEnvelope("/aws/rds/instance/orders-db/audit", lines...)), "k")
	if !ok || len(evs) != len(lines) || len(unh) != 0 {
		t.Fatalf("her satır ayrıştırılmalı: ok=%v evs=%d unh=%v", ok, len(evs), unh)
	}
	e := evs[0]
	if e.DbUser != "admin" || e.ClientIp != "10.0.1.55" || e.DbName != "sales" || e.SqlQuery != "SELECT * FROM customers WHERE id=1" || e.Verb != "SELECT" || e.RequestType != "DB_SQL" ||
		e.Succeeded != "TRUE" || e.SessionId != "23" || e.ServerType != "MYSQL" || e.ServerHostname != "ip-10-0-1-100" || e.SqlTimestamp != "2026-10-17 07:00:01.000" || e.ServiceName != "orders-db" {
		t.Errorf("QUERY: %+v", e)
	}
	if e := evs[1]; e.SqlQuery != `INSERT INTO orders (a, b) VALUES ('x,y', 2)` || e.ClientIp != "10.0.1.56" || e.ClientPort != "54312" || e.Verb != "INSERT" {
		t.Errorf("virgüllü ve kaçışlı sorgu, host:port: %+v", e)
	}
	if e := evs[2]; e.RequestType != "SESSION_CONNECT" || e.Succeeded != "FALSE" || e.Error != "retcode 1045" || e.DbUser != "mallory" || e.QueryCategory != "AUTH" {
		t.Errorf("FAILED_CONNECT: %+v", e)
	}
	if e := evs[3]; e.RequestType != "SESSION_CONNECT" || e.Succeeded != "TRUE" || e.DbName != "sales" {
		t.Errorf("CONNECT: %+v", e)
	}
	if e := evs[4]; e.SqlQuery != "SELECT 1\nFROM dual" || e.Succeeded != "FALSE" || e.ClientHostname != "localhost" || e.ClientIp != "" {
		t.Errorf("hatalı sorgu (retcode 1064), çok satırlı, yerel ana makine: %+v", e)
	}
	if e := evs[5]; e.RequestType != "DB_ACCESS" || e.Objects != "customers" || e.QueryCategory != "DQL_SELECT" || len(e.AffectedTables) != 1 {
		t.Errorf("TABLE olayı: %+v", e)
	}
	if e := evs[6]; e.RequestType != "SESSION_DISCONNECT" {
		t.Errorf("DISCONNECT: %+v", e)
	}
	for i := range evs {
		if _, err := RawLogToEnvelope(&evs[i]); err != nil {
			t.Errorf("satır %d zamanı çözülemedi: %v", i, err)
		}
	}
}

func TestRDSPgAuditLines(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	prefix := "2026-10-17 07:00:01 UTC:192.0.2.7(39330):testpar@test_database:[21638]:LOG:  "
	lines := []string{
		prefix + `AUDIT: SESSION,2,1,READ,SELECT,,,select * from test_table;,<not logged>`,
		prefix + `AUDIT: OBJECT,1,1,WRITE,UPDATE,TABLE,public.account,"update account set a = 1, b = 2",<none>`,
		prefix + `AUDIT: SESSION,5,1,DDL,CREATE TABLE,TABLE,public.t1,CREATE TABLE t1 (id int);,<not logged>`,
		"2026-10-17 07:00:09 UTC:[local]:postgres@postgres:[1]:LOG:  AUDIT: SESSION,1,1,ROLE,GRANT,,,GRANT ALL ON t1 TO bob;,<not logged>",
		"2026-10-17 07:00:10 UTC:2001:db8::7(5432):v6@db:[9]:LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>",
		prefix + `connection authorized: user=testpar database=test_database`, // non-AUDIT server line: a session event (since 10 November)
		"2026-10-17 07:00:11 UTC::@:[1362]:LOG:  checkpoint starting: time",   // non-audit: not written, counted
		"freeform text from somewhere else", // unrecognised -> raw
	}
	evs, unh, ok := decodeKinesisRecord(gz(t, cwEnvelope("/aws/rds/instance/orders-pg/postgresql", lines...)), "k")
	if !ok || len(evs) != 7 || len(unh) != 1 {
		t.Fatalf("7 kayıt (5 denetim + oturum + yoksayılan checkpoint) + 1 ham satır beklenir: ok=%v evs=%d unh=%d", ok, len(evs), len(unh))
	}
	if c := evs[5]; c.RequestType != "SESSION_CONNECT" || c.Succeeded != "TRUE" || c.DbUser != "testpar" {
		t.Fatalf("oturum satırı: %+v", c)
	}
	if !evs[6].Ignored {
		t.Fatalf("checkpoint yazılmamalı: %+v", evs[6])
	}
	e := evs[0]
	if e.DbUser != "testpar" || e.DbName != "test_database" || e.ClientIp != "192.0.2.7" || e.ClientPort != "39330" || e.SessionId != "21638" || e.SqlQuery != "select * from test_table;" ||
		e.Verb != "SELECT" || e.Category != "READ" || e.ServerType != "POSTGRESQL" || e.ServerHostname != "orders-pg" || e.SqlTimestamp != "2026-10-17 07:00:01.000" || e.RequestType != "DB_SQL" || e.Succeeded != "" {
		t.Errorf("SESSION/READ: %+v", e)
	}
	if e := evs[1]; e.SqlQuery != "update account set a = 1, b = 2" || e.Objects != "public.account" || e.ObjectType != "TABLE" || e.Verb != "UPDATE" || e.Category != "WRITE" {
		t.Errorf("OBJECT/WRITE (tırnaklı virgüllü ifade): %+v", e)
	}
	if e := evs[2]; e.Verb != "CREATE TABLE" || e.Objects != "public.t1" {
		t.Errorf("DDL: %+v", e)
	}
	if e := evs[3]; e.ClientIp != "" || e.DbUser != "postgres" || e.Verb != "GRANT" {
		t.Errorf("yerel bağlantı: %+v", e)
	}
	if e := evs[4]; e.ClientIp != "2001:db8::7" || e.ClientPort != "5432" {
		t.Errorf("IPv6 istemci: %+v", e)
	}
	if !strings.Contains(unh[0], "freeform text") {
		t.Errorf("tanınmayan satır ham kalmalı: %v", unh)
	}
}

func TestKinesisStandardShapesAndUnknownJSONAreNotLost(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	// Old/standard formats must not break.
	for _, payload := range []string{
		`{"db_user":"u","sql_query":"SELECT 1","verb":"SELECT"}`,
		`[{"db_user":"u","sql_query":"SELECT 1"}]`,
		`{"records":[{"db_user":"u","sql_query":"SELECT 1"}]}`,
	} {
		if evs, unh, ok := decodeKinesisRecord([]byte(payload), "k"); !ok || len(evs) != 1 || len(unh) != 0 {
			t.Errorf("%s: %v %d %d", payload, ok, len(evs), len(unh))
		}
	}
	// An unrecognised but valid JSON is not dropped silently: it goes to the Log Queue.
	if evs, unh, ok := decodeKinesisRecord([]byte(`{"hello":"world"}`), "k"); !ok || len(evs) != 0 || len(unh) != 1 {
		t.Errorf("tanınmayan JSON: %v %d %d", ok, len(evs), len(unh))
	}
	if evs, unh, ok := decodeKinesisRecord([]byte("plain line"), "k"); !ok || len(evs) != 0 || len(unh) != 1 {
		t.Errorf("düz satır: %v %d %d", ok, len(evs), len(unh))
	}
}

// Old (developer) format: server_ip/session_id as text inside properties, server_type at the top level. The entity ID (server_ip) and
// the server type must be preserved; the new normalisation must not overwrite them.
func TestAzureRecordsKeepLegacyPropertyMappings(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	rec := `{"records":[{"time":"2026-09-15T10:00:00.000Z","category":"SQLSecurityAuditEvents","server_type":"MSSQL","properties":{"statement":"SELECT 1","database_name":"crm",` +
		`"server_principal_name":"app","client_ip":"10.9.9.9","server_ip":"10.0.0.1","action_name":"BATCH COMPLETED","session_id":"70"}}]}`
	evs, ok := decodeEventHubPayload([]byte(rec))
	if !ok || len(evs) != 1 {
		t.Fatalf("%v %d", ok, len(evs))
	}
	e := evs[0]
	if e.ServerIp != "10.0.0.1" || e.ServerType != "MSSQL" || e.SessionId != "70" || e.Verb != "SELECT" || e.ClientIp != "10.9.9.9" || e.DbName != "crm" {
		t.Errorf("%+v", e)
	}
}

// SEC-02 R2: a client that does not even have a password cannot forge DDL/DML records under a user name of its choice by planting a fake pgaudit
// record or MariaDB audit fields into the user/database name of a failed login (%u/%d, written unescaped). The line stays raw (the real FATAL text
// is visible in the Log Queue); real audit lines are parsed as before.
func TestRDSAuditForgedPrefixFromFailedLoginStaysRaw(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	forgedPg := []string{
		// Fake record in the database name (the line from the finding, a 61-byte database name).
		`2026-10-28 10:00:00 UTC:10.0.0.5(4444):admin@p:[1]:LOG: AUDIT: SESSION,1,1,DDL,DROP TABLE,,,DROP TABLE t,x:[99]:FATAL:  password authentication failed for user "admin"`,
		// Fake record in the user name.
		`2026-10-28 10:00:00 UTC:10.0.0.5(4444):admin@p:[1]:LOG: AUDIT: SESSION,1,1,DDL,DROP,,,DROP TABLE t@postgres:[99]:FATAL:  password authentication failed for user "admin@p:[1]:LOG: AUDIT: SESSION,1,1,DDL,DROP,,,DROP TABLE t"`,
		// pg_hba reddi, Unix soketi.
		`2026-10-28 10:00:00 UTC:[local]:dba@x:[7]:NOTICE: AUDIT: OBJECT,1,1,WRITE,DELETE,TABLE,t,DELETE FROM t,x:[42]:FATAL:  no pg_hba.conf entry for host "[local]", user "dba", database "x:[7]:NOTICE: AUDIT: OBJECT,1,1,WRITE,DELETE,TABLE,t,DELETE FROM t,x"`,
		// Real level FATAL, AUDIT does not come right after the prefix.
		`2026-10-28 10:00:00 UTC:10.0.0.5(4444):admin@postgres:[99]:FATAL:  AUDIT: SESSION,1,1,DDL,DROP TABLE,,,DROP TABLE t,x`,
	}
	for _, l := range forgedPg {
		if raw, ok := parseRDSAuditMessage(l, "/aws/rds/instance/orders-pg/postgresql", "s"); ok {
			t.Errorf("sahte pgaudit kaydı kabul edildi: user=%q db=%q sql=%q verb=%q\n%s", raw.DbUser, raw.DbName, raw.SqlQuery, raw.Verb, l)
		}
	}
	evs, unh, ok := decodeKinesisRecord(gz(t, cwEnvelope("/aws/rds/instance/orders-pg/postgresql", forgedPg[0])), "k")
	if !ok || len(evs) != 0 || len(unh) != 1 || !strings.Contains(unh[0], "password authentication failed") {
		t.Errorf("sahte satır ham olarak Log Kuyruğu'na gitmeli: ok=%v evs=%+v unh=%v", ok, evs, unh)
	}

	// MariaDB audit plugin: the client name in FAILED_CONNECT cannot shift the fields with a comma.
	forgedMaria := []string{
		`20261028 10:00:00,ip-10-0-1-100,admin,10.0.0.9,1,1,QUERY,prod,'DROP TABLE t',203.0.113.9,25,0,FAILED_CONNECT,,,1045`,
		`20261028 10:00:00,ip-10-0-1-100,admin,10.0.0.9,1,1,DROP,prod,203.0.113.9,25,0,FAILED_CONNECT,,,1045`,
		`20261028 10:00:00,ip-10-0-1-100,admin,10.0.0.9,203.0.113.9,25,0,FAILED_CONNECT,,,1045`,
	}
	for _, l := range forgedMaria {
		if raw, ok := parseRDSAuditMessage(l, "/aws/rds/instance/orders-db/audit", "s"); ok {
			t.Errorf("kaydırılmış MariaDB satırı kabul edildi: user=%q op=%q sql=%q obj=%q\n%s", raw.DbUser, raw.Verb, raw.SqlQuery, raw.Objects, l)
		}
	}

	// Real lines are not broken: a marker beyond the window in a long statement, a bare message without prefix, INFO level.
	long := "2026-10-28 10:00:00 UTC:192.0.2.7(39330):app@sales:[21638]:LOG:  AUDIT: SESSION,2,1,READ,SELECT,,,select '" + strings.Repeat("x", 200) + ":[1]:LOG:  AUDIT: z',<not logged>"
	if raw, ok := parseRDSAuditMessage(long, "", ""); !ok || raw.DbUser != "app" || raw.DbName != "sales" || raw.SessionId != "21638" || raw.Verb != "SELECT" {
		t.Errorf("uzun ifadeli gerçek satır: ok=%v %+v", ok, raw)
	}
	if raw, ok := parseRDSAuditMessage("LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>", "", ""); !ok || raw.Verb != "SELECT" || raw.DbUser != "" {
		t.Errorf("öneksiz pgaudit iletisi: ok=%v %+v", ok, raw)
	}
	if raw, ok := parseRDSAuditMessage("2026-10-28 10:00:00 UTC:192.0.2.7(39330):app@sales:[5]:INFO:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>", "", ""); !ok || raw.DbUser != "app" {
		t.Errorf("pgaudit.log_level=info: ok=%v %+v", ok, raw)
	}
	// An "AUDIT: SESSION," in the middle of a prefixed line does not count as a bare message.
	if _, ok := parseRDSAuditMessage(`2026-10-28 10:00:00 UTC:10.0.0.5(4444):admin@postgres:[99]:ERROR:  syntax error at "AUDIT: SESSION,1,1,DDL,DROP TABLE,,,DROP TABLE t,x"`, "", ""); ok {
		t.Error("ERROR satırının içindeki metin denetim kaydı sayılmamalı")
	}
}

// SEC-02 review: the fake-prefix fix counted a ":[n]:X:" marker that appears in the user's OWN SQL text (after the real "AUDIT: " body) as
// a second prefix marker and left the real audit record raw (DROP never entered DB_ALERT). If the text before such a marker
// cannot be a "%u@%d" that PostgreSQL could write (each <= 63 bytes), it is not a prefix marker; fake prefix lines still stay raw.
func TestRDSPgAuditMarkInsideOwnSQLIsParsedForgeryStaysRaw(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	own := []struct{ line, user, db, sql, verb string }{
		// The line from the review: the marker in the comment, ~80 bytes after the real prefix.
		{`2026-10-28 10:00:00 UTC:10.0.0.5(4444):app@prod:[12345]:LOG:  AUDIT: SESSION,1,1,DDL,DROP TABLE,TABLE,public.t,DROP TABLE t /*:[1]:A:*/,<not logged>`,
			"app", "prod", "DROP TABLE t /*:[1]:A:*/", "DROP TABLE"},
		// The marker is at the start of the SQL, looks like a level but is not followed by a space.
		{`2026-10-28 10:00:00 UTC:10.0.0.5(4444):app@prod:[12345]:LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,/*:[1]:LOG:*/ select 1,<not logged>`,
			"app", "prod", "/*:[1]:LOG:*/ select 1", "SELECT"},
		// A complete pgaudit message inside the statement (a query that searches the audit table).
		{`2026-10-28 10:00:00 UTC:[local]:app@prod:[7]:LOG:  AUDIT: OBJECT,1,1,WRITE,DELETE,TABLE,public.orders,delete from orders where note = ':[1]:LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1',<none>`,
			"app", "prod", "delete from orders where note = ':[1]:LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1'", "DELETE"},
	}
	for _, c := range own {
		raw, ok := parseRDSAuditMessage(c.line, "/aws/rds/instance/orders-pg/postgresql", "s")
		if !ok || raw.DbUser != c.user || raw.DbName != c.db || raw.SqlQuery != c.sql || raw.Verb != c.verb {
			t.Errorf("kendi SQL'inde işaret olan gerçek kayıt ayrıştırılmalı: ok=%v user=%q db=%q sql=%q verb=%q\n%s", ok, raw.DbUser, raw.DbName, raw.SqlQuery, raw.Verb, c.line)
		}
	}
	evs, unh, ok := decodeKinesisRecord(gz(t, cwEnvelope("/aws/rds/instance/orders-pg/postgresql", own[0].line)), "k")
	if !ok || len(evs) != 1 || len(unh) != 0 || evs[0].Verb != "DROP TABLE" {
		t.Errorf("DROP kaydı etkinlik tablosuna gitmeli, karantinaya değil: ok=%v evs=%+v unh=%v", ok, evs, unh)
	}

	// Fake prefix lines (the %u/%d of a failed login) must stay raw: the original finding + 63-byte limits + localised level.
	db63 := "p:[1]:LOG:  AUDIT: SESSION,1,1,DDL,DROP TABLE,,,DROP TABLE t,"
	db63 += strings.Repeat("x", 63-len(db63))
	user63 := "admin@u:[1]:LOG:  AUDIT: SESSION,1,1,DDL,DROP TABLE,,,DROP t,"
	user63 += strings.Repeat("y", 63-len(user63))
	forged := []string{
		`2026-10-28 10:00:00 UTC:10.0.0.5(4444):admin@p:[1]:LOG: AUDIT: SESSION,1,1,DDL,DROP TABLE,,,DROP TABLE t,x:[99]:FATAL:  password authentication failed for user "admin"`,
		`2026-10-28 10:00:00 UTC:10.0.0.5(4444):admin@p:[1]:LOG: AUDIT: SESSION,1,1,DDL,DROP,,,DROP TABLE t@postgres:[99]:FATAL:  password authentication failed for user "admin@p:[1]:LOG: AUDIT: SESSION,1,1,DDL,DROP,,,DROP TABLE t"`,
		`2026-10-28 10:00:00 UTC:[local]:dba@x:[7]:NOTICE: AUDIT: OBJECT,1,1,WRITE,DELETE,TABLE,t,DELETE FROM t,x:[42]:FATAL:  no pg_hba.conf entry for host "[local]", user "dba", database "x:[7]:NOTICE: AUDIT: OBJECT,1,1,WRITE,DELETE,TABLE,t,DELETE FROM t,x"`,
		`2026-10-28 10:00:00 UTC:10.0.0.5(4444):admin@postgres:[99]:FATAL:  AUDIT: SESSION,1,1,DDL,DROP TABLE,,,DROP TABLE t,x`,
		// A 63-byte database name (the truncation limit) and a 63-byte user name + 63-byte database name.
		`2026-10-28 10:00:00 UTC:10.0.0.5(4444):admin@` + db63 + `:[99]:FATAL:  password authentication failed for user "admin"`,
		`2026-10-28 10:00:00 UTC:10.0.0.5(4444):` + user63 + "@" + strings.Repeat("d", 63) + `:[99]:FATAL:  password authentication failed`,
		// The fake statement itself contains ":[n]:" (it tries to swallow the ':' of the real marker).
		`2026-10-28 10:00:00 UTC:10.0.0.5(4444):admin@p:[1]:LOG:  AUDIT: SESSION,1,1,DDL,DROP TABLE,,,DROP TABLE t:[2]:[99]:FATAL:  password authentication failed`,
		// The FATAL that drops while the startup packet is being decoded writes the names WITHOUT truncation (replication=invalid): the real marker is far beyond 127 bytes.
		`2026-10-28 10:00:00 UTC:10.0.0.5(4444):admin@p:[1]:LOG:  AUDIT: SESSION,1,1,DDL,DROP TABLE,,,DROP TABLE t,` + strings.Repeat("x", 300) +
			`:[99]:FATAL:  invalid value for parameter "replication": "bogus"`,
		// The LOG line that arrives when the same connection closes immediately is also written with untruncated names.
		`2026-10-28 10:00:00 UTC:10.0.0.5(4444):admin@p:[1]:LOG:  AUDIT: SESSION,1,1,DDL,DROP TABLE,,,DROP TABLE t,` + strings.Repeat("x", 300) +
			`:[99]:LOG:  could not send data to client: Broken pipe`,
		// No user name given (%u = [unknown]), database name untruncated.
		`2026-10-28 10:00:00 UTC:10.0.0.5(4444):[unknown]@p:[1]:LOG:  AUDIT: SESSION,1,1,DDL,DROP TABLE,,,DROP TABLE t,` + strings.Repeat("x", 300) +
			`:[99]:FATAL:  no PostgreSQL user name specified in startup packet`,
		// lc_messages localised: the real level is not ASCII uppercase.
		`2026-10-28 10:00:00 UTC:10.0.0.5(4444):admin@p:[1]:LOG:  AUDIT: SESSION,1,1,DDL,DROP TABLE,,,DROP TABLE t,x:[99]:ÖLÜMCÜL (FATAL):  "admin" kullanıcısı için parola doğrulaması başarısız oldu`,
	}
	// Known limit: a marker in the SQL text in the form of a real prefix end (":[n]:LEVEL:  ") cannot be distinguished from a FATAL line with untruncated
	// names; the line stays raw (visible in the Log Queue), it is not accepted as a fake record.
	forged = append(forged,
		`2026-10-28 10:00:00 UTC:10.0.0.5(4444):app@prod:[12345]:LOG:  AUDIT: SESSION,1,1,DDL,DROP TABLE,TABLE,public.t,DROP TABLE t /*:[99]:FATAL:  x*/,<not logged>`)
	for _, l := range forged {
		if raw, ok := parseRDSAuditMessage(l, "/aws/rds/instance/orders-pg/postgresql", "s"); ok {
			t.Errorf("sahte pgaudit kaydı kabul edildi: user=%q db=%q sql=%q verb=%q\n%s", raw.DbUser, raw.DbName, raw.SqlQuery, raw.Verb, l)
		}
	}
}

// The audit line of RDS for MySQL 8.4 writes the connection type after retcode (real AWS output, 10 November 2026).
func TestRDSMySQL84AuditLinesWithTrailingFields(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	lines := []string{
		`20261110 13:20:16,ip-10-1-5-59,qsadmin,172.31.71.77,50,0,CONNECT,,,0,SSL`,
		`20261110 13:20:16,ip-10-1-5-59,qsadmin,172.31.71.77,50,3880,QUERY,,'INSERT INTO cw_t VALUES (1,\'a\')',0,,`,
		`20261110 13:20:16,ip-10-1-5-59,qsadmin,172.31.71.77,50,3886,QUERY,,'SELECT * FROM qs_no_such_table',1146,,`,
		`20261110 13:20:16,ip-10-1-5-59,qsadmin,172.31.71.77,50,0,DISCONNECT,cwdb,,0,SSL`,
		`20261110 13:20:16,ip-10-1-5-59,qsadmin,172.31.71.77,51,0,FAILED_CONNECT,,,1045,SSL`,
		`20261110 13:22:00,ip-10-1-5-59,rdsadmin,localhost,13,4018,QUERY,mysql,'SELECT 1',0,,`,
	}
	var got []RawLog
	for _, l := range lines {
		r, ok := parseRDSAuditMessage(l, "/aws/rds/instance/qs-das2-mysql/audit", "s")
		if !ok {
			t.Fatalf("not parsed: %s", l)
		}
		got = append(got, r)
	}
	if got[0].RequestType != "SESSION_CONNECT" || got[0].Succeeded != "TRUE" || got[0].ClientIp != "172.31.71.77" || !strings.Contains(got[0].AdditionalInfo, "SSL") {
		t.Fatalf("connect: %+v", got[0])
	}
	if got[1].SqlQuery != "INSERT INTO cw_t VALUES (1,'a')" || got[1].Verb != "INSERT" || got[1].Succeeded != "TRUE" {
		t.Fatalf("insert: %+v", got[1])
	}
	if got[2].Succeeded != "FALSE" || got[2].Error != "retcode 1146" {
		t.Fatalf("error statement: %+v", got[2])
	}
	if got[3].RequestType != "SESSION_DISCONNECT" || got[3].DbName != "cwdb" {
		t.Fatalf("disconnect: %+v", got[3])
	}
	if got[4].Verb != "FAILED_CONNECT" || got[4].Succeeded != "FALSE" {
		t.Fatalf("failed connect: %+v", got[4])
	}
	if !isAWSRDSAdminActivity(&got[5]) {
		t.Fatalf("rdsadmin local query must be recognised: %+v", got[5])
	}
	// The extra field cannot contain anything other than letters/digits (a shift by a comma in the user name is still rejected).
	for _, bad := range []string{
		`20261110 13:20:16,h,qs,1.2.3.4,50,1,QUERY,db,'SELECT 1',0,'x'`,
		`20261110 13:20:16,h,qs,1.2.3.4,50,1,QUERY,db,'SELECT 1',0,a b`,
	} {
		if _, ok := parseRDSAuditMessage(bad, "", ""); ok {
			t.Fatalf("accepted: %s", bad)
		}
	}
}
