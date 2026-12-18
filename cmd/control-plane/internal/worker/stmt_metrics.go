// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

// Statement measurements (S3/S4, 2.0.101; docs/plans/SESSIONS_AND_SLOWLOGS_2_0_101.md): PostgreSQL duration lines, MySQL/MariaDB slow query log,
// MongoDB "Slow query". These are NOT events: they are not written to the event table, they go to statement_metrics_v1; at query time reports attach them to the SQL
// event in the same session (S5). The parser marks the line with RawLog.metric; flushBatch separates it at the start (a single hook), it never enters the event stream.
//
// OFF by default (a per-source switch, system_settings "slowlog_ingest"): it increases volume on the customer side. While off the line is not written as before
// and is counted in the Pipeline with the "slowlog" kind. If the rate limit is exceeded the excess is counted, not written (it is not an event loss: events
// already come from the audit record; the measurement is derived information).

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"log"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qubesight/control-plane/internal/sqlkey"
)

// Measurement kinds.
const (
	MetricPGDuration = "pg_duration"
	MetricMySQLSlow  = "mysql_slow"
	MetricMongoSlow  = "mongo_slow"
)

// DropKindSlowlog: Pipeline counter kind (rule = "<kind>:off" - "<kind>:rate" - "<kind>:no_table").
const DropKindSlowlog = "slowlog"

// StatementMetric, the measurement of a statement. Unknown numeric fields are -1.
type StatementMetric struct {
	Kind         string
	DurationMs   float64
	LockMs       float64
	RowsReturned int64
	RowsExamined int64
	RowsAffected int64
	KeysExamined int64
	PlanSummary  string
	SQLText      string
}

func newMetric(kind string) *StatementMetric {
	return &StatementMetric{Kind: kind, DurationMs: -1, LockMs: -1, RowsReturned: -1, RowsExamined: -1, RowsAffected: -1, KeysExamined: -1}
}

// SlowlogSettings: per-source switches and the rate limit (Settings -> Stream Sources -> Slow operation logs).
type SlowlogSettings struct {
	PGDuration bool `json:"pg_duration"`
	MySQLSlow  bool `json:"mysql_slow"`
	MongoSlow  bool `json:"mongo_slow"`
	// RatePerSec: the maximum measurements written per second per kind, per worker (0 -> default 500).
	RatePerSec int `json:"rate_per_sec"`
	// PGLogLinePrefix: the log_line_prefix the customer defined on Azure PostgreSQL (S7, pgprefix.go). If empty the default/RDS prefixes.
	PGLogLinePrefix string `json:"pg_log_line_prefix,omitempty"`
}

// SlowlogSettingsKey: the system_settings key.
const SlowlogSettingsKey = "slowlog_ingest"

// DefaultSlowlogRate: default rate limit.
const DefaultSlowlogRate = 500

func (s SlowlogSettings) enabled(kind string) bool {
	switch kind {
	case MetricPGDuration:
		return s.PGDuration
	case MetricMySQLSlow:
		return s.MySQLSlow
	case MetricMongoSlow:
		return s.MongoSlow
	}
	return false
}

func (s SlowlogSettings) rate() int {
	if s.RatePerSec <= 0 {
		return DefaultSlowlogRate
	}
	if s.RatePerSec > 100000 {
		return 100000
	}
	return s.RatePerSec
}

var slowlogSettings atomic.Pointer[SlowlogSettings]

// CurrentSlowlogSettings: the current setting (all off if not loaded).
func CurrentSlowlogSettings() SlowlogSettings {
	if p := slowlogSettings.Load(); p != nil {
		return *p
	}
	return SlowlogSettings{}
}

// SetSlowlogSettings: changes the setting (tests and the loader).
func SetSlowlogSettings(s SlowlogSettings) { slowlogSettings.Store(&s) }

// LoadSlowlogSettings reads the setting from PostgreSQL; all off if there is no row.
func LoadSlowlogSettings(ctx context.Context, dbx *sql.DB) (SlowlogSettings, error) {
	var s SlowlogSettings
	if dbx == nil {
		return s, nil
	}
	var raw []byte
	err := dbx.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, SlowlogSettingsKey).Scan(&raw)
	if err == sql.ErrNoRows {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return SlowlogSettings{}, err
	}
	return s, nil
}

// StartSlowlogSettingsLoader: refreshes the setting every 30 s (called once at worker startup).
func StartSlowlogSettingsLoader(ctx context.Context) {
	load := func() {
		lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if s, err := LoadSlowlogSettings(lctx, ConfigDB()); err == nil {
			SetSlowlogSettings(s)
		}
	}
	load()
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				load()
			}
		}
	}()
}

// metricLimiter: a per-second window per kind (per worker process).
type metricLimiter struct {
	mu  sync.Mutex
	sec int64
	n   map[string]int
}

var metricLimit = &metricLimiter{n: map[string]int{}}

