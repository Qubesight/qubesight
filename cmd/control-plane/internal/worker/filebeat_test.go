// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"strings"
	"testing"

	"github.com/segmentio/kafka-go"
)

// Real production audit lines (.128: MongoDB Enterprise 8.0, Couchbase 7.2.3).

func wrapEnvelope(message string) []byte {
	// Filebeat 9.5.3 Kafka output envelope (simplified)
	return []byte(`{"@timestamp":"2026-09-09T19:37:27.557Z","@metadata":{"beat":"filebeat","type":"_doc","version":"9.5.3"},` +
		`"input":{"type":"filestream"},"agent":{"type":"filebeat","name":"dbowner.corp.example"},` +
		`"host":{"name":"dbowner.corp.example","hostname":"dbowner.corp.example"},` +
		`"log":{"offset":0,"file":{"path":"/var/log/mongodb/audit.json","inode":"106403653"}},` +
		`"message":` + quoteJSON(message) + `}`)
}

const mongoInsertAudit = `{ "atype" : "authCheck", "ts" : { "$date" : "2026-09-09T22:37:40.623+03:00" }, "local" : { "ip" : "127.0.0.1", "port" : 27017 }, "remote" : { "ip" : "10.0.0.5", "port" : 34020 }, "users" : [ { "user" : "qubesight", "db" : "admin" } ], "roles" : [ { "role" : "root", "db" : "admin" } ], "param" : { "command" : "insert", "ns" : "audit_test.customers", "args" : { "insert" : "customers", "documents" : [ { "name" : "envelope-test", "t" : 1788982660599 } ], "ordered" : true, "$db" : "audit_test" } }, "result" : 0 }`

const couchbaseSelectAudit = `{"description":"A N1QL SELECT statement was executed","errors":null,"id":28672,"isAdHoc":true,"local":{"ip":"127.0.0.1","port":8093},"metrics":{"elapsedTime":"15.219455ms","executionTime":"14.211188ms","resultCount":3,"resultSize":1},"name":"SELECT statement","node":"127.0.0.1:8091","real_userid":{"domain":"local","user":"Administrator"},"remote":{"ip":"192.168.1.42","port":55362},"requestId":"e92f72c5-dda0-4c70-9e19-9c03c6534bfb","statement":"SELECT name FROM ` + "`furkanbuket`" + ` LIMIT 3;","status":"success","timestamp":"2026-09-09T22:38:47.634+03:00","userAgent":"CBQ/2.0"}`

const couchbaseAuthFailAudit = `{"description":"REST operation failed due to authentication failure","id":8264,"local":{"ip":"127.0.0.1","port":8091},"name":"authentication failure","raw_url":"/pools/default","real_userid":{"domain":"anonymous","user":""},"remote":{"ip":"172.16.3.9","port":52882},"timestamp":"2026-09-09T22:28:47.883+03:00"}`

func TestFilebeatMongoInsert(t *testing.T) {
	raw, ok := tryDecodeFilebeat(wrapEnvelope(mongoInsertAudit))
	if !ok {
		t.Fatal("filebeat zarfı tanınmadı")
	}
	if !raw.IsParsed {
		t.Fatalf("parse edilemedi: %+v", raw)
	}
	if raw.Source != "filebeat:dbowner.corp.example" {
		t.Errorf("source=%s", raw.Source)
	}
	if raw.LogSource != "MONGODB" || raw.ServerType != "MONGODB" {
		t.Errorf("log_source=%s server_type=%s", raw.LogSource, raw.ServerType)
	}
	if raw.DbUser != "qubesight" {
		t.Errorf("db_user=%s", raw.DbUser)
	}
	if raw.DbName != "audit_test" {
		t.Errorf("db_name=%s", raw.DbName)
	}
	if raw.ClientIp != "10.0.0.5" || raw.ServerIp != "127.0.0.1" || raw.ServerPort != "27017" {
		t.Errorf("adres alanları: client=%s:%s server=%s:%s", raw.ClientIp, raw.ClientPort, raw.ServerIp, raw.ServerPort)
	}
	if raw.QueryCategory != "DML_MODIFY" {
		t.Errorf("category=%s", raw.QueryCategory)
	}
	if len(raw.AffectedTables) != 1 || raw.AffectedTables[0] != "audit_test.customers" {
		t.Errorf("affected=%v", raw.AffectedTables)
	}
	if raw.Succeeded != "1" || raw.SqlQuery == "" || !strings.Contains(raw.SqlQuery, "insert") {
		t.Errorf("succeeded=%s sql=%s", raw.Succeeded, raw.SqlQuery)
	}
	if raw.Signature == "" {
		t.Error("imza hesaplanmadı")
	}
	if raw.SqlTimestamp != "2026-09-09 19:37:40.623" { // 22:37:40+03:00 = 19:37:40 UTC; independent of the server's time zone
		t.Errorf("sql_timestamp=%s", raw.SqlTimestamp)
	}
}

