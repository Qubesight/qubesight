// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auditoff"
	"github.com/qubesight/control-plane/internal/auth"

	"github.com/qubesight/control-plane/internal/db"
)

// Threat Analytics - step 2: the rule catalogue and the novelty signal.
//
//   - qs_template_entities: who (user, application/program) ran which SQL pattern first and last, and when, how many events. Live data
//     goes in with a materialized view, history is filled once (the counts are a log_id set: no double counting).
//   - Novelty: when a user or application, after its baseline has formed (seen for at least analysisBaselineDays days and has at least
//     analysisBaselineMin patterns), runs a pattern it never ran before, a signal is produced (the per-account allowlist
//     approach in the industry). Since 2.0.80 it is model-free: the severity comes from what the pattern does (privilege,
//     delete, bulk change, system discovery, ordinary query: noveltyRisk) and from the entity's norm (an application account with fixed queries, or a
//     management tool that produces new queries every day); text similarity to the entity's known patterns (ClickHouse ngramDistance) is used only for the "almost
//     identical" distinction and for the nearest pattern.
//   - Rules: built-in pattern detections (the same conditions as the Security dashboard's detections, not a copy), patterns that turn off auditing and
//     custom rules written by the administrator (RE2, on the SQL text). A rule is applied to the pattern (the sample SQL); a signal is produced
//     for every entity that ran the pattern.
//
// Signals are kept in qs_threat_signals (key: type, rule, entity, pattern); an unchanged row is not rewritten. The first-seen moment
// (detected_at) is kept.

const (
	templateEntities   = "qs_template_entities"
	templateEntitiesMV = "mv_template_entities_v1"
	threatSignals      = "qs_threat_signals"
	// templateEntitiesBackfill is the marker that the entity summary has been filled from history once.
	templateEntitiesBackfill = "template_entities_backfill_v1"

	signalNewTemplate = "new_template"
	signalRule        = "rule"

	analysisLookbackDays = 30 // the default window of the screen and the rule counts (detection applies to the whole history)
	analysisBaselineDays = 7  // for novelty the entity must have been seen for at least this many days
	analysisBaselineMin  = 3  // ... and have at least this many patterns
	analysisNoveltyBatch = 2000
)

func templateEntitiesDDL() []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS ` + templateEntities + ` (
	entity_kind LowCardinality(String),
	entity String,
	template_hash UInt64,
	first_seen SimpleAggregateFunction(min, DateTime64(3)),
	last_seen SimpleAggregateFunction(max, DateTime64(3)),
	events AggregateFunction(uniqCombined64, UUID)
) ENGINE = AggregatingMergeTree ORDER BY (entity_kind, entity, template_hash)`,
		`CREATE MATERIALIZED VIEW IF NOT EXISTS ` + templateEntitiesMV + ` TO ` + templateEntities + ` AS ` + templateEntitiesSelect("global_db_activity_logs"),
		`CREATE TABLE IF NOT EXISTS ` + threatSignals + ` (
	kind LowCardinality(String),
	rule_id LowCardinality(String),
	entity_kind LowCardinality(String),
	entity String,
	template_hash UInt64,
	severity LowCardinality(String),
	score Float32,
	distance Float32,
	nearest_hash UInt64,
	first_seen DateTime64(3),
	last_seen DateTime64(3),
	events UInt64,
	detected_at DateTime64(3),
	updated_at DateTime64(3),
	calib UInt8 DEFAULT 0
) ENGINE = ReplacingMergeTree(updated_at) ORDER BY (kind, rule_id, entity_kind, entity, template_hash)`,
		// 2.0.41: the calibration version in which the novelty signal is written (rescoreNovelty). The column is added in old installations; old rows are 0.
		`ALTER TABLE ` + threatSignals + ` ADD COLUMN IF NOT EXISTS calib UInt8 DEFAULT 0`,
	}
}

func templateEntitiesSelect(from string) string {
	return `SELECT entity_kind, entity, normalizedQueryHash(sql_query) AS template_hash,
	min(sql_timestamp) AS first_seen, max(sql_timestamp) AS last_seen, uniqCombined64State(log_id) AS events
FROM ` + from + `
ARRAY JOIN ['user', 'program'] AS entity_kind,
	[trimBoth(toString(db_user)), trimBoth(if(toString(source_program) != '', toString(source_program), toString(program)))] AS entity
