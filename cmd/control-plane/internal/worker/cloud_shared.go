// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"errors"
	"fmt"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/awsdas"
	"strings"
	"time"

	"math/bits"
)

// sleepCtx: waits until the context is cancelled; returns false if it was cancelled.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// decodeKinesisRecord: converts the record body into QubeSight RawLogs.
// Returns: (events to ingest, raw lines that are not JSON [for the unparsed queue],
// whether the record was processed). Because flushBatch sends IsParsed=false lines to the unparsed queue,
// the raw lines are returned separately from here.
//
// Real AWS formats (see cloudaudit.go, rdsaudit.go):
//   - A CloudWatch Logs subscription filter writes to Kinesis GZIP-compressed; the data is inflated first. Envelope: {"messageType":"DATA_MESSAGE","owner",
//     "logGroup","logStream","subscriptionFilters","logEvents":[{"id","timestamp","message"}]}; "CONTROL_MESSAGE" records
//     (destination health check) are skipped.
//   - The text of a log event can be JSON with QubeSight fields, an RDS/Aurora MySQL audit plugin line, or an RDS PostgreSQL pgaudit
//     line; a line that is not recognised goes to the quarantine queue as raw (it is not dropped silently).
func decodeKinesisRecord(data []byte, name string) ([]RawLog, []string, bool) {
	inflated, err := inflateIfGzip(data)
	if err != nil {
		return nil, []string{undecodablePayloadNote("gzip açılamadı: "+err.Error(), data)}, true
	}
	trimmed := trimSpaceBytes(inflated)
	if len(trimmed) == 0 {
		return nil, nil, false
	}
	if _, isDAS, _ := awsdas.ParseEnvelope(trimmed); isDAS {
		// A Database Activity Streams record is encrypted; this path has no KMS decryptor so it cannot be opened -> quarantine (with its original envelope, it is not lost).
		return nil, []string{dasQuarantineNote(errors.New("bu yolda KMS çözücüsü yok"), trimmed)}, true
	}

	v, jsonErr := decodeLooseJSON(trimmed)
	if jsonErr != nil {
		// Not JSON: a single raw log line (it may be an RDS audit line) -> parse it or send it to the Log Queue
		line := string(trimmed)
		if raw, ok := parseRDSAuditMessage(line, "", ""); ok {
			return []RawLog{raw}, nil, true
		}
		return nil, []string{line}, true
	}

	switch t := v.(type) {
	case map[string]any:
		// 1) CloudWatch Logs Subscription Filter envelope
		switch strings.ToUpper(looseString(t["messageType"])) {
		case "CONTROL_MESSAGE":
			return nil, nil, true // CloudWatch Logs destination health check: not an event
		case "DATA_MESSAGE":
			if events, ok := t["logEvents"].([]any); ok && len(events) > 0 {
				if out, unparsed := decodeCloudWatchEvents(events, looseString(t["logGroup"]), looseString(t["logStream"])); len(out) > 0 || len(unparsed) > 0 {
					return out, unparsed, true
				}
				return nil, nil, false
			}
		}
		// 2) {"records":[...]} envelope
		if recs, ok := t["records"].([]any); ok && len(recs) > 0 {
			evs, _ := recordsToRawLogs(recs)
			return evs, nil, true
		}
		// 3) Tek olay JSON
		if raw, ok := recordToRawLog(t); ok && (raw.DbUser != "" || raw.SqlQuery != "" || raw.Verb != "") {
			return []RawLog{raw}, nil, true
		}
		// Valid JSON but an unrecognised schema: it is not dropped silently, it goes to the queue as raw.
		return nil, []string{string(trimmed)}, true
	case []any:
		// 4) JSON dizisi
		if evs, ok := recordsToRawLogs(t); ok {
			return evs, nil, true
		}
		return nil, nil, false
	}
	// Single raw log line -> Log Queue
	return nil, []string{string(trimmed)}, true
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// mysqlErrorText: short description of the error numbers that Aurora MySQL writes without a message (e.g. FAILED_CONNECT).
func mysqlErrorText(code string) string {
	names := map[string]string{
		"1044": "access denied to database", "1045": "access denied (wrong user name or password)", "1049": "unknown database",
		"1129": "host blocked", "1130": "host not allowed to connect", "1251": "client does not support the authentication protocol",
		"1820": "password expired", "3118": "account locked", "3159": "secure transport required",
	}
	if n, ok := names[code]; ok {
		return code + ": " + n
	}
	return "MySQL error " + code
}

type ehConnIface = driver.Conn

// cfgQuery runs a query on the settings database.
type cfgQuery func(ctx context.Context, query string) (cfgRows, error)

// pgConfigQuery is the worker's PostgreSQL settings database.
func pgConfigQuery(ctx context.Context, query string) (cfgRows, error) {
	dbx := ConfigDB()
	if dbx == nil {
		return nil, fmt.Errorf("ayar veritabanı bağlı değil")
	}
	return dbx.QueryContext(ctx, query)
}

// decodeEventHubPayload: Event Hub message bodies can be a single event JSON, a JSON array, or an Azure Monitor
// {"records":[...]} envelope. The records may be written with QubeSight field names or with the Azure SQL audit schema (SQLSecurityAuditEvents:
// inside `properties`, or top-level fields with _s/_d suffixes; numbers as JSON numbers) (see cloudaudit.go).
// Records that cannot be decoded or are empty are not dropped silently: they return with IsParsed=false and go to quarantine in flushBatch.
func decodeEventHubPayload(value []byte) ([]RawLog, bool) {
	trimmed := trimSpaceBytes(value)
	if len(trimmed) == 0 {
		return nil, false
	}
	// Fast screening: if an object-shaped payload lacks the text hints needed for it to be Azure/"records", the expensive general parsing is not done.
	// The per-message cost on the main Kafka path therefore never exceeds one parse (see mayBeAzureAudit).
	if trimmed[0] == '{' && !mayBeAzureAudit(trimmed) {
		return nil, false
	}
	v, err := decodeLooseJSON(trimmed)
	if err != nil {
		return nil, false
	}
	switch t := v.(type) {
	case []any:
		return recordsToRawLogs(t)
	case map[string]any:
		if recs, ok := t["records"].([]any); ok && len(recs) > 0 {
			return recordsToRawLogs(recs)
		}
		// A single Azure SQL audit record without an envelope (the format agents write).
		if looksLikeAzureSQLAudit(t) {
			return recordsToRawLogs([]any{t})
		}
	}
	return nil, false
}

// decodeCloudWatchEvents decodes the log events inside a CloudWatch Logs subscription envelope.
func decodeCloudWatchEvents(events []any, logGroup, logStream string) ([]RawLog, []string) {
	out := make([]RawLog, 0, len(events))
	var unparsed []string
	for _, e := range events {
		le, ok := e.(map[string]any)
		if !ok {
			continue
		}
		msg := strings.TrimSpace(looseString(le["message"]))
		if msg == "" {
			continue
		}
		eventTime := cloudWatchEventTime(le["timestamp"])
		// a) JSON message with QubeSight field names
		if strings.HasPrefix(msg, "{") {
			if inner, err := decodeLooseJSON([]byte(msg)); err == nil {
				if obj, ok := inner.(map[string]any); ok {
					raw := rawLogFromObject(obj)
					if raw.DbUser != "" || raw.SqlQuery != "" || raw.Verb != "" {
						raw.RawPayload = msg
						raw.LogSource = firstNonEmpty(raw.LogSource, logGroup)
						if raw.SqlTimestamp == "" && raw.Time == "" {
							raw.SqlTimestamp = eventTime // if the message has no time, CloudWatch's event time
						}
						raw.IsParsed = true
						out = append(out, raw)
						continue
					}
				}
			}
		}
		// b0) MySQL/MariaDB slow query log block (.../slowquery group): not an event, a statement measurement (S4; flushBatch separates it).
		if raw, ok := parseMySQLSlowBlock(msg); ok {
			raw.LogSource = logGroup
			raw.ServerHostname = firstNonEmpty(dbIdentifierFromLogGroup(logGroup), logStream)
			raw.ServiceName = raw.ServerHostname
			if raw.SqlTimestamp == "" {
				raw.SqlTimestamp = eventTime
			}
			out = append(out, raw)
			continue
		}
		// b) RDS/Aurora audit line (MySQL/MariaDB audit plugin, PostgreSQL pgaudit)
		if raw, ok := parseRDSAuditMessage(msg, logGroup, logStream); ok {
			if raw.SqlTimestamp == "" {
				raw.SqlTimestamp = eventTime
			}
			out = append(out, raw)
			continue
		}
		// c) unrecognised line -> Log Queue
		unparsed = append(unparsed, msg)
	}
	return out, unparsed
}

// dasQuarantineNote: a line that goes to quarantine. The original envelope (encrypted; can be reprocessed later) is stored together with the reason.
func dasQuarantineNote(err error, data []byte) string {
	reason := err.Error()
	if !errors.Is(err, awsdas.ErrPayload) {
		reason = awsdas.ErrPayload.Error() + ": " + reason
	}
	return fmt.Sprintf("[%s] %s", reason, truncateStr(string(data), 1<<20))
}

// cfgRows are the rows of the settings query (*sql.Rows; fake rows in tests).
type cfgRows interface {
	Next() bool
	Scan(dest ...any) error
	Close() error
	Err() error
}

// mayBeAzureAudit looks for the text hints that a JSON object NEEDS in order to be one of the formats decodeEventHubPayload can accept
// (the "records" envelope, AuditEvent in the category/operation name, or at least two of the field names looksLikeAzureSQLAudit checks). A false positive is harmless
// (the final decision is in the general parse); the hints are derived from the conditions of that decision so that there is no false negative.
//
// On the main Kafka path every message passes through here and no hint is found (the most expensive case). Instead of eight separate searches a single-pass Aho-Corasick automaton is used: it is
// case-insensitive (widens the positive set, removes no positive) and allocates no memory. Measurement (amd64, 1.9 KB message): chain of bytes.Contains ~ 15 us, automaton ~ 2-3 us.
func mayBeAzureAudit(b []byte) bool {
	var seen uint16
	s := 0
	for _, c := range b {
		s = int(azureHintDFA.next[s<<8|int(c)])
		if m := azureHintDFA.out[s]; m != 0 {
			if seen |= m; azureHintsDecided(seen) {
				return true
			}
		}
	}
	return false
}

func trimSpaceBytes(b []byte) []byte {
	start := 0
	for start < len(b) && (b[start] == ' ' || b[start] == '\n' || b[start] == '\r' || b[start] == '\t') {
		start++
	}
	end := len(b)
	for end > start && (b[end-1] == ' ' || b[end-1] == '\n' || b[end-1] == '\r' || b[end-1] == '\t') {
		end--
	}
	return b[start:end]
}

// azureHintsDecided: bit 0 "records", bit 1 auditevent, bit 2+ field-name hints; a records envelope/category or at least two different field names is enough.
func azureHintsDecided(seen uint16) bool {
	return seen&3 != 0 || bits.OnesCount16(seen>>2) >= 2
}

// azureHintDFA is the Aho-Corasick automaton for azureHintPatterns: the number of states is < 256, transitions are per byte (uppercase letters follow the same transition as lowercase).
var azureHintDFA = buildHintDFA(azureHintPatterns())

// azureHintPatterns: lowercase hints; the order is the bit position (0: "records", 1: auditevent, 2..: azureAuditMarkers).
func azureHintPatterns() [][]byte {
	return append([][]byte{recordsKey, []byte("auditevent")}, azureAuditMarkers...)
}

func buildHintDFA(patterns [][]byte) *hintDFA {
	type node struct {
		next map[byte]int
		fail int
		out  uint16
	}
	nodes := []node{{next: map[byte]int{}}}
	for pi, p := range patterns {
		cur := 0
		for _, c := range p {
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			nx, ok := nodes[cur].next[c]
			if !ok {
				nodes = append(nodes, node{next: map[byte]int{}})
				nx = len(nodes) - 1
				nodes[cur].next[c] = nx
			}
			cur = nx
		}
		nodes[cur].out |= 1 << uint(pi)
	}
	if len(nodes) > 255 {
		panic("hintDFA: durum sayısı uint8'e sığmıyor")
	}
	d := &hintDFA{}
	var queue []int
	for c := 0; c < 256; c++ {
		lc := byte(c)
		if lc >= 'A' && lc <= 'Z' {
			lc += 'a' - 'A'
		}
		if nx, ok := nodes[0].next[lc]; ok {
			d.next[c] = uint8(nx)
			if byte(c) == lc { // 'A' and 'a' go to the same child; it must enter the queue once
				queue = append(queue, nx)
			}
		}
	}
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		nodes[u].out |= nodes[nodes[u].fail].out
		for c := 0; c < 256; c++ {
			lc := byte(c)
			if lc >= 'A' && lc <= 'Z' {
				lc += 'a' - 'A'
			}
			if v, ok := nodes[u].next[lc]; ok {
				d.next[u<<8|c] = uint8(v)
				if byte(c) == lc {
					nodes[v].fail = int(d.next[nodes[u].fail<<8|c])
					queue = append(queue, v)
				}
			} else {
				d.next[u<<8|c] = d.next[nodes[u].fail<<8|c]
			}
		}
	}
	for i := range nodes {
		d.out[i] = nodes[i].out
	}
	return d
}

var (
	recordsKey = []byte(`"records"`)
	// The names looksLikeAzureSQLAudit looks at in its field-name heuristic (the suffix does not matter: bytes.Contains finds the substring).
	azureAuditMarkers = [][]byte{[]byte("action_id"), []byte("server_principal_name"), []byte("database_name"), []byte("statement"), []byte("audit_schema_version"), []byte("session_server_principal_name")}
)

type hintDFA struct {
	next [256 * 256]uint8 // [state<<8 | byte] -> next state
	out  [256]uint16      // bit mask of the patterns ending at the state (merged with failure links)
}
