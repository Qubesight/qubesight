// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/segmentio/kafka-go"
)

// V1 (2.0.114): lines that are legitimately identical must stay distinct events; a redelivery must not create a second one.

func idOf(t *testing.T, r RawLog) string {
	t.Helper()
	if !r.IsParsed || r.Ignored {
		t.Fatalf("not an event: %+v", r)
	}
	env, err := RawLogToEnvelope(&r)
	if err != nil {
		t.Fatal(err)
	}
	return env.EventID
}

// pickFile: first line of a fixture that Filebeat dispatch turns into a stored event.
func pickFile(t *testing.T, rel string) string {
	t.Helper()
	for _, l := range dxFile(t, rel) {
		if r, ok := tryDecodeFilebeat(dxEnvelopeAt(t, l, 1, "/p")); ok && r.IsParsed && !r.Ignored {
			return l
		}
	}
	t.Fatalf("%s has no event", rel)
	return ""
}

// pickSyslog: first wire line of a fixture that the syslog dispatch turns into a stored event.
func pickSyslog(t *testing.T, w *IngestionWorker, rel string) string {
	t.Helper()
	for _, l := range dxFile(t, rel) {
		if r, _ := dxSyslog(t, w, l); r.IsParsed && !r.Ignored {
			return l
		}
	}
	t.Fatalf("%s has no event", rel)
	return ""
}

