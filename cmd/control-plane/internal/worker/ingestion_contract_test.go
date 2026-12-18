// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/segmentio/kafka-go"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kinesis"

	"github.com/qubesight/control-plane/internal/metadata"
)

type mockMetadataClient struct {
	mu            sync.Mutex
	checkpoints   []*metadata.Checkpoint
	quarantined   []*metadata.QuarantinedEvent
	saveCPErr     error
	getCPErr      error
	quarantineErr error
}

func (m *mockMetadataClient) SaveCheckpoint(ctx context.Context, cp *metadata.Checkpoint) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.saveCPErr != nil {
		return m.saveCPErr
	}
	m.checkpoints = append(m.checkpoints, cp)
	return nil
}

func (m *mockMetadataClient) GetCheckpoint(ctx context.Context, sourceID, streamOrTopic, partitionOrShard string) (*metadata.Checkpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.getCPErr != nil {
		return nil, m.getCPErr
	}
	for _, cp := range m.checkpoints {
		if cp.SourceID == sourceID && cp.StreamOrTopic == streamOrTopic && cp.PartitionOrShard == partitionOrShard {
			return cp, nil
		}
	}
	return nil, metadata.ErrNotFound
}

func (m *mockMetadataClient) SaveQuarantine(ctx context.Context, q *metadata.QuarantinedEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.quarantineErr != nil {
		return m.quarantineErr
	}
	m.quarantined = append(m.quarantined, q)
	return nil
}

func (m *mockMetadataClient) ListQuarantine(ctx context.Context, limit, offset int) ([]metadata.QuarantinedEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	res := make([]metadata.QuarantinedEvent, 0, len(m.quarantined))
	for _, q := range m.quarantined {
		res = append(res, *q)
	}
	return res, nil
}

type mockBatch struct {
	driver.Batch
	appendErr error
	sendErr   error
	aborted   bool
	sent      bool
	appended  [][]any
	onSend    func(int)
}

func (b *mockBatch) Append(v ...any) error {
	if b.appendErr != nil {
		return b.appendErr
	}
	b.appended = append(b.appended, v)
	return nil
}

func (b *mockBatch) Send() error {
	if b.sendErr != nil {
		return b.sendErr
	}
	b.sent = true
	if b.onSend != nil {
		b.onSend(len(b.appended))
	}
	return nil
}

func (b *mockBatch) Abort() error {
	b.aborted = true
	return nil
}

type mockCHConn struct {
	driver.Conn
	batch          *mockBatch
	prepareErr     error
	execErr        error
	unparsedErr    error
	execQueries    []string
	queryRowResult string
	queryRowErr    error
	failSendCount  int
	dynamicFail    bool
	persistedRows  int
	prepareQueries []string
}

func (c *mockCHConn) PrepareBatch(ctx context.Context, query string, opts ...driver.PrepareBatchOption) (driver.Batch, error) {
	c.prepareQueries = append(c.prepareQueries, query)
	if c.prepareErr != nil {
		return nil, c.prepareErr
	}
	if c.dynamicFail {
		newBatch := &mockBatch{onSend: func(n int) { c.persistedRows += n }}
		if c.failSendCount > 0 {
			newBatch.sendErr = errors.New("clickhouse temporary failure")
			c.failSendCount--
		}
		c.batch = newBatch
		return newBatch, nil
	}
	if c.batch == nil {
		c.batch = &mockBatch{}
	}
	return c.batch, nil
}

func (c *mockCHConn) Exec(ctx context.Context, query string, args ...any) error {
	if strings.Contains(query, "unparsed_logs_queue") && c.unparsedErr != nil {
		return c.unparsedErr
	}
	if c.execErr != nil {
		return c.execErr
	}
	c.execQueries = append(c.execQueries, query)
	return nil
}

func (c *mockCHConn) Query(ctx context.Context, query string, args ...any) (driver.Rows, error) {
	return &mockRows{}, nil
}

type mockRows struct {
	driver.Rows
}

func (r *mockRows) Next() bool {
	return false
}

func (r *mockRows) Close() error {
	return nil
}

func (r *mockRows) Scan(dest ...any) error {
	return nil
}

func (c *mockCHConn) QueryRow(ctx context.Context, query string, args ...any) driver.Row {
	return &mockRow{val: c.queryRowResult, err: c.queryRowErr}
}

type mockRow struct {
	driver.Row
	val string
	err error
}

func (r *mockRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) > 0 {
		if p, ok := dest[0].(*string); ok {
			*p = r.val
		}
	}
	return nil
}

