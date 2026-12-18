// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/cmdclass"
	"github.com/qubesight/control-plane/internal/kafkaauth"
	"github.com/qubesight/control-plane/internal/lifecycle"
	"github.com/qubesight/control-plane/internal/metadata"
	"github.com/segmentio/kafka-go"
	"github.com/xwb1989/sqlparser"
)

type RawLog struct {
	// Internal disposition: never accepted from a producer's JSON payload.
	Ignored bool `json:"-"`
	// hbAsset: asset ID of the audit source on its own server (a dropped server record also updates the "last audit record" time; auditheartbeat.go).
	hbAsset string `json:"-"`
	// loginHB: QubeSight's own login heartbeat record (login_heartbeat.go); it does not enter the "last audit record" observation, and it is not written while the built-in rule is on.
	loginHB bool `json:"-"`
	// metric: statement measurement (PostgreSQL duration line, MySQL/MongoDB slow operation). If set it is NOT an event: flushBatch writes it to statement_metrics_v1
	// and removes it from the event stream (stmt_metrics.go).
	metric *StatementMetric `json:"-"`
	// RawIgnoreRule: the rule name Vector writes when its raw-text ignore rule matches (qs_raw_ignore). If set the event is not written, it is counted.
	RawIgnoreRule     string `json:"qs_raw_ignore,omitempty"`
	ReceivedAt        string `json:"received_at"`
	LogSource         string `json:"log_source"`
	Time              string `json:"time"`
	TimeMills         string `json:"time_mills"`
	SqlTimestamp      string `json:"sql_timestamp"`
	RuleId            string `json:"rule_id"`
	RuleDescription   string `json:"rule_description"`
	Severity          string `json:"severity"`
	ViolationId       string `json:"violation_id"`
	ClientIp          string `json:"client_ip"`
	AnalyzedClientIp  string `json:"analyzed_client_ip"`
	ClientPort        string `json:"client_port"`
	ClientHostname    string `json:"client_hostname"`
	ServerIp          string `json:"server_ip"`
	SenderIp          string `json:"sender_ip"`
	ServerPort        string `json:"server_port"`
	ServerHostname    string `json:"server_hostname"`
	ServerType        string `json:"server_type"`
	ServiceName       string `json:"service_name"`
	AppUserName       string `json:"app_user_name"`
	SourceProgram     string `json:"source_program"`
	Program           string `json:"program"`
	ProcessId         string `json:"process_id"`
	DbUser            string `json:"db_user"`
	CurrentDbUser     string `json:"current_db_user"`
	OsUser            string `json:"os_user"`
	EndUser           string `json:"end_user"`
	CicsUser          string `json:"cics_user"`
	DbName            string `json:"db_name"`
	DbProtocol        string `json:"db_protocol"`
	DbProtocolVersion string `json:"db_protocol_version"`
	NetworkProtocol   string `json:"network_protocol"`
	SessionId         string `json:"session_id"`
	SessionStart      string `json:"session_start"`
	SessionStartMills string `json:"session_start_mills"`
	// SessionEnd: the moment the session closed (only in session-close events; e.g. the PostgreSQL "disconnection" line, Azure SQL LGO). Same format as SqlTimestamp.
	SessionEnd        string `json:"session_end"`
	RequestType       string `json:"request_type"`
	SqlQuery          string `json:"sql_query"`
	SqlNoValue        string `json:"sql_no_value"`
	Verb              string `json:"verb"`
	ConstructId       string `json:"construct_id"`
	Classification    string `json:"classification"`
	Category          string `json:"category"`
	Objects           string `json:"objects"`
	ObjectType        string `json:"object_type"`
	RecordsAffected   string `json:"records_affected"`
	ResponseLength    string `json:"response_length"`
	ReturnedDataCount string `json:"returned_data_count"`
	// ResponseTime: duration of the statement, in milliseconds (may be fractional; performance dashboards read response_time). Filled if the source provides it:
	// Azure SQL / MI duration_milliseconds, Cosmos DB duration, Aurora MySQL DAS endTime - startTime, the producer's own response_time field.
	ResponseTime       string `json:"response_time"`
	Succeeded          string `json:"succeeded"`
	Error              string `json:"error"`
	CompressedUidChain string `json:"compressed_uid_chain"`
	UidChain           string `json:"uid_chain"`
	AppEventType       string `json:"app_event_type"`
	EventDate          string `json:"event_date"`
	EventValueNum      string `json:"event_value_num"`
	EventValueStr      string `json:"event_value_str"`
	AuthorizationCode  string `json:"authorization_code"`
	BindVarVal         string `json:"bind_var_val"`
	ClientAcctng       string `json:"client_acctng"`
	ClientApplname     string `json:"client_applname"`
	ClientWrkstn       string `json:"client_wrkstn"`
	ImsPartArea        string `json:"ims_part_area"`
	UnitOfWork         string `json:"unit_of_work"`
	SubjectTag         string `json:"subject_tag"`
	Vendor             string `json:"vendor"`
	Product            string `json:"product"`
	Version            string `json:"version"`
	RawPayload         string `json:"raw_payload"`
	IsParsed           bool   `json:"is_parsed"`

	// AdditionalInfo: JSON object of the Guardium alarm template keys that map to no column (Vector's extra_fields field; ClickHouse column additional_info). The old Vector
	// configuration sent the WHOLE key set under the name additional_info and nothing read it; the JSON name is different so that it is not stored.
	AdditionalInfo string `json:"extra_fields"`
	// QueryType: cheap type hint Vector derives from the first word/verb of the SQL (DQL_SELECT, DML_MODIFY, DDL, DCL, TCL, verb or UNKNOWN). For events in the scope of the ingest policy's "write directly" rule
	// this hint is used instead of SQL parsing (AST).
	QueryType string `json:"query_type"`

	// The TCP peer (sender's address) written by the Vector socket source and the gate's internal transport marker ("internal" | "socket"): only for the ingest source
	// counters (ingest_source_seen), not written to a column. It does not break decoding in other formats (Filebeat's "host" object).
	Peer peerString `json:"host,omitempty"`
	Via  peerString `json:"qs_via,omitempty"`

	// Real source and transport coordinates (Kinesis/EventHub/Filebeat/Kafka)
	IntegrationID    string `json:"integration_id,omitempty"`
	StreamOrTopic    string `json:"stream_or_topic,omitempty"`
	PartitionOrShard string `json:"partition_or_shard,omitempty"`
	SequenceOrOffset string `json:"sequence_or_offset,omitempty"`
	RecordEventIndex int    `json:"record_event_index,omitempty"`
	// IDScope: if set, the event ID (signature_hash -> log_id) is derived from this scope instead of the integration ID. The CloudWatch Logs reader
	// uses "cwl:<region>": if the integration is deleted and re-added, or a second integration is attached to the same group, the same event gets the same log_id (2.0.129).
	IDScope string `json:"-"`

	// Precomputed fields filled on the Filebeat (MongoDB/Couchbase audit) path;
	// these keys do not exist in the kafka/syslog schema.
	QueryCategory  string   `json:"-"`
	AffectedTables []string `json:"-"`
	Source         string   `json:"-"`
	Signature      string   `json:"-"`
	RawPayloadRef  string   `json:"-"`

	// quarantined: the quarantine writes (metadata + unparsed queue) are complete. If flushBatch errors in the middle of an event and the same batch
	// is retried, the ones already quarantined are skipped so that they do not create duplicate records.
	quarantined bool
	// awsRDSNative: the event passed through the product's own Amazon RDS/Aurora parser (Database Activity Streams, the RDS audit line in CloudWatch);
	// it cannot be set from the producer's payload (the built-in aws_rdsadmin rule looks only at these events).
	awsRDSNative bool
	// azureNative: the event passed through the product's own Azure managed database parser (diagnostic setting -> Event Hub; azuredb.go); it cannot be set from the
	// producer's payload (the built-in azure_postgres_azuresu rule looks only at these events).
	azureNative bool
	// azureActivityID: the activityId of a Cosmos DB request (matches the DataPlaneRequests and QueryRuntimeStatistics records of the same request).
	azureActivityID string
	// direct: the ingest policy's "write directly" (DIRECT) rule matched this event: SQL parsing (AST) and DB_ALERT rules are skipped, the event is written as it is, field by field.
	direct bool
	// sess: the session state at the moment the event is processed (identity switch, active role; sessionswitch.go). The session-conditional recording rule looks at it.
	sess sessionView
	// maskSalt: if "masked recording" removed the SQL values, a short digest of the original SQL; it takes part in the event signature (see maskRawLog).
	maskSalt string
	// policyDone: the policy decision (session condition, mask) was applied to this row; it is not applied a second time if the batch is retried.
	policyDone bool
	sessSeen   bool // applied to the session state (not applied a second time on retry; it must not see the state of later events)

	// Noise management (QubeSight-side "Summarize", noise_summarize.go): the position of the Kafka message the event came from (kOK: known) and the summarisation decision.
	// The decision is made on the first attempt and stays on the row: a retry of the same batch writes the same rows and the same summaries.
	kPart          int
	kTime          int64  // Kafka message time, epoch milliseconds (0 = none); with kTopic/kOff it decides whether an "already stored" mark covers the row (offset_marks.go)
	kTopic         string // Kafka topic of the message (stampKafka only; the "already stored" marks are per topic and partition: offset_marks.go)
	kSeq           string // Kinesis sequence number (instead of kOff; see stampKinesis)
	kOff           int64
	kIdx           int
	kOK            bool
	noise          uint8
	noiseRule      int64
	noiseFP        string
	noiseKeepCount bool

	// rq: marker of a row reprocessed from the unrecognised-logs queue (unparsed_reprocess.go); read only from Vector's internal transport path.
	rq rqMark
}