func dxEnvelopeAt(t *testing.T, msg string, offset int, path string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"@metadata": map[string]any{"beat": "filebeat"}, "agent": map[string]any{"type": "filebeat", "name": "db1"},
		"input": map[string]any{"type": "filestream"}, "host": map[string]any{"name": "db1.example.com", "ip": []string{"192.0.2.10"}},
		"event": map[string]any{"timezone": "+03:00"}, "message": msg,
		"log": map[string]any{"offset": offset, "file": map[string]any{"path": path, "inode": "403792", "device_id": "64512", "fingerprint": "773a60136439eec7"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestIdentitySyslogIdenticalLinesStayDistinct(t *testing.T) {
	oracleReset(t)
	w := &IngestionWorker{filebeatEnabled: true, isolated: true}
	lines := map[string]string{
		"pg":      "<134>1 2026-11-26T15:44:12+03:00 pghost postgres 1 - - " + smAudit,
		"pgerr":   "<134>1 2026-11-26T15:44:12+03:00 pghost postgres 1 - - " + smErr,
		"hana":    "<134>1 2026-11-26T10:15:30+03:00 hana1 HDB_HXE 1 - - " + dxFile(t, "hana/audit_new.log")[4],
		"mariadb": pickSyslog(t, w, "mysql/mariadb-syslog-5424.txt"),
		"percona": pickSyslog(t, w, "mysql/percona80-json-syslog-5424.txt"),
		"oracle":  pickSyslog(t, w, "oracle/syslog-5424.log"),
	}
	send := func(payload, vecID string, partition int, offset int64) RawLog {
		m := map[string]any{"host": "172.31.14.5", "is_parsed": false, "db_user": "unknown", "raw_payload": payload}
		if vecID != "" {
			m["sequence_or_offset"] = vecID
		}
		b, _ := json.Marshal(m)
		batch := w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Partition: partition, Offset: offset, Value: b})
		if len(batch) != 1 {
			t.Fatalf("batch %d", len(batch))
		}
		return batch[0]
	}
	for name, l := range lines {
		// no Vector id (fallback = Kafka position): 5 identical lines at 5 offsets -> 5 events; the same record redelivered -> the same event
		ids := map[string]bool{}
		for i := 0; i < 5; i++ {
			ids[idOf(t, send(l, "", 0, int64(100+i)))] = true
		}
		if len(ids) != 5 {
			t.Errorf("%s: 5 identical lines gave %d events", name, len(ids))
		}
		if idOf(t, send(l, "", 0, 100)) != idOf(t, send(l, "", 0, 100)) {
			t.Errorf("%s: redelivered record changed identity", name)
		}
		// with the Vector line id (production): distinct ids -> distinct events, same id (Vector/Kafka redelivery, other offset) -> one event
		if idOf(t, send(l, "vl:aaa", 0, 1)) == idOf(t, send(l, "vl:bbb", 0, 2)) {
			t.Errorf("%s: two Vector line ids collapsed", name)
		}
		if idOf(t, send(l, "vl:aaa", 0, 1)) != idOf(t, send(l, "vl:aaa", 3, 77)) {
			t.Errorf("%s: the same Vector line id must keep its identity after redelivery", name)
		}
	}
}

func TestIdentityFilebeatPosition(t *testing.T) {
	oracleReset(t)
	msgs := map[string]string{
		"pg": smAudit, "pgerr": smErr, "hana": dxFile(t, "hana/audit_new.log")[4], "mariadb": pickFile(t, "mysql/mariadb-file.txt"),
		"percona": pickFile(t, "mysql/percona80-json-file.txt"), "oracletext": pickFile(t, "oracle/syslog-5424.log"),
	}
	for name, m := range msgs {
		a, _ := tryDecodeFilebeat(dxEnvelopeAt(t, m, 1000, "/var/log/x.log"))
		a2, _ := tryDecodeFilebeat(dxEnvelopeAt(t, m, 1000, "/var/log/x.log")) // Filebeat re-send: same offset
		b, _ := tryDecodeFilebeat(dxEnvelopeAt(t, m, 2000, "/var/log/x.log"))  // identical line elsewhere in the file
		c, _ := tryDecodeFilebeat(dxEnvelopeAt(t, m, 1000, "/var/log/y.log"))  // another file
		if idOf(t, a) != idOf(t, a2) {
			t.Errorf("%s: re-sent line changed identity", name)
		}
		if idOf(t, a) == idOf(t, b) || idOf(t, a) == idOf(t, c) {
			t.Errorf("%s: identical lines at other positions collapsed", name)
		}
	}
	// no position (older Filebeat / unit input): identity from content as before
	r, _ := tryDecodeFilebeat(dxEnvelope(t, smAudit))
	if r.SequenceOrOffset != "" {
		t.Errorf("no position -> no id, got %q", r.SequenceOrOffset)
	}
}

// Export rows carry their own keys: all rows of a real fixture are distinct events (two identical statements = two rows), and the same row shipped again (job overlap, other
// file offset) is ONE event.
func TestIdentityExportRows(t *testing.T) {
	oracleReset(t)
	for _, f := range []string{"mssql/export-main.jsonl", "mssql/export-bc.jsonl", "clickhouse/audit-export.jsonl", "oracle/export-main.jsonl"} {
		ids := map[string]bool{}
		n := 0
		for i, l := range dxFile(t, f) {
			r, _ := tryDecodeFilebeat(dxEnvelopeAt(t, l, 10000+i*500, "/var/log/qubesight/audit.jsonl"))
			if !r.IsParsed || r.Ignored {
				continue
			}
			n++
			id := idOf(t, r)
			ids[id] = true
			again, _ := tryDecodeFilebeat(dxEnvelopeAt(t, l, 900000+i, "/var/log/qubesight/audit.jsonl.1"))
			if idOf(t, again) != id {
				t.Fatalf("%s #%d: the same row shipped again got a second identity", f, i+1)
			}
		}
		if n == 0 || len(ids) != n {
			t.Errorf("%s: %d events, %d identities", f, n, len(ids))
		}
	}
	// two identical statements by the same user in the same instant but different rows stay two events
	row := pickFile(t, "mssql/export-main.jsonl")
	other := strings.Replace(row, `"audit_file_offset":`, `"audit_file_offset":1`, 1)
	x, _ := tryDecodeFilebeat(dxEnvelopeAt(t, row, 1, "/f"))
	y, _ := tryDecodeFilebeat(dxEnvelopeAt(t, other, 1, "/f"))
	if other == row || !y.IsParsed || idOf(t, x) == idOf(t, y) {
		t.Errorf("two rows that differ only in audit_file_offset must be two events")
	}
}

func TestIdentityWinlogbeatRecordID(t *testing.T) {
	var ids = map[string]bool{}
	n := 0
	for i, l := range dxFile(t, "mssql/winlog-main.jsonl") {
		r, ok := tryDecodeFilebeat([]byte(l))
		if !ok {
			t.Fatal("envelope")
		}
		if r.IsParsed && !r.Ignored {
			n++
			ids[idOf(t, r)] = true
			if !strings.HasPrefix(r.SequenceOrOffset, "wl:") && !strings.HasPrefix(r.SequenceOrOffset, "mssql:") {
				t.Errorf("#%d: id %q", i, r.SequenceOrOffset)
			}
		}
	}
	if n == 0 {
		t.Fatal("no events")
	}
	t.Logf("winlog events %d identities %d", n, len(ids))
}

// MongoDB and Couchbase identities are unchanged: no id is attached, so the content identity is exactly as before (and independent of the file offset).
func TestIdentityMongoCouchbaseUnchanged(t *testing.T) {
	for name, m := range map[string]string{"mongo": mongoInsertAudit, "couchbase": couchbaseSelectAudit, "couchbasefail": couchbaseAuthFailAudit} {
		a, _ := tryDecodeFilebeat(dxEnvelopeAt(t, m, 100, "/var/log/audit.json"))
		b, _ := tryDecodeFilebeat(dxEnvelopeAt(t, m, 900, "/var/log/audit.json"))
		if !a.IsParsed || a.SequenceOrOffset != "" || b.SequenceOrOffset != "" {
			t.Errorf("%s: parsed=%v id=%q", name, a.IsParsed, a.SequenceOrOffset)
		}
		if idOf(t, a) != idOf(t, b) {
			t.Errorf("%s: content identity must not depend on the offset", name)
		}
	}
	// a Guardium event (already parsed by Vector) is never touched by the self-managed hooks
	w := &IngestionWorker{filebeatEnabled: true, isolated: true}
	b, _ := json.Marshal(map[string]any{"host": "h", "is_parsed": true, "db_user": "U", "sql_query": "SELECT 1", "sequence_or_offset": "g-1", "raw_payload": smAudit})
	batch := w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: b})
	if len(batch) != 1 || batch[0].SequenceOrOffset != "g-1" || batch[0].DbUser != "U" {
		t.Errorf("guardium id changed: %+v", batch)
	}
	_ = fmt.Sprint()
}