type mockKafkaReader struct {
	mu        sync.Mutex
	messages  []kafka.Message
	fetchIdx  int
	committed []kafka.Message
	commitErr error
}

func (r *mockKafkaReader) FetchMessage(ctx context.Context) (kafka.Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fetchIdx < len(r.messages) {
		m := r.messages[r.fetchIdx]
		r.fetchIdx++
		return m, nil
	}
	select {
	case <-ctx.Done():
		return kafka.Message{}, ctx.Err()
	case <-time.After(10 * time.Millisecond):
		return kafka.Message{}, context.DeadlineExceeded
	}
}

func (r *mockKafkaReader) CommitMessages(ctx context.Context, msgs ...kafka.Message) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.commitErr != nil {
		return r.commitErr
	}
	r.committed = append(r.committed, msgs...)
	return nil
}

func (r *mockKafkaReader) Close() error {
	return nil
}

type mockKinesisClient struct {
	getShardIteratorFn func(ctx context.Context, params *kinesis.GetShardIteratorInput) (*kinesis.GetShardIteratorOutput, error)
	getRecordsFn       func(ctx context.Context, params *kinesis.GetRecordsInput) (*kinesis.GetRecordsOutput, error)
	listShardsFn       func(ctx context.Context, params *kinesis.ListShardsInput) (*kinesis.ListShardsOutput, error)
}

func (m *mockKinesisClient) GetShardIterator(ctx context.Context, params *kinesis.GetShardIteratorInput, optFns ...func(*kinesis.Options)) (*kinesis.GetShardIteratorOutput, error) {
	if m.getShardIteratorFn != nil {
		return m.getShardIteratorFn(ctx, params)
	}
	return &kinesis.GetShardIteratorOutput{ShardIterator: aws.String("iter-1")}, nil
}

func (m *mockKinesisClient) GetRecords(ctx context.Context, params *kinesis.GetRecordsInput, optFns ...func(*kinesis.Options)) (*kinesis.GetRecordsOutput, error) {
	if m.getRecordsFn != nil {
		return m.getRecordsFn(ctx, params)
	}
	return &kinesis.GetRecordsOutput{}, nil
}

func (m *mockKinesisClient) ListShards(ctx context.Context, params *kinesis.ListShardsInput, optFns ...func(*kinesis.Options)) (*kinesis.ListShardsOutput, error) {
	if m.listShardsFn != nil {
		return m.listShardsFn(ctx, params)
	}
	return &kinesis.ListShardsOutput{}, nil
}