func (l *metricLimiter) allow(kind string, rate int, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if s := now.Unix(); s != l.sec {
		l.sec, l.n = s, map[string]int{}
	}
	if l.n[kind] >= rate {
		return false
	}
	l.n[kind]++
	return true
}

// metricTableState: does statement_metrics_v1 exist (per process; if not, rechecked every 5 min).
var metricTable struct {
	mu        sync.Mutex
	ok        bool
	checkedAt time.Time
	warned    bool
}

func metricTableReady(ctx context.Context, w *IngestionWorker) bool {
	metricTable.mu.Lock()
	defer metricTable.mu.Unlock()
	if metricTable.ok {
		return true
	}
	if time.Since(metricTable.checkedAt) < 5*time.Minute && !metricTable.checkedAt.IsZero() {
		return false
	}
	metricTable.checkedAt = time.Now()
	var n uint64
	if err := w.chConn.QueryRow(ctx, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 'statement_metrics_v1'").Scan(&n); err == nil && n > 0 {
		metricTable.ok = true
		return true
	}
	if !metricTable.warned {
		metricTable.warned = true
		log.Printf("[slowlog] no statement_metrics_v1 table: statement metrics are not written (they are counted in the Pipeline)")
	}
	return false
}

// metricID: an identity derived from content (the same row on redelivery; ReplacingMergeTree deduplicates).
func metricID(raw *RawLog) string {
	h := sha256.New()
	for _, p := range []string{raw.metric.Kind, raw.Source, raw.LogSource, raw.ServerHostname, raw.ServerIp, raw.SessionId, raw.SqlTimestamp, raw.RawPayload, raw.metric.SQLText} {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// flushMetrics separates and writes the measurement rows in the batch. Measurement rows are always removed from the event stream (Ignored); a write
// error fails the batch (the position does not advance, it is retried; the identity is deterministic). Called BEFORE the events: a batch consisting only of measurements
// is also written before the position advances.
func (w *IngestionWorker) flushMetrics(ctx context.Context, batch []RawLog) error {
	var idx []int
	for i := range batch {
		if batch[i].metric != nil && !batch[i].Ignored {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 {
		return nil
	}
	set := CurrentSlowlogSettings()
	rate := set.rate()
	now := time.Now()
	drops := map[string]int64{}
	var keep []int
	for _, i := range idx {
		batch[i].Ignored = true
		k := batch[i].metric.Kind
		switch {
		case !set.enabled(k):
			drops[k+":off"]++
		case !metricLimit.allow(k, rate, now):
			drops[k+":rate"]++
		default:
			keep = append(keep, i)
		}
	}
	if len(keep) > 0 && !metricTableReady(ctx, w) {
		for _, i := range keep {
			drops[batch[i].metric.Kind+":no_table"]++
		}
		keep = nil
	}
	for rule, n := range drops {
		countDrop(DropKindSlowlog, rule, n)
	}
	if len(keep) == 0 {
		return nil
	}
	b, err := w.chConn.PrepareBatch(ctx, `INSERT INTO statement_metrics_v1 (metric_id, kind, source, log_source, server_ip, server_hostname, db_name,
		session_id, db_user, client_ip, client_hostname, source_program, event_time, query_hash, sql_text, duration_ms, lock_ms, rows_returned,
		rows_examined, rows_affected, keys_examined, plan_summary, raw_payload)`)
	if err != nil {
		return err
	}
	defer func() {
		if b != nil {
			b.Abort()
		}
	}()
	for _, i := range keep {
		raw := &batch[i]
		m := raw.metric
		ts, terr := parseEventTimestamp(raw)
		if terr != nil {
			ts = now.UTC()
		}
		source := raw.Source
		if w.sourceOverride != "" {
			source = w.sourceOverride
		}
		if source == "" {
			source = "kafka:raw-db-logs"
		}
		if err := b.Append(metricID(raw), m.Kind, source, raw.LogSource, raw.ServerIp, raw.ServerHostname, raw.DbName, raw.SessionId,
			raw.DbUser, raw.ClientIp, raw.ClientHostname, raw.SourceProgram, ts, sqlkey.Hash(m.SQLText), truncateStr(m.SQLText, 64*1024),
			m.DurationMs, m.LockMs, m.RowsReturned, m.RowsExamined, m.RowsAffected, m.KeysExamined, m.PlanSummary,
			truncateStr(raw.RawPayload, 16*1024)); err != nil {
			return err
		}
	}
	if err := w.ingestBatchSend(b.Send); err != nil {
		return err
	}
	b = nil
	return nil
}

// parseFloatField / parseIntField: helpers (-1 if invalid).
func parseFloatField(s string) float64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return -1
	}
	return f
}

func parseIntField(s string) int64 {
	s = strings.TrimSpace(s)
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		return i
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return int64(f)
	}
	return -1
}
