// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"bytes"
	"github.com/segmentio/kafka-go"

	"context"
	"database/sql"
	"encoding/json"

	"io"
	"net/http"

	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/qubesight/control-plane/internal/metadata"

	"github.com/qubesight/control-plane/internal/testutil"

	"github.com/segmentio/kafka-go/sasl/plain"
)

// Emulator-based integration tests (without opening an account): REAL transport protocols, REAL consumer loops and the REAL ClickHouse write path.
//
//   - Azure Event Hubs: the Kafka endpoint of Microsoft's official emulator (SASL_PLAINTEXT, user "$ConnectionString").
//   - AWS: moto -- the Kinesis API and the CloudWatch Logs subscription filter (gzipped DATA_MESSAGE envelope) in the same format as AWS.
//
// To run: make test-cloud-emulators  (scripts/cloud-emulators is started with docker compose). If the environment variables are absent the test is skipped:
//
//	QUBESIGHT_TEST_EVENTHUB_KAFKA_ADDR=localhost:9092
//	QUBESIGHT_TEST_AWS_ENDPOINT=http://127.0.0.1:15000
//
// Also QUBESIGHT_TEST_CLICKHOUSE_ADDR for ClickHouse (a single-use database is opened). The payload contents are the producers' documented
// formats (the top of cloudaudit_test.go); the emulators only imitate the transport.

const emulatorEventHubConn = "Endpoint=sb://localhost;SharedAccessKeyName=RootManageSharedAccessKey;SharedAccessKey=SAS_KEY_VALUE;UseDevelopmentEmulator=true;"

// memMeta: an in-memory pair for the control plane (checkpoint and quarantine); the same interface as the HTTP client in production.
type memMeta struct {
	mu          sync.Mutex
	cps         map[string]*metadata.Checkpoint
	quarantined []*metadata.QuarantinedEvent
}

func newMemMeta() *memMeta { return &memMeta{cps: map[string]*metadata.Checkpoint{}} }

func (m *memMeta) key(src, stream, part string) string { return src + "|" + stream + "|" + part }
func (m *memMeta) SaveCheckpoint(_ context.Context, cp *metadata.Checkpoint) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := *cp
	m.cps[m.key(cp.SourceID, cp.StreamOrTopic, cp.PartitionOrShard)] = &c
	return nil
}
func (m *memMeta) GetCheckpoint(_ context.Context, src, stream, part string) (*metadata.Checkpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.cps[m.key(src, stream, part)]; ok {
		cc := *c
		return &cc, nil
	}
	return nil, metadata.ErrNotFound
}
func (m *memMeta) SaveQuarantine(_ context.Context, q *metadata.QuarantinedEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.quarantined = append(m.quarantined, q)
	return nil
}
func (m *memMeta) ListQuarantine(context.Context, int, int) ([]metadata.QuarantinedEvent, error) {
	return nil, nil
}
func (m *memMeta) quarantineCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.quarantined)
}

