// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"github.com/segmentio/kafka-go"

	"errors"
	"github.com/qubesight/control-plane/internal/capabilities"
	"testing"
	"time"
)

// Commit must observe durable data, even when the following record is disabled.
type guardedReader struct {
	mockKafkaReader
	check       func([]kafka.Message)
	beforeFetch func()
}

func (r *guardedReader) FetchMessage(ctx context.Context) (kafka.Message, error) {
	if r.beforeFetch != nil {
		r.beforeFetch()
	}
	return r.mockKafkaReader.FetchMessage(ctx)
}
func (r *guardedReader) CommitMessages(ctx context.Context, m ...kafka.Message) error {
	r.check(m)
	return r.mockKafkaReader.CommitMessages(ctx, m...)
}
func TestDisabledFilebeatCannotCommitPastPendingWrite(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ch := &mockCHConn{dynamicFail: true, failSendCount: 1}
	reader := &guardedReader{}
	reader.messages = []kafka.Message{
		{Topic: "raw", Partition: 0, Offset: 100, Value: []byte(`{"sql_timestamp":"2026-09-15 10:00:00","db_user":"alice","sql_query":"SELECT 1","verb":"SELECT"}`)},
		{Topic: "raw", Partition: 0, Offset: 101, Value: wrapEnvelope(mongoInsertAudit)},
	}
	var committed bool
	reader.check = func(msgs []kafka.Message) {
		if ch.batch == nil || !ch.batch.sent {
			t.Error("offset committed before pending write became durable")
		}
		if len(msgs) != 2 || msgs[0].Offset != 100 || msgs[1].Offset != 101 {
			t.Errorf("unexpected commit: %+v", msgs)
		}
		committed = true
		cancel()
	}
	w := &IngestionWorker{reader: reader, chConn: ch, BatchSize: 2, FlushInterval: time.Hour}
	w.Start(ctx)
	if !committed {
		t.Fatal("no commit after recovery")
	}
	if len(ch.batch.appended) != 1 {
		t.Fatalf("disabled Filebeat must not be written: %d", len(ch.batch.appended))
	}
}
func TestRetryStopsOnCancellation(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0
	err := drainBeforeFetch(ctx, func(context.Context) error { attempts++; cancel(); return errors.New("sink unavailable") })
	if !errors.Is(err, context.Canceled) || attempts != 1 {
		t.Fatalf("err=%v attempts=%d", err, attempts)
	}
}