// 1. Canonical contract and source type validation
func TestRawLogToEnvelope_CanonicalContract(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	tests := []struct {
		name       string
		raw        RawLog
		wantSource string
		wantSrcID  string
	}{
		{
			name: "Kinesis log with real transport coordinates",
			raw: RawLog{
				Source:           "kinesis:rds-app-stream",
				LogSource:        "kinesis",
				IntegrationID:    "integ-aws-rds-prod",
				StreamOrTopic:    "rds-app-stream",
				PartitionOrShard: "shardId-000000000002",
				SequenceOrOffset: "496551029384",
				SqlTimestamp:     "2026-09-14 10:00:00.000",
				ReceivedAt:       "2026-09-14T10:00:01.000Z",
				DbUser:           "rds_user",
				ClientIp:         "10.0.1.10",
				ServerIp:         "10.0.2.20",
				DbName:           "prod_db",
				SqlQuery:         "SELECT 1",
				Verb:             "SELECT",
				IsParsed:         true,
			},
			wantSource: metadata.SourceTypeKinesis,
			wantSrcID:  "integ-aws-rds-prod",
		},
		{
			name: "EventHub log with real transport coordinates",
			raw: RawLog{
				Source:           "eventhub:azure-eventhub-orders",
				LogSource:        "eventhub",
				IntegrationID:    "integ-azure-orders-eh",
				StreamOrTopic:    "orders-topic",
				PartitionOrShard: "3",
				SequenceOrOffset: "105432",
				SqlTimestamp:     "2026-09-14 10:00:00.000",
				ReceivedAt:       "2026-09-14T10:00:01.000Z",
				DbUser:           "eh_user",
				ClientIp:         "10.0.3.10",
				ServerIp:         "10.0.3.20",
				DbName:           "orders_db",
				SqlQuery:         "INSERT INTO orders VALUES (1)",
				Verb:             "INSERT",
				IsParsed:         true,
			},
			wantSource: metadata.SourceTypeEventHub,
			wantSrcID:  "integ-azure-orders-eh",
		},
		{
			name: "Filebeat MongoDB log",
			raw: RawLog{
				Source:           "filebeat:mongo-node-01",
				LogSource:        "filebeat",
				IntegrationID:    "fb-mongo-node-01",
				StreamOrTopic:    "/var/log/mongodb/audit.json",
				PartitionOrShard: "0",
				SequenceOrOffset: "987654",
				SqlTimestamp:     "2026-09-14 10:00:00.000",
				ReceivedAt:       "2026-09-14T10:00:01.000Z",
				DbUser:           "mongo_admin",
				ClientIp:         "10.0.4.10",
				ServerIp:         "10.0.4.20",
				DbName:           "audit",
				SqlQuery:         "find",
				Verb:             "DQL_SELECT",
				IsParsed:         true,
			},
			wantSource: metadata.SourceTypeFilebeat,
			wantSrcID:  "fb-mongo-node-01",
		},
		{
			name: "Guardium SNMP log",
			raw: RawLog{
				Source:       "guardium_snmp:collector-01",
				LogSource:    "guardium_snmp",
				SqlTimestamp: "2026-09-14 10:00:00.000",
				ReceivedAt:   "2026-09-14T10:00:01.000Z",
				DbUser:       "guard_user",
				ClientIp:     "10.0.5.10",
				ServerIp:     "10.0.5.20",
				DbName:       "customer_db",
				SqlQuery:     "UPDATE customers SET status = 'active'",
				Verb:         "UPDATE",
				IsParsed:     true,
			},
			wantSource: metadata.SourceTypeGuardiumSNMP,
			wantSrcID:  "collector-01",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, err := RawLogToEnvelope(&tc.raw)
			if err != nil {
				t.Fatalf("RawLogToEnvelope unexpected error: %v", err)
			}
			if env.SourceType != tc.wantSource {
				t.Errorf("expected SourceType %s, got %s", tc.wantSource, env.SourceType)
			}
			if env.SourceID != tc.wantSrcID {
				t.Errorf("expected SourceID %s, got %s", tc.wantSrcID, env.SourceID)
			}
			if env.SignatureHash == "" {
				t.Errorf("expected non-empty SignatureHash")
			}
			if env.EventID == "" {
				t.Errorf("expected non-empty EventID")
			}
			if env.ParserVersion != metadata.CurrentParserVersion {
				t.Errorf("expected parser version %s, got %s", metadata.CurrentParserVersion, env.ParserVersion)
			}

			// Replay with different ReceivedAt MUST generate identical EventID and SignatureHash
			rawReplay := tc.raw
			rawReplay.ReceivedAt = time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339Nano)
			envReplay, errReplay := RawLogToEnvelope(&rawReplay)
			if errReplay != nil {
				t.Fatalf("RawLogToEnvelope replay unexpected error: %v", errReplay)
			}

			if env.SignatureHash != envReplay.SignatureHash {
				t.Errorf("replay signature hash mismatch: %s != %s", env.SignatureHash, envReplay.SignatureHash)
			}
			if env.EventID != envReplay.EventID {
				t.Errorf("replay EventID mismatch: %s != %s", env.EventID, envReplay.EventID)
			}
		})
	}
}

// 2. The same payload with different source coordinates must produce different event IDs
func TestRawLogToEnvelope_DifferentCoordinatesProduceDifferentIDs(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	baseRaw := RawLog{
		Source:           "kinesis:rds-stream",
		LogSource:        "kinesis",
		IntegrationID:    "integ-aws-1",
		StreamOrTopic:    "rds-stream",
		PartitionOrShard: "shardId-000000000000",
		SequenceOrOffset: "1000",
		SqlTimestamp:     "2026-09-14 12:00:00.000",
		DbUser:           "dbadmin",
		ClientIp:         "192.168.1.50",
		ServerIp:         "10.0.0.5",
		DbName:           "users_db",
		SqlQuery:         "SELECT * FROM users",
		Verb:             "SELECT",
		IsParsed:         true,
	}

	envBase, err := RawLogToEnvelope(&baseRaw)
	if err != nil {
		t.Fatalf("base RawLogToEnvelope error: %v", err)
	}

	// Case A: different sequence/offset
	rawDiffOffset := baseRaw
	rawDiffOffset.SequenceOrOffset = "1001"
	envDiffOffset, _ := RawLogToEnvelope(&rawDiffOffset)

	if envBase.EventID == envDiffOffset.EventID {
		t.Errorf("expected different EventID for different sequence offset, got same %s", envBase.EventID)
	}
	if envBase.SignatureHash == envDiffOffset.SignatureHash {
		t.Errorf("expected different SignatureHash for different sequence offset")
	}

	// Case B: different Shard/Partition
	rawDiffShard := baseRaw
	rawDiffShard.PartitionOrShard = "shardId-000000000001"
	envDiffShard, _ := RawLogToEnvelope(&rawDiffShard)

	if envBase.EventID == envDiffShard.EventID {
		t.Errorf("expected different EventID for different shard, got same %s", envBase.EventID)
	}

	// Case C: different IntegrationID
	rawDiffInteg := baseRaw
	rawDiffInteg.IntegrationID = "integ-aws-2"
	envDiffInteg, _ := RawLogToEnvelope(&rawDiffInteg)

	if envBase.EventID == envDiffInteg.EventID {
		t.Errorf("expected different EventID for different integration id, got same %s", envBase.EventID)
	}

	// Case D: different in-record index within the same record
	rawIndex0 := baseRaw
	rawIndex0.RecordEventIndex = 0
	rawIndex1 := baseRaw
	rawIndex1.RecordEventIndex = 1

	envIdx0, _ := RawLogToEnvelope(&rawIndex0)
	envIdx1, _ := RawLogToEnvelope(&rawIndex1)

	if envIdx0.EventID == envIdx1.EventID {
		t.Errorf("expected different EventID for different in-record index, got same %s", envIdx0.EventID)
	}
}