WHERE sql_query != '' AND request_type IN ('DB_SQL','DB_ACCESS') AND entity != '' GROUP BY entity_kind, entity, template_hash`
}

// templateEntitiesView: the combined summary of entity x pattern.
const templateEntitiesView = `SELECT entity_kind, entity, template_hash, min(first_seen) AS first_seen, max(last_seen) AS last_seen,
	uniqCombined64Merge(events) AS events FROM ` + templateEntities + ` GROUP BY entity_kind, entity, template_hash`

// ---- rule catalogue ----

// ThreatRule is a rule in the catalogue.
type ThreatRule struct {
	ID          string     `json:"id"`
	Builtin     bool       `json:"builtin"`
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	Pattern     string     `json:"pattern,omitempty"` // only in custom rules (the condition of built-ins is in code)
	Severity    string     `json:"severity"`
	Basis       string     `json:"basis"` // pattern | audit | custom
	Enabled     bool       `json:"enabled"`
	Hits        uint64     `json:"hits"` // number of pattern x entity that received hits recently
	UpdatedAt   *time.Time `json:"updated_at,omitempty"`
	UpdatedBy   string     `json:"updated_by,omitempty"`

	cond func(q *secQB) string // condition on the pattern row (sql_query, verb, request_type, succeeded)
}

const auditOffRuleID = "audit_disable"

// builtinThreatRules are the built-in rules: the Security dashboard's pattern detections (the same condition functions) and the patterns that turn off auditing.
func builtinThreatRules() []ThreatRule {
	var out []ThreatRule
	for _, d := range securityDetectors {
		if d.Basis != "pattern" {
			continue // behaviour detections (brute force, DoS, data leak) are a matter of volume/time, not patterns: step 4
		}
		pred := d.pred
		out = append(out, ThreatRule{ID: d.Key, Builtin: true, Name: d.Label, Description: d.Desc, Severity: d.Severity, Basis: "pattern", Enabled: true,
			cond: func(q *secQB) string { return pred(q, "1") }})
	}
	out = append(out, ThreatRule{ID: auditOffRuleID, Builtin: true, Name: "Disabling database auditing",
		Description: "Denetimi kapatan ya da kısan komutlar (Oracle NOAUDIT, SQL Server AUDIT … STATE=OFF, pgaudit, MySQL audit_log, MongoDB, Couchbase)",
		Severity:    "high", Basis: "audit", Enabled: true,
		cond: func(q *secQB) string { return q.re("sql_query", auditoff.CombinedPattern()) }})
	return out
}

func severityScore(sev string) float32 {
	switch sev {
	case "high":
		return 80
	case "medium":
		return 50
	}
	return 25
}

var ruleIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)

// loadRules reads the catalogue (built-in + custom) and their on/off states.
func (s *AnalysisService) loadRules(ctx context.Context) ([]ThreatRule, error) {
	rules := builtinThreatRules()
	db := s.a.GM.getDB()
	if db == nil {
		return rules, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id, builtin, name, description, pattern, severity, enabled, updated_at, updated_by FROM threat_rules ORDER BY created_at, id`)
	if err != nil {
		return rules, err
	}
	defer rows.Close()
	idx := map[string]int{}
	for i, r := range rules {
		idx[r.ID] = i
	}
	for rows.Next() {
		var r ThreatRule
		var at time.Time
		if err := rows.Scan(&r.ID, &r.Builtin, &r.Name, &r.Description, &r.Pattern, &r.Severity, &r.Enabled, &at, &r.UpdatedBy); err != nil {
			return rules, err
		}
		at = at.UTC()
		if r.Builtin {
			if i, ok := idx[r.ID]; ok {
				rules[i].Enabled, rules[i].UpdatedAt, rules[i].UpdatedBy = r.Enabled, &at, r.UpdatedBy
			}
			continue
		}
		pattern := r.Pattern
		r.Basis, r.UpdatedAt = "custom", &at
		r.cond = func(q *secQB) string { return q.re("sql_query", pattern) }
		rules = append(rules, r)
	}
	return rules, rows.Err()
}

// ruleSource: the pattern rows the rule conditions are applied to (the Security dashboard conditions expect the raw row columns).
func ruleSource() string {
	return `(SELECT template_hash, sample AS sql_query, verb, 'DB_SQL' AS request_type, '1' AS succeeded FROM (` + sqlTemplateView + `) WHERE ` + sqlTemplateIsSQL + `)`
}

// ---- tespit ----

// detect updates the rule and novelty signals (after the indexing round, with the same lock).
func (s *AnalysisService) detect(ctx context.Context) (int, error) {
	rules, err := s.loadRules(ctx)
	if err != nil {
		log.Printf("[analysis] could not read the rule catalog, continuing with the built-in rules: %v", err)
	}
	// The XSS rule looks at the decision table (analytics_xss.go): candidates whose pattern samples have no decision are first given to libinjection.
	if err := confirmXSS(ctx, s.a.GM.Repo.Conn, xssCandidatesTemplatesSQL(), xssCandidatePattern); err != nil {
		log.Printf("[analysis] could not decide on XSS (the rule is applied with the previous decisions this round): %v", err)
	}
	total := 0
	for _, r := range rules {
		if !r.Enabled || r.cond == nil {
			continue
		}
		n, err := s.detectRule(ctx, r)
		if err != nil {
			log.Printf("[analysis] could not apply rule %s: %v", r.ID, err)
			continue
		}
		total += n
	}
	// The novelty signal is model-free (2.0.80): it also works while the embedding engine is off.
	if err := s.rescoreNovelty(ctx); err != nil {
		return total, err
	}
	n, err := s.detectNovelty(ctx)
	total += n
	if err != nil {
		return total, err
	}
	return total, nil
}

func (s *AnalysisService) detectRule(ctx context.Context, r ThreatRule) (int, error) {
	q := &secQB{}
	cond := r.cond(q)
	conn := s.a.GM.Repo.Conn
	// Only new rows or rows whose last-seen has advanced are written; the first detection moment is kept.
	stmt := `INSERT INTO ` + threatSignals + ` (kind, rule_id, entity_kind, entity, template_hash, severity, score, distance, nearest_hash, first_seen, last_seen, events, detected_at, updated_at)
	SELECT '` + signalRule + `', ?, e.entity_kind, e.entity, e.template_hash, ?, ?, 0, 0, e.first_seen, e.last_seen, e.events,
		if(o.detected_at > toDateTime64('2001-01-01 00:00:00', 3), o.detected_at, now64(3)), now64(3)
	FROM (` + templateEntitiesView + `) AS e
	LEFT JOIN (SELECT entity_kind, entity, template_hash, detected_at, last_seen FROM ` + threatSignals + ` FINAL WHERE kind = '` + signalRule + `' AND rule_id = ?) AS o
		ON o.entity_kind = e.entity_kind AND o.entity = e.entity AND o.template_hash = e.template_hash
	WHERE e.last_seen > o.last_seen
		AND e.template_hash IN (SELECT template_hash FROM ` + ruleSource() + ` WHERE ` + cond + `)`
	// Argument order: first the parameters of the SELECT and of the LEFT JOIN, those of the condition last (subquery).
	ordered := append([]any{r.ID, r.Severity, severityScore(r.Severity), r.ID}, q.args...)
	before, _ := s.signalCount(ctx, signalRule, r.ID)
	if err := conn.Exec(ctx, stmt, ordered...); err != nil {
		return 0, err
	}
	after, _ := s.signalCount(ctx, signalRule, r.ID)
	if after > before {
		return int(after - before), nil
	}
	return 0, nil
}

