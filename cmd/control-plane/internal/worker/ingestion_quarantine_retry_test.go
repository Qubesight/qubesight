// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/metadata"
	"github.com/segmentio/kafka-go"
)

// flakyQuarantineMeta errors once at the failAt-th SaveQuarantine call (as when the control plane returns a transient 5xx).
type flakyQuarantineMeta struct {
	*mockMetadataClient
	calls, failAt int
}

func (m *flakyQuarantineMeta) SaveQuarantine(ctx context.Context, q *metadata.QuarantinedEvent) error {
	m.calls++
	if m.calls == m.failAt {
		return errors.New("quarantine save failed with status 500")
	}
	return m.mockMetadataClient.SaveQuarantine(ctx, q)
}

// If flushBatch errors in the middle of an event, consumers retry the same batch as a whole. Events quarantined earlier
// must not be written a second time: otherwise a persistent error doubles the quarantine list on every attempt (this is how 3 broken messages
// turned into 33 records on the real stack).
func TestFlushBatchRetryDoesNotDuplicateQuarantine(t *testing.T) {
	ctx := context.Background()
	mockCH := &mockCHConn{}
	meta := &flakyQuarantineMeta{mockMetadataClient: &mockMetadataClient{}, failAt: 3}
	w := &IngestionWorker{chConn: mockCH, metaClient: meta}

	bad := func(payload string) RawLog {
		return RawLog{Source: "eventhub:x", LogSource: "eventhub:x", IntegrationID: "integ-1", RawPayload: payload, Error: "json değil", IsParsed: false}
	}
	valid := RawLog{Source: "eventhub:x", LogSource: "eventhub:x", IntegrationID: "integ-1", SqlTimestamp: "2026-10-17 10:00:00.000", ReceivedAt: "2026-10-17T10:00:01.000Z",
		DbUser: "app_user", SqlQuery: "SELECT 1", IsParsed: true}
	// A record with an invalid time also enters the quarantine path (IsParsed true at the start).
	badTime := valid
	badTime.SqlTimestamp, badTime.RawPayload = "INVALID_TIMESTAMP", `{"sql_timestamp":"INVALID_TIMESTAMP"}`
	batch := []RawLog{bad("garbage one"), valid, bad("garbage two"), bad("garbage three"), badTime}

	if err := w.flushBatch(ctx, batch, nil); err == nil {
		t.Fatal("üçüncü karantina kaydı hata verdiği için ilk deneme başarısız olmalı")
	}
	if err := w.flushBatch(ctx, batch, nil); err != nil {
		t.Fatalf("yeniden deneme başarılı olmalı: %v", err)
	}
	// Once more (e.g. a later round): nothing must be rewritten.
	if err := w.flushBatch(ctx, batch, nil); err != nil {
		t.Fatal(err)
	}

	want := map[string]bool{"garbage one": false, "garbage two": false, "garbage three": false, `{"sql_timestamp":"INVALID_TIMESTAMP"}`: false}
	for _, q := range meta.quarantined {
		if _, ok := want[q.RawPayload]; !ok {
			t.Errorf("beklenmeyen karantina yükü %q", q.RawPayload)
			continue
		}
		if want[q.RawPayload] {
			t.Errorf("%q birden çok kez karantinaya yazıldı (yeniden denemede çift kayıt)", q.RawPayload)
		}
		want[q.RawPayload] = true
	}
	for p, seen := range want {
		if !seen {
			t.Errorf("%q karantinaya yazılmadı", p)
		}
	}
	if len(meta.quarantined) != 4 {
		t.Errorf("metadata karantina kaydı: %d (beklenen 4)", len(meta.quarantined))
	}
	unparsed := 0
	for _, q := range mockCH.execQueries {
		if strings.Contains(q, "unparsed_logs_queue") {
			unparsed++
		}
	}
	if unparsed != 4 {
		t.Errorf("unparsed_logs_queue yazımı: %d (beklenen 4)", unparsed)
	}
}

// If the batch is bounded only by event count, memory grows without bound for events with large SQL (50 thousand messages of 20 KB killed a 1 GiB worker with OOM and put it in a loop
// re-reading the same messages without progress). When the byte limit is exceeded, a flush must happen even if the event count is very small.
func TestStartFlushesWhenTheBatchByteCapIsReached(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pad := strings.Repeat("x", 300_000)
	mk := func(off int64) kafka.Message {
		return kafka.Message{Topic: "raw-db-logs", Partition: 0, Offset: off,
			Value: []byte(`{"time":"2026-10-17 10:00:00.000","db_user":"u","verb":"SELECT","sql_query":"SELECT 1 /* ` + pad + ` */"}`)}
	}
	reader := &mockKafkaReader{messages: []kafka.Message{mk(1), mk(2), mk(3), mk(4), mk(5), mk(6)}}
	mockCH := &mockCHConn{}
	// As if the count limit (5000) and the timer (1 h) were disabled: only the byte limit (1 MiB) can trigger a flush.
	w := &IngestionWorker{reader: reader, chConn: mockCH, MaxBatchBytes: 1 << 20, FlushInterval: time.Hour}
	done := make(chan struct{})
	go func() { w.Start(ctx); close(done) }()

	committed := func() int {
		reader.mu.Lock()
		defer reader.mu.Unlock()
		return len(reader.committed)
	}
	deadline := time.Now().Add(3 * time.Second)
	for committed() < 4 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond) // the 5th and 6th messages (600 KB in total) stay under the limit: it must not wait
	if n := committed(); n != 4 {
		t.Fatalf("4 ileti (4 x ~300 KB = 1,2 MB >= 1 MiB) bayt sınırıyla flush edilmeli, kalan 2'si beklemeli; zamanlayıcı/sayı sınırı olmadan commit edilen: %d", n)
	}
	cancel()
	<-done
	if n := committed(); n != 6 {
		t.Fatalf("kapanışta kalan iletiler de commit edilmeli: %d", n)
	}
}