// 3. An invalid or missing timestamp must explicitly return an error and go to quarantine, it must not produce a silent time.Now drift
func TestRawLogToEnvelope_InvalidTimestampFailsExplicitly(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	invalidCases := []struct {
		name string
		raw  RawLog
	}{
		{
			name: "completely empty timestamps",
			raw: RawLog{
				Source:       "kinesis:rds-stream",
				LogSource:    "kinesis",
				SqlTimestamp: "",
				Time:         "",
				DbUser:       "user",
				SqlQuery:     "SELECT 1",
			},
		},
		{
			name: "garbage non-date string",
			raw: RawLog{
				Source:       "eventhub:orders",
				LogSource:    "eventhub",
				SqlTimestamp: "unparseable-random-text",
				DbUser:       "user",
				SqlQuery:     "SELECT 1",
			},
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := RawLogToEnvelope(&tc.raw)
			if err == nil {
				t.Fatalf("expected error for invalid/missing timestamp, got nil")
			}
		})
	}
}

// 4. IngestionWorker: a record with an invalid timestamp must go to quarantine, it must not be covered with time.Now
func TestFlushBatch_InvalidTimestampQuarantined(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	ctx := context.Background()
	mockCH := &mockCHConn{}
	mockMeta := &mockMetadataClient{}
	reader := &mockKafkaReader{}

	w := &IngestionWorker{
		reader:     reader,
		chConn:     mockCH,
		metaClient: mockMeta,
	}

	badLog := RawLog{
		Source:           "kinesis:rds-stream",
		LogSource:        "kinesis",
		IntegrationID:    "integ-1",
		StreamOrTopic:    "rds-stream",
		PartitionOrShard: "shardId-0",
		SequenceOrOffset: "100",
		SqlTimestamp:     "INVALID_TIMESTAMP",
		DbUser:           "app_user",
		SqlQuery:         "SELECT 1",
		IsParsed:         true, // initially marked true by decoder
		RawPayload:       `{"db_user":"app_user","sql_timestamp":"INVALID_TIMESTAMP"}`,
	}

	msg := kafka.Message{Topic: "raw-db-logs", Partition: 0, Offset: 10}

	err := w.flushBatch(ctx, []RawLog{badLog}, []kafka.Message{msg})
	if err != nil {
		t.Fatalf("flushBatch failed: %v", err)
	}

	// 1. ClickHouse activity logs batch must NOT contain this record!
	if mockCH.batch != nil && len(mockCH.batch.appended) > 0 {
		t.Errorf("record with invalid timestamp must not be inserted into global_db_activity_logs")
	}

	// 2. Must be sent to PostgreSQL metadata quarantine!
	if len(mockMeta.quarantined) != 1 {
		t.Fatalf("expected 1 quarantined event in metadata store, got %d", len(mockMeta.quarantined))
	}
	q := mockMeta.quarantined[0]
	if !strings.Contains(q.ErrorDetail, "geçersiz veya eksik olay zamanı") {
		t.Errorf("expected quarantine error to mention timestamp error, got: %s", q.ErrorDetail)
	}

	// 3. Must be sent to ClickHouse unparsed_logs_queue
	foundUnparsed := false
	for _, qry := range mockCH.execQueries {
		if strings.Contains(qry, "unparsed_logs_queue") {
			foundUnparsed = true
			break
		}
	}
	if !foundUnparsed {
		t.Errorf("expected unparsed_logs_queue insert query, got: %v", mockCH.execQueries)
	}

	// 4. Since quarantine succeeded, offset must be committed
	if len(reader.committed) != 1 || reader.committed[0].Offset != 10 {
		t.Errorf("expected message to be committed after durable quarantine, got: %v", reader.committed)
	}
}

