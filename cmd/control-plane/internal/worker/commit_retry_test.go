// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/segmentio/kafka-go"
)

// flakyCommitReader fails the first `fail` acknowledgements, then succeeds.
type flakyCommitReader struct {
	mockKafkaReader
	fail, calls int
	onOK        func()
}

func (r *flakyCommitReader) CommitMessages(ctx context.Context, m ...kafka.Message) error {
	r.calls++
	if r.calls <= r.fail {
		return errors.New("[16] Not Coordinator For Group")
	}
	if r.onOK != nil {
		defer r.onOK()
	}
	return r.mockKafkaReader.CommitMessages(ctx, m...)
}

// A batch that is in ClickHouse and whose acknowledgement fails for a moment is acknowledged again, not written again.
func TestCommitFailureAfterAWriteRetriesTheCommitNotTheWrite(t *testing.T) {
	old := commitRetryWaits
	commitRetryWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	defer func() { commitRetryWaits = old }()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ch := &mockCHConn{dynamicFail: true}
	reader := &flakyCommitReader{fail: 2, onOK: cancel}
	reader.messages = []kafka.Message{
		{Topic: "raw", Partition: 0, Offset: 100, Value: []byte(`{"sql_timestamp":"2026-09-15 10:00:00","db_user":"alice","sql_query":"SELECT 1","verb":"SELECT"}`)},
		{Topic: "raw", Partition: 0, Offset: 101, Value: []byte(`{"sql_timestamp":"2026-09-15 10:00:01","db_user":"alice","sql_query":"SELECT 2","verb":"SELECT"}`)},
	}
	w := &IngestionWorker{reader: reader, chConn: ch, BatchSize: 2, FlushInterval: time.Hour}
	w.Start(ctx)
	if reader.calls != 3 {
		t.Fatalf("acknowledgement attempts = %d, want 3", reader.calls)
	}
	if len(reader.committed) != 2 {
		t.Fatalf("committed %d messages, want 2", len(reader.committed))
	}
	if ch.persistedRows != 2 {
		t.Fatalf("rows written = %d, want 2 (the batch must not be written again)", ch.persistedRows)
	}
}

// When the acknowledgement keeps failing the batch is given back (at-least-once), as before.
func TestCommitFailureThatLastsGivesTheBatchBack(t *testing.T) {
	old := commitRetryWaits
	commitRetryWaits = []time.Duration{time.Millisecond, time.Millisecond}
	defer func() { commitRetryWaits = old }()
	reader := &flakyCommitReader{fail: 1000}
	w := &IngestionWorker{reader: reader}
	if err := w.commitAfterWrite(context.Background(), []kafka.Message{{Topic: "raw", Offset: 1}}); err == nil {
		t.Fatal("want the error after the retries")
	}
	if reader.calls != 3 {
		t.Fatalf("attempts = %d, want 3", reader.calls)
	}
}
