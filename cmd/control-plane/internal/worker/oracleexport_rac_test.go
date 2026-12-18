// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/json"
	"strings"
	"testing"
)

func oracleExportEnvelope(t *testing.T, line, jobHost string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"@metadata": map[string]any{"beat": "filebeat"}, "agent": map[string]any{"type": "filebeat", "name": jobHost},
		"input": map[string]any{"type": "filestream"}, "host": map[string]any{"name": jobHost}, "message": line,
		"log": map[string]any{"file": map[string]any{"path": "/var/log/qubesight/oracle-audit.jsonl"}, "offset": 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func decodeOracleExport(t *testing.T, line, jobHost string) RawLog {
	t.Helper()
	raw, ok := tryDecodeFilebeat(oracleExportEnvelope(t, line, jobHost))
	if !ok || !raw.IsParsed || raw.Ignored || raw.ServerType != "ORACLE" {
		t.Fatalf("not an Oracle event: ok=%v %+v", ok, raw)
	}
	return raw
}

// The same audit row exported twice (a second job on another host, an overlapping re-read) is ONE event: the identity holds the row's own keys and the database
// name, never the host that ran the job. Rows of the real 23ai Free trail (DB_UNIQUE_NAME present) and of the 18c shape (no DB_UNIQUE_NAME, SERVER_HOST present).
func TestOracleExportSameRowTwiceIsOneEvent(t *testing.T) {
	n := 0
	for _, l := range readLines(t, "testdata/oracle/export-main.jsonl") {
		if r, _ := tryDecodeFilebeat(oracleExportEnvelope(t, l, "x")); r.Ignored { // implicit rows are counted, not stored
			continue
		}
		n++
		a := decodeOracleExport(t, l, "node-a.example.com")
		b := decodeOracleExport(t, l, "node-b.example.com")
		if a.Signature != b.Signature || a.SequenceOrOffset != b.SequenceOrOffset || a.Signature == "" {
			t.Fatalf("one row, two jobs, two identities: %q vs %q", a.SequenceOrOffset, b.SequenceOrOffset)
		}
	}
	if n < 50 {
		t.Fatalf("only %d rows checked", n)
	}
	// a different instance of the same database is a different event (same time, session and entry numbers can repeat across instances)
	row := func(inst, host string) string {
		return `{"EVENT_TIMESTAMP_UTC":"2026-11-27T10:00:00.123456","AUDIT_TYPE":"Standard","SESSIONID":4711,"ENTRY_ID":3,"STATEMENT_ID":9,"DBID":2222222222,"INSTANCE_ID":` + inst +
			`,"DB_UNIQUE_NAME":"ORCL","SERVER_HOST":"` + host + `","DBUSERNAME":"APP","ACTION_NAME":"INSERT","RETURN_CODE":0,"OBJECT_SCHEMA":"APP","OBJECT_NAME":"ORDERS","SQL_TEXT":"INSERT INTO app.orders VALUES (1)"}`
	}
	r1 := decodeOracleExport(t, row("1", "rac1.example.com"), "rac1.example.com")
	r2 := decodeOracleExport(t, row("2", "rac2.example.com"), "rac1.example.com")  // job on node 1 exports the row of instance 2
	r2b := decodeOracleExport(t, row("2", "rac2.example.com"), "rac2.example.com") // a second job on node 2 exports it again
	if r1.SequenceOrOffset == r2.SequenceOrOffset {
		t.Fatal("rows of two instances collapsed")
	}
	if r2.SequenceOrOffset != r2b.SequenceOrOffset {
		t.Fatal("the same instance-2 row exported by two jobs is two events")
	}
	// the server label is the instance's host from the trail, not the job's host
	if r1.ServerHostname != "rac1.example.com" || r2.ServerHostname != "rac2.example.com" || r2b.ServerHostname != "rac2.example.com" {
		t.Fatalf("server labels: %q %q %q", r1.ServerHostname, r2.ServerHostname, r2b.ServerHostname)
	}
	if !strings.Contains(r2.AdditionalInfo, `"instance_id":"2"`) || !strings.Contains(r2.AdditionalInfo, `"dbid":"2222222222"`) {
		t.Fatalf("instance and dbid missing from the event: %s", r2.AdditionalInfo)
	}
	// 18c shape: no DB_UNIQUE_NAME in the row; the identity then falls back to the server label (SERVER_HOST), still not the job host
	r18 := strings.Replace(row("2", "rac2.example.com"), `"DB_UNIQUE_NAME":"ORCL",`, "", 1)
	x := decodeOracleExport(t, r18, "rac1.example.com")
	y := decodeOracleExport(t, r18, "rac2.example.com")
	if x.SequenceOrOffset != y.SequenceOrOffset || x.ServerHostname != "rac2.example.com" {
		t.Fatalf("18c shape: %q %q %q", x.SequenceOrOffset, y.SequenceOrOffset, x.ServerHostname)
	}
	// no SERVER_HOST at all (single instance, the job runs on the database host): the job host is the label
	z := strings.Replace(row("1", "x"), `,"SERVER_HOST":"x"`, "", 1)
	if got := decodeOracleExport(t, z, "db1.example.com"); got.ServerHostname != "db1.example.com" {
		t.Fatalf("fallback label: %q", got.ServerHostname)
	}
}