type kafkaReader interface {
	FetchMessage(ctx context.Context) (kafka.Message, error)
	CommitMessages(ctx context.Context, msgs ...kafka.Message) error
	Close() error
}

type IngestionWorker struct {
	reader kafkaReader
	chConn driver.Conn
	// keepSourceReceivedAt: tests only; writes the value the event carries as received_at (in production the write time is written).
	keepSourceReceivedAt bool
	dbAlertRules         []DBAlertRule
	// filebeatEnabled: global Filebeat collection switch (filebeat_settings,
	// on by default). Refreshed from ClickHouse every 30 seconds; while off,
	// filebeat-db-logs messages are committed without being written.
	filebeatEnabled bool
	// If sourceOverride is set, this source is written to all rows this worker produces
	// (e.g. "eventhub:<name>"); if empty the decoded/defaultSource is used.
	sourceOverride   string
	healthy          atomic.Bool
	metaClient       metadata.InternalClient
	batchSendWrapper func(send func() error) error
	BatchSize        int
	MaxBufferSize    int
	FlushInterval    time.Duration
	// MaxBatchBytes: limit on the Kafka message bytes accumulated in a single ClickHouse batch (in addition to the count limit). If bytes are not looked at instead of the event count, memory grows
	// without bound for events with large SQL; default 32 MiB (changed with INGEST_BATCH_MAX_BYTES).
	MaxBatchBytes int
	// isolated: the isolated (attached to a temporary database) worker of Settings -> Benchmark. It does NOT apply production's ingest policy and DB_ALERT rules (so that synthetic events do not hit an
	// "ignore" rule and distort the measurement or raise alarms) and does not write a log line per batch.
	isolated bool
	// historical: historical import worker (CloudWatch Logs history, source = "backfill:..."; docs/CLOUDWATCH_HISTORY_IMPORT.md). Old events do not
	// change live state: the audit-record heartbeat (source silence) and the in-session identity-switch tracking do not see these rows; while disk protection is in "drop" mode
	// a historical row is NOT DROPPED, it is held back (history stays at the source, the cursor does not advance).
	historical bool
	// noise: noise management summarisation state (rules, minute counters, bucket positions); created on first use.
	noise *noiseState
	// additionalInfo: the event table has an additional_info column and INSERT writes it too. Checked from table metadata at startup and (while the column is missing) every five minutes
	// (refreshAdditionalInfoColumn). Off by default: if the column is missing or could not be checked the old INSERT is used, no event is rejected because of this.
	additionalInfo atomic.Bool
	aiCheckedAt    time.Time
	// offsetMarks: where the highest stored offset per partition is kept so that a batch that is stored but whose Kafka acknowledgement was lost is not stored a second
	// time (offset_marks.go). Only the main Kafka worker sets it; nil (tests, benchmark, the other sources) means the old at-least-once behaviour.
	offsetMarks offsetMarkStore
}

// emptyRecordDrop: built-in drop id of a syslog/TCP record that carried no text at all.
const emptyRecordDrop = "empty_record"

// vectorMarkedUnparsed reports that the message carries Vector's explicit "is_parsed":false flag (the absence of the flag counts as "parsed": non-Vector
// producers, old format). Vector's JSON encoder writes compactly; the same sequence cannot occur inside a text value (there the quotes are escaped as \").
func vectorMarkedUnparsed(b []byte) bool {
	return bytes.Contains(b, []byte(`"is_parsed":false`))
}

func isValidRawLog(r *RawLog) bool {
	if r == nil {
		return false
	}
	return r.DbUser != "" || r.SqlQuery != "" || r.Verb != "" || r.DbName != "" ||
		r.ClientIp != "" || r.ServerIp != "" || r.ServiceName != "" || r.ConstructId != ""
}

func (w *IngestionWorker) SetMetadataClient(client metadata.InternalClient) {
	w.metaClient = client
}

func NewIngestionWorker(brokers []string, topics []string, chConn driver.Conn) *IngestionWorker {
	// The cluster's Kafka wants SASL/SCRAM (KAFKA_SASL_*). If the credentials are wrong (e.g. the password file could not be read) the reader is
	// built without credentials and the broker rejects the connection; the error is visible in the log.
	dialer, derr := kafkaauth.Dialer(10 * time.Second)
	if derr != nil {
		log.Printf("[ingest] Kafka credentials: %v", derr)
		dialer = nil
	}
	r := kafka.NewReader(kafka.ReaderConfig{
		Dialer:      dialer,
		Brokers:     brokers,
		GroupID:     "qubesight-enrichment-group-v2",
		GroupTopics: topics,
		MinBytes:    1,
		MaxBytes:    10e6,
		MaxWait:     1 * time.Second,
		// If partitions are added to the topic later (cluster: to share load among workers) the group is rebalanced; otherwise the new partitions
		// are not consumed at all until a member leaves/joins.
		WatchPartitionChanges:  true,
		PartitionWatchInterval: 30 * time.Second,
		// The reader's own errors (cannot reach the group coordinator, rejoin, SASL/TLS): these were never logged before. Lab, 2.0.46:
		// while the brokers restarted one by one, node-2's worker dropped out of the group, did not rejoin for ~15 minutes, and there was no trace in the log.
		ErrorLogger: kafka.LoggerFunc(func(f string, a ...any) { log.Printf("[ingest] kafka: "+f, a...) }),
	})
	return &IngestionWorker{reader: r, chConn: chConn, dbAlertRules: make([]DBAlertRule, 0), filebeatEnabled: true, offsetMarks: newPGOffsetMarks(brokers, topics)}
}

func (w *IngestionWorker) IsHealthy() bool {
	return w.healthy.Load()
}

// defaultFlushInterval: INGEST_FLUSH_INTERVAL (Go duration, e.g. "5s"; at least 1 s) or 30 s. At a low event rate, events do not reach ClickHouse
// until a batch fills or this time passes (30 s is the worst-case delay for DB_ALERT and dashboards); shortening it means more small parts in ClickHouse.
func defaultFlushInterval() time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(os.Getenv("INGEST_FLUSH_INTERVAL"))); err == nil && d >= time.Second {
		return d
	}
	return 30 * time.Second
}

// defaultMaxBatchBytes: INGEST_BATCH_MAX_BYTES (en az 1 MiB) ya da 32 MiB.
func defaultMaxBatchBytes() int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("INGEST_BATCH_MAX_BYTES"))); err == nil && v >= 1<<20 {
		return v
	}
	return 32 << 20
}

func (w *IngestionWorker) Start(ctx context.Context) {
	log.Println("Starting Go Ingestion Worker (Batching & AST Parsing)...")
	w.healthy.Store(true)
	defer w.healthy.Store(false)
	w.refreshDbAlertPolicies(ctx)
	w.refreshFilebeatEnabled(ctx)
	w.refreshAdditionalInfoColumn(ctx, true)

	batchSize := w.BatchSize
	if batchSize <= 0 {
		batchSize = 5000
	}
	maxBufferSize := w.MaxBufferSize
	if maxBufferSize <= 0 {
		maxBufferSize = 10000
	}
	flushInterval := w.FlushInterval
	if flushInterval <= 0 {
		flushInterval = defaultFlushInterval()
	}

	maxBatchBytes := w.MaxBatchBytes
	if maxBatchBytes <= 0 {
		maxBatchBytes = defaultMaxBatchBytes()
	}
	batchBytes := 0 // Kafka message bytes waiting in the batch

	batch := make([]RawLog, 0, batchSize)
	msgs := make([]kafka.Message, 0, batchSize)
	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()
	flushFailed := false

	flush := func(flushCtx context.Context) error {
		if len(batch) == 0 {
			return nil
		}
		if err := w.flushBatch(flushCtx, batch, msgs); err != nil {
			flushFailed = true
			if !errors.Is(err, ErrStoragePaused) { // the hold writes its own sparse log
				log.Printf("[worker] flushBatch failed, retaining %d logs in buffer for retry: %v", len(batch), err)
			}
			return err
		}
		batch = batch[:0]
		msgs = msgs[:0]
		batchBytes = 0
		flushFailed = false
		return nil
	}

	defer func() {
		if len(batch) > 0 {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := flush(shutdownCtx); err != nil {
				log.Printf("[worker] shutdown flushBatch failed: %v (%d messages uncommitted)", err, len(batch))
			}
		}
	}()

	for {
		if ctx.Err() != nil {
			return
		}

		// Backpressure: If buffer reaches or exceeds maxBufferSize, pause fetching
		// and retry flushing until buffer clears or context is canceled.
		for len(batch) >= maxBufferSize || flushFailed {
			if drainBeforeFetch(ctx, flush) != nil {
				return
			}
			ticker.Reset(flushInterval)
		}

		ctxFetch, cancel := context.WithTimeout(ctx, 1*time.Second)
		m, err := w.reader.FetchMessage(ctxFetch)
		cancel()

		if err == nil {
			batchBytes += len(m.Value)
			before := len(batch)
			batch = w.appendDecoded(batch, m)
			stampKafka(batch[before:], m)
			msgs = append(msgs, m)
		} else if !errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			log.Printf("Kafka fetch error: %v", err)
			time.Sleep(1 * time.Second)
		}

		if ctx.Err() != nil {
			return
		}

		if len(batch) >= batchSize || batchBytes >= maxBatchBytes {
			flushCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			if err := flush(flushCtx); err == nil {
				ticker.Reset(flushInterval)
			}
			cancel()
		}

		select {
		case <-ticker.C:
			w.refreshDbAlertPolicies(ctx)
			w.refreshFilebeatEnabled(ctx)
			w.refreshAdditionalInfoColumn(ctx, false)
			if len(batch) > 0 {
				flushCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
				_ = flush(flushCtx)
				cancel()
			}
		default:
		}
	}
}