func (s *AnalysisService) signalCount(ctx context.Context, kind, rule string) (uint64, error) {
	var n uint64
	err := s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT count() FROM `+threatSignals+` FINAL WHERE kind = ? AND rule_id = ?`, kind, rule).Scan(&n)
	return n, err
}

// Novelty calibration (2.0.80, model-free). Lab measurement (4,944 candidates): of the 106 signals given "high" by embedding distance, 72 were management
// tool noise (desc, @@trancount, version queries) and the distance did not separate risk (critical vs noise AUC 0.50). The new rule:
//   - Almost identical: text distance to a known pattern of the entity under noveltyNearDup ("name=?" instead of "id=?") -> "info", hidden in the list.
//     ngramDistance (4-gram) is strongly correlated with embedding distance (lab: r = 0.90); the 0.10 threshold is the equivalent of the embedding's 0.05 threshold.
//   - Session and setting commands (SET, USE, a lone BEGIN/END, SHOW VARIABLES..., DESC, EXPLAIN, ALTER SESSION, reading version/session
//     information) -> "info". Discovery commands such as SHOW TABLES are not counted as session.
//   - Severity comes from what the pattern does (noveltyRisk): privilege/account change, permanent delete, TRUNCATE, unconditional bulk change, operating system
//     command and file access, timing functions, server setting, turning off auditing -> "high"; schema change, data write, bulk transfer and
//     system catalog/privilege discovery -> "medium"; other queries -> "low". Lab: all 38 high signals were real privilege/delete/bulk change.
//   - The entity's norm: one that in the last noveltyChurnDays days runs noveltyChurnHigh or more new patterns (a management tool, a human) gets at most "low";
//     noveltyChurnMid or more drops one level. System/service accounts and telemetry tools get at most "low".
const (
	noveltyNearDup   = 0.10
	noveltyChurnDays = 30
	noveltyChurnMid  = 10
	noveltyChurnHigh = 20
	noveltyTextLen   = 1000 // the first this many characters of the pattern text for ngramDistance
	// noveltyCalib: the version of the novelty calibration; written to every novelty row (calib). Rows written with an older version are deleted every round
	// and rewritten with the new rules (rescoreNovelty). Incremented when the calibration changes.
	noveltyCalib uint8 = 4
)

var (
	noveltySessionRE = regexp.MustCompile(`(?i)^\s*((SET|DECLARE|USE|PRINT|COMMIT|ROLLBACK|SAVEPOINT|RELEASE\s+SAVEPOINT|BEGIN\s+(TRAN|TRANSACTION|WORK)|START\s+TRANSACTION|SESSION_STARTED|SHOW\s+(VARIABLES|STATUS|WARNINGS|ERRORS)|DESC|DESCRIBE|EXPLAIN|ALTER\s+SESSION|DISCARD|RESET|LISTEN|UNLISTEN|DEALLOCATE)\b|(BEGIN|END)\s*;?\s*$|SELECT\s+(@@\w+|version\s*\(\s*\)|current_\w+(\s*\(\s*\))?|session_user|user\s*\(\s*\)|database\s*\(\s*\)|pg_is_in_recovery\s*\(\s*\)|now\s*\(\s*\))\s*;?\s*$)`)
	noveltyServiceRE = regexp.MustCompile(secSystemRE + `|(?i)(ceip|telemetry)`)
	// noveltyHighRE: privilege/account, permanent delete, OS command and file, timing, server setting, turning off auditing, NoSQL user/delete commands.
	noveltyHighRE      = regexp.MustCompile(`(?i)^\s*(GRANT|REVOKE|CREATE\s+(USER|LOGIN|ROLE)|ALTER\s+(USER|LOGIN|ROLE|SERVER\s+ROLE|SYSTEM)|DROP\s+(USER|LOGIN|ROLE|TABLE|DATABASE|SCHEMA|VIEW|PROCEDURE|FUNCTION|TRIGGER|COLLECTION)|TRUNCATE)\b|xp_cmdshell|sp_OACreate|sp_add(srv)?rolemember|sp_configure|INTO\s+(OUT|DUMP)FILE|LOAD\s+DATA|FROM\s+PROGRAM|load_file\s*\(|pg_read_(binary_)?file|pg_sleep|\bsleep\s*\(|WAITFOR\s+DELAY|benchmark\s*\(|SET\s+GLOBAL|\bNOAUDIT\b|STATE\s*=\s*OFF|\.(createUser|dropUser|dropDatabase|grantRolesToUser|updateUser)\(`)
	noveltyMassWriteRE = regexp.MustCompile(`(?i)^\s*(DELETE(\s+FROM)?\s+\S+|UPDATE\s+\S+\s+SET\s)`)
	noveltyWhereRE     = regexp.MustCompile(`(?i)\bWHERE\b`)
	noveltyTempRE      = regexp.MustCompile(`(?i)^\s*(DELETE\s+(FROM\s+)?|UPDATE\s+)[\[\"]?[#@]`)
	// noveltyMediumRE: schema change, data write, bulk transfer, system catalog and privilege discovery.
	noveltyMediumRE = regexp.MustCompile(`(?i)^\s*(CREATE|ALTER|DROP|COPY|BULK|MERGE|INSERT|UPDATE|DELETE|REPLACE|RENAME|UPSERT)\b|information_schema|\bsys\.|pg_catalog|\bmysql\.(user|db)\b|\bdba_\w+|\ball_users\b|\bv\$\w+|pg_authid|pg_shadow|sql_logins|server_principals|database_permissions|_priv\b|\bSELECT\b.*\bINTO\s+[#@\w]|\.(insert|update|delete|remove|createIndex|createCollection|aggregate)\(`)
)

// noveltyRisk: the severity level by what the pattern does (0 session/setting, 1 ordinary, 2 change/discovery, 3 high risk).
func noveltyRisk(text string) int {
	switch {
	case noveltySessionRE.MatchString(text):
		return 0
	case noveltyHighRE.MatchString(text),
		noveltyMassWriteRE.MatchString(text) && !noveltyWhereRE.MatchString(text) && !noveltyTempRE.MatchString(text):
		return 3
	case noveltyMediumRE.MatchString(text):
		return 2
	}
	return 1
}

// noveltySeverity: the risk class, text distance (1 - similarity; the almost-identical distinction), the number of new patterns of the entity in the recent past (recent)
// and the service account. The score is for ordering: severity level + distance.
func noveltySeverity(distance float64, recent int, risk int, service bool) (string, float32) {
	score := float32(min(100, max(0, float64(risk)*25+distance*25)))
	if risk == 0 || distance < noveltyNearDup {
		return "info", score
	}
	level := risk
	switch {
	case recent >= noveltyChurnHigh:
		level = 1
	case recent >= noveltyChurnMid && level > 1:
		level--
	}
	if service {
		level = 1
	}
	return [...]string{"", "low", "medium", "high"}[level], score
}

// rescoreNovelty: deletes the novelty signals written with an older calibration; later rounds rewrite them with the new rules (detected_at becomes that
// round's time). A per-row version instead of a one-time marker: while versions are mixed in the cluster (a patch is first installed on one node) the old-code node
// rewrote the deleted signals with the old rules and, because the marker had been written, it was not corrected (2.0.40 lab: 243 -> ~90 instead of 156). Rows
// written by the old node carry calib = 0: they are deleted every round and rewritten by the new node.
func (s *AnalysisService) rescoreNovelty(ctx context.Context) error {
	conn := s.a.GM.Repo.Conn
	var stale uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM `+threatSignals+` WHERE kind = '`+signalNewTemplate+`' AND calib < ?`, noveltyCalib).Scan(&stale); err != nil || stale == 0 {
		return err
	}
	if err := conn.Exec(ctx, `DELETE FROM `+threatSignals+` WHERE kind = '`+signalNewTemplate+`' AND calib < ?`, noveltyCalib); err != nil {
		return fmt.Errorf("eski yenilik sinyalleri silinemedi: %w", err)
	}
	log.Printf("[analysis] %d novelty signals will be re-scored with the new calibration (%d)", stale, noveltyCalib)
	return nil
}

type noveltyCandidate struct {
	kind, entity  string
	hash, nearest uint64
	sim           float64
	first, last   time.Time
	events        uint64
	recent        uint64
	text          string // pattern text (for the risk class)
}

// detectNovelty: the SQL patterns the entity ran for the first time after its baseline has formed (the whole history; at most
// analysisNoveltyBatch candidates per round, the rest in later rounds). Model-free: the nearest known pattern is found by text similarity (ngramDistance).
func (s *AnalysisService) detectNovelty(ctx context.Context) (int, error) {
	conn := s.a.GM.Repo.Conn
	q := `WITH ents AS (` + templateEntitiesView + `),
	base AS (SELECT entity_kind, entity, min(first_seen) AS since, count() AS n FROM ents GROUP BY entity_kind, entity),
	tx AS (SELECT template_hash, substring(normalizeQuery(sample), 1, ` + strconv.Itoa(noveltyTextLen) + `) AS t FROM (` + sqlTemplateView + `) WHERE ` + sqlTemplateIsSQL + `),
	cand AS (
		SELECT c.entity_kind AS entity_kind, c.entity AS entity, c.template_hash AS template_hash, c.first_seen AS first_seen, c.last_seen AS last_seen, c.events AS events
		FROM ents AS c INNER JOIN base AS b ON b.entity_kind = c.entity_kind AND b.entity = c.entity
		WHERE b.since < c.first_seen - INTERVAL ` + strconv.Itoa(analysisBaselineDays) + ` DAY AND b.n >= ` + strconv.Itoa(analysisBaselineMin) + `
			AND c.template_hash IN (SELECT template_hash FROM tx)
			AND (c.entity_kind, c.entity, c.template_hash) NOT IN (SELECT entity_kind, entity, template_hash FROM ` + threatSignals + ` FINAL WHERE kind = '` + signalNewTemplate + `')
		LIMIT ` + strconv.Itoa(analysisNoveltyBatch) + `)
	SELECT cand.entity_kind, cand.entity, cand.template_hash, argMax(k.template_hash, sim) AS nearest, max(sim) AS best,
		any(cand.first_seen), any(cand.last_seen), any(cand.events),
		uniqExactIf(k.template_hash, k.first_seen >= cand.first_seen - INTERVAL ` + strconv.Itoa(noveltyChurnDays) + ` DAY) AS recent, any(t1.t)
	FROM cand
	INNER JOIN ents AS k ON k.entity_kind = cand.entity_kind AND k.entity = cand.entity
	INNER JOIN tx AS t1 ON t1.template_hash = cand.template_hash
	INNER JOIN tx AS t2 ON t2.template_hash = k.template_hash
	ARRAY JOIN [1 - ngramDistanceCaseInsensitiveUTF8(t1.t, t2.t)] AS sim
	WHERE k.template_hash != cand.template_hash AND k.first_seen < cand.first_seen
	GROUP BY cand.entity_kind, cand.entity, cand.template_hash
	SETTINGS max_execution_time = 600, join_algorithm = 'hash'`
	rows, err := conn.Query(ctx, q)
	if err != nil {
		return 0, fmt.Errorf("yenilik adayları okunamadı: %w", err)
	}
	var cands []noveltyCandidate
	for rows.Next() {
		var c noveltyCandidate
		if err := rows.Scan(&c.kind, &c.entity, &c.hash, &c.nearest, &c.sim, &c.first, &c.last, &c.events, &c.recent, &c.text); err != nil {
			rows.Close()
			return 0, err
		}
		cands = append(cands, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(cands) == 0 {
		return 0, nil
	}
	batch, err := conn.PrepareBatch(ctx, `INSERT INTO `+threatSignals+` (kind, rule_id, entity_kind, entity, template_hash, severity, score, distance, nearest_hash, first_seen, last_seen, events, detected_at, updated_at, calib)`)
	if err != nil {
		return 0, err
	}
	now := time.Now().UTC()
	for _, c := range cands {
		d := 1 - c.sim
		sev, score := noveltySeverity(d, int(c.recent), noveltyRisk(c.text), noveltyServiceRE.MatchString(c.entity))
		if err := batch.Append(signalNewTemplate, "", c.kind, c.entity, c.hash, sev, score, float32(d), c.nearest, c.first, c.last, c.events, now, now, noveltyCalib); err != nil {
			return 0, err
		}
	}
	if err := batch.Send(); err != nil {
		return 0, err
	}
	return len(cands), nil
}

// ---- okuma ----

// ThreatSignal is a signal shown on the screen.
type ThreatSignal struct {
	Kind            string    `json:"kind"`
	RuleID          string    `json:"rule_id,omitempty"`
	RuleName        string    `json:"rule_name,omitempty"`
	EntityKind      string    `json:"entity_kind"`
	Entity          string    `json:"entity"`
	TemplateHash    string    `json:"template_hash"`
	Template        string    `json:"template"`
	SampleSQL       string    `json:"sample_sql"`
	Verb            string    `json:"verb"`
	Assets          []string  `json:"assets"`
	Severity        string    `json:"severity"`
	Score           float64   `json:"score"`
	Distance        float64   `json:"distance,omitempty"`
	NearestTemplate string    `json:"nearest_template,omitempty"`
	FirstSeen       time.Time `json:"first_seen"`
	LastSeen        time.Time `json:"last_seen"`
	Events          uint64    `json:"events"`
	DetectedAt      time.Time `json:"detected_at"`
}

type signalQuery struct {
	Kind, Severity, EntityKind, Entity, Rule string
	Days, Limit, Offset                      int
	// From/To: the dashboard's time window (Dashboards > Security). New behaviour is counted if its first sighting is inside the window; a rule hit is counted if its activity
	// intersects the window. When given, Days is not used.
	From, To time.Time
	// Feedback: the false-positive exceptions (analysis_feedback.go); matching signals are not counted or listed.
	Feedback []SignalFeedback
}

// windowWhere: when From/To are given, the condition for the signal to count in the window.
func (q signalQuery) windowWhere() (string, []any) {
	if q.From.IsZero() || q.To.IsZero() {
		return "", nil
	}
	return "((kind = ? AND first_seen >= ? AND first_seen < ?) OR (kind = ? AND last_seen >= ? AND first_seen < ?))",
		[]any{signalNewTemplate, q.From, q.To, signalRule, q.From, q.To}
}

// signalWhere: the common condition of the signal list and its counts (signals of open rules and of new behaviour, filters, window) and the rule names.
func signalWhere(q signalQuery, rules []ThreatRule) ([]string, []any, map[string]string) {
	enabled := []string{""}
	names := map[string]string{}
	for _, r := range rules {
		names[r.ID] = r.Name
		if r.Enabled {
			enabled = append(enabled, r.ID)
		}
	}
	where := []string{"rule_id IN ?"}
	args := []any{enabled}
	if w, wargs := q.windowWhere(); w != "" {
		where = append(where, w)
		args = append(args, wargs...)
	} else if q.Days > 0 {
		where = append(where, "last_seen >= now64(3) - INTERVAL ? DAY")
		args = append(args, q.Days)
	}
	add := func(c string, v any) {
		where = append(where, c)
		args = append(args, v)
	}
	if q.Kind != "" {
		add("kind = ?", q.Kind)
	}
	if q.EntityKind != "" {
		add("entity_kind = ?", q.EntityKind)
	}
	if q.Entity != "" {
		add("positionCaseInsensitiveUTF8(entity, ?) > 0", q.Entity)
	}
	if q.Rule != "" {
		add("rule_id = ?", q.Rule)
	}
	if fw, fargs := feedbackWhere(q.Feedback); fw != "" {
		where = append(where, fw)
		args = append(args, fargs...)
	}
	return where, args, names
}

// signalTotals: the number by type and the total of the signals listed in the window (those whose severity is not "info" or is the requested severity).
func (s *AnalysisService) signalTotals(ctx context.Context, q signalQuery, rules []ThreatRule) (map[string]uint64, uint64, error) {
	ctx = feedbackQueryCtx(ctx)
	where, args, _ := signalWhere(q, rules)
	sev := " AND severity != 'info'"
	if q.Severity != "" {
		sev = " AND severity = ?"
		args = append(args, q.Severity)
	}
	rows, err := s.a.GM.Repo.Conn.Query(ctx, `SELECT kind, count() FROM `+threatSignals+` FINAL WHERE `+strings.Join(where, " AND ")+sev+` GROUP BY kind`, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	byKind := map[string]uint64{signalNewTemplate: 0, signalRule: 0}
	var total uint64
	for rows.Next() {
		var kind string
		var n uint64
		if err := rows.Scan(&kind, &n); err != nil {
			return nil, 0, err
		}
		byKind[kind] = n
		total += n
	}
	return byKind, total, rows.Err()
}

func (s *AnalysisService) listSignals(ctx context.Context, q signalQuery, rules []ThreatRule) ([]ThreatSignal, map[string]uint64, error) {
	ctx = feedbackQueryCtx(ctx)
	where, args, names := signalWhere(q, rules)
	// "info" (almost identical pattern) is listed only when explicitly requested; it appears in the counts.
	sevWhere := " AND severity != 'info'"
	if q.Severity != "" {
		sevWhere = " AND severity = ?"
	}
	conn := s.a.GM.Repo.Conn
	counts := map[string]uint64{}
	crows, err := conn.Query(ctx, `SELECT severity, count() FROM `+threatSignals+` FINAL WHERE `+strings.Join(where, " AND ")+` GROUP BY severity`, args...)
	if err != nil {
		return nil, nil, err
	}
	for crows.Next() {
		var sev string
		var n uint64
		if crows.Scan(&sev, &n) == nil {
			counts[sev] = n
		}
	}
	crows.Close()
	listArgs := append([]any{}, args...)
	if q.Severity != "" {
		listArgs = append(listArgs, q.Severity)
	}
	listArgs = append(listArgs, q.Limit, q.Offset)
	rows, err := conn.Query(ctx, `SELECT s.kind, s.rule_id, s.entity_kind, s.entity, toString(s.template_hash), t.template, t.sample, t.verb, t.assets,
		s.severity, s.score, s.distance, ifNull(n.template, ''), s.first_seen, s.last_seen, s.events, s.detected_at
	FROM (SELECT * FROM `+threatSignals+` FINAL WHERE `+strings.Join(where, " AND ")+sevWhere+`) AS s
	LEFT JOIN (SELECT template_hash, normalizeQuery(sample) AS template, substring(sample, 1, 2000) AS sample, verb, assets FROM (`+sqlTemplateView+`)) AS t ON t.template_hash = s.template_hash
	LEFT JOIN (SELECT template_hash, normalizeQuery(sample) AS template FROM (`+sqlTemplateView+`)) AS n ON n.template_hash = s.nearest_hash AND s.nearest_hash != 0
	ORDER BY multiIf(s.severity = 'high', 3, s.severity = 'medium', 2, 1) DESC, s.last_seen DESC, s.entity, s.template_hash LIMIT ? OFFSET ?
	SETTINGS join_use_nulls = 1`, listArgs...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	out := []ThreatSignal{}
	for rows.Next() {
		var g ThreatSignal
		var score, dist float32
		var tpl, sample, verb *string
		var assets []string
		if err := rows.Scan(&g.Kind, &g.RuleID, &g.EntityKind, &g.Entity, &g.TemplateHash, &tpl, &sample, &verb, &assets,
			&g.Severity, &score, &dist, &g.NearestTemplate, &g.FirstSeen, &g.LastSeen, &g.Events, &g.DetectedAt); err != nil {
			return nil, nil, err
		}
		g.Template, g.SampleSQL, g.Verb, g.Assets = deref(tpl), deref(sample), deref(verb), assets
		if g.Assets == nil {
			g.Assets = []string{}
		}
		g.Score, g.Distance = float64(score), float64(dist)
		g.RuleName = names[g.RuleID]
		g.FirstSeen, g.LastSeen, g.DetectedAt = g.FirstSeen.UTC(), g.LastSeen.UTC(), g.DetectedAt.UTC()
		out = append(out, g)
	}
	return out, counts, rows.Err()
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (s *AnalysisService) ruleHits(ctx context.Context, days int) map[string]uint64 {
	out := map[string]uint64{}
	rows, err := s.a.GM.Repo.Conn.Query(ctx, `SELECT if(kind = '`+signalRule+`', rule_id, kind), count() FROM `+threatSignals+` FINAL
		WHERE severity != 'info' AND (? = 0 OR last_seen >= now64(3) - INTERVAL ? DAY) GROUP BY 1`, days, days)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var n uint64
		if rows.Scan(&k, &n) == nil {
			out[k] = n
		}
	}
	return out
}

// ---- rule management ----

type ruleInput struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Pattern     string `json:"pattern"`
	Severity    string `json:"severity"`
	Enabled     *bool  `json:"enabled"`
}

func validateRuleInput(in ruleInput, custom bool) error {
	if in.Severity != "" && in.Severity != "low" && in.Severity != "medium" && in.Severity != "high" {
		return errL("önem low, medium ya da high olmalı", "severity must be low, medium or high")
	}
	if !custom {
		return nil
	}
	if n := len([]rune(strings.TrimSpace(in.Name))); n == 0 || n > 120 {
		return errL("kural adı 1–120 karakter olmalı", "the rule name must be 1–120 characters")
	}
	if len(in.Description) > 1000 {
		return errL("açıklama en çok 1000 karakter olabilir", "the description can be at most 1000 characters")
	}
	p := strings.TrimSpace(in.Pattern)
	if p == "" || len(p) > 2000 {
		return errL("düzenli ifade 1–2000 karakter olmalı", "the pattern must be 1–2000 characters")
	}
	// ClickHouse match() also uses RE2: an expression Go can compile is valid there too (non-RE2 constructs such as backreferences are rejected).
	if _, err := regexp.Compile(p); err != nil {
		return errLf("düzenli ifade geçersiz (RE2): %v", "the pattern is not a valid RE2 expression: %v", err)
	}
	return nil
}

func newRuleID(name string) string {
	b := strings.Builder{}
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '_':
			b.WriteByte('_')
		}
	}
	base := strings.Trim(b.String(), "_")
	if len(base) > 32 {
		base = base[:32]
	}
	if base == "" {
		base = "rule"
	}
	return "custom_" + base + "_" + strconv.FormatInt(time.Now().UnixNano()%1_000_000, 36)
}

func (s *AnalysisService) createRule(ctx context.Context, in ruleInput, actor string) (ThreatRule, error) {
	db := s.a.GM.getDB()
	if db == nil {
		return ThreatRule{}, errNoDB
	}
	if in.Severity == "" {
		in.Severity = "medium"
	}
	id := newRuleID(in.Name)
	if !ruleIDRe.MatchString(id) {
		return ThreatRule{}, errL("kural kimliği üretilemedi", "a rule ID could not be made")
	}
	enabled := in.Enabled == nil || *in.Enabled
	_, err := db.ExecContext(ctx, `INSERT INTO threat_rules (id, builtin, name, description, pattern, severity, enabled, created_by, updated_by)
		VALUES ($1, FALSE, $2, $3, $4, $5, $6, $7, $7)`, id, strings.TrimSpace(in.Name), strings.TrimSpace(in.Description), strings.TrimSpace(in.Pattern), in.Severity, enabled, actor)
	if err != nil {
		return ThreatRule{}, err
	}
	s.poke()
	return s.ruleByID(ctx, id)
}

func (s *AnalysisService) ruleByID(ctx context.Context, id string) (ThreatRule, error) {
	rules, err := s.loadRules(ctx)
	if err != nil {
		return ThreatRule{}, err
	}
	for _, r := range rules {
		if r.ID == id {
			return r, nil
		}
	}
	return ThreatRule{}, errRuleNotFound
}

var errRuleNotFound = errors.New("kural bulunamadı")

func (s *AnalysisService) updateRule(ctx context.Context, id string, in ruleInput, actor string) (ThreatRule, error) {
	db := s.a.GM.getDB()
	if db == nil {
		return ThreatRule{}, errNoDB
	}
	cur, err := s.ruleByID(ctx, id)
	if err != nil {
		return ThreatRule{}, err
	}
	if cur.Builtin {
		// Only the on/off state of a built-in rule changes.
		if in.Enabled == nil {
			return cur, nil
		}
		_, err = db.ExecContext(ctx, `INSERT INTO threat_rules (id, builtin, enabled, created_by, updated_by) VALUES ($1, TRUE, $2, $3, $3)
			ON CONFLICT (id) DO UPDATE SET enabled = EXCLUDED.enabled, updated_at = NOW(), updated_by = EXCLUDED.updated_by`, id, *in.Enabled, actor)
	} else {
		if in.Name == "" {
			in.Name = cur.Name
		}
		if in.Pattern == "" {
			in.Pattern = cur.Pattern
		}
		if in.Severity == "" {
			in.Severity = cur.Severity
		}
		if err := validateRuleInput(in, true); err != nil {
			return ThreatRule{}, err
		}
		enabled := cur.Enabled
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		_, err = db.ExecContext(ctx, `UPDATE threat_rules SET name = $2, description = $3, pattern = $4, severity = $5, enabled = $6, updated_at = NOW(), updated_by = $7
			WHERE id = $1 AND NOT builtin`, id, strings.TrimSpace(in.Name), strings.TrimSpace(in.Description), strings.TrimSpace(in.Pattern), in.Severity, enabled, actor)
		if err == nil && (in.Pattern != cur.Pattern || in.Severity != cur.Severity) {
			// The condition or severity changed: the old hits are deleted, the next round recomputes.
			s.dropRuleSignals(ctx, id)
		}
	}
	if err != nil {
		return ThreatRule{}, err
	}
	s.poke()
	return s.ruleByID(ctx, id)
}

func (s *AnalysisService) deleteRule(ctx context.Context, id string) error {
	db := s.a.GM.getDB()
	if db == nil {
		return errNoDB
	}
	res, err := db.ExecContext(ctx, `DELETE FROM threat_rules WHERE id = $1 AND NOT builtin`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errRuleNotFound
	}
	s.dropRuleSignals(ctx, id)
	return nil
}

func (s *AnalysisService) dropRuleSignals(ctx context.Context, id string) {
	if err := s.a.GM.Repo.Conn.Exec(ctx, `ALTER TABLE `+threatSignals+` DELETE WHERE kind = ? AND rule_id = ?`, signalRule, id); err != nil {
		log.Printf("[analysis] could not delete the hits of rule %s: %v", id, err)
	}
}

// ---- HTTP ----

func (a *Assurance) registerSignalRoutes(mux *http.ServeMux, cap func(http.HandlerFunc) http.HandlerFunc) {
	s := a.Analysis
	mux.HandleFunc("GET /api/v1/analysis/signals", cap(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, analysisReaderRoles...); !ok {
			return
		}
		v := r.URL.Query()
		q := signalQuery{Kind: v.Get("kind"), Severity: v.Get("severity"), EntityKind: v.Get("entity_kind"), Entity: strings.TrimSpace(v.Get("entity")), Rule: v.Get("rule"), Days: analysisLookbackDays, Limit: 200}
		if q.Kind != "" && q.Kind != signalNewTemplate && q.Kind != signalRule {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("bilinmeyen sinyal türü", "unknown signal kind"))
			return
		}
		if q.Severity != "" && q.Severity != "info" && q.Severity != "low" && q.Severity != "medium" && q.Severity != "high" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("bilinmeyen önem", "unknown severity"))
			return
		}
		if q.EntityKind != "" && q.EntityKind != "user" && q.EntityKind != "program" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("bilinmeyen varlık türü", "unknown entity kind"))
			return
		}
		if n, err := strconv.Atoi(v.Get("days")); err == nil && n >= 0 {
			q.Days = signalLookbackDays(n)
		}
		if n, err := strconv.Atoi(v.Get("limit")); err == nil && n >= 1 {
			q.Limit = min(n, 1000)
		}
		if n, err := strconv.Atoi(v.Get("offset")); err == nil && n >= 0 {
			q.Offset = n
		}
		// Dashboards > Security: the dashboard's time window (hours=... or from/to) is given; signals outside the window are not counted.
		if v.Get("hours") != "" || v.Get("from") != "" {
			rg := parseDashRange(r)
			q.From, q.To = rg.From, rg.To
		}
		if !s.chReady() {
			writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("ClickHouse bağlantısı yok", "no ClickHouse connection"))
			return
		}
		if err := s.ensureSchema(r.Context()); err != nil {
			writeJSONErrorFrom(w, http.StatusBadGateway, err)
			return
		}
		rules, _ := s.loadRules(r.Context())
		q.Feedback, _ = s.loadFeedback(r.Context())
		byKind, total, err := s.signalTotals(r.Context(), q, rules)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("sinyaller okunamadı: ", "signals could not be read: ", err))
			return
		}
		// summary=1: only the counts (the dashboard's detection category cards).
		if v.Get("summary") == "1" {
			writeJSON(w, http.StatusOK, map[string]any{"by_kind": byKind, "total": total})
			return
		}
		sigs, counts, err := s.listSignals(r.Context(), q, rules)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("sinyaller okunamadı: ", "signals could not be read: ", err))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"signals": sigs, "counts": counts, "by_kind": byKind, "total": total, "limit": q.Limit, "offset": q.Offset, "days": q.Days})
	}))
	mux.HandleFunc("GET /api/v1/analysis/rules", cap(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, analysisReaderRoles...); !ok {
			return
		}
		rules, err := s.loadRules(r.Context())
		if err != nil {
			writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("kurallar okunamadı: ", "rules could not be read: ", err))
			return
		}
		if s.chReady() && s.ensureSchema(r.Context()) == nil {
			days := 0
			if n, err := strconv.Atoi(r.URL.Query().Get("days")); err == nil && n >= 0 && n <= 3650 {
				days = n
			}
			hits := s.ruleHits(r.Context(), days)
			for i := range rules {
				rules[i].Hits = hits[rules[i].ID]
			}
		}
		sort.SliceStable(rules, func(i, j int) bool { return rules[i].Builtin && !rules[j].Builtin })
		writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
	}))
	mux.HandleFunc("POST /api/v1/analysis/rules", cap(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, auth.RoleAdmin)
		if !ok {
			return
		}
		var in ruleInput
		if !decodeJSON(w, r, &in) {
			return
		}
		if err := validateRuleInput(in, true); err != nil {
			writeJSONErrorFrom(w, http.StatusBadRequest, err)
			return
		}
		rule, err := s.createRule(r.Context(), in, u.Username)
		if err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		a.auditReq(r, AuditCatConfig, "threat_rule_created", "success", "threat_rule", rule.ID, map[string]any{"name": rule.Name, "severity": rule.Severity})
		writeJSON(w, http.StatusCreated, rule)
	}))
	mux.HandleFunc("PUT /api/v1/analysis/rules/{id}", cap(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, auth.RoleAdmin)
		if !ok {
			return
		}
		var in ruleInput
		if !decodeJSON(w, r, &in) {
			return
		}
		if err := validateRuleInput(in, false); err != nil {
			writeJSONErrorFrom(w, http.StatusBadRequest, err)
			return
		}
		rule, err := s.updateRule(r.Context(), r.PathValue("id"), in, u.Username)
		if errors.Is(err, errRuleNotFound) {
			writeJSONErrorLoc(w, http.StatusNotFound, L("kural bulunamadı", "rule not found"))
			return
		}
		if err != nil {
			writeJSONErrorFrom(w, http.StatusBadRequest, err)
			return
		}
		a.auditReq(r, AuditCatConfig, "threat_rule_updated", "success", "threat_rule", rule.ID, map[string]any{"enabled": rule.Enabled, "severity": rule.Severity})
		writeJSON(w, http.StatusOK, rule)
	}))
	mux.HandleFunc("DELETE /api/v1/analysis/rules/{id}", cap(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
			return
		}
		id := r.PathValue("id")
		if err := s.deleteRule(r.Context(), id); errors.Is(err, errRuleNotFound) {
			writeJSONErrorLoc(w, http.StatusNotFound, L("özel kural bulunamadı (yerleşik kurallar silinemez, kapatılır)", "custom rule not found (built-in rules cannot be deleted, only turned off)"))
			return
		} else if err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		a.auditReq(r, AuditCatConfig, "threat_rule_deleted", "success", "threat_rule", id, nil)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))
}

// signalLookbackDays: the relative window of the signal list (days). There is no all-time (2.0.98): 0 (the old "whole history") and values
// above 365 count as the last 1 year; anything older is requested with from/to.
func signalLookbackDays(n int) int {
	if maxDays := db.MaxWindowHours / 24; n <= 0 || n > maxDays {
		return maxDays
	}
	return n
}