// E1 (lab E2E): SQL Server writes five identical statements with the same event_time, sequence_number, session and audit_file_offset. The export job adds
// qs_row_ordinal (position inside the audit block); identity comes from the record position only, never from the text.
func TestIdentityMSSQLExportOrdinal(t *testing.T) {
	row := pickFile(t, "mssql/export-main.jsonl")
	withOrd := func(ord int, stmt string) string {
		s := row[:len(row)-1] + fmt.Sprintf(`,"qs_row_ordinal":%d}`, ord)
		if stmt != "" {
			s = strings.Replace(s, `"statement":"`, `"statement":"`+stmt, 1)
		}
		return s
	}
	ids := map[string]bool{}
	for i := 1; i <= 5; i++ {
		r, _ := tryDecodeFilebeat(dxEnvelopeAt(t, withOrd(i, ""), 100+i, "/f"))
		ids[idOf(t, r)] = true
	}
	if len(ids) != 5 {
		t.Fatalf("5 identical rows with ordinals 1..5 = %d events, want 5", len(ids))
	}
	// the same row (same ordinal) shipped again, from another file/offset, is one event
	a, _ := tryDecodeFilebeat(dxEnvelopeAt(t, withOrd(3, ""), 1, "/f"))
	b, _ := tryDecodeFilebeat(dxEnvelopeAt(t, withOrd(3, ""), 777, "/f.1"))
	if idOf(t, a) != idOf(t, b) {
		t.Errorf("the same audit position shipped again must keep its identity")
	}
	// the identity ignores the statement text: same position, other text = same id
	c, _ := tryDecodeFilebeat(dxEnvelopeAt(t, withOrd(3, "X"), 5, "/f"))
	if a.SequenceOrOffset == "" || a.SequenceOrOffset != c.SequenceOrOffset {
		t.Errorf("source record id must not depend on content: %q vs %q", a.SequenceOrOffset, c.SequenceOrOffset)
	}
}
