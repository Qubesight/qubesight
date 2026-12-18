// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
	"github.com/segmentio/kafka-go"
)

// Real ClickHouse: two rows reprocessed from the queue (one now matches the rule, one is still not recognised) arrive at the worker in the form Vector would write.
// Expected: the matching row is written to the event table with its first arrival time, the unrecognised row returns to the queue with its first arrival time and first source (with a new identity), the two old
// queue rows are deleted, the unrelated row stays in place. Even if the same messages are redelivered (Kafka) the event and queue row do not multiply.
func TestReprocessedQueueLinesAreWrittenThenRemovedFromTheQueue(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS unparsed_logs_queue (log_id UUID DEFAULT generateUUIDv4(), event_time DateTime64(3), source String, raw_payload String) ENGINE = MergeTree ORDER BY event_time`); err != nil {
		t.Fatal(err)
	}
	first := time.Date(2025, 11, 18, 7, 30, 0, 123e6, time.UTC)
	const idA, idB, idC = "3f2a9c1e-0b7d-4e21-9a3c-5d6e7f809a1b", "9a1b3f2a-0b7d-4e21-9a3c-5d6e7f809a1b", "7f809a1b-0b7d-4e21-9a3c-5d6e3f2a9c1e"
	for _, r := range []struct{ id, payload string }{{idA, "acme user=a"}, {idB, "still unknown"}, {idC, "untouched"}} {
		if err := conn.Exec(ctx, "INSERT INTO unparsed_logs_queue (log_id, event_time, source, raw_payload) VALUES (?, ?, 'syslog:192.0.2.128', ?)", r.id, first, r.payload); err != nil {
			t.Fatal(err)
		}
	}
	src := "c3lzbG9nOjE5Mi4wLjIuMTI4" // base64url("syslog:192.0.2.128")
	msgs := []kafka.Message{
		{Topic: "raw-db-logs", Partition: 0, Offset: 10, Value: []byte(`{"is_parsed":true,"qs_via":"internal","qs_rq_id":"` + idA + `","qs_rq_ms":"1763451000123","qs_rq_src":"` + src +
			`","sql_timestamp":"2025-11-18 07:30:00.123","time":"2025-11-18 07:30:00.123","received_at":"2026-11-19T15:00:00.000Z","db_user":"a","log_source":"syslog","raw_payload":"acme user=a","host":"10.89.0.5"}`)},
		{Topic: "raw-db-logs", Partition: 0, Offset: 11, Value: []byte(`{"is_parsed":false,"qs_via":"internal","qs_rq_id":"` + idB + `","qs_rq_ms":"1763451000123","qs_rq_src":"` + src +
			`","received_at":"2026-11-19T15:00:00.000Z","raw_payload":"still unknown","host":"10.89.0.5"}`)},
	}
	w := &IngestionWorker{chConn: conn, metaClient: &mockMetadataClient{}}
	for round := 0; round < 2; round++ { // second round: Kafka redelivers the same messages
		var batch []RawLog
		for _, m := range msgs {
			before := len(batch)
			batch = w.appendDecoded(batch, m)
			stampKafka(batch[before:], m) // as in the Start loop: the Kafka position (the same identities on redelivery)
		}
		if len(batch) != 2 || !batch[0].rq.ok() || !batch[1].rq.ok() {
			t.Fatalf("tur %d: işaretler okunmadı: %+v", round, batch)
		}
		if err := w.flushBatch(ctx, batch, nil); err != nil {
			t.Fatalf("tur %d: %v", round, err)
		}
	}

	var gone uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM unparsed_logs_queue WHERE CAST(log_id AS String) IN (?)", []string{idA, idB}).Scan(&gone); err != nil || gone != 0 {
		t.Fatalf("eski kuyruk satırları silinmeli: %d %v", gone, err)
	}
	var keep uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM unparsed_logs_queue WHERE CAST(log_id AS String) = ?", idC).Scan(&keep); err != nil || keep != 1 {
		t.Fatalf("ilgisiz satır yerinde kalmalı: %d %v", keep, err)
	}
	var n uint64
	var at time.Time
	var source string
	if err := conn.QueryRow(ctx, "SELECT uniqExact(log_id), min(event_time), any(source) FROM unparsed_logs_queue WHERE raw_payload = 'still unknown'").Scan(&n, &at, &source); err != nil {
		t.Fatal(err)
	}
	if n != 1 || !at.Equal(first) || source != "syslog:192.0.2.128" {
		t.Fatalf("tanınmayan satır bir kez, ilk geliş anı ve kaynağıyla dönmeli: %d %v %q", n, at.UTC(), source)
	}
	var events uint64
	var ts time.Time
	if err := conn.QueryRow(ctx, "SELECT uniqExact(log_id), min(sql_timestamp) FROM global_db_activity_logs WHERE raw_payload = 'acme user=a'").Scan(&events, &ts); err != nil {
		t.Fatal(err)
	}
	if events != 1 || !ts.Equal(first) {
		t.Fatalf("uyan satır bir olay olarak ilk geliş anıyla yazılmalı: %d %v", events, ts.UTC())
	}
}
