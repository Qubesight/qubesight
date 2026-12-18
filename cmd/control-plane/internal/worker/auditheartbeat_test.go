// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/segmentio/kafka-go"
)

const hbPing80 = `{"audit_record":{"name":"Ping","record":"9_2026-11-26T18:23:49","timestamp":"2026-11-26T18:25:20Z","command_class":"ping","connection_id":"11","status":0,"user":"","host":"","ip":"","db":""}}`
const hbPing84 = `{"timestamp":"2026-11-26 18:25:20","id":0,"class":"general","event":"status","connection_id":12,"account":{"user":"root","host":"localhost"},"login":{"user":"root","os":"","ip":"","proxy":""},"general_data":{"command":"Ping","sql_command":"","query":"","status":0}}`

func hbReset() {
	hbMu.Lock()
	hbState = map[string]*hbMem{}
	hbMu.Unlock()
	_ = takeDrops()
}

func TestPerconaPingIsCountedHeartbeat(t *testing.T) {
	hbReset()
	// Percona 8.0 audit_log through Filebeat
	r, ok := tryDecodeFilebeat(wrapEnvelopeJSON(hbPing80))
	if !ok || !r.Ignored || r.hbAsset != "dbowner.corp.example" || r.SqlQuery != "" {
		t.Fatalf("filebeat 8.0: %+v", r)
	}
	if dropsFor(DropKindBuiltin, "mysql_heartbeat") != 1 || dropsFor(DropKindBuiltin, "mysql_server_log") != 0 {
		t.Fatal("8.0 Ping must be counted under mysql_heartbeat only")
	}
	// Percona 8.4 audit_log_filter (Ping is a general/status record without a statement)
	r, _ = tryDecodeFilebeat(wrapEnvelopeJSON(hbPing84))
	if !r.Ignored || r.hbAsset == "" || dropsFor(DropKindBuiltin, "mysql_heartbeat") != 2 {
		t.Fatalf("filebeat 8.4: %+v drops %d", r, dropsFor(DropKindBuiltin, "mysql_heartbeat"))
	}
	// syslog path
	w := &IngestionWorker{filebeatEnabled: true, isolated: false}
	mk := func(payload string) kafka.Message {
		b, _ := json.Marshal(map[string]any{"host": "172.31.14.5", "is_parsed": false, "db_user": "unknown", "raw_payload": payload})
		return kafka.Message{Topic: "raw-db-logs", Value: b, Offset: 5}
	}
	hdr := `<150>1 2026-11-26T21:25:20.438270+03:00 db1.example.com percona-audit - - -  `
	batch := w.appendDecoded(nil, mk(hdr+hbPing80))
	if len(batch) != 1 || !batch[0].Ignored || batch[0].hbAsset != "db1.example.com" || dropsFor(DropKindBuiltin, "mysql_heartbeat") != 3 {
		t.Fatalf("syslog ping: %+v", batch)
	}
	// startup record: noise (old id), but still a record of this server
	startup := `{"audit_record":{"name":"Audit","record":"1_2026-11-26T18:23:49","timestamp":"2026-11-26T18:23:49Z","server_id":1}}`
	batch = w.appendDecoded(nil, mk(hdr+startup))
	if len(batch) != 1 || !batch[0].Ignored || batch[0].hbAsset != "db1.example.com" || dropsFor(DropKindBuiltin, "mysql_server_log") != 1 {
		t.Fatalf("startup: %+v", batch)
	}
	// a Ping is never an event, and a statement named Ping is not a heartbeat
	if raw, kind := parseMySQLSelfManagedLine(hbPing80, nil); kind != pgServerSkip || raw.RuleDescription != hbMarker {
		t.Fatal("parse 8.0")
	}
	_ = takeDrops()
}