func TestFilebeatCouchbaseSelect(t *testing.T) {
	env := wrapEnvelope(couchbaseSelectAudit)
	// simulate the couchbase path
	env = []byte(strings.Replace(string(env), "/var/log/mongodb/audit.json", "/opt/couchbase/var/lib/couchbase/logs/audit.log", 1))
	raw, ok := tryDecodeFilebeat(env)
	if !ok || !raw.IsParsed {
		t.Fatalf("parse edilemedi: ok=%v raw=%+v", ok, raw)
	}
	if raw.LogSource != "COUCHBASE" || raw.ServerType != "COUCHBASE" {
		t.Errorf("log_source=%s", raw.LogSource)
	}
	if raw.DbUser != "Administrator" {
		t.Errorf("db_user=%s", raw.DbUser)
	}
	if raw.ClientIp != "192.168.1.42" {
		t.Errorf("client_ip=%s", raw.ClientIp)
	}
	if raw.QueryCategory != "DQL_SELECT" {
		t.Errorf("category=%s", raw.QueryCategory)
	}
	if raw.DbName != "furkanbuket" {
		t.Errorf("db_name=%s bucket çıkarılamadı", raw.DbName)
	}
	// resultCount is the result returned to the client (returned_data_count); a SELECT modifies no document (records_affected empty). elapsedTime -> ms.
	if raw.Succeeded != "1" || raw.ReturnedDataCount != "3" || raw.RecordsAffected != "" || raw.ResponseTime != "15.219455" {
		t.Errorf("succeeded=%s returned=%s records=%s response=%s", raw.Succeeded, raw.ReturnedDataCount, raw.RecordsAffected, raw.ResponseTime)
	}
	if raw.SessionId != "e92f72c5-dda0-4c70-9e19-9c03c6534bfb" {
		t.Errorf("session=%s", raw.SessionId)
	}
}

func TestFilebeatCouchbaseAuthFail(t *testing.T) {
	env := wrapEnvelope(couchbaseAuthFailAudit)
	env = []byte(strings.Replace(string(env), "/var/log/mongodb/audit.json", "/opt/couchbase/var/lib/couchbase/logs/audit.log", 1))
	raw, ok := tryDecodeFilebeat(env)
	if !ok || !raw.IsParsed {
		t.Fatalf("parse edilemedi")
	}
	if raw.DbUser != "anonymous" {
		t.Errorf("db_user=%s", raw.DbUser)
	}
	if raw.QueryCategory != "AUTH" || raw.RequestType != "SESSION_CONNECT" {
		t.Errorf("category=%s request=%s", raw.QueryCategory, raw.RequestType)
	}
	if raw.Succeeded != "0" {
		t.Errorf("auth failure succeeded=0 olmalı, %s", raw.Succeeded)
	}
}

func TestFilebeatNonFilebeatAndJunk(t *testing.T) {
	// The Vector syslog schema is not an envelope
	if _, ok := tryDecodeFilebeat([]byte(`{"log_source":"POSTGRESQL","client_ip":"1.2.3.4","is_parsed":true}`)); ok {
		t.Error("vector mesajı filebeat sanıldı")
	}
	// Invalid JSON content -> unparsed queue
	raw, ok := tryDecodeFilebeat(wrapEnvelope("bu bir json değil"))
	if !ok {
		t.Fatal("zarf tanınmadı")
	}
	if raw.IsParsed || raw.RawPayload != "bu bir json değil" || raw.LogSource != "filebeat:dbowner.corp.example" {
		t.Errorf("unparsed bekleniyordu: %+v", raw)
	}
}