// 5. IngestionWorker: the offset must not advance on an Append error or a Send error (P0 verification)
func TestFlushBatch_FailClosedOnAppendOrSendError(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	ctx := context.Background()

	validLog := RawLog{
		Source:           "kinesis:rds-stream",
		LogSource:        "kinesis",
		IntegrationID:    "integ-1",
		StreamOrTopic:    "rds-stream",
		PartitionOrShard: "shardId-0",
		SequenceOrOffset: "100",
		SqlTimestamp:     "2026-09-14 10:00:00.000",
		ReceivedAt:       "2026-09-14T10:00:01.000Z",
		DbUser:           "app_user",
		SqlQuery:         "SELECT 1",
		IsParsed:         true,
	}
	msg := kafka.Message{Topic: "raw-db-logs", Partition: 0, Offset: 10}

	// Test A: b.Append error
	t.Run("Append error halts batch and prevents commit", func(t *testing.T) {
		mockCH := &mockCHConn{batch: &mockBatch{appendErr: errors.New("clickhouse append disk full")}}
		reader := &mockKafkaReader{}
		w := &IngestionWorker{reader: reader, chConn: mockCH}

		err := w.flushBatch(ctx, []RawLog{validLog}, []kafka.Message{msg})
		if err == nil {
			t.Fatalf("expected flushBatch to fail on append error, got nil")
		}
		if !mockCH.batch.aborted {
			t.Errorf("expected batch.Abort() to be called on append error")
		}
		if len(reader.committed) != 0 {
			t.Errorf("messages must NOT be committed on append error, committed: %v", reader.committed)
		}
	})

	// Test B: b.Send error
	t.Run("Send error halts batch and prevents commit", func(t *testing.T) {
		mockCH := &mockCHConn{batch: &mockBatch{sendErr: errors.New("clickhouse connection refused")}}
		reader := &mockKafkaReader{}
		w := &IngestionWorker{reader: reader, chConn: mockCH}

		err := w.flushBatch(ctx, []RawLog{validLog}, []kafka.Message{msg})
		if err == nil {
			t.Fatalf("expected flushBatch to fail on send error, got nil")
		}
		if len(reader.committed) != 0 {
			t.Errorf("messages must NOT be committed on send error, committed: %v", reader.committed)
		}
	})
}

// 6. IngestionWorker: there must be no message loss on a quarantine write error, the batch must fail
func TestFlushBatch_FailClosedOnQuarantineError(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	ctx := context.Background()

	badLog := RawLog{
		Source:       "kinesis:rds-stream",
		LogSource:    "kinesis",
		SqlTimestamp: "INVALID",
		IsParsed:     false,
		RawPayload:   "bad-payload",
	}
	msg := kafka.Message{Topic: "raw-db-logs", Partition: 0, Offset: 20}

	// Test A: Metadata SaveQuarantine error
	t.Run("Metadata quarantine failure aborts and does not commit", func(t *testing.T) {
		mockCH := &mockCHConn{}
		mockMeta := &mockMetadataClient{quarantineErr: errors.New("postgres connection down")}
		reader := &mockKafkaReader{}
		w := &IngestionWorker{reader: reader, chConn: mockCH, metaClient: mockMeta}

		err := w.flushBatch(ctx, []RawLog{badLog}, []kafka.Message{msg})
		if err == nil {
			t.Fatalf("expected flushBatch to fail on quarantine save error")
		}
		if len(reader.committed) != 0 {
			t.Errorf("messages must NOT be committed when quarantine fails")
		}
	})

	// Test B: ClickHouse unparsed_logs_queue error
	t.Run("ClickHouse unparsed queue failure aborts and does not commit", func(t *testing.T) {
		mockCH := &mockCHConn{unparsedErr: errors.New("clickhouse unparsed queue table locked")}
		mockMeta := &mockMetadataClient{}
		reader := &mockKafkaReader{}
		w := &IngestionWorker{reader: reader, chConn: mockCH, metaClient: mockMeta}

		err := w.flushBatch(ctx, []RawLog{badLog}, []kafka.Message{msg})
		if err == nil {
			t.Fatalf("expected flushBatch to fail on unparsed queue exec error")
		}
		if len(reader.committed) != 0 {
			t.Errorf("messages must NOT be committed when unparsed queue exec fails")
		}
	})
}

