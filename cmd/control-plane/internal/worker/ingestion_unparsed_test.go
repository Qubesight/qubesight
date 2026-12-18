// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/segmentio/kafka-go"
)

// Vector sends a line it does not recognise with is_parsed=false and default values (db_user "unknown", client_ip "127.0.0.1", product "Guardium"). This line must not be written to the event
// table, it must go to quarantine raw (source: the sender's address). Lab, November 2026: TDS/TLS probes from port scanners and
// "<134>1 ... qs-tls-check" test lines had been written as "Guardium / UNKNOWN" events.
func TestAppendDecodedQuarantinesVectorUnparsedLines(t *testing.T) {
	w := &IngestionWorker{filebeatEnabled: true, isolated: true}
	line := `<134>1 2026-11-03T07:40:00Z dbowner qs-tls-check - - - QS_INGEST_TLS_E2E_CHECK syslog over TLS`
	ev := map[string]any{
		"host": "192.0.2.128", "is_parsed": false, "db_user": "unknown", "client_ip": "127.0.0.1", "product": "Guardium",
		"log_source": "Guardium", "raw_payload": line, "sql_timestamp": "2026-11-03 07:37:37.000",
	}
	b, _ := json.Marshal(ev)
	batch := w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: b, Partition: 2, Offset: 77})
	if len(batch) != 1 {
		t.Fatalf("tek kayıt beklenir: %+v", batch)
	}
	q := batch[0]
	if q.IsParsed || q.Ignored {
		t.Fatalf("tanınmayan satır karantinaya gitmeli: %+v", q)
	}
	if q.RawPayload != line {
		t.Fatalf("karantinaya JSON değil ham satır yazılmalı: %q", q.RawPayload)
	}
	if q.LogSource != "syslog:192.0.2.128" {
		t.Fatalf("kaynak gönderenin adresi olmalı: %q", q.LogSource)
	}
	if q.DbUser != "" || q.Product != "" {
		t.Fatalf("Vector'ün varsayılan değerleri taşınmamalı: %+v", q)
	}

	// A parsed line (is_parsed=true) and an old/non-Vector format that carries no flag at all are written as before.
	ok := `{"is_parsed":true,"db_user":"U","sql_query":"SELECT 1","raw_payload":"LEEF:1.0|IBM|Guardium|x|y|dbUser=U|sql=SELECT 1"}`
	batch = w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: []byte(ok)})
	if len(batch) != 1 || !batch[0].IsParsed || batch[0].DbUser != "U" {
		t.Fatalf("ayrıştırılmış satır: %+v", batch)
	}
	legacy := `{"db_user":"U","sql_query":"SELECT 1"}`
	batch = w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: []byte(legacy)})
	if len(batch) != 1 || !batch[0].IsParsed {
		t.Fatalf("bayraksız biçim yazılmalı: %+v", batch)
	}
	// An "is_parsed":false (escaped) appearing in the SQL text does not send the line to quarantine.
	tricky := `{"is_parsed":true,"db_user":"U","sql_query":"SELECT '\"is_parsed\":false'"}`
	batch = w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: []byte(tricky)})
	if len(batch) != 1 || !batch[0].IsParsed {
		t.Fatalf("metindeki bayrak taklidi: %+v", batch)
	}
}

// The benchmark generator imitates Vector's parsed output: it must carry is_parsed=true (otherwise the measurement would measure quarantine).
func TestBenchGeneratorEventsAreParsed(t *testing.T) {
	g := NewBenchGenerator(1, "t", new(atomic.Int64), false, nil, "")
	raw, _ := g.Event(time.Now())
	b, _ := json.Marshal(raw)
	if vectorMarkedUnparsed(b) {
		t.Fatalf("benchmark olayı ayrıştırılmış işaretlenmeli: %s", b)
	}
}
