// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
)

// The foundation of Threat Analytics: monitored SQL is reduced to patterns (normalizeQuery: literals become ?); rules and new-behaviour signals
// work on these patterns (analysis_signals.go). Until 2.0.80 every pattern was also converted to a vector with an embedding model (EmbeddingGemma);
// once detections moved to rules, the model, the index table (qs_sql_templates) and the "Analysis engine" screen were removed.
//
//   - qs_sql_template_states: a summary per pattern (sample SQL, verb, samples of engine/entity/user, event/error/violation counts, first and last
//     seen). Live data is updated on every write with a materialized view; history (hot table + locked archive) is filled once.
//     The counts are log_id sets (uniqCombined64): replay and backfill overlap does not double count.
//
// The loop runs on a single node in the cluster (lock): fills the history into the summary once, updates the signals every round.

const (
	sqlTemplateStates = "qs_sql_template_states"
	sqlTemplateMV     = "mv_sql_template_states_v1"
	// sqlTemplateBackfill is the marker that the history has been filled into the summary once (activity_migrations).
	sqlTemplateBackfill = "sql_template_states_backfill_v1"
	analysisTick        = 2 * time.Minute
	analysisFirstTick   = 45 * time.Second
	analysisSampleMax   = 2000 // stored sample SQL
)

// analysisDroppedTables: the tables of removed features; dropped when the schema is set up (the 2.0.23-2.0.26 semantic search trial; until 2.0.80
// the embedding index and indexer state).
var analysisDroppedTables = []string{"qs_semantic_sql_poc", "qs_sql_templates", "qs_analysis_runtime"}

// sqlTemplateCond: the rows that enter the summary (SQL with SQL text, error and violation events).
const sqlTemplateCond = `sql_query != '' AND request_type IN ('DB_SQL','DB_ACCESS','EXCEPTION','POLICY_VIOLATION')`

func sqlTemplateSelect(from string) string {
	return `SELECT normalizedQueryHash(sql_query) AS template_hash,
	anyState(substring(sql_query, 1, ` + strconv.Itoa(analysisSampleMax) + `)) AS sample,
	anyIfState(upper(trimBoth(toString(verb))), request_type IN ('DB_SQL','DB_ACCESS') AND trimBoth(toString(verb)) != '') AS verb,
	groupUniqArrayState(5)(toString(` + engineExpr + `)) AS engines,
	groupUniqArrayState(5)(toString(` + assetExpr + `)) AS assets,
	groupUniqArrayState(20)(toString(db_user)) AS users,
	uniqCombined64IfState(log_id, request_type IN ('DB_SQL','DB_ACCESS')) AS sql_events,
	uniqCombined64IfState(log_id, request_type = 'EXCEPTION') AS errors,
	uniqCombined64IfState(log_id, request_type = 'POLICY_VIOLATION') AS violations,
	min(sql_timestamp) AS first_seen, max(sql_timestamp) AS last_seen
FROM ` + from + ` WHERE ` + sqlTemplateCond + ` GROUP BY template_hash`
}

func sqlTemplateDDL() []string {
	return []string{
		// Marker of one-time jobs (the same table as the activity summary; created here if that schema was not set up).
		`CREATE TABLE IF NOT EXISTS activity_migrations (name String, completed_at DateTime64(3)) ENGINE = ReplacingMergeTree(completed_at) ORDER BY name`,
		`CREATE TABLE IF NOT EXISTS ` + sqlTemplateStates + ` (
	template_hash UInt64,
	sample AggregateFunction(any, String),
	verb AggregateFunction(anyIf, String, UInt8),
	engines AggregateFunction(groupUniqArray(5), String),
	assets AggregateFunction(groupUniqArray(5), String),
	users AggregateFunction(groupUniqArray(20), String),
	sql_events AggregateFunction(uniqCombined64If, UUID, UInt8),
	errors AggregateFunction(uniqCombined64If, UUID, UInt8),
	violations AggregateFunction(uniqCombined64If, UUID, UInt8),
	first_seen SimpleAggregateFunction(min, DateTime64(3)),
	last_seen SimpleAggregateFunction(max, DateTime64(3))
) ENGINE = AggregatingMergeTree ORDER BY template_hash`,
		`CREATE MATERIALIZED VIEW IF NOT EXISTS ` + sqlTemplateMV + ` TO ` + sqlTemplateStates + ` AS ` + sqlTemplateSelect("global_db_activity_logs"),
	}
}

// sqlTemplateView: the combined summary per pattern (as a subquery in queries).
const sqlTemplateView = `SELECT template_hash, anyMerge(sample) AS sample, anyIfMerge(verb) AS verb,
	groupUniqArrayMerge(5)(engines) AS engines, groupUniqArrayMerge(5)(assets) AS assets, groupUniqArrayMerge(20)(users) AS users,
	uniqCombined64IfMerge(sql_events) AS sql_events, uniqCombined64IfMerge(errors) AS errors, uniqCombined64IfMerge(violations) AS violations,
	min(first_seen) AS first_seen, max(last_seen) AS last_seen
	FROM ` + sqlTemplateStates + ` GROUP BY template_hash`

// sqlTemplateIsSQL: real SQL patterns (the new-behaviour signal looks only at these). Couchbase's HTTP calls come with verbs like "__CB GET".
const sqlTemplateIsSQL = `sql_events > 0 AND verb != '' AND NOT startsWith(verb, '__')`