func quoteJSON(s string) string {
	// minimal JSON string escape for the test helpers
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// SEC-02 R2: someone who writes to filebeat-db-logs with the shared qs-filebeat identity cannot forge events under another product name
// (Guardium/Oracle) by sending a plain RawLog that is NOT a Filebeat envelope, and cannot bypass the Filebeat off switch. Real Filebeat envelopes (Mongo/Couchbase) are decoded as before;
// the Vector RawLog in raw-db-logs is not affected.
func TestFilebeatTopicAcceptsOnlyFilebeatEnvelopes(t *testing.T) {
	forged := []byte(`{"product":"Guardium","vendor":"IBM","server_type":"ORACLE","server_ip":"10.0.0.1","db_user":"SYS","client_ip":"10.0.0.9",` +
		`"sql_query":"GRANT DBA TO X","sql_timestamp":"2026-10-28 10:00:00","integration_id":"guardium-cm","stream_or_topic":"raw-db-logs"}`)
	eh := []byte(`{"records":[{"time":"2026-10-28T10:00:00Z","category":"SQLSecurityAuditEvents","properties":{"statement":"DROP TABLE t","server_principal_name":"sa","action_name":"BATCH COMPLETED"}}]}`)

	on := &IngestionWorker{filebeatEnabled: true}
	for name, v := range map[string][]byte{"düz RawLog": forged, "Event Hub": eh} {
		b := on.appendDecoded(nil, kafka.Message{Topic: "filebeat-db-logs", Partition: 2, Offset: 7, Value: v})
		if len(b) != 1 {
			t.Fatalf("%s: tek kayıt beklenir: %+v", name, b)
		}
		r := b[0]
		if r.IsParsed || r.Ignored || r.RawPayload != string(v) || r.Product != "" || r.DbUser != "" || r.IntegrationID != "" ||
			r.StreamOrTopic != "filebeat-db-logs" || r.SequenceOrOffset != "7" || r.PartitionOrShard != "2" {
			t.Errorf("%s: zarf olmayan ileti ham olarak karantinaya gitmeli, alanları uydurulmamalı: %+v", name, r)
		}
	}
	// With a real envelope (Filebeat 9.5.3, Mongo) it is decoded when on.
	if b := on.appendDecoded(nil, kafka.Message{Topic: "filebeat-db-logs", Value: wrapEnvelope(mongoInsertAudit)}); len(b) != 1 || !b[0].IsParsed || b[0].Ignored ||
		b[0].DbUser != "qubesight" || b[0].ServerType != "MONGODB" {
		t.Errorf("gerçek Filebeat zarfı çözülmeli: %+v", b)
	}
	if b := on.appendDecoded(nil, kafka.Message{Topic: "filebeat-db-logs", Value: wrapEnvelope(couchbaseSelectAudit)}); len(b) != 1 || !b[0].IsParsed || b[0].Ignored {
		t.Errorf("gerçek Couchbase zarfı çözülmeli: %+v", b)
	}

	// Filebeat off: EVERY message on the topic is not written (envelope or not).
	off := &IngestionWorker{filebeatEnabled: false}
	for name, v := range map[string][]byte{"düz RawLog": forged, "Event Hub": eh, "zarf": wrapEnvelope(mongoInsertAudit)} {
		if b := off.appendDecoded(nil, kafka.Message{Topic: "filebeat-db-logs", Value: v}); len(b) != 1 || !b[0].Ignored {
			t.Errorf("%s: Filebeat kapalıyken yazılmamalı: %+v", name, b)
		}
	}

	// raw-db-logs (written only by Vector) is unchanged: the plain RawLog is decoded, the Filebeat switch does not affect it.
	if b := off.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: forged}); len(b) != 1 || !b[0].IsParsed || b[0].Ignored || b[0].DbUser != "SYS" {
		t.Errorf("raw-db-logs RawLog'u eskisi gibi çözülmeli: %+v", b)
	}
}

// Couchbase DML: mutationCount -> records_affected, resultCount (0 if no RETURNING) -> returned_data_count, executionTime if elapsedTime is absent.
func TestFilebeatCouchbaseMutationMetrics(t *testing.T) {
	line := `{"description":"A N1QL UPDATE statement was executed","id":28676,"local":{"ip":"127.0.0.1","port":8093},"metrics":{"executionTime":"1.5s","mutationCount":7,"resultCount":0},"name":"UPDATE statement","node":"127.0.0.1:8091","real_userid":{"domain":"local","user":"app"},"remote":{"ip":"192.168.1.42","port":55362},"requestId":"r-1","statement":"UPDATE b SET x=1","status":"success","timestamp":"2026-11-17T10:00:00.000+03:00"}`
	var raw RawLog
	if !mapCouchbaseAudit(line, "h", &raw) {
		t.Fatal("ayrışmalı")
	}
	if raw.RecordsAffected != "7" || raw.ReturnedDataCount != "0" || raw.ResponseTime != "1500" {
		t.Fatalf("records=%s returned=%s response=%s", raw.RecordsAffected, raw.ReturnedDataCount, raw.ResponseTime)
	}
}

func TestCouchbaseDurationMs(t *testing.T) {
	for in, want := range map[string]string{"15.219455ms": "15.219455", "1.2s": "1200", "850µs": "0.85", "850μs": "0.85", "1m2s": "62000", "": "", "abc": "", "-1ms": ""} {
		if got := couchbaseDurationMs(in); got != want {
			t.Errorf("%q → %q, beklenen %q", in, got, want)
		}
	}
}