// 7. P0 - when a ClickHouse write error occurs for an IGNORE record that follows a record to be kept in the same partition,
// the IGNORE message must not be committed early and the earlier record to be kept must not be skipped.
func TestFlushBatch_IngestPolicy_FailClosedOnSamePartition(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	ctx := context.Background()

	// Ingest policy setup: drop queries with "DROP ME"
	policy := &IngestPolicySnapshot{
		Rules: []IngestRule{
			{
				Order:  1,
				Action: "IGNORE",
				Criteria: []IngestCriteria{
					{Field: "db_user", Operator: "eq", Value: "ignored_user"},
				},
			},
		},
	}
	ingestPolicyPtr.Store(policy)
	defer ingestPolicyPtr.Store(nil)

	recordKept := RawLog{
		Source:           "kinesis:rds-stream",
		LogSource:        "kinesis",
		IntegrationID:    "integ-1",
		StreamOrTopic:    "rds-stream",
		PartitionOrShard: "0",
		SequenceOrOffset: "100",
		SqlTimestamp:     "2026-09-14 10:00:00.000",
		ReceivedAt:       "2026-09-14T10:00:01.000Z",
		DbUser:           "legit_user",
		SqlQuery:         "SELECT 1",
		IsParsed:         true,
	}
	msgKept := kafka.Message{Topic: "raw-db-logs", Partition: 0, Offset: 100}

	recordIgnored := RawLog{
		Source:           "kinesis:rds-stream",
		LogSource:        "kinesis",
		IntegrationID:    "integ-1",
		StreamOrTopic:    "rds-stream",
		PartitionOrShard: "0",
		SequenceOrOffset: "101",
		SqlTimestamp:     "2026-09-14 10:00:00.000",
		ReceivedAt:       "2026-09-14T10:00:01.000Z",
		DbUser:           "ignored_user", // matches IGNORE rule!
		SqlQuery:         "SELECT 'drop me'",
		IsParsed:         true,
	}
	msgIgnored := kafka.Message{Topic: "raw-db-logs", Partition: 0, Offset: 101}

	// ClickHouse write fails on Send
	mockCH := &mockCHConn{batch: &mockBatch{sendErr: errors.New("clickhouse write timeout")}}
	reader := &mockKafkaReader{}
	w := &IngestionWorker{reader: reader, chConn: mockCH}

	batch := []RawLog{recordKept, recordIgnored}
	msgs := []kafka.Message{msgKept, msgIgnored}

	err := w.flushBatch(ctx, batch, msgs)
	if err == nil {
		t.Fatalf("expected flushBatch to fail due to ClickHouse send error")
	}

	// CRITICAL P0 ASSERTION:
	// msgIgnored (Offset 101) must NOT have been committed!
	// If Offset 101 had been committed, Kafka would skip msgKept (Offset 100)!
	if len(reader.committed) != 0 {
		t.Fatalf("P0 VIOLATION: %d messages were committed despite write failure! Committed: %+v",
			len(reader.committed), reader.committed)
	}

	// Verify that when write succeeds, BOTH messages are committed together
	mockCHSuccess := &mockCHConn{batch: &mockBatch{}}
	readerSuccess := &mockKafkaReader{}
	wSuccess := &IngestionWorker{reader: readerSuccess, chConn: mockCHSuccess}

	err = wSuccess.flushBatch(ctx, batch, msgs)
	if err != nil {
		t.Fatalf("flushBatch unexpected error on healthy CH: %v", err)
	}
	if len(readerSuccess.committed) != 2 {
		t.Fatalf("expected both messages to be committed on success, got %d", len(readerSuccess.committed))
	}
	if readerSuccess.committed[0].Offset != 100 || readerSuccess.committed[1].Offset != 101 {
		t.Errorf("committed offsets mismatch: %+v", readerSuccess.committed)
	}
}

