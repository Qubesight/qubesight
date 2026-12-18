// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"testing"

	"github.com/qubesight/control-plane/internal/ingestallow"
	"github.com/segmentio/kafka-go"
)

// Vector's allow-list summary record is not written as an event (and does not fall into quarantine), it is applied to the rejected source counter; the TCP peer of normal events is counted as an
// accepted syslog source, QubeSight's internal transport (qs_via=internal) and those from other topics are not counted.
func TestAppendDecodedDivertsSourceStatsAndCountsPeers(t *testing.T) {
	rec := ingestallow.NewSeenRecorder("t")
	SetSourceSeenRecorder(rec)
	t.Cleanup(func() { SetSourceSeenRecorder(nil) })
	w := &IngestionWorker{filebeatEnabled: true}

	stat := kafka.Message{Topic: "raw-db-logs", Value: []byte(`{"count":42,"first_ms":1792790247601,"last_ms":1792790257601,"qs_source_stat":"rejected","source_ip":"10.9.9.9","transport":"syslog"}`)}
	batch := w.appendDecoded(nil, stat)
	if len(batch) != 1 || !batch[0].Ignored || batch[0].RawPayload != "" {
		t.Fatalf("özet kaydı yazılmadan onaylanmalı: %+v", batch)
	}
	if rec.Pending() != 1 {
		t.Fatalf("red sayacı: %d", rec.Pending())
	}

	ev := `{"host":"192.0.2.8","port":51234,"qs_via":"socket","db_user":"U","sql_query":"SELECT 1","client_ip":"10.1.1.1","raw_payload":"LEEF:1.0|x"}`
	batch = w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: []byte(ev)})
	if len(batch) != 1 || batch[0].Ignored || batch[0].DbUser != "U" || string(batch[0].Peer) != "192.0.2.8" {
		t.Fatalf("normal olay: %+v", batch)
	}
	if rec.Pending() != 2 {
		t.Fatalf("kabul edilen eş sayılmalı: %d", rec.Pending())
	}
	internal := `{"host":"10.89.0.23","qs_via":"internal","db_user":"U","sql_query":"SELECT 1"}`
	w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: []byte(internal)})
	other := `{"host":"10.1.1.1","db_user":"U","sql_query":"SELECT 1"}`
	w.appendDecoded(nil, kafka.Message{Topic: "filebeat-db-logs", Value: []byte(other)})
	if rec.Pending() != 2 {
		t.Fatalf("iç iletim ve başka konu sayılmamalı: %d", rec.Pending())
	}

	// A non-text "host" (Filebeat format) does not break decoding.
	odd := `{"host":{"name":"x"},"db_user":"U","sql_query":"SELECT 1"}`
	batch = w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: []byte(odd)})
	if len(batch) != 1 || !batch[0].IsParsed || batch[0].DbUser != "U" || batch[0].Peer != "" {
		t.Fatalf("nesne host: %+v", batch)
	}
	// A key (escaped) appearing in the event text does not count as a summary record.
	tricky := `{"host":"192.0.2.8","db_user":"U","sql_query":"SELECT '\"qs_source_stat\":\"rejected\"'"}`
	batch = w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: []byte(tricky)})
	if len(batch) != 1 || batch[0].Ignored || batch[0].DbUser != "U" {
		t.Fatalf("olay metnindeki anahtar olayı yutmamalı: %+v", batch)
	}
	// The isolated (benchmark) worker does not touch the counter.
	iso := &IngestionWorker{filebeatEnabled: true, isolated: true}
	before := rec.Pending()
	iso.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: []byte(`{"host":"203.0.113.1","db_user":"U","sql_query":"SELECT 1"}`)})
	if rec.Pending() != before {
		t.Fatal("benchmark işçisi alım sayaçlarını değiştirmemeli")
	}
}