// emulatorClickHouse: a single-use database + the helper tables the worker touches.
func emulatorClickHouse(t *testing.T) driver.Conn {
	t.Helper()
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS unparsed_logs_queue (log_id UUID DEFAULT generateUUIDv4(), event_time DateTime64(3), source String, raw_payload String) ENGINE = MergeTree() ORDER BY event_time`,
		`CREATE TABLE IF NOT EXISTS kinesis_shard_checkpoints (integration_id String, shard_id String, sequence_number String, updated_at DateTime DEFAULT now()) ENGINE = ReplacingMergeTree(updated_at) ORDER BY (integration_id, shard_id)`,
	} {
		if err := conn.Exec(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	return conn
}

// withPolicies: sets up the ingest policy (LOG/IGNORE) and the DB_ALERT system rules; restores the old state at the end of the test.
func withPolicies(t *testing.T, conn driver.Conn, ignore []IngestCriteria, alerts ...[3]string) {
	t.Helper()
	ctx := context.Background()
	prev := ingestPolicyPtr.Load()
	prevAlerts := sharedDBAlertRules.Load()
	t.Cleanup(func() { ingestPolicyPtr.Store(prev); sharedDBAlertRules.Store(prevAlerts) })
	rules := make([]IngestRule, 0, len(ignore)+1)
	for i, c := range ignore {
		rules = append(rules, IngestRule{Order: i + 1, Description: "ignore " + c.Field + "=" + c.Value, Action: "IGNORE", Criteria: []IngestCriteria{c}})
	}
	rules = append(rules, IngestRule{Order: len(ignore) + 1, Description: "catch-all", Action: "LOG"})
	ingestPolicyPtr.Store(&IngestPolicySnapshot{Name: "emulator-test", Source: "qubesight", Rules: rules, LoadedAt: time.Now()})
	// The DB_ALERT system rules are in PostgreSQL (all settings are in PostgreSQL).
	pg := testutil.Postgres(t)
	prevDB := configDB.Load()
	SetConfigDB(func() *sql.DB { return pg })
	t.Cleanup(func() { configDB.Store(prevDB) })
	for _, a := range alerts { // {name, JSON condition, severity}
		if _, err := pg.ExecContext(ctx, `INSERT INTO system_policies (name, regex_pattern, policy_type, severity) VALUES ($1, $2, 'DB_ALERT', $3)`, a[0], a[1], a[2]); err != nil {
			t.Fatal(err)
		}
	}
	// The real load path: read from PostgreSQL and shared with all pipelines.
	refreshSharedDBAlertRules(ctx, conn)
	if len(alerts) > 0 {
		if p := sharedDBAlertRules.Load(); p == nil || len(*p) != len(alerts) {
			t.Fatalf("DB_ALERT kuralları yüklenemedi: %v", p)
		}
	}
}

type logRow struct {
	User, DB, ClientIP, Program, SQL, Verb, ReqType, Succeeded, Session, ServerType, Category, Severity, Objects, Err, Rule, Host string
	Tables                                                                                                                        []string
	Risk                                                                                                                          uint8
	Ts                                                                                                                            time.Time
}

func fetchRows(t *testing.T, conn driver.Conn, source string) []logRow {
	t.Helper()
	rows, err := conn.Query(context.Background(), `SELECT db_user, db_name, client_ip, source_program, sql_query, verb, request_type, succeeded, session_id, server_type, query_category,
		severity, objects, error, rule_description, server_hostname, affected_tables, risk_score, sql_timestamp FROM global_db_activity_logs WHERE source = ? ORDER BY sql_timestamp, db_user, sql_query`, source)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []logRow
	for rows.Next() {
		var r logRow
		if err := rows.Scan(&r.User, &r.DB, &r.ClientIP, &r.Program, &r.SQL, &r.Verb, &r.ReqType, &r.Succeeded, &r.Session, &r.ServerType, &r.Category, &r.Severity, &r.Objects, &r.Err, &r.Rule, &r.Host, &r.Tables, &r.Risk, &r.Ts); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func countQuery(t *testing.T, conn driver.Conn, query string, args ...any) uint64 {
	t.Helper()
	var n uint64
	if err := conn.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func policyCounters() (evaluated, ignored, logged uint64) {
	return atomic.LoadUint64(&ingEvaluated), atomic.LoadUint64(&ingIgnored), atomic.LoadUint64(&ingLogged)
}

// requireEmptyTopic: the emulator must have been started clean for this test session (messages left over from earlier runs would corrupt the counts).
func requireEmptyTopic(t *testing.T, addr, topic string) {
	t.Helper()
	d := &kafka.Dialer{Timeout: 10 * time.Second, SASLMechanism: plain.Mechanism{Username: "$ConnectionString", Password: emulatorEventHubConn}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	parts, err := d.LookupPartitions(ctx, "tcp", addr, topic)
	if err != nil || len(parts) == 0 {
		t.Fatalf("Event Hubs emülatörü %s konusu okunamadı: %v", topic, err)
	}
	for _, p := range parts {
		c, err := d.DialLeader(ctx, "tcp", addr, topic, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, last, err := c.ReadOffsets()
		c.Close()
		if err != nil {
			t.Fatal(err)
		}
		if last != 0 {
			t.Fatalf("emülatör temiz değil: %s bölüm %d ofseti %d. `make test-cloud-emulators` emülatörleri sıfırdan başlatır", topic, p.ID, last)
		}
	}
}

// waitFor: waits until the condition is satisfied (the consumer loops run with a 2 s batch write interval).
func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("zaman aşımı: %s", what)
}

func byUserAndVerb(rows []logRow, user, verb string) *logRow {
	for i := range rows {
		if rows[i].User == user && rows[i].Verb == verb {
			return &rows[i]
		}
	}
	return nil
}

// ---- Azure Event Hubs ----

func produceToEventHub(t *testing.T, addr, topic string, payloads ...[]byte) {
	t.Helper()
	w := &kafka.Writer{Addr: kafka.TCP(addr), Topic: topic, Balancer: &kafka.RoundRobin{}, RequiredAcks: kafka.RequireOne, BatchTimeout: 10 * time.Millisecond,
		Transport: &kafka.Transport{SASL: plain.Mechanism{Username: "$ConnectionString", Password: emulatorEventHubConn}}}
	defer w.Close()
	msgs := make([]kafka.Message, len(payloads))
	for i, p := range payloads {
		msgs[i] = kafka.Message{Value: p}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := w.WriteMessages(ctx, msgs...); err != nil {
		t.Fatal("Event Hubs emülatörüne yazılamadı:", err)
	}
}

// ---- AWS: CloudWatch Logs -> Kinesis (moto) ----

type motoAPI struct {
	t        *testing.T
	endpoint string
}

func (m motoAPI) logs(target string, body map[string]any) map[string]any {
	m.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", m.endpoint+"/", bytes.NewReader(b))
	req.Header.Set("X-Amz-Target", "Logs_20140328."+target)
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=test/20261017/us-east-1/logs/aws4_request, SignedHeaders=host, Signature=x")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		m.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		m.t.Fatalf("CloudWatch Logs %s -> %d %s", target, resp.StatusCode, raw)
	}
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return out
}

func (m motoAPI) putLines(group, stream string, base time.Time, lines ...string) {
	m.t.Helper()
	events := make([]map[string]any, len(lines))
	for i, l := range lines {
		events[i] = map[string]any{"timestamp": base.Add(time.Duration(i) * time.Second).UnixMilli(), "message": l}
	}
	m.logs("PutLogEvents", map[string]any{"logGroupName": group, "logStreamName": stream, "logEvents": events})
}