// 9. Real consumer loop (Start): when the first write fails the buffer must not be cleared,
// when a new message arrives and ClickHouse recovers all records must be durably written and the commit order must not break.
func TestConsumerLoop_RetainsFailedBatchAndRecovers(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mockCH := &mockCHConn{
		batch:         &mockBatch{},
		failSendCount: 1, // ClickHouse Send() errors on the first flush attempt
		dynamicFail:   true,
	}
	reader := &mockKafkaReader{
		messages: []kafka.Message{
			{
				Topic:     "raw-db-logs",
				Partition: 0,
				Offset:    100,
				Value:     []byte(`{"time":"2026-09-15 10:00:00.000","db_user":"user1","sql_query":"SELECT 1","verb":"SELECT"}`),
			},
			{
				Topic:     "raw-db-logs",
				Partition: 0,
				Offset:    101,
				Value:     []byte(`{"time":"2026-09-15 10:00:01.000","db_user":"user2","sql_query":"SELECT 2","verb":"SELECT"}`),
			},
		},
	}

	w := &IngestionWorker{
		reader:        reader,
		chConn:        mockCH,
		BatchSize:     1, // Her mesajda flush tetikle
		FlushInterval: 50 * time.Millisecond,
	}

	done := make(chan struct{})
	go func() {
		w.Start(ctx)
		close(done)
	}()

	// Wait for the consumer to get the first error and recover with the second message
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		reader.mu.Lock()
		committedCount := len(reader.committed)
		reader.mu.Unlock()
		if committedCount >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done

	reader.mu.Lock()
	defer reader.mu.Unlock()

	if len(reader.committed) < 2 {
		t.Fatalf("expected both messages to be committed after recovery, got %d", len(reader.committed))
	}
	if reader.committed[0].Offset != 100 || reader.committed[1].Offset != 101 {
		t.Errorf("commit sequence out of order or offset skipped: %+v", reader.committed)
	}
	if mockCH.persistedRows != 2 {
		t.Errorf("expected 2 durably written records across successful batches, got %d", mockCH.persistedRows)
	}
}

// 9b. Consumer loop backpressure: when the buffer reaches the MaxBufferSize limit, fetching new messages stops,
// and when ClickHouse recovers via retry all accumulated records are written in order and committed.
func TestConsumerLoop_Backpressure(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mockCH := &mockCHConn{
		batch:         &mockBatch{},
		failSendCount: 2, // errors twice, the buffer reaches MaxBufferSize
		dynamicFail:   true,
	}

	reader := &mockKafkaReader{
		messages: []kafka.Message{
			{
				Topic:     "raw-db-logs",
				Partition: 0,
				Offset:    200,
				Value:     []byte(`{"time":"2026-09-15 10:00:00.000","db_user":"user1","sql_query":"SELECT 1","verb":"SELECT"}`),
			},
			{
				Topic:     "raw-db-logs",
				Partition: 0,
				Offset:    201,
				Value:     []byte(`{"time":"2026-09-15 10:00:01.000","db_user":"user2","sql_query":"SELECT 2","verb":"SELECT"}`),
			},
			{
				Topic:     "raw-db-logs",
				Partition: 0,
				Offset:    202,
				Value:     []byte(`{"time":"2026-09-15 10:00:02.000","db_user":"user3","sql_query":"SELECT 3","verb":"SELECT"}`),
			},
		},
	}

	w := &IngestionWorker{
		reader:        reader,
		chConn:        mockCH,
		BatchSize:     1,
		MaxBufferSize: 2, // buffer limit 2
		FlushInterval: 50 * time.Millisecond,
	}

	done := make(chan struct{})
	go func() {
		w.Start(ctx)
		close(done)
	}()

	// Wait for all 3 messages to be committed after recovery
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		reader.mu.Lock()
		committedCount := len(reader.committed)
		reader.mu.Unlock()
		if committedCount >= 3 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done

	reader.mu.Lock()
	defer reader.mu.Unlock()

	if len(reader.committed) < 3 {
		t.Fatalf("expected 3 messages committed after backpressure recovery, got %d", len(reader.committed))
	}
	for i := 0; i < 3; i++ {
		expectedOffset := int64(200 + i)
		if reader.committed[i].Offset != expectedOffset {
			t.Errorf("expected offset %d at index %d, got %d", expectedOffset, i, reader.committed[i].Offset)
		}
	}
}