type DBAlertCondition struct {
	QueryCategory  string   `json:"query_category"`
	AffectedTables []string `json:"affected_tables"`
	DbUser         string   `json:"db_user"`
	ClientIp       string   `json:"client_ip"`
}

type DBAlertRule struct {
	Name      string
	Severity  string
	Condition DBAlertCondition
}

// sharedDBAlertRules: DB_ALERT rules loaded from ClickHouse. The Event Hub and Kinesis consumers build their own IngestionWorker instance
// (they have no kafka reader) and cannot reach the main worker's rule list; the rules are read from this shared snapshot, so
// system policies (DB_ALERT) behave the same on all integration lines.
var sharedDBAlertRules atomic.Pointer[[]DBAlertRule]

// activeDBAlertRules: the worker's own rules if it has any, otherwise the shared snapshot.
func (w *IngestionWorker) activeDBAlertRules() []DBAlertRule {
	if w.isolated {
		return nil
	}
	if len(w.dbAlertRules) > 0 {
		return w.dbAlertRules
	}
	if p := sharedDBAlertRules.Load(); p != nil {
		return *p
	}
	return nil
}

// loadDBAlertRules: reads DB_ALERT rules from the system policies (PostgreSQL).
func loadDBAlertRules(ctx context.Context, query cfgQuery) ([]DBAlertRule, error) {
	rows, err := query(ctx, "SELECT name, regex_pattern, severity FROM system_policies WHERE policy_type = 'DB_ALERT'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var newRules []DBAlertRule
	for rows.Next() {
		var name, regexPattern, severity string
		// An unreadable row or an interrupted stream returns an error: an incomplete rule set must not replace the previous one (the caller keeps the previous).
		if err := rows.Scan(&name, &regexPattern, &severity); err != nil {
			return nil, err
		}
		var cond DBAlertCondition
		if err := json.Unmarshal([]byte(regexPattern), &cond); err != nil {
			// A single broken rule does not stop the others; the skip should be visible.
			log.Printf("[db-alert] could not parse the condition of rule '%s', the rule was skipped: %v", name, err)
			continue
		}
		newRules = append(newRules, DBAlertRule{Name: name, Severity: severity, Condition: cond})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return newRules, nil
}

// refreshSharedDBAlertRules: refreshes the shared snapshot (for the Event Hub/Kinesis lines). If it cannot be read the previous value is kept.
func refreshSharedDBAlertRules(ctx context.Context, conn driver.Conn) {
	rules, err := loadDBAlertRules(ctx, pgConfigQuery)
	if err != nil {
		return
	}
	sharedDBAlertRules.Store(&rules)
}

// appendDecoded decodes a Kafka message into event(s) and appends them to the end of the batch: first the Filebeat envelope, then the Event Hub/Azure format, then Vector's RawLog; if none of
// these, an unparsed record is added that will go to quarantine. The main loop and Settings -> Benchmark use the SAME decode path (so that the benchmark measures the real cost).
// Exactly one msgs entry is born from each message; the caller appends it.
func (w *IngestionWorker) appendDecoded(batch []RawLog, m kafka.Message) []RawLog {
	// Writing every message to the log eats processing power and dumped SQL texts (which may be sensitive) into container logs; only errors are written.
	var raw RawLog
	// Vector's allow-list summary record (count per rejected source): not an event, it is added to the counter and acknowledged without being written.
	if !w.isolated && m.Topic == "raw-db-logs" {
		if st, ok := decodeSourceStat(m.Value); ok {
			recordRejectedSource(st)
			return append(batch, RawLog{Ignored: true, IsParsed: true, StreamOrTopic: m.Topic, LogSource: "kafka"})
		}
	}
	// External Filebeat clients write to filebeat-db-logs with the SHARED qs-filebeat identity (the same password on every monitored MongoDB/Couchbase server).
	// On this topic ONLY the Filebeat envelope is accepted: the envelope sets the product/server type/source labels itself (Mongo/Couchbase). A plain RawLog or
	// the Event Hub format is not decoded on this topic; otherwise someone holding that identity could forge events with any product (Guardium, Oracle...), server, user and SQL as if they were
	// Vector's record ("kafka:raw-db-logs"). A message that is not an envelope goes to quarantine as raw (it stays visible). The Filebeat
	// collection switch applies to EVERY message on this topic: while off, none is written.
	if m.Topic == filebeatKafkaTopic {
		fr, isBeat := tryDecodeFilebeat(m.Value)
		if !isBeat {
			fr = RawLog{
				RawPayload:       string(m.Value),
				IsParsed:         false,
				Error:            "filebeat-db-logs konusunda Filebeat zarfı olmayan ileti",
				LogSource:        "kafka",
				StreamOrTopic:    m.Topic,
				PartitionOrShard: strconv.Itoa(m.Partition),
				SequenceOrOffset: strconv.FormatInt(m.Offset, 10),
			}
		}
		fr.Ignored = fr.Ignored || !w.filebeatEnabled
		if w.sourceOverride != "" {
			fr.Source = w.sourceOverride
		}
		return append(batch, fr)
	}
	if fr, isBeat := tryDecodeFilebeat(m.Value); isBeat {
		fr.Ignored = fr.Ignored || !w.filebeatEnabled
		raw = fr
		if w.sourceOverride != "" {
			raw.Source = w.sourceOverride
		}
		return append(batch, raw)
	}
	if evs, ok := decodeEventHubPayload(m.Value); ok {
		// Event Hub payloads: JSON array or {"records":[...]} envelope
		for _, ev := range evs {
			if w.sourceOverride != "" {
				ev.Source = w.sourceOverride
			}
			batch = append(batch, ev)
		}
		return batch
	}
	jErr := json.Unmarshal(m.Value, &raw)
	if jErr == nil && !w.isolated && m.Topic == "raw-db-logs" {
		recordAcceptedPeer(&raw)
		if mk, ok := decodeRqMark(m.Value); ok {
			raw.rq = mk
		}
	}
	// Raw-text ignore rule (Pipeline -> Recording rules -> Raw text): Vector marks the line with the name of the matching rule, the worker does not write it and counts it
	// (previously Vector dropped the line silently; how many lines were dropped was not visible anywhere).
	if jErr == nil && raw.RawIgnoreRule != "" {
		if !w.isolated {
			countDrop(DropKindRaw, raw.RawIgnoreRule, 1)
		}
		return append(batch, RawLog{Ignored: true, IsParsed: true, StreamOrTopic: m.Topic, LogSource: "kafka", rq: raw.rq})
	}
	// If Vector could not recognise the line with any parser (built-in LEEF/JSON or a user parsing rule) it writes is_parsed=false. This flag used to be
	// ignored: because Vector also put default values on the unrecognised line (db_user "unknown", client_ip "127.0.0.1", product "Guardium"), isValidRawLog
	// counted every line as valid, and binary probes from port scanners, TLS handshakes, or test lines such as "<134>1 ... qs-tls-check" were written to the event
	// table as "Guardium / UNKNOWN" events; the unrecognised logs queue never filled. Now these lines go raw to quarantine
	// (unparsed_logs_queue) and appear under Pipeline -> Parsing rules -> Unrecognised logs, where a rule can be written from them.
	if jErr == nil && !raw.IsParsed && vectorMarkedUnparsed(m.Value) {
		// If there is no text sent (a probe that connects and closes without sending anything: port scan, TCP health check, empty frame) there is nothing to lose:
		// it is not an event, it is counted (built-in empty_record). A line is "empty" only if raw_payload is absent/blank in Vector's own record.
		if strings.TrimSpace(raw.RawPayload) == "" || isWrappedEmptyRecord(raw.RawPayload) {
			if !w.isolated {
				countDrop(DropKindBuiltin, emptyRecordDrop, 1)
			}
			return append(batch, RawLog{Ignored: true, IsParsed: true, StreamOrTopic: m.Topic, LogSource: "syslog", rq: raw.rq})
		}
		line := raw.RawPayload
		// rsyslog "message repeated N times: [ <original message> ]" (RepeatedMsgReduction): the original line is read with the built-in parsers and ONE event is written
		// (qs_repeated=N; N events are not forged). If the inner line is not recognised, the wrapper stays unrecognised as it is.
		origLine, repeated := line, 0
		if inner, n, ok := unwrapRsyslogRepeated(line); ok {
			line, repeated = inner, n
		}
		src := "syslog"
		if p := strings.TrimSpace(string(raw.Peer)); p != "" {
			src = "syslog:" + p
		}
		// PostgreSQL log on the own server (pgaudit, connection, error...): if no rule recognised it, it is parsed live with the parser on the CloudWatch path
		// (pgselfmanaged.go). The user's rule runs first in Vector; only lines the rule did not recognise arrive here.
		if pg, kind := parsePostgresSyslog(line, strings.TrimSpace(string(raw.Peer))); kind != pgServerUnknown {
			if kind == pgServerSkip {
				if !w.isolated {
					countDrop(DropKindBuiltin, "postgres_server_log", 1)
				}
				return append(batch, RawLog{Ignored: true, IsParsed: true, StreamOrTopic: m.Topic, LogSource: src, rq: raw.rq, hbAsset: pg.ServerHostname})
			}
			tagRepeated(&pg, repeated, origLine)
			pg.Peer, pg.Via = raw.Peer, raw.Via
			pg.SequenceOrOffset = syslogLineID(raw, m)
			pg.rq = raw.rq
			if w.sourceOverride != "" {
				pg.Source = w.sourceOverride
			}
			return append(batch, pg)
		}
		// SAP HANA audit record on the own server / RISE (hanaselfmanaged.go): a line that the rule did not recognise and that fits the ";"-delimited HANA layout.
		if hn, kind := parseHanaSyslog(line, strings.TrimSpace(string(raw.Peer))); kind == pgServerEvent {
			tagRepeated(&hn, repeated, origLine)
			hn.Peer, hn.Via = raw.Peer, raw.Via
			hn.SequenceOrOffset = syslogLineID(raw, m)
			hn.rq = raw.rq
			if w.sourceOverride != "" {
				hn.Source = w.sourceOverride
			}
			return append(batch, hn)
		}
		// MySQL family on the own server (MariaDB server_audit, Percona audit_log / audit_log_filter): mysqlselfmanaged.go. Tried after PostgreSQL.
		if my, kind := parseMySQLSyslog(line, strings.TrimSpace(string(raw.Peer))); kind != pgServerUnknown {
			if kind == pgServerSkip {
				if !w.isolated {
					countDrop(DropKindBuiltin, hbDropID(my, "mysql_server_log"), 1)
				}
				return append(batch, RawLog{Ignored: true, IsParsed: true, StreamOrTopic: m.Topic, LogSource: src, rq: raw.rq, hbAsset: my.ServerHostname})
			}
			tagRepeated(&my, repeated, origLine)
			my.Peer, my.Via = raw.Peer, raw.Via
			my.SequenceOrOffset = syslogLineID(raw, m)
			my.rq = raw.rq
			if w.sourceOverride != "" {
				my.Source = w.sourceOverride
			}
			return append(batch, my)
		}
		// Oracle unified audit syslog record on the own server (UNIFIED_AUDIT_SYSTEMLOG; oracleselfmanaged.go).
		if ora, kind := parseOracleSyslog(line, strings.TrimSpace(string(raw.Peer))); kind != oracleUnknown {
			if kind == oracleSkip {
				if !w.isolated {
					countDrop(DropKindBuiltin, oracleDropImplicit, 1)
				}
				return append(batch, RawLog{Ignored: true, IsParsed: true, StreamOrTopic: m.Topic, LogSource: src, rq: raw.rq})
			}
			tagRepeated(&ora, repeated, origLine)
			ora.Peer, ora.Via = raw.Peer, raw.Via
			ora.SequenceOrOffset = syslogLineID(raw, m)
			ora.rq = raw.rq
			if w.sourceOverride != "" {
				ora.Source = w.sourceOverride
			}
			return append(batch, ora)
		}
		// Operating system / agent noise (sshd, systemd, cron...): only a well-formed syslog line from the explicit program list and only if NO database parser
		// recognised it (the parsers run first; the user's rule runs even earlier in Vector). List: hostsystemlog.go.
		if isHostSystemLog(origLine) {
			if !w.isolated {
				countDrop(DropKindBuiltin, hostSystemLogDrop, 1)
			}
			return append(batch, RawLog{Ignored: true, IsParsed: true, StreamOrTopic: m.Topic, LogSource: src, rq: raw.rq})
		}
		q := RawLog{
			RawPayload:       origLine,
			IsParsed:         false,
			Error:            "Vector: hiçbir ayrıştırıcı (yerleşik LEEF/JSON ya da ayrıştırma kuralı) satırı tanımadı",
			LogSource:        src,
			StreamOrTopic:    m.Topic,
			PartitionOrShard: strconv.Itoa(m.Partition),
			SequenceOrOffset: strconv.FormatInt(m.Offset, 10),
			rq:               raw.rq,
		}
		if w.sourceOverride != "" {
			q.Source = w.sourceOverride
		}
		return append(batch, q)
	}
	if jErr == nil && isValidRawLog(&raw) {
		raw.IsParsed = true
		if w.sourceOverride != "" {
			raw.Source = w.sourceOverride
		}
		return append(batch, raw)
	} else {
		errMsg := "JSON unmarshal error or empty activity fields"
		if jErr != nil {
			errMsg = fmt.Sprintf("JSON unmarshal error: %v", jErr)
		}
		log.Printf("Failed to decode log, queuing for quarantine: %s", errMsg)
		rq := raw.rq
		raw = RawLog{
			rq:               rq,
			RawPayload:       string(m.Value),
			IsParsed:         false,
			Error:            errMsg,
			LogSource:        "kafka",
			StreamOrTopic:    m.Topic,
			PartitionOrShard: strconv.Itoa(m.Partition),
			SequenceOrOffset: strconv.FormatInt(m.Offset, 10),
		}
		if w.sourceOverride != "" {
			raw.Source = w.sourceOverride
		}
		return append(batch, raw)
	}
}

func (w *IngestionWorker) refreshDbAlertPolicies(ctx context.Context) {
	newRules, err := loadDBAlertRules(ctx, pgConfigQuery)
	if err != nil {
		log.Printf("Failed to refresh DB Alert policies: %v", err)
		return
	}
	w.dbAlertRules = newRules
	sharedDBAlertRules.Store(&newRules)
	log.Printf("Refreshed %d DB_ALERT policies", len(newRules))
}

// refreshFilebeatEnabled: reads the global Filebeat switch from the PostgreSQL general settings (on if there is no record). If it cannot be read the previous value
// is kept.
func (w *IngestionWorker) refreshFilebeatEnabled(ctx context.Context) {
	dbx := ConfigDB()
	if dbx == nil {
		return
	}
	if on, err := metadata.FilebeatEnabled(ctx, dbx); err == nil {
		w.filebeatEnabled = on
	}
}

// categorizeRawLog determines the category of an event for which the source gave no category. Guardium correlation alerts (request_type GUARDIUM_ALERT) carry no SQL: they become "ALERT" and
// never enter the SQL parser (previously empty text would produce an "[AST PARSE ERROR]" note). The request type is trusted only when the SQL is EMPTY: an event carrying SQL cannot be
// counted as an alert by its request type and bypass parsing (table/command rules).
func categorizeRawLog(raw RawLog) (category string, tables []string, columns []string, parserErr error) {
	if raw.RequestType == "GUARDIUM_ALERT" && strings.TrimSpace(raw.SqlQuery) == "" {
		return "ALERT", make([]string, 0), make([]string, 0), nil
	}
	return ParseQuery(raw.SqlQuery, raw.ServerType)
}

// ParseQuery extracts the query_category value and the affected tables/columns of the SQL/command text. The type in order: Couchbase REST call
// (__CB ...) -> ADMIN; MongoDB command; the type from the SQL parser (AST) (SELECT/UNION -> DQL_SELECT, INSERT/UPDATE/DELETE -> DML_MODIFY, DDL);
// if the parser errors or its type is none of these (SET, BEGIN, SHOW, USE, CREATE DATABASE...) the start of the text is classified from the SAME table as at read time
// (internal/cmdclass): TCL, SESSION, PROC, ADMIN, EXEC, DCL... UNKNOWN is only for empty or unrecognised (garbage) text.
func ParseQuery(sql string, serverType string) (category string, tables []string, columns []string, parserErr error) {
	category = "UNKNOWN"
	tables = make([]string, 0)
	columns = make([]string, 0)
	serverType = strings.ToUpper(serverType)
	// Empty text is nothing to parse (an event without a command): it stays UNKNOWN without producing an error note.
	if strings.TrimSpace(sql) == "" {
		return
	}

	// Couchbase REST calls in Guardium look like "__CB GET /pools/default/buckets/x..." (two underscores; "_CB GET" used to be searched for and
	// none matched). These are management/monitoring calls (ADMIN at read time); the bucket name is written to the table.
	if serverType == "COUCHBASE" || strings.HasPrefix(strings.TrimSpace(sql), "_CB") || strings.HasPrefix(strings.TrimSpace(sql), "__CB") {
		if u := strings.ToUpper(strings.TrimLeft(strings.TrimSpace(sql), "_")); strings.HasPrefix(u, "CB ") || u == "CB" {
			category = "ADMIN"
			parts := strings.Split(sql, "/")
			if len(parts) > 4 && parts[3] == "buckets" {
				tables = append(tables, strings.Split(parts[4], "?")[0])
			}
			return
		}
	}

	// MongoDB: shell/command syntax is not SQL (db.users.find({...}), admin.$cmd.hello({...})); the command name and collection are read from the text.
	if cat, tbl, ok := classifyMongoCommand(sql, serverType); ok {
		return cat, tbl, columns, nil
	}

	// Priority chunks ("select bucket", "alter session", "alter system") come before the parser's type: the MySQL grammar takes "select bucket"
	// for a SELECT.
	if c := cmdclass.OverrideClass(stripSQLComments(sql)); c != "" {
		return cmdclass.WorkerCategory(c), tables, columns, nil
	}

	stmt, err := sqlparser.Parse(sql)
	if err != nil {
		parserErr = err
		// The parser has a MySQL grammar; T-SQL (TOP, [bracketed].[name], WITH (NOLOCK)...) and other dialects error. Because sensitive object
		// alarms rely on the table name, table names are also extracted with a regular expression from text that cannot be parsed.
		tables = fallbackTables(sql)
		category = keywordCategory(sql)
		if serverType == "COUCHBASE" {
			parserErr = nil // N1QL/KV text does not fit the MySQL grammar: even if not recognised it does not produce a parse error note (old behaviour)
		}
		return
	}

	// Tables are collected from the whole statement: including JOINs, subqueries (WHERE ... IN (SELECT ...), derived tables), the INSERT ... SELECT source and UNION arms.
	// Previously only the top-level FROM list was looked at: `FROM orders o JOIN salary s ...` returned no table, and a DB_ALERT rule for "salary" could be bypassed with a JOIN.
	switch stmt := stmt.(type) {
	case *sqlparser.Select:
		category = "DQL_SELECT"
		for _, expr := range stmt.SelectExprs {
			if _, ok := expr.(*sqlparser.StarExpr); ok {
				columns = append(columns, "*")
			}
		}
		tables = astTables(stmt)
	case *sqlparser.Union:
		category = "DQL_SELECT"
		tables = astTables(stmt)
	case *sqlparser.Insert:
		category = "DML_MODIFY"
		tables = astTables(stmt)
	case *sqlparser.Update:
		category = "DML_MODIFY"
		tables = astTables(stmt)
	case *sqlparser.Delete:
		category = "DML_MODIFY"
		tables = astTables(stmt)
	case *sqlparser.DDL:
		category = "DDL"
		// With dialect-specific column types (Oracle NUMBER(10), VARCHAR2...) the parser may skip the DDL body and leave the table name empty: then the
		// table name is read from the text (Guardium .135: "create table Feriye (CID number(10) ...)" was left without a table).
		if name := sqlparser.String(stmt.Table); strings.TrimSpace(name) != "" {
			tables = append(tables, name)
		} else {
			tables = fallbackTables(sql)
		}
	default:
		// Set, Begin, Commit, Rollback, Show, Use, DBDDL, OtherRead, OtherAdmin...: the type comes from the start of the text.
		category = keywordCategory(sql)
	}
	return
}

// keywordCategory converts the start of the text (comments removed) to a query_category value with the read-time classification table (internal/cmdclass);
// a statement consisting of a single bare name is a procedure call (EXEC). UNKNOWN if not recognised.
func keywordCategory(sql string) string {
	if c := cmdclass.WorkerCategory(cmdclass.SQLOpClass(stripSQLComments(sql))); c != "" {
		return c
	}
	return "UNKNOWN"
}

// astTables returns the real table names in the statement tree (not derived table/subquery text) in first-seen order without repeats; INSERT's target table comes first.
func astTables(stmt sqlparser.SQLNode) []string {
	tables := make([]string, 0)
	seen := map[string]bool{}
	add := func(n sqlparser.SQLNode) {
		name := sqlparser.String(n)
		if key := strings.ToLower(name); name != "" && !seen[key] {
			seen[key] = true
			tables = append(tables, name)
		}
	}
	if ins, ok := stmt.(*sqlparser.Insert); ok {
		add(ins.Table)
	}
	_ = sqlparser.Walk(func(node sqlparser.SQLNode) (bool, error) {
		if aliased, ok := node.(*sqlparser.AliasedTableExpr); ok {
			if tn, ok := aliased.Expr.(sqlparser.TableName); ok {
				add(tn)
			}
		}
		return true, nil
	}, stmt)
	return tables
}

// parseSourceTypeAndID extracts the canonical source type and the source ID from the raw source.
func parseSourceTypeAndID(sourceOverride, logSource string) (sourceType, sourceID string) {
	src := strings.ToLower(strings.TrimSpace(sourceOverride))
	if src == "" {
		src = strings.ToLower(strings.TrimSpace(logSource))
	}

	parts := strings.SplitN(src, ":", 2)
	prefix := parts[0]
	if len(parts) == 2 {
		sourceID = parts[1]
	} else {
		sourceID = logSource
	}

	switch prefix {
	case "kinesis", "cloudwatch":
		// cloudwatch:<name> = CloudWatch Logs direct read; the canonical type stays that of the AWS ingest path (kinesis) (5 canonical types).
		sourceType = metadata.SourceTypeKinesis
	case "eventhub":
		sourceType = metadata.SourceTypeEventHub
	case "filebeat":
		sourceType = metadata.SourceTypeFilebeat
	case "guardium_snmp", "snmp", "leef":
		sourceType = metadata.SourceTypeGuardiumSNMP
	case "guardium_restore", "restore":
		sourceType = metadata.SourceTypeGuardiumRestore
	default:
		if strings.Contains(src, "filebeat") {
			sourceType = metadata.SourceTypeFilebeat
		} else if strings.Contains(src, "kinesis") {
			sourceType = metadata.SourceTypeKinesis
		} else if strings.Contains(src, "eventhub") {
			sourceType = metadata.SourceTypeEventHub
		} else if strings.Contains(src, "restore") {
			sourceType = metadata.SourceTypeGuardiumRestore
		} else {
			sourceType = metadata.SourceTypeGuardiumSNMP
		}
	}
	return sourceType, sourceID
}

// parseEventTimestamp parses the sql_timestamp or time field of the raw log as UTC.
// A missing or invalid timestamp is definitely not covered with time.Now(), an explicit error is returned.
func parseEventTimestamp(raw *RawLog) (time.Time, error) {
	tsStr := strings.TrimSpace(raw.SqlTimestamp)
	if tsStr == "" {
		tsStr = strings.TrimSpace(raw.Time)
	}
	if tsStr == "" {
		return time.Time{}, errors.New("olay zamanı (sql_timestamp/time) eksik veya boş")
	}

	formats := []string{
		"2006-01-02 15:04:05.000",
		"2006-01-02 15:04:05",
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.000Z07:00",
		"2006-01-02 15:04:05.999999",
	}
	for _, layout := range formats {
		if t, err := time.Parse(layout, tsStr); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("geçersiz olay zamanı formatı: '%s'", tsStr)
}

// ParseEventTimeString tries the formats the worker accepts for the event time (preview of Pipeline -> New rule wizard: if the mapped time field
// is in a format the worker cannot read, the row falls into quarantine; the preview shows this before saving).
func ParseEventTimeString(s string) (time.Time, error) {
	return parseEventTimestamp(&RawLog{SqlTimestamp: s})
}

// RawLogToEnvelope converts a raw log record into the CanonicalEventEnvelope format and calls EnsureEventID.
// Real source coordinates (Kinesis shard/sequence, EventHub partition/offset) take precedence.
// On an invalid or missing event time there is NO time.Now() fallback, an error is returned.
func RawLogToEnvelope(raw *RawLog) (metadata.CanonicalEventEnvelope, error) {
	srcType, srcID := parseSourceTypeAndID(raw.Source, raw.LogSource)
	if raw.IntegrationID != "" {
		srcID = raw.IntegrationID
	}

	sqlTimestamp, err := parseEventTimestamp(raw)
	if err != nil {
		return metadata.CanonicalEventEnvelope{}, err
	}

	var receivedAt time.Time
	if t, err := time.Parse("2006-01-02T15:04:05.000Z", raw.ReceivedAt); err == nil {
		receivedAt = t.UTC()
	} else if t, err := time.Parse(time.RFC3339Nano, raw.ReceivedAt); err == nil {
		receivedAt = t.UTC()
	} else if t, err := time.Parse(time.RFC3339, raw.ReceivedAt); err == nil {
		receivedAt = t.UTC()
	} else {
		receivedAt = time.Now().UTC()
	}

	clientPort, _ := strconv.Atoi(raw.ClientPort)
	serverPort, _ := strconv.Atoi(raw.ServerPort)
	recordsAffected, _ := strconv.ParseUint(raw.RecordsAffected, 10, 64)

	rawRef := ""
	if raw.RawPayload != "" {
		h := sha256.Sum256([]byte(raw.RawPayload))
		rawRef = hex.EncodeToString(h[:])
	}

	assetID := raw.ConstructId
	if assetID == "" && raw.DbName != "" {
		assetID = "ast-" + raw.DbName
	}

	streamOrTopic := raw.StreamOrTopic
	partitionOrShard := raw.PartitionOrShard
	sourceRecordID := raw.SequenceOrOffset
	if raw.RecordEventIndex > 0 && sourceRecordID != "" {
		sourceRecordID = fmt.Sprintf("%s#%d", sourceRecordID, raw.RecordEventIndex)
	}

	// Guardium / Syslog fallback
	if streamOrTopic == "" {
		streamOrTopic = raw.SubjectTag
	}
	if partitionOrShard == "" {
		partitionOrShard = raw.ProcessId
	}
	if sourceRecordID == "" {
		sourceRecordID = raw.ViolationId
	}
	if raw.rq.ok() {
		// Row reprocessed from the queue: the event ID derives from the queue ID (same on resend, different for separate rows; unparsed_reprocess.go).
		sourceRecordID = "rq:" + raw.rq.ID
	}
	if raw.maskSalt != "" {
		sourceRecordID += "#m" + raw.maskSalt
	}
	// SEC-05 #10: in syslog all 14 identity fields come from the line content; any sender that passed the allow list could overwrite another
	// source's real event by writing the same fields (in ReplacingMergeTree the later one wins). For a line from the network the connection's
	// remote end (the .host of the Vector socket source; it cannot change content) takes part in the identity: only a line sent from the same
	// address can produce the same identity. The internal transport (SNMP listener, reprocessing) and the Filebeat/cloud paths do not change.
	if v := string(raw.Via); (v == "socket" || v == "tls") && raw.Peer != "" && !raw.rq.ok() {
		sourceRecordID += "#p" + string(raw.Peer)
	}

	env := metadata.CanonicalEventEnvelope{
		SourceType:       srcType,
		SourceID:         srcID,
		AssetID:          assetID,
		SourceRecordID:   sourceRecordID,
		StreamOrTopic:    streamOrTopic,
		PartitionOrShard: partitionOrShard,
		ParserVersion:    metadata.CurrentParserVersion,
		Timestamp:        sqlTimestamp,
		ReceivedAt:       receivedAt,
		DBUser:           raw.DbUser,
		ClientIP:         raw.ClientIp,
		ClientPort:       clientPort,
		ClientHostname:   raw.ClientHostname,
		ServerIP:         raw.ServerIp,
		ServerPort:       serverPort,
		ServerHostname:   raw.ServerHostname,
		ServiceName:      raw.ServiceName,
		DBName:           raw.DbName,
		Action:           raw.Verb,
		SQLQuery:         raw.SqlQuery,
		RowsAffected:     recordsAffected,
		ErrorCode:        raw.Error,
		SessionID:        raw.SessionId,
		RawPayloadRef:    rawRef,
	}
	if raw.IDScope != "" {
		// The identity scope is independent of the integration; the SourceID column is still the integration ID.
		env.SourceID = raw.IDScope
		env.SignatureHash = env.ComputeSignatureHash()
		env.SourceID = srcID
	}
	env.EnsureEventID()
	return env, nil
}

// RawLogToLegacyEnvelope: envelope with the identity format from before IDScope was introduced (<= 2.0.128). In the overlap window after the update
// the CloudWatch reader checks this too, so as not to rewrite events written with the old identity.
func RawLogToLegacyEnvelope(raw *RawLog) (metadata.CanonicalEventEnvelope, error) {
	c := *raw
	c.IDScope = ""
	return RawLogToEnvelope(&c)
}

// activityInsertColumns, the columns written to the event table (additional_info is appended at the end if present; the order is the same as the b.Append arguments).
const activityInsertColumns = `log_id, received_at, log_source, query_category, affected_tables, affected_columns, risk_score, sql_hash,
		 sql_timestamp, rule_id, rule_description, severity, violation_id,
		 client_ip, analyzed_client_ip, client_port, client_hostname, server_ip, sender_ip, server_port, server_hostname, server_type, service_name, app_user_name, source_program, program, process_id,
		 db_user, current_db_user, os_user, end_user, cics_user, db_name, db_protocol, db_protocol_version, network_protocol,
		 session_id, session_start, session_start_mills, request_type, sql_query, sql_no_value, verb, construct_id,
		 classification, category, objects, object_type, records_affected, response_length, returned_data_count,
		 succeeded, error, compressed_uid_chain, uid_chain, app_event_type, event_date, event_value_num, event_value_str,
		 authorization_code, bind_var_val, client_acctng, client_applname, client_wrkstn, ims_part_area, unit_of_work, subject_tag,
		 vendor, product, version, raw_payload, signature_hash, source, response_time, session_end`

func (w *IngestionWorker) flushBatch(ctx context.Context, batch []RawLog, msgs []kafka.Message) error {
	if len(batch) == 0 {
		return nil
	}
	// Rows of messages that an earlier delivery already stored (its Kafka acknowledgement was lost: rebalance, restart) are not stored again, only acknowledged. The
	// partition locks are held until the marks of this batch are written (offset_marks.go).
	g, err := w.beginWriteGuard(ctx, msgs)
	if err != nil {
		return err
	}
	if g != nil {
		defer g.release()
		n := g.split(batch)
		if g.skipped > 0 {
			// the earlier delivery may have stored these rows and died before it deleted their queue rows (reprocessed lines): delete them now, it is idempotent
			if err := w.deleteReprocessed(ctx, batch[n:]); err != nil {
				log.Printf("[unparsed] %v", err)
				return err
			}
		}
		if n == 0 {
			g.advance(ctx)
			if err := w.commitAfterWrite(ctx, msgs); err != nil {
				log.Printf("Failed to commit messages to Kafka: %v", err)
				return err
			}
			w.noiseCommitted(msgs)
			return nil
		}
		batch = batch[:n]
	}
	return w.flushRows(ctx, batch, msgs, g)
}

// flushRows stores the rows of a batch and acknowledges its messages. g (may be nil) holds the partition locks and the marks to write between the two.
func (w *IngestionWorker) flushRows(ctx context.Context, batch []RawLog, msgs []kafka.Message, g *writeGuard) error {

	// Audit-record heartbeat: the last record time of self-managed sources (event or dropped server record; auditheartbeat.go).
	// Historical import rows do not count as liveness (a silent source must not look alive) and are not applied to the session state (an old identity switch must not
	// change the live session's active user): sessSeen is marked beforehand, observeSession skips them.
	if w.historical {
		for i := range batch {
			batch[i].sessSeen = true
		}
	} else {
		// Login heartbeat records (QubeSight's own failed login) are marked first: noted in Login, not entered in Last (login_heartbeat.go).
		markLoginHeartbeats(batch)
		hbObserveBatch(batch)
	}
	// Ingest policy: events from all integrations pass through this single point.
	// If the first matching rule says IGNORE the row is not written; if it says LOG or if no rule matches it is written.
	// IMPORTANT (P0 fix): the offsets of IGNORE messages are NOT committed early here.
	// If an early commit is made before the records to be kept in the same batch are durably written, then on a ClickHouse write error
	// earlier records in that partition could be skipped. Therefore IGNORE messages too are committed together
	// after the whole batch has been durably written.
	// succeeded is converted to a single rule (TRUE/FALSE): the Guardium live path and Filebeat wrote "1"/"0" (succeeded_norm.go).
	normalizeBatchSucceeded(batch)
	// Statement measurements (duration lines, slow operation logs) are separated and written before entering the event stream (a single hook; stmt_metrics.go).
	if err := w.flushMetrics(ctx, batch); err != nil {
		log.Printf("[slowlog] could not write the statement metrics: %v", err)
		return err
	}
	var keptIndices []int
	if !w.isolated {
		// Built-in rules (off by default; if on, a matching event is not written, it is counted). Before the user policy.
		applyBuiltinIngestRules(batch)
	}
	// In-session identity switch: the active user (current_db_user) and the state for session-conditional recording (sessionswitch.go). When there is a policy it is processed
	// row by row, right before the rule.
	sessNow := time.Now().UTC()
	if snap := ingestPolicyPtr.Load(); !w.isolated && snap != nil && len(snap.Rules) > 0 {
		// A row that a built-in rule or an earlier attempt ignored is not re-evaluated (so the counters are not incremented twice). The IGNORE decision is recorded on the row:
		// if the ClickHouse write fails and the same batch is retried, the same event is not counted a second time. The decision for a row to be written (write directly,
		// mask) also stays on the row: the mask is not applied a second time and the event ID does not change.
		policyDrops := map[string]int64{}
		for i := range batch {
			if batch[i].Ignored {
				continue
			}
			observeSession(&batch[i], sessNow)
			if batch[i].policyDone {
				keptIndices = append(keptIndices, i)
				continue
			}
			act, _, label := evaluateIngest(&batch[i])
			batch[i].policyDone = true
			if act == ActionIgnore {
				batch[i].Ignored = true
				policyDrops[label]++
				continue
			}
			batch[i].direct = act == ActionDirect
			keptIndices = append(keptIndices, i)
		}
		for label, n := range policyDrops {
			countDrop(DropKindPolicy, label, n)
		}
		{
			// New identity switches are written immediately: if the partition moves to another worker or the worker restarts, the session condition is not lost (an error does not stop the event).
			pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			persistSessionSwitches(pctx, ConfigDB())
			cancel()
		}
		if len(keptIndices) == 0 {
			log.Printf("[ingest-policy] %d events ignored by the policy (all)", len(batch))
			if err := w.deleteReprocessed(ctx, batch); err != nil {
				return err
			}
			g.release()
			if w.reader != nil && len(msgs) > 0 {
				if err := w.reader.CommitMessages(ctx, msgs...); err != nil {
					log.Printf("Failed to commit ignored messages: %v", err)
					return err
				}
			}
			return nil
		}
	} else {
		if !w.isolated {
			observeSessions(batch, sessNow)
			pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			persistSessionSwitches(pctx, ConfigDB())
			cancel()
		}
		for i := range batch {
			if !batch[i].Ignored {
				keptIndices = append(keptIndices, i)
			}
		}
	}

	// An explicit column list instead of positional insert: in the distributed table, columns added later with ALTERs
	// (response_time, client_mac...) break the order.
	// The signature_hash and deterministic event_id produced through CanonicalEventEnvelope are recorded.
	const defaultSource = "kafka:raw-db-logs"

	// Disk protection (Settings -> Data Lifecycle). Isolated workers such as the benchmark are not affected.
	//   hold: nothing is written and the position is not advanced; the batch stays with the caller, events wait at the source (lossless).
	//   drop: if the customer chose it knowingly, events are counted per DB user and the position is advanced.
	if !w.isolated && RestoreHold() {
		g.release()
		return restorePauseFlush(ctx)
	}
	hold := lifecycle.HoldNone
	if !w.isolated {
		hold = LifecycleHold()
	}
	if hold == lifecycle.HoldPause || hold == lifecycle.HoldDrop && w.historical {
		g.release()
		return pauseFlush(ctx)
	}
	if hold == lifecycle.HoldDrop {
		g.release()
		w.dropBatch(ctx, batch, keptIndices, defaultSource)
		if w.reader != nil && len(msgs) > 0 {
			if err := w.reader.CommitMessages(ctx, msgs...); err != nil {
				log.Printf("Failed to commit dropped messages: %v", err)
				return err
			}
		}
		return nil
	}

	// received_at = the moment of WRITING to ClickHouse. Vector writes the moment it received the event, but a batch can wait up to INGEST_FLUSH_INTERVAL (default 30 s; longer
	// with Kafka lag under load). The live alarm engine and dashboard summaries use a cursor on received_at that advances with a short safety margin;
	// if a row is written after the cursor has passed, no rule would see it (lab, November 2026: 15 s delay, 5 s margin ->
	// an UPDATE on a sensitive table raised no alarm). The write time is taken once at the start of the batch; since the event signature does not include received_at it does not change.
	writeAt := time.Now().UTC()

	// If the additional_info column exists (checked at startup) INSERT writes it too; if not it continues with the old column set (no event is rejected because of this).
	withAdditionalInfo := w.additionalInfo.Load()
	// Noise management (Summarize): nil if there is no active rule (fast path). While a rule exists the event_count column is also written (the summary row carries the number of events folded into it).
	plan, perr := w.noisePrepare(ctx, batch, keptIndices, withAdditionalInfo)
	if perr != nil {
		log.Printf("[noise] %v", perr)
		return perr
	}
	withEventCount := plan != nil && plan.active
	insertColumns := activityInsertColumns
	if withAdditionalInfo {
		insertColumns += ", additional_info"
	}
	if withEventCount {
		insertColumns += ", event_count"
	}
	b, err := w.chConn.PrepareBatch(ctx, "INSERT INTO global_db_activity_logs\n("+insertColumns+")")
	if err != nil {
		if withAdditionalInfo && strings.Contains(err.Error(), "additional_info") {
			w.disableAdditionalInfo(err) // the column is gone now (removed/another database): this batch is written with the old INSERT on the next attempt
		}
		log.Printf("Failed to prepare batch: %v", err)
		return err
	}
	defer func() {
		if b != nil {
			b.Abort()
		}
	}()

	hasKeptRows := false
	for _, idx := range keptIndices {
		raw := &batch[idx]
		if raw.noise == noiseSkip {
			continue // was already folded into a summary row in the earlier delivery
		}

		// 1) If the record's timestamp is invalid or cannot be parsed, time.Now() is not
		// silently assigned; it is marked as an explicit parse error and routed to quarantine.
		if raw.IsParsed {
			if _, tsErr := parseEventTimestamp(raw); tsErr != nil {
				raw.IsParsed = false
				raw.Error = "geçersiz veya eksik olay zamanı: " + tsErr.Error()
			}
		}

		if !raw.IsParsed {
			if raw.quarantined {
				continue
			}
			srcType, srcID := parseSourceTypeAndID(raw.Source, raw.LogSource)
			if raw.IntegrationID != "" {
				srcID = raw.IntegrationID
			}
			errDetail := raw.Error
			if errDetail == "" {
				errDetail = "Ayrıştırma (parse) hatası: sözdizimi desteklenmiyor veya eksik alanlar"
			}
			payload := raw.RawPayload
			if payload == "" {
				if bJSON, errM := json.Marshal(raw); errM == nil {
					payload = string(bJSON)
				}
			}
			q := metadata.NewQuarantinedEvent(srcType, srcID, payload, errDetail)
			raw.RawPayloadRef = q.RawHash

			if w.metaClient != nil {
				if qErr := w.metaClient.SaveQuarantine(ctx, q); qErr != nil {
					log.Printf("[worker] metadata quarantine record error: %v", qErr)
					return fmt.Errorf("metadata karantina kaydı başarısız: %w", qErr)
				}
			}

			qTime, qSrc := quarantineTimeAndSource(raw)
			if chErr := w.chConn.Exec(ctx, "INSERT INTO unparsed_logs_queue (log_id, event_time, source, raw_payload) VALUES (?, fromUnixTimestamp64Milli(?), ?, ?)", unparsedLogID(raw, payload, q.ID), qTime.UnixMilli(), qSrc, truncateStr(payload, 2000)); chErr != nil {
				log.Printf("[worker] unparsed_logs_queue insert error: %v", chErr)
				return fmt.Errorf("unparsed_logs_queue insert başarısız: %w", chErr)
			}
			raw.quarantined = true
			continue
		}

		envelope, envErr := RawLogToEnvelope(raw)
		if envErr != nil {
			if raw.quarantined {
				continue
			}
			srcType, srcID := parseSourceTypeAndID(raw.Source, raw.LogSource)
			if raw.IntegrationID != "" {
				srcID = raw.IntegrationID
			}
			payload := raw.RawPayload
			if payload == "" {
				if bJSON, errM := json.Marshal(raw); errM == nil {
					payload = string(bJSON)
				}
			}
			q := metadata.NewQuarantinedEvent(srcType, srcID, payload, envErr.Error())
			if w.metaClient != nil {
				if qErr := w.metaClient.SaveQuarantine(ctx, q); qErr != nil {
					return fmt.Errorf("metadata karantina kaydı başarısız: %w", qErr)
				}
			}
			qTime, qSrc := quarantineTimeAndSource(raw)
			if chErr := w.chConn.Exec(ctx, "INSERT INTO unparsed_logs_queue (log_id, event_time, source, raw_payload) VALUES (?, fromUnixTimestamp64Milli(?), ?, ?)", unparsedLogID(raw, payload, q.ID), qTime.UnixMilli(), qSrc, truncateStr(payload, 2000)); chErr != nil {
				return fmt.Errorf("unparsed_logs_queue insert başarısız: %w", chErr)
			}
			raw.quarantined = true
			continue
		}

		raw.Signature = envelope.SignatureHash
		raw.RawPayloadRef = envelope.RawPayloadRef

		hash := sha256.Sum256([]byte(raw.SqlQuery))
		sqlHash := hex.EncodeToString(hash[:])

		receivedAt := writeAt
		if w.keepSourceReceivedAt {
			receivedAt = envelope.ReceivedAt // tests only: scenarios that supply the time themselves
		}
		sqlTimestamp := envelope.Timestamp

		queryCategory := raw.QueryCategory
		affectedTables := raw.AffectedTables
		affectedColumns := make([]string, 0)
		var parserErr error
		if queryCategory == "" {
			if raw.direct {
				// "Write directly" rule: no SQL parsing (AST) is done; the type comes from Vector's hint (or from the cheap MongoDB command classification), tables/columns are not extracted.
				queryCategory, affectedTables = directCategory(raw), make([]string, 0)
			} else {
				queryCategory, affectedTables, affectedColumns, parserErr = categorizeRawLog(*raw)
			}
		}

		origErr := raw.Error // the error (reported by the source) from before the AST note was added
		if parserErr != nil && queryCategory == "UNKNOWN" {
			astErrMsg := "[AST PARSE ERROR] " + parserErr.Error()
			if raw.Error != "" {
				raw.Error = astErrMsg + " | " + raw.Error
			} else {
				raw.Error = astErrMsg
			}
		}

		// Evaluate DB_ALERT Rules (Layer 2). DB_ALERT rules are not applied to events in the scope of a "write directly" rule (risk 0).
		riskScore := uint8(0)
		alertRules := w.activeDBAlertRules()
		if raw.direct {
			alertRules = nil
		}
		for _, rule := range alertRules {
			matched := true
			if rule.Condition.QueryCategory != "" && rule.Condition.QueryCategory != queryCategory {
				matched = false
			}
			if rule.Condition.DbUser != "" && !strings.EqualFold(rule.Condition.DbUser, raw.DbUser) {
				matched = false
			}
			if rule.Condition.ClientIp != "" && rule.Condition.ClientIp != raw.ClientIp {
				matched = false
			}
			if len(rule.Condition.AffectedTables) > 0 {
				tableMatched := false
				for _, affected := range affectedTables {
					for _, condTable := range rule.Condition.AffectedTables {
						if tableConditionMatches(condTable, affected) {
							tableMatched = true
							break
						}
					}
				}
				if !tableMatched {
					matched = false
				}
			}

			isEmptyRule := rule.Condition.QueryCategory == "" && rule.Condition.DbUser == "" && rule.Condition.ClientIp == "" && len(rule.Condition.AffectedTables) == 0

			if matched && !isEmptyRule {
				if !w.historical { // in a historical import the match is recorded on the row but no alert row is written for every old event
					log.Printf("[ALERT] DB SECURITY ALERT TRIGGERED: Rule '%s' matched for log %s", rule.Name, raw.LogSource)
				}
				raw.Severity = "CRITICAL"
				riskScore = 100
				break
			}
		}

		source := raw.Source
		if source == "" {
			source = defaultSource
		}

		// Non-Guardium sources (Event Hub, Kinesis, Filebeat) do not always fill the request type and object field; yet dashboards and
		// alarm rules rely on them. If there is SQL/command text the request type is DB_SQL; if the object field is empty the parsed tables are used.
		requestType := raw.RequestType
		if requestType == "" && strings.TrimSpace(raw.SqlQuery) != "" {
			requestType = "DB_SQL"
		}
		objects := raw.Objects
		if objects == "" && len(affectedTables) > 0 {
			objects = strings.Join(affectedTables, ",")
		}
		verb := sqlVerbFallback(raw.Verb, requestType, raw.SqlQuery)

		logUUID, err := uuid.Parse(envelope.EventID)
		if err != nil {
			logUUID = uuid.New()
		}

		rowArgs := []any{
			logUUID, receivedAt, raw.LogSource, queryCategory, affectedTables, affectedColumns, riskScore, sqlHash,
			sqlTimestamp, raw.RuleId, raw.RuleDescription, raw.Severity, raw.ViolationId,
			raw.ClientIp, raw.AnalyzedClientIp, raw.ClientPort, raw.ClientHostname, raw.ServerIp, raw.SenderIp,
			raw.ServerPort, raw.ServerHostname, raw.ServerType, raw.ServiceName, raw.AppUserName, raw.SourceProgram,
			raw.Program, raw.ProcessId, raw.DbUser, raw.CurrentDbUser, raw.OsUser, raw.EndUser, raw.CicsUser,
			raw.DbName, raw.DbProtocol, raw.DbProtocolVersion, raw.NetworkProtocol, raw.SessionId, raw.SessionStart,
			raw.SessionStartMills, requestType, raw.SqlQuery, raw.SqlNoValue, verb, raw.ConstructId,
			raw.Classification, raw.Category, objects, raw.ObjectType, raw.RecordsAffected, raw.ResponseLength,
			raw.ReturnedDataCount, raw.Succeeded, raw.Error, raw.CompressedUidChain, raw.UidChain, raw.AppEventType,
			raw.EventDate, raw.EventValueNum, raw.EventValueStr, raw.AuthorizationCode, raw.BindVarVal, raw.ClientAcctng,
			raw.ClientApplname, raw.ClientWrkstn, raw.ImsPartArea, raw.UnitOfWork, raw.SubjectTag, raw.Vendor,
			raw.Product, raw.Version, raw.RawPayload,
			envelope.SignatureHash, source, raw.ResponseTime, raw.SessionEnd,
		}
		if plan != nil {
			f := noiseFacts{RequestType: requestType, Category: queryCategory, RiskScore: riskScore, OrigError: origErr, Objects: noiseObjects(objects, affectedTables),
				SQLTimestamp: sqlTimestamp, LogID: logUUID}
			if plan.decide(raw, f) {
				plan.add(raw, f, rowArgs) // folded: the row is not written, it is added to the minute's summary row
				continue
			}
		}
		if withAdditionalInfo {
			rowArgs = append(rowArgs, stripSummaryMarker(raw.AdditionalInfo))
		}
		if withEventCount {
			rowArgs = append(rowArgs, uint32(1))
		}
		err = b.Append(rowArgs...)
		if err != nil {
			log.Printf("Batch append error: %v", err)
			return fmt.Errorf("batch append error: %w", err)
		}
		hasKeptRows = true
	}

	if plan != nil {
		for _, args := range plan.summaries() {
			if err := b.Append(args...); err != nil {
				return fmt.Errorf("batch append error (özet satırı): %w", err)
			}
			hasKeptRows = true
		}
	}

	if hasKeptRows {
		if sendErr := w.ingestBatchSend(b.Send); sendErr != nil {
			log.Printf("Failed to send batch to ClickHouse: %v", sendErr)
			return fmt.Errorf("failed to send batch to ClickHouse: %w", sendErr)
		}
	}
	// Rows reprocessed from the queue: the event/quarantine was durably written, the old queue row is deleted now (before the Kafka acknowledgement; error -> the batch is retried).
	if err := w.deleteReprocessed(ctx, batch); err != nil {
		log.Printf("[unparsed] %v", err)
		return err
	}

	// The batch is durable: the marks are written (and the partition locks released) BEFORE the Kafka acknowledgement, so whoever is handed these messages after a
	// lost acknowledgement finds them marked. If the marks cannot be written the batch goes on as before (offset_marks.go).
	g.advance(ctx)

	// For sources without commit such as Kinesis the reader is nil (the checkpoint is kept in PostgreSQL and CH).
	// A commit is made only when the durable write or durable quarantine has completed successfully.
	if w.reader != nil && len(msgs) > 0 {
		if err := w.commitAfterWrite(ctx, msgs); err != nil {
			log.Printf("Failed to commit messages to Kafka: %v", err)
			return err
		}
		w.noiseCommitted(msgs)
	}
	if !w.isolated && !w.historical {
		if plan != nil {
			if rows, segs := plan.folded(); rows > 0 {
				log.Printf("Successfully flushed %d logs to ClickHouse in one batch (noise: %d events folded into %d summary rows)", len(batch), rows, segs)
				return nil
			}
		}
		log.Printf("Successfully flushed %d logs to ClickHouse in one batch", len(batch))
	}
	return nil
}

func (w *IngestionWorker) Close() error {
	w.healthy.Store(false)
	if w.reader != nil {
		return w.reader.Close()
	}
	return nil
}

func (w *IngestionWorker) ingestBatchSend(send func() error) error {
	if w != nil && w.batchSendWrapper != nil {
		return w.batchSendWrapper(send)
	}
	return send()
}

var (
	sqlLineComment  = regexp.MustCompile(`--[^\n]*`)
	sqlBlockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	sqlIdentPart    = `(?:\[[^\]]+\]|"[^"]+"|` + "`[^`]+`" + `|[A-Za-z_#@][\w$#@]*)`
	sqlTableRef     = regexp.MustCompile(`(?i)\b(FROM|JOIN|INTO|UPDATE(?:\s+TOP\s*\([^)]*\)(?:\s+PERCENT)?)?|TRUNCATE\s+TABLE|ALTER\s+TABLE|DROP\s+TABLE(?:\s+IF\s+EXISTS)?|CREATE\s+TABLE|MERGE(?:\s+INTO)?)\s+(` + sqlIdentPart + `(?:\s*\.\s*` + sqlIdentPart + `){0,3})`)
	sqlPLSQLBlock   = regexp.MustCompile(`(?is)^\s*(DECLARE|BEGIN)\b`)
	sqlInsertTail   = regexp.MustCompile(`(?is)\b(INSERT|MERGE)\s*$`)
	sqlNotATable    = map[string]bool{"SELECT": true, "SET": true, "WHERE": true, "VALUES": true, "TABLE": true, "TOP": true, "OPENQUERY": true, "OPENROWSET": true, "LATERAL": true, "UNNEST": true, "DUAL": true}
)

// sqlInsertBefore: is there an INSERT/MERGE word right before INTO (the target of INSERT INTO / MERGE INTO is a table).
func sqlInsertBefore(prefix string) bool {
	return sqlInsertTail.MatchString(prefix)
}

// stripSQLComments replaces -- line and /* block */ comments with a space.
func stripSQLComments(sql string) string {
	return sqlBlockComment.ReplaceAllString(sqlLineComment.ReplaceAllString(sql, " "), " ")
}

// fallbackTables extracts the table names after FROM/JOIN/INTO/UPDATE/TRUNCATE/ALTER/DROP/CREATE from texts the SQL parser could not resolve (e.g. T-SQL):
// comments are dropped, bracketed/double-quoted/backticked names are simplified ("[dbo].[customers]" -> "dbo.customers").
func fallbackTables(sql string) []string {
	text := stripSQLComments(sql)
	seen := map[string]bool{}
	out := make([]string, 0)
	plsqlBlock := sqlPLSQLBlock.MatchString(text)
	for _, m := range sqlTableRef.FindAllStringSubmatchIndex(text, -1) {
		kw := strings.ToUpper(text[m[2]:m[3]])
		// In a PL/SQL block (DECLARE/BEGIN ...) the target of "SELECT ... INTO variable" is a local variable, not a table (Guardium .135 comparison:
		// variables such as IS_CLUSTER, NVAL, SVER were counted as tables). The target of INSERT/MERGE INTO is a table.
		if kw == "INTO" && plsqlBlock && !sqlInsertBefore(text[:m[2]]) {
			continue
		}
		parts := strings.Split(text[m[4]:m[5]], ".")
		for i, p := range parts {
			p = strings.TrimSpace(p)
			p = strings.Trim(p, "[]\"`")
			parts[i] = p
		}
		name := strings.Join(parts, ".")
		last := strings.ToUpper(parts[len(parts)-1])
		if name == "" || strings.HasPrefix(last, "#") || strings.HasPrefix(last, "@") || sqlNotATable[last] || seen[strings.ToLower(name)] {
			continue // temporary tables/variables and keywords are not tables
		}
		seen[strings.ToLower(name)] = true
		out = append(out, name)
	}
	return out
}

// unparsedNS: identity namespace of lines that cannot be parsed (UUID v5).
var unparsedNS = uuid.MustParse("7f3c2a90-5b1e-4c7d-9a2e-6d4b8e1f0c35")

// unparsedLogID is the queue identity of a line that cannot be parsed. If a Kafka message is redelivered (worker restart, consumer group rebalance during the
// blue-green switch in a patch: processed but not yet acknowledged messages come back to the new owner) the same
// line gets the same identity; counts are deduplicated with uniqExact(log_id) (AWS cluster test B6: 45% repeats during the patch, with a random identity
// every repeat was counted as a separate row). The identity derives from the source's receive time (Vector's stamp, inside the message: the same on redelivery), the Kafka
// position and the payload digest; if none of these exist, the old behaviour (random identity).
func unparsedLogID(raw *RawLog, payload, fallback string) string {
	if raw != nil && raw.IDScope != "" && raw.StreamOrTopic != "" && raw.SequenceOrOffset != "" {
		// Readers whose source coordinate is stable (CloudWatch Logs: region + group + stream + eventId): the same line gets the same queue identity whichever read it arrives in
		// (live overlap, a re-read day of the historical import) (docs/CLOUDWATCH_HISTORY_IMPORT.md D4).
		h := sha256.Sum256([]byte(payload))
		key := fmt.Sprintf("scope|%s|%s|%s|%s|%d|%x", raw.IDScope, raw.StreamOrTopic, raw.PartitionOrShard, raw.SequenceOrOffset, raw.RecordEventIndex, h[:16])
		return uuid.NewSHA1(unparsedNS, []byte(key)).String()
	}
	if raw == nil || (strings.TrimSpace(raw.ReceivedAt) == "" && !raw.kOK) {
		return fallback
	}
	h := sha256.Sum256([]byte(payload))
	key := fmt.Sprintf("%s|%s|%t|%d|%d|%s|%d|%x", raw.LogSource, strings.TrimSpace(raw.ReceivedAt), raw.kOK, raw.kPart, raw.kOff, raw.kSeq, raw.kIdx, h[:16])
	return uuid.NewSHA1(unparsedNS, []byte(key)).String()
}

// commitRetryWaits are the pauses between the attempts to acknowledge a batch that is ALREADY in ClickHouse (tests shorten them).
var commitRetryWaits = []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second}

// commitAfterWrite acknowledges the messages of a batch whose rows were just written. A failed acknowledgement makes the caller keep the batch and write it
// AGAIN on the next flush (at-least-once), which stores every row of the batch twice. Right after the brokers were replaced or restarted the group coordinator
// is briefly unknown ("[16] Not Coordinator For Group", seen on the AWS cluster run of 2.0.141: 5,000 rows twice), so the acknowledgement alone is tried again
// for about half a minute before the batch is given back. What remains after that is the plain at-least-once rule.
func (w *IngestionWorker) commitAfterWrite(ctx context.Context, msgs []kafka.Message) error {
	err := w.reader.CommitMessages(ctx, msgs...)
	for i := 0; err != nil && i < len(commitRetryWaits); i++ {
		log.Printf("[worker] the batch is written but its Kafka acknowledgement failed (%v): trying the acknowledgement again in %s (%d of %d)", err, commitRetryWaits[i], i+1, len(commitRetryWaits))
		select {
		case <-ctx.Done():
			return err
		case <-time.After(commitRetryWaits[i]):
		}
		err = w.reader.CommitMessages(ctx, msgs...)
	}
	return err
}