// AnalysisService is the background job of Threat Analytics (pattern summary and signals).
type AnalysisService struct {
	a *Assurance

	schemaMu sync.Mutex
	schemaOK bool

	mu       sync.Mutex
	backfill string // "", running, done, failed: <hata>
	wake     chan struct{}
}

func NewAnalysisService(a *Assurance) *AnalysisService {
	return &AnalysisService{a: a, wake: make(chan struct{}, 1)}
}

func (s *AnalysisService) chReady() bool {
	return s.a != nil && s.a.GM != nil && s.a.GM.Repo != nil && s.a.GM.Repo.Conn != nil
}

// ensureSchema sets up the tables and the live summary on every node.
func (s *AnalysisService) ensureSchema(ctx context.Context) error {
	s.schemaMu.Lock()
	defer s.schemaMu.Unlock()
	if s.schemaOK {
		return nil
	}
	if !s.chReady() {
		return errAnalysisNoCH
	}
	conn := s.a.GM.Repo.Conn
	for _, stmt := range append(sqlTemplateDDL(), templateEntitiesDDL()...) {
		if err := conn.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("analiz şeması: %w", err)
		}
	}
	for _, t := range analysisDroppedTables {
		if err := conn.Exec(ctx, `DROP TABLE IF EXISTS `+t); err != nil {
			log.Printf("[analysis] could not drop the old table %s: %v", t, err)
		}
	}
	s.schemaOK = true
	return nil
}

// Start sets up the schema and starts the signal loop.
func (s *AnalysisService) Start(ctx context.Context) {
	if !s.chReady() {
		return
	}
	go func() {
		timer := time.NewTimer(analysisFirstTick)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			case <-s.wake:
			}
			s.tick(ctx)
			timer.Reset(analysisTick)
		}
	}()
}

func (s *AnalysisService) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *AnalysisService) tick(ctx context.Context) {
	if err := s.ensureSchema(ctx); err != nil {
		log.Printf("[analysis] %v", err)
		return
	}
	if restoreHold(ctx, s.a.GM.getDB(), "threat analysis") {
		return
	}
	release, ok, lerr := clusterTryLock(ctx, s.a.GM.getDB(), lockAnalysis)
	if lerr != nil || !ok {
		return
	}
	defer release()
	if err := s.ensureBackfill(ctx); err != nil {
		log.Printf("[analysis] could not backfill the historical summary: %v", err)
	}
	sig, err := s.detect(ctx)
	if err != nil {
		log.Printf("[analysis] signal detection: %v", err)
	} else if sig > 0 {
		log.Printf("[analysis] %d new signals", sig)
	}
}

// ensureBackfill fills the data before the materialized view (hot table and locked archive) into the summary once. If it is left half-done it is repeated from the start in the
// next round: since states are a cluster union there is no double counting.
func (s *AnalysisService) ensureBackfill(ctx context.Context) error {
	for _, b := range []struct{ marker, target, sel string }{
		{sqlTemplateBackfill, sqlTemplateStates, ""},
		{templateEntitiesBackfill, templateEntities, "entities"},
	} {
		if err := s.backfillOnce(ctx, b.marker, b.target, b.sel); err != nil {
			return err
		}
	}
	s.setBackfill("done")
	return nil
}

func (s *AnalysisService) backfillOnce(ctx context.Context, marker, target, kind string) error {
	conn := s.a.GM.Repo.Conn
	var done uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM activity_migrations WHERE name = ?`, marker).Scan(&done); err != nil {
		return err
	}
	if done > 0 {
		return nil
	}
	s.setBackfill("running")
	from := "global_db_activity_logs"
	if gm := s.a.GM; gm.ColdSource != nil {
		var first time.Time
		if err := conn.QueryRow(ctx, `SELECT min(hour) FROM dash_facts_hourly`).Scan(&first); err != nil || first.Year() < 1971 {
			first = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
		}
		if sub, ok := gm.ColdSource(ctx, first.UTC(), time.Now().UTC()); ok {
			from = "(" + sub + ") AS global_db_activity_logs"
		}
	}
	started := time.Now()
	bctx, cancel := context.WithTimeout(ctx, 3*time.Hour)
	defer cancel()
	sel := sqlTemplateSelect(from)
	if kind == "entities" {
		sel = templateEntitiesSelect(from)
	}
	q := `INSERT INTO ` + target + ` ` + sel + ` SETTINGS max_execution_time = 10800, priority = 10`
	if err := conn.Exec(bctx, q); err != nil {
		s.setBackfill("failed: " + err.Error())
		return err
	}
	if err := conn.Exec(ctx, `INSERT INTO activity_migrations (name, completed_at) VALUES (?, now64(3))`, marker); err != nil {
		return err
	}
	log.Printf("[analysis] historical data backfilled into table %s (%s)", target, time.Since(started).Round(time.Second))
	return nil
}

func (s *AnalysisService) setBackfill(v string) {
	s.mu.Lock()
	s.backfill = v
	s.mu.Unlock()
}

// ---- HTTP ----

var analysisReaderRoles = []auth.Role{auth.RoleAdmin, auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor}

func (a *Assurance) RegisterAnalysisRoutes(mux *http.ServeMux, reg *capabilities.Registry) {
	if a.Analysis == nil {
		a.Analysis = NewAnalysisService(a)
	}
	cap := func(h http.HandlerFunc) http.HandlerFunc {
		return capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, h)
	}
	a.registerSignalRoutes(mux, cap)
	a.registerFeedbackRoutes(mux, cap)
}

var errAnalysisNoCH = errors.New("ClickHouse bağlantısı yok")