func TestPostgresServerWarningIsCountedNoise(t *testing.T) {
	hbReset()
	w := &IngestionWorker{filebeatEnabled: true}
	mk := func(payload string) kafka.Message {
		b, _ := json.Marshal(map[string]any{"host": "172.31.14.5", "is_parsed": false, "db_user": "unknown", "raw_payload": payload})
		return kafka.Message{Topic: "raw-db-logs", Value: b, Offset: 5}
	}
	warn := `2026-11-26 15:25:10.123 UTC [4242] WARNING:  there is already a transaction in progress`
	// syslog, file (Filebeat)
	batch := w.appendDecoded(nil, mk(`<134>1 2026-11-26T15:44:12.000000+00:00 pghost postgres 123 - - `+warn))
	if len(batch) != 1 || !batch[0].Ignored || batch[0].hbAsset != "pghost" || dropsFor(DropKindBuiltin, "postgres_server_log") != 1 {
		t.Fatalf("syslog warning: %+v", batch)
	}
	r, _ := tryDecodeFilebeat(wrapEnvelope(warn))
	if !r.Ignored || dropsFor(DropKindBuiltin, "postgres_server_log") != 2 {
		t.Fatalf("filebeat warning: %+v", r)
	}
	// a genuinely unknown line still goes to Unrecognized
	batch = w.appendDecoded(nil, mk(`<134>1 2026-11-26T15:44:12.000000+00:00 pghost postgres 123 - - something that is not postgres`))
	if len(batch) != 1 || batch[0].IsParsed || batch[0].Ignored {
		t.Fatalf("unknown must be quarantined: %+v", batch)
	}
	if r, _ := tryDecodeFilebeat(wrapEnvelope(`WARNING:  no header at all`)); r.Ignored || r.IsParsed {
		t.Fatalf("headerless: %+v", r)
	}
	_ = takeDrops()
}

func TestHeartbeatObservationTracksGapsAndIgnoresOthers(t *testing.T) {
	hbReset()
	t0 := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	old := hbNow
	defer func() { hbNow = old }()
	at := t0
	hbNow = func() time.Time { return at }
	pgEvent := RawLog{IsParsed: true, Vendor: "PostgreSQL", ServerHostname: "pg1", Source: "filebeat:pg1"}
	guard := RawLog{IsParsed: true, Vendor: "IBM", Product: "Guardium", ServerHostname: "g1", Source: "guardium:cm"}
	noise := RawLog{Ignored: true, IsParsed: true, hbAsset: "my1"}
	hbObserveBatch([]RawLog{pgEvent, guard, noise, noise})
	at = t0.Add(90 * time.Second)
	hbObserveBatch([]RawLog{noise})
	at = t0.Add(10 * time.Minute)
	hbObserveBatch([]RawLog{pgEvent, noise})
	hbMu.Lock()
	defer hbMu.Unlock()
	if _, ok := hbState["g1"]; ok || len(hbState) != 2 {
		t.Fatalf("only self-managed sources are tracked: %v", hbState)
	}
	my := hbState["my1"].rec
	if !my.Last.Equal(t0.Add(10*time.Minute)) || my.Gaps[t0.Truncate(time.Hour).Unix()] != int64((8*time.Minute+30*time.Second).Seconds()) {
		t.Fatalf("gap tracking: %+v", my)
	}
	if pg := hbState["pg1"].rec; pg.Engine != "PostgreSQL" || pg.Gaps[t0.Truncate(time.Hour).Unix()] != 600 {
		t.Fatalf("event source: %+v", pg)
	}
}

func TestHeartbeatAssetOfMatchesAssetExpr(t *testing.T) {
	cases := []struct {
		r    RawLog
		want string
	}{
		{RawLog{ServerIp: "10.0.0.5", ServerHostname: "h"}, "10.0.0.5"},
		{RawLog{ServerIp: "127.0.0.1", ServerHostname: "h"}, "h"},
		{RawLog{ServerHostname: "N/A", Source: "filebeat:x"}, "filebeat:x"},
	}
	for _, c := range cases {
		if got := hbAssetOf(c.r); got != c.want {
			t.Errorf("%+v: %q want %q", c.r, got, c.want)
		}
	}
}