// 11. EventHub envelope decoding order and the empty/mismatched JSON validation contract
func TestEventHubPayload_DecodingPrecedenceAndValidation(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	// 1. Azure Native Diagnostic Records envelope (with a nested properties object)
	azureJSON := []byte(`{
		"records": [
			{
				"time": "2026-09-15T10:00:00.000Z",
				"category": "SQLSecurityAuditEvents",
				"properties": {
					"statement": "SELECT id, secret FROM credentials",
					"database_name": "vault_db",
					"server_principal_name": "app_admin",
					"client_ip": "10.20.30.40",
					"server_ip": "10.20.30.1",
					"action_name": "SELECT",
					"session_id": "sess-xyz"
				}
			}
		]
	}`)
	evs, ok := decodeEventHubPayload(azureJSON)
	if !ok || len(evs) != 1 {
		t.Fatalf("failed to decode Azure records envelope: ok=%v, len=%d", ok, len(evs))
	}
	if evs[0].SqlQuery != "SELECT id, secret FROM credentials" {
		t.Errorf("expected SqlQuery 'SELECT id, secret FROM credentials', got: %s", evs[0].SqlQuery)
	}
	if evs[0].DbName != "vault_db" || evs[0].DbUser != "app_admin" || evs[0].ClientIp != "10.20.30.40" {
		t.Errorf("unexpected mapped fields: %+v", evs[0])
	}
	if !evs[0].IsParsed {
		t.Errorf("expected IsParsed true")
	}

	// 2. Plain JSON array [...]
	arrJSON := []byte(`[
		{"db_user":"userA","sql_query":"SELECT 1","verb":"SELECT"},
		{"db_user":"userB","sql_query":"DELETE FROM x","verb":"DELETE"}
	]`)
	evsArr, okArr := decodeEventHubPayload(arrJSON)
	if !okArr || len(evsArr) != 2 {
		t.Fatalf("failed to decode JSON array: ok=%v, len=%d", okArr, len(evsArr))
	}
	if evsArr[0].DbUser != "userA" || evsArr[1].Verb != "DELETE" {
		t.Errorf("unexpected array records: %+v", evsArr)
	}

	// 3. Single valid RawLog JSON
	singleJSON := []byte(`{"db_user":"userC","sql_query":"INSERT INTO t VALUES (1)","verb":"INSERT"}`)
	var singleRaw RawLog
	if err := json.Unmarshal(singleJSON, &singleRaw); err != nil {
		t.Fatalf("single JSON unmarshal failed: %v", err)
	}
	if !isValidRawLog(&singleRaw) {
		t.Fatal("expected single RawLog with SQL to be valid")
	}

	// 4. JSON objects that are empty or contain no activity field (isValidRawLog must return false)
	emptyJSON := []byte(`{}`)
	var emptyRaw RawLog
	_ = json.Unmarshal(emptyJSON, &emptyRaw)
	if isValidRawLog(&emptyRaw) {
		t.Fatal("empty JSON must NOT be considered a valid RawLog!")
	}

	unrelatedJSON := []byte(`{"status":"ok","code":200,"message":"health check"}`)
	var unrelatedRaw RawLog
	_ = json.Unmarshal(unrelatedJSON, &unrelatedRaw)
	if isValidRawLog(&unrelatedRaw) {
		t.Fatal("unrelated JSON must NOT be considered a valid RawLog!")
	}
}

// 12. Canonical Event Envelope Replay Idempotency and Determinism Contract
// (NOTE: verification of the real ClickHouse ReplacingMergeTree and the FINAL query
// is done in an isolated database in internal/worker/clickhouse_live_test.go).
func TestEnvelopeReplayIdentity(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	// Replay scenario: a log with the same source coordinates and event time
	// is received 3 times at different times (different ReceivedAt).
	raw1 := RawLog{
		Source:           "kinesis:rds-stream",
		LogSource:        "kinesis",
		IntegrationID:    "integ-aws-1",
		StreamOrTopic:    "rds-stream",
		PartitionOrShard: "shard-0001",
		SequenceOrOffset: "496551029384",
		SqlTimestamp:     "2026-09-14 15:30:00.000",
		ReceivedAt:       "2026-09-14T15:30:01.000Z",
		DbUser:           "app_user",
		SqlQuery:         "SELECT count(*) FROM orders",
		Verb:             "SELECT",
		IsParsed:         true,
	}

	env1, err := RawLogToEnvelope(&raw1)
	if err != nil {
		t.Fatalf("env1 error: %v", err)
	}

	raw2 := raw1
	raw2.ReceivedAt = "2026-09-14T15:35:00.000Z"
	env2, err := RawLogToEnvelope(&raw2)
	if err != nil {
		t.Fatalf("env2 error: %v", err)
	}

	raw3 := raw1
	raw3.ReceivedAt = "2026-09-14T16:00:00.000Z"
	env3, err := RawLogToEnvelope(&raw3)
	if err != nil {
		t.Fatalf("env3 error: %v", err)
	}

	// The EventID and SignatureHash of the replay events must be EXACTLY THE SAME.
	if env1.EventID != env2.EventID || env2.EventID != env3.EventID {
		t.Fatalf("EventID replay mismatch: env1=%s env2=%s env3=%s", env1.EventID, env2.EventID, env3.EventID)
	}
	if env1.SignatureHash != env2.SignatureHash || env2.SignatureHash != env3.SignatureHash {
		t.Fatalf("SignatureHash replay mismatch: env1=%s env2=%s env3=%s", env1.SignatureHash, env2.SignatureHash, env3.SignatureHash)
	}
}
