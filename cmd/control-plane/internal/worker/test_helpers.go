// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !production

package worker

import (
	"context"
	"errors"
	"fmt"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// NewTestIngestionWorker creates a worker without opening a Kafka reader.
// It is used by cross-package integration tests that exercise the ClickHouse
// write path. The production build tag excludes this file from release
// binaries; it cannot be named _test.go because the CORE-03F API test package
// must call this narrow seam across the worker package boundary.
// Tests supply the time themselves (received_at = the value the event carries); in production received_at is the write moment.
func NewTestIngestionWorker(chConn driver.Conn) *IngestionWorker {
	return &IngestionWorker{chConn: chConn, keepSourceReceivedAt: true}
}

// FlushBatchForTest exposes the production batch writer to tests in other packages.
func (w *IngestionWorker) FlushBatchForTest(ctx context.Context, batch []RawLog) error {
	return w.flushBatch(ctx, batch, nil)
}

// SourceDelivery is the transport coordinates that a source's consumer loop adds to every decoded event.
type SourceDelivery struct {
	IntegrationID string
	Stream        string // Event Hub name / Kinesis stream
	Partition     string // partition or shard
	Sequence      string // offset or sequence number
	Source        string // source name override (e.g. "eventhub:crm-audit")
	ReceivedAt    string // if set, the received_at of every event (given with the ClickHouse clock so that there is no clock skew)
}

// IngestSourcePayloadForTest runs the REAL decoder of the eventhub | kinesis | filebeat sources and the ClickHouse write path end
// to end: it decodes as the consumer loop does, adds the transport coordinates and writes with flushBatch. Kinesis's
// non-JSON raw lines also go to the quarantine queue as in the consumer. Returns: the number of events parsed and written.
func (w *IngestionWorker) IngestSourcePayloadForTest(ctx context.Context, kind string, payload []byte, d SourceDelivery) (int, error) {
	var batch []RawLog
	stamp := func(ev *RawLog, i int) {
		ev.IntegrationID, ev.StreamOrTopic, ev.PartitionOrShard, ev.SequenceOrOffset, ev.RecordEventIndex = d.IntegrationID, d.Stream, d.Partition, d.Sequence, i
		if d.Source != "" {
			ev.Source = d.Source
		}
		if d.ReceivedAt != "" {
			ev.ReceivedAt = d.ReceivedAt
		}
	}
	switch kind {
	case "eventhub":
		evs, ok := decodeEventHubPayload(payload)
		if !ok {
			return 0, errors.New("eventhub yükü çözülemedi")
		}
		for i := range evs {
			stamp(&evs[i], i)
		}
		batch = evs
	case "kinesis":
		evs, unhandled, ok := decodeKinesisRecord(payload, d.Stream)
		if !ok {
			return 0, errors.New("kinesis kaydı çözülemedi")
		}
		for i := range evs {
			stamp(&evs[i], i)
		}
		batch = evs
		for i, line := range unhandled {
			batch = append(batch, RawLog{RawPayload: line, IsParsed: false, IntegrationID: d.IntegrationID, StreamOrTopic: d.Stream, PartitionOrShard: d.Partition,
				SequenceOrOffset: d.Sequence, RecordEventIndex: len(evs) + i, Source: d.Source, LogSource: "kinesis", Error: "kinesis unhandled non-json log payload"})
		}
	case "filebeat":
		fr, ok := tryDecodeFilebeat(payload)
		if !ok {
			return 0, errors.New("filebeat zarfı tanınmadı")
		}
		fr.Ignored = false // Filebeat ingest enabled
		if d.Source != "" {
			fr.Source = d.Source
		}
		if d.ReceivedAt != "" {
			fr.ReceivedAt = d.ReceivedAt
		}
		batch = []RawLog{fr}
	default:
		return 0, fmt.Errorf("bilinmeyen kaynak türü %q", kind)
	}
	parsed := 0
	for _, ev := range batch {
		if ev.IsParsed {
			parsed++
		}
	}
	return parsed, w.flushBatch(ctx, batch, nil)
}
