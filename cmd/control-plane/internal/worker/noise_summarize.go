// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/noisefp"
	"github.com/qubesight/control-plane/internal/sensitive"
	"github.com/segmentio/kafka-go"
)

// Noise management - QubeSight-side "Summarize" (docs/ACTIONABLE_ALERTS.md, "QubeSight side").
//
// While an active noise rule exists (PostgreSQL qs_noise_rules: an approved suggestion, a manually created rule, or a sudden burst in automatic mode), for every
// PATTERN (same bucket values + same SQL fingerprint, internal/noisefp) that fits the rule's bucket (DB user + client IP + source program [+ server IP + service name]; an empty field is a wildcard) and
// optional SQL pattern, the first N rows of each minute (sql_timestamp) are written as they are,
// and the rest of that minute is collected in a SINGLE summary row. The summary row carries the fields of the first folded row; event_count = number of folded events
// (execution counter: reports, the dashboards' execution counts and alarms read sum(event_count) - the same
// meaning as the DB_ACCESS rows of the Guardium archive), additional_info starts with '{"qs_summary":{...}' (first/last time, Kafka positions, rule, pattern). The detail of each folded row is
// lost (user approval); no row without approval is folded.
//
// Never folded (the class that needs review, same as EE-13): every request type other than DB_SQL (policy violation, session/login, exception),
// failed or erroring statements, DDL/DCL/ADMIN/authentication and unrecognised (UNKNOWN) statements, rows that hit a DB_ALERT rule,
// protected DB users (the pattern in the Noise management settings) and statements touching high/critical sensitive objects.
//
// Crash and redelivery (Kafka at least once): the decision is stored on each row (a retry of the same batch produces the same decision and the same summary
// rows; the summary's log_id is derived from the pattern + partition + the Kafka position of the first folded message). When the process restarts or a partition
// is taken over from another worker (every partition that does not continue from the last committed position in this process is "fresh") for the first batch of that partition:
// messages at positions covered by summary rows in ClickHouse were already counted (skipped), messages whose own log_id is in the table were
// fully written in the earlier delivery (written in full again: ReplacingMergeTree deduplicates). Thus no event is counted twice; in the worst case
// (because the in-memory minute counters are lost) more than N rows in a minute stay in full.
//
// Cost: when there is no rule (and no rule that ended in the last 3 hours) only a time comparison per batch; when there is a rule, a fingerprint (~1.5 us) and a map update only for rows
// that fit a rule.

const (
	noiseUndecided uint8 = iota
	noiseKeep
	noiseFold
	noiseSkip // already folded into a summary row in an earlier delivery: not rewritten
)

const (
	noiseConfigEvery    = 20 * time.Second
	noiseSensitiveEvery = 5 * time.Minute
	noiseCounterMinutes = 30     // counters older than this many minutes are dropped
	noiseCounterCap     = 200000 // the largest size of the counter map (if exceeded it is reset: more rows stay in full, nothing is lost)
	noiseSummaryPrefix  = `{"qs_summary":`
	noiseSampleChars    = 300
	noiseQuietBatches   = 3 // recovery ends after this many consecutive batches without a trace for the partition in recovery
)

// DefaultKeepPerMinute: rows written in full per pattern per minute (if the rule carries no value of its own).
const DefaultKeepPerMinute = 20

// noiseRule is the active noise rule the worker applies (fields are lowercase; empty = wildcard).
type noiseRule struct {
	ID                                                     int64
	DBUser, ClientIP, SourceProgram, ServerIP, ServiceName string
	FP                                                     string
	Keep                                                   int
}

func (r noiseRule) matches(user, ip, prog, srv, svc, fp string) bool {
	eq := func(want, got string) bool { return want == "" || want == got }
	return eq(r.DBUser, user) && eq(r.ClientIP, ip) && eq(r.SourceProgram, prog) && eq(r.ServerIP, srv) && eq(r.ServiceName, svc) && (r.FP == "" || r.FP == fp)
}

// tupleOnly: does the bucket match without looking at the SQL pattern (so the fingerprint is computed only if needed).
func (r noiseRule) tupleOnly(user, ip, prog, srv, svc string) bool {
	return r.matches(user, ip, prog, srv, svc, r.FP)
}

type noiseConfig struct {
	Rules []noiseRule
	// Recent: there is an active rule or one that ended in the last 3 hours; fresh partitions need a recovery check.
	Recent    bool
	Protected *regexp.Regexp
}

// noiseState is the worker's summarisation state (flushBatch is called from a single goroutine; no lock is needed).
type noiseState struct {
	cfg    noiseConfig
	cfgAt  time.Time
	cfgOK  bool
	sens   map[string]bool
	sensAt time.Time
	counts map[string]int
	next   map[int]int64 // partition -> last committed position in this process + 1
	// lastSeq: Kinesis partition -> sequence number of the last record durably written (checkpointed) in this process.
	lastSeq map[int]string
	// recovering: partitions that carry messages an earlier process may have processed (see recover); quiet: the number of consecutive batches in which no trace was found.
	recovering map[int]bool
	quiet      map[int]int
	disabled   string // if not empty summarisation is disabled (column missing); logged once
	ecCol      atomic.Bool
	ecAt       time.Time
	// test hooks
	loadConfig    func(ctx context.Context) (noiseConfig, error)
	loadSensitive func(ctx context.Context) (map[string]bool, error)
	lookup        noiseLookup
}

// noiseLookup is the two queries that look at ClickHouse for recovery (fake in tests).
type noiseLookup interface {
	summaries(ctx context.Context, from, to time.Time) ([]noiseSummaryRef, error)
	existing(ctx context.Context, from, to time.Time, ids []uuid.UUID) (map[uuid.UUID]bool, error)
}

// noiseSummaryRef is the Kafka position range covered by a summary row in the table.
type noiseSummaryRef struct {
	Key    string // pattern key (see noisePatternKey)
	Part   int
	O1, O2 int64
	I1, I2 int
	S1, S2 string // Kinesis: sequence number (decimal text; O1/O2 are not used)
}

// noiseSummaryMeta is the "qs_summary" object in the summary row's additional_info.
type noiseSummaryMeta struct {
	V       int    `json:"v"`
	Rule    int64  `json:"rule"`
	FP      string `json:"fp"`
	Pattern string `json:"pattern,omitempty"`
	Minute  string `json:"minute"`
	N       uint64 `json:"n"`
	First   string `json:"first"`
	Last    string `json:"last"`
	Keep    int    `json:"keep"`
	Part    int    `json:"p"`
	O1      int64  `json:"o1"`
	I1      int    `json:"i1"`
	O2      int64  `json:"o2"`
	I2      int    `json:"i2"`
	Key     string `json:"k"`
	// S1/S2: sequence number of the first/last record folded on Kinesis sources (does not fit int64; o1/o2 are 0 in this case).
	S1 string `json:"s1,omitempty"`
	S2 string `json:"s2,omitempty"`
}

func (w *IngestionWorker) noiseSt() *noiseState {
	if w.noise == nil {
		w.noise = &noiseState{counts: map[string]int{}, next: map[int]int64{}}
	}
	return w.noise
}

// stampKafka writes the message's Kafka position onto the events decoded from a message (summarisation and recovery use this).
func stampKafka(evs []RawLog, m kafka.Message) {
	for i := range evs {
		evs[i].kPart, evs[i].kOff, evs[i].kIdx, evs[i].kOK = m.Partition, m.Offset, i, true
		evs[i].kTopic, evs[i].kTime = m.Topic, msgMillis(m)
	}
}

// noisePartID is the summarisation "partition" ID for sources other than the main Kafka topic (an Event Hub partition, a Kinesis shard): derived from
// the source + partition name, greater than 2^30 (does not collide with the main topic's partition numbers) and stable across processes (recovery uses this).
func noisePartID(scope string) int {
	h := fnv.New32a()
	h.Write([]byte(scope))
	return 1<<30 | int(h.Sum32()&0x3fffffff)
}

// stampEventHub: writes the partition (integration + partition) and Kafka position onto the events decoded from an Event Hub message.
func stampEventHub(evs []RawLog, integID string, m kafka.Message) {
	part := noisePartID("eventhub:" + integID + "/" + strconv.Itoa(m.Partition))
	for i := range evs {
		evs[i].kPart, evs[i].kOff, evs[i].kIdx, evs[i].kOK = part, m.Offset, i, true
	}
}

// stampKinesis: writes the partition (integration + shard) and sequence number onto the events decoded from a Kinesis record.
func stampKinesis(evs []RawLog, part int, seq string) {
	if seq == "" {
		return // a record whose position is unknown is not summarised
	}
	for i := range evs {
		evs[i].kPart, evs[i].kSeq, evs[i].kIdx, evs[i].kOK = part, seq, i, true
	}
}

// seqCmp compares two Kinesis sequence numbers (decimal text without leading zeros) as numbers.
func seqCmp(a, b string) int {
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

// posLEs: position comparison (Kafka position or Kinesis sequence number; the two are not mixed within the same partition) + index within the record.
func posLEs(o1 int64, s1 string, i1 int, o2 int64, s2 string, i2 int) bool {
	if s1 != "" || s2 != "" {
		c := seqCmp(s1, s2)
		return c < 0 || (c == 0 && i1 <= i2)
	}
	return posLE(o1, i1, o2, i2)
}

// ---- configuration ----

func (n *noiseState) refresh(ctx context.Context, w *IngestionWorker) {
	if time.Since(n.cfgAt) >= noiseConfigEvery || !n.cfgOK {
		n.cfgAt = time.Now()
		load := n.loadConfig
		if load == nil {
			load = loadNoiseConfigPG
		}
		if cfg, err := load(ctx); err == nil {
			if len(cfg.Rules) != len(n.cfg.Rules) {
				log.Printf("[noise] %d active noise (summarize) rules", len(cfg.Rules))
			}
			n.cfg, n.cfgOK = cfg, true
		} else if !n.cfgOK {
			// If it could not be read at all, no summarisation is done (no row is folded without knowing the rule), but the recovery check is done: the earlier process
			// may have folded rows in these partitions (if a message covered by a summary were rewritten it would be counted twice).
			n.cfg = noiseConfig{Recent: true}
		}
	}
	if len(n.cfg.Rules) > 0 && (n.sens == nil || time.Since(n.sensAt) >= noiseSensitiveEvery) {
		n.sensAt = time.Now()
		load := n.loadSensitive
		if load == nil {
			load = func(ctx context.Context) (map[string]bool, error) { return loadNoiseSensitive(ctx, w.chConn) }
		}
		if s, err := load(ctx); err == nil {
			n.sens = s
		} else if n.sens == nil {
			// The sensitive object list could not be read: an unknown state does not count as "not sensitive", the rules are not applied in this round.
			n.sens = nil
		}
	}
	if w.chConn != nil && (!n.ecCol.Load()) && time.Since(n.ecAt) >= additionalInfoRecheck {
		n.ecAt = time.Now()
		var c uint64
		if err := w.chConn.QueryRow(ctx, `SELECT count() FROM system.columns WHERE database = currentDatabase() AND table = 'global_db_activity_logs' AND name = 'event_count'`).Scan(&c); err == nil {
			n.ecCol.Store(c > 0)
		}
	}
}

// loadNoiseConfigPG: active rules, the "there was a rule recently" marker and the protected user pattern (Noise management settings).
func loadNoiseConfigPG(ctx context.Context) (noiseConfig, error) {
	var cfg noiseConfig
	dbx := ConfigDB()
	if dbx == nil {
		return cfg, fmt.Errorf("ayar veritabanı bağlı değil")
	}
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := dbx.QueryContext(qctx, `SELECT id, tuple::text, sql_fp, keep_per_minute FROM qs_noise_rules
		WHERE status = 'active' AND (expires_at IS NULL OR expires_at > NOW()) ORDER BY id`)
	if err != nil {
		return cfg, err
	}
	for rows.Next() {
		var id int64
		var tup, fp string
		var keep int
		if err := rows.Scan(&id, &tup, &fp, &keep); err != nil {
			rows.Close()
			return cfg, err
		}
		var t struct {
			DBUser        string `json:"db_user"`
			SourceProgram string `json:"source_program"`
			ClientIP      string `json:"client_ip"`
			ServerIP      string `json:"server_ip"`
			ServiceName   string `json:"service_name"`
		}
		if json.Unmarshal([]byte(tup), &t) != nil || strings.TrimSpace(t.DBUser) == "" {
			continue // a rule without a DB user is not applied (too broad)
		}
		if keep <= 0 {
			keep = DefaultKeepPerMinute
		}
		cfg.Rules = append(cfg.Rules, noiseRule{ID: id, DBUser: noiseNorm(t.DBUser), ClientIP: noiseNorm(t.ClientIP), SourceProgram: noiseNorm(t.SourceProgram),
			ServerIP: noiseNorm(t.ServerIP), ServiceName: noiseNorm(t.ServiceName), FP: strings.ToLower(strings.TrimSpace(fp)), Keep: keep})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return cfg, err
	}
	if err := dbx.QueryRowContext(qctx, `SELECT EXISTS (SELECT 1 FROM qs_noise_rules WHERE status = 'active' OR ended_at > NOW() - interval '3 hours')`).Scan(&cfg.Recent); err != nil {
		return cfg, err
	}
	pattern := noisefp.DefaultProtectedUsers
	var stored *string
	if err := dbx.QueryRowContext(qctx, `SELECT value->>'protected_users_regex' FROM guardium_ignore_settings WHERE id = 1`).Scan(&stored); err == nil && stored != nil {
		pattern = *stored // empty: no protection (deliberately emptied in the settings)
	}
	if pattern != "" {
		re, err := regexp.Compile(pattern)
		if err != nil {
			re = regexp.MustCompile(noisefp.DefaultProtectedUsers) // an invalid pattern does not mean "no protection"
		}
		cfg.Protected = re
	}
	return cfg, nil
}

// loadNoiseSensitive: high/critical sensitive objects (catalog). Keys are lowercase: "db\x1fobj" and "\x1fobj" (for rows whose database name is unknown).
func loadNoiseSensitive(ctx context.Context, conn driver.Conn) (map[string]bool, error) {
	out := map[string]bool{}
	if conn == nil {
		return out, nil
	}
	var exists uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 'qs_sensitive_objects'`).Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return out, nil
	}
	rows, err := conn.Query(ctx, `SELECT db_name, obj FROM qs_sensitive_objects FINAL WHERE rank >= ? LIMIT 500000`, uint8(sensitive.LevelRank(sensitive.LevelHigh)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var db, obj string
		if err := rows.Scan(&db, &obj); err != nil {
			return nil, err
		}
		o := strings.ToLower(strings.TrimSpace(obj))
		out[strings.ToLower(strings.TrimSpace(db))+"\x1f"+o] = true
		out["\x1f"+o] = true
		if i := strings.LastIndexByte(o, '.'); i >= 0 { // schema.table -> table
			out["\x1f"+o[i+1:]] = true
		}
	}
	return out, rows.Err()
}

func noiseNorm(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	switch v {
	case "%", "*", "n/a", "na", "null", "none", "?", "unknown":
		return ""
	}
	return v
}

// ---- karar ----

// noiseFacts are the fields of a row computed in flushBatch and used in the decision.
type noiseFacts struct {
	RequestType  string
	Category     string
	RiskScore    uint8
	OrigError    string
	Objects      []string
	SQLTimestamp time.Time
	LogID        uuid.UUID
}

var noiseFoldable = map[string]bool{"DQL_SELECT": true, "DML_MODIFY": true, "TCL": true, "EXEC": true, "PROC": true, "SESSION": true}

func noiseFailed(succeeded, origErr string) bool {
	switch strings.ToUpper(strings.TrimSpace(succeeded)) {
	case "FALSE", "PARTIAL", "0", "F", "N", "NO":
		return true
	}
	return strings.TrimSpace(origErr) != ""
}

// eligible: does the row fall into no review class and match a rule; if it does, the rule and the pattern fingerprint.
func (n *noiseState) eligible(raw *RawLog, f noiseFacts) (noiseRule, string, bool) {
	if !raw.kOK || f.RequestType != "DB_SQL" || !noiseFoldable[f.Category] || f.RiskScore > 0 || noiseFailed(raw.Succeeded, f.OrigError) {
		return noiseRule{}, "", false
	}
	user, ip, prog, srv, svc := noiseNorm(raw.DbUser), noiseNorm(raw.ClientIp), noiseNorm(raw.SourceProgram), noiseNorm(raw.ServerIp), noiseNorm(raw.ServiceName)
	if user == "" {
		return noiseRule{}, "", false
	}
	var cand []noiseRule
	for _, r := range n.cfg.Rules {
		if r.tupleOnly(user, ip, prog, srv, svc) {
			cand = append(cand, r)
		}
	}
	if len(cand) == 0 {
		return noiseRule{}, "", false
	}
	if n.cfg.Protected != nil && n.cfg.Protected.MatchString(strings.TrimSpace(raw.DbUser)) {
		return noiseRule{}, "", false
	}
	if n.sens == nil {
		return noiseRule{}, "", false // hassas nesne listesi bilinmiyor
	}
	db := strings.ToLower(strings.TrimSpace(raw.DbName))
	for _, o := range f.Objects {
		o = strings.ToLower(strings.TrimSpace(o))
		if o == "" {
			continue
		}
		if n.sens[db+"\x1f"+o] || n.sens["\x1f"+o] {
			return noiseRule{}, "", false
		}
		if i := strings.LastIndexByte(o, '.'); i >= 0 && n.sens["\x1f"+o[i+1:]] {
			return noiseRule{}, "", false
		}
	}
	fp := noisefp.Of(raw.SqlQuery)
	if fp == "" {
		return noiseRule{}, "", false
	}
	legacy := ""
	for _, r := range cand {
		if r.FP == "" || r.FP == fp {
			return r, fp, true
		}
		if legacy == "" {
			legacy = noisefp.OfLegacy(raw.SqlQuery)
		}
		if legacy != "" && r.FP == legacy {
			return r, fp, true // an old rule sampled with a trailing ";": the pattern key is still kept with the new fingerprint
		}
	}
	return noiseRule{}, "", false
}

// noisePatternKey: pattern + minute key (bucket values lowercase, fingerprint, minute). The rule ID does not enter the key: even if two rules match the same pattern
// a single counter works.
func noisePatternKey(raw *RawLog, fp string, minute time.Time) string {
	return strings.Join([]string{noiseNorm(raw.DbUser), noiseNorm(raw.ClientIp), noiseNorm(raw.SourceProgram), noiseNorm(raw.ServerIp), noiseNorm(raw.ServiceName), fp,
		strconv.FormatInt(minute.Unix(), 10)}, "\x1f")
}

// ---- batch plan ----

// noiseSeg is the summary of the rows folded for one pattern + minute + partition in a batch.
type noiseSeg struct {
	key     string
	part    int
	rule    noiseRule
	fp      string
	pattern string
	minute  time.Time
	args    []any // INSERT values of the first folded row (log_id and additional columns change when the summary is written)
	ai      string
	n       uint64
	first   time.Time
	last    time.Time
	o1, o2  int64
	s1, s2  string // Kinesis sequence number
	i1, i2  int
}

type noisePlan struct {
	st     *noiseState
	active bool // there is a rule to apply in this batch (the event_count column is written)
	segs   map[string]*noiseSeg
	order  []string
}

// noisePrepare is the batch's summarisation plan: refreshes the configuration, does the recovery check on fresh partitions. nil: no summarisation (fast path).
func (w *IngestionWorker) noisePrepare(ctx context.Context, batch []RawLog, kept []int, withAI bool) (*noisePlan, error) {
	if w.isolated || (w.chConn == nil && w.noise == nil) {
		return nil, nil
	}
	n := w.noiseSt()
	if n.lookup == nil && w.chConn != nil {
		n.lookup = chNoiseLookup{conn: w.chConn}
	}
	n.refresh(ctx, w)
	if len(n.cfg.Rules) == 0 && !n.cfg.Recent {
		return nil, nil
	}
	if !withAI || !n.ecCol.Load() {
		if n.disabled == "" {
			n.disabled = "additional_info / event_count sütunu yok"
			log.Printf("[noise] summarizing is off: %s (the rows are written as they are)", n.disabled)
		}
		return nil, nil
	}
	n.disabled = ""
	if err := n.recover(ctx, batch, kept); err != nil {
		return nil, err
	}
	return &noisePlan{st: n, active: len(n.cfg.Rules) > 0, segs: map[string]*noiseSeg{}}, nil
}

// recover: an earlier process (or another worker that held the partition before) may have processed this partition's messages; it derives the decisions for those messages
// from ClickHouse. A partition enters "recovery" when first seen in this process or when it does not continue from the last committed position, and stays there
// until the range the earlier process processed ends: it leaves when the highest-position message that fits a rule is seen to be neither covered by a summary nor in the table
// (the earlier process did not reach there) or when no trace is found in noiseQuietBatches consecutive batches.
func (n *noiseState) recover(ctx context.Context, batch []RawLog, kept []int) error {
	if n.recovering == nil {
		n.recovering, n.quiet = map[int]bool{}, map[int]int{}
	}
	minOff := map[int]int64{}
	minSeq := map[int]string{}
	for _, i := range kept {
		r := &batch[i]
		if !r.kOK || r.noise != noiseUndecided {
			continue
		}
		if r.kSeq != "" {
			if s, ok := minSeq[r.kPart]; !ok || seqCmp(r.kSeq, s) < 0 {
				minSeq[r.kPart] = r.kSeq
			}
			if _, ok := minOff[r.kPart]; !ok {
				minOff[r.kPart] = 0
			}
			continue
		}
		if o, ok := minOff[r.kPart]; !ok || r.kOff < o {
			minOff[r.kPart] = r.kOff
		}
	}
	for p, o := range minOff {
		fresh := false
		if s, isSeq := minSeq[p]; isSeq {
			// Kinesis: sequence numbers are not consecutive; if it does not come AFTER the last record committed in this process (first seen or a re-read) it is fresh.
			last, ok := n.lastSeq[p]
			fresh = !ok || seqCmp(s, last) <= 0
		} else if nx, ok := n.next[p]; !ok || nx != o {
			fresh = true
		}
		if fresh && !n.recovering[p] {
			n.recovering[p], n.quiet[p] = true, 0
		}
	}
	type cand struct {
		idx int
		ts  time.Time
	}
	var cands []cand
	var lo, hi time.Time
	for _, i := range kept {
		r := &batch[i]
		if !r.kOK || r.noise != noiseUndecided || !n.recovering[r.kPart] || !r.IsParsed {
			continue
		}
		if !(r.RequestType == "DB_SQL" || (r.RequestType == "" && strings.TrimSpace(r.SqlQuery) != "")) {
			continue
		}
		ts, err := parseEventTimestamp(r)
		if err != nil {
			continue
		}
		cands = append(cands, cand{i, ts})
		if lo.IsZero() || ts.Before(lo) {
			lo = ts
		}
		if ts.After(hi) {
			hi = ts
		}
	}
	if len(cands) == 0 || n.lookup == nil {
		return nil
	}
	from, to := lo.Truncate(time.Minute), hi.Truncate(time.Minute).Add(time.Minute)
	refs, err := n.lookup.summaries(ctx, from, to)
	if err != nil {
		return fmt.Errorf("gürültü özeti kurtarma (özetler): %w", err)
	}
	byPart := map[int][]noiseSummaryRef{}
	for _, s := range refs {
		if n.recovering[s.Part] {
			byPart[s.Part] = append(byPart[s.Part], s)
		}
	}
	// Per partition: was a trace found, which is the highest-position message that fits a rule (the one asked about).
	evidence := map[int]bool{}
	type top struct {
		off   int64
		seq   string
		idx   int
		id    uuid.UUID
		found bool
		set   bool
	}
	highest := map[int]*top{}
	var ask []uuid.UUID
	askIdx := map[uuid.UUID][]int{}
	for _, c := range cands {
		r := &batch[c.idx]
		if segs := byPart[r.kPart]; len(segs) > 0 {
			key := noisePatternKey(r, noisefp.Of(r.SqlQuery), c.ts.Truncate(time.Minute))
			covered := false
			for _, s := range segs {
				if s.Key == key && posLEs(s.O1, s.S1, s.I1, r.kOff, r.kSeq, r.kIdx) && posLEs(r.kOff, r.kSeq, r.kIdx, s.O2, s.S2, s.I2) {
					covered = true
					break
				}
			}
			if covered {
				r.noise = noiseSkip
				evidence[r.kPart] = true
				if h := highest[r.kPart]; h == nil || !posLEs(r.kOff, r.kSeq, r.kIdx, h.off, h.seq, h.idx) {
					highest[r.kPart] = &top{off: r.kOff, seq: r.kSeq, idx: r.kIdx, found: true, set: true}
				}
				continue
			}
		}
		// Whether a row that could fit an active rule was written in full in an earlier delivery (if it was, it is written in full again).
		user, ip, prog, srv, svc := noiseNorm(r.DbUser), noiseNorm(r.ClientIp), noiseNorm(r.SourceProgram), noiseNorm(r.ServerIp), noiseNorm(r.ServiceName)
		match := false
		for _, rule := range n.cfg.Rules {
			if rule.tupleOnly(user, ip, prog, srv, svc) {
				match = true
				break
			}
		}
		if !match {
			continue
		}
		env, err := RawLogToEnvelope(r)
		if err != nil {
			continue
		}
		id, err := uuid.Parse(env.EventID)
		if err != nil {
			continue
		}
		ask = append(ask, id)
		askIdx[id] = append(askIdx[id], c.idx)
		if h := highest[r.kPart]; h == nil || !posLEs(r.kOff, r.kSeq, r.kIdx, h.off, h.seq, h.idx) {
			highest[r.kPart] = &top{off: r.kOff, seq: r.kSeq, idx: r.kIdx, id: id, set: true}
		}
	}
	if len(ask) > 0 {
		have, err := n.lookup.existing(ctx, from, to, ask)
		if err != nil {
			return fmt.Errorf("gürültü özeti kurtarma (satırlar): %w", err)
		}
		for id := range have {
			for _, i := range askIdx[id] {
				batch[i].noise = noiseKeep
				batch[i].noiseKeepCount = true
				evidence[batch[i].kPart] = true
			}
		}
		for _, h := range highest {
			if h.set && h.id != uuid.Nil && have[h.id] {
				h.found = true
			}
		}
	}
	for p := range minOff {
		if !n.recovering[p] {
			continue
		}
		h := highest[p]
		switch {
		case h != nil && h.set && !h.found:
			// The highest-position message that fits the rule was not processed in the earlier process: there is nothing left to recover in this partition.
			delete(n.recovering, p)
		case evidence[p]:
			n.quiet[p] = 0
		default:
			if n.quiet[p]++; n.quiet[p] >= noiseQuietBatches {
				delete(n.recovering, p)
			}
		}
	}
	return nil
}

// noiseObjects: the objects the row touches (the object field + parsed tables).
func noiseObjects(objects string, tables []string) []string {
	out := append([]string(nil), tables...)
	if objects != "" {
		out = append(out, strings.Split(objects, ",")...)
	}
	return out
}

func posLE(o1 int64, i1 int, o2 int64, i2 int) bool { return o1 < o2 || (o1 == o2 && i1 <= i2) }

// decide makes the row's decision (the first time) or returns the stored decision. Returns: true = fold (the row is not written, it is added to the summary).
func (p *noisePlan) decide(raw *RawLog, f noiseFacts) bool {
	n := p.st
	switch raw.noise {
	case noiseFold:
		return true
	case noiseKeep:
		if raw.noiseKeepCount {
			// Fully written in an earlier delivery (recovery): applied to the minute counter so that later rows fold correctly.
			raw.noiseKeepCount = false
			if rule, fp, ok := n.eligible(raw, f); ok {
				raw.noiseRule, raw.noiseFP = rule.ID, fp
				n.counts[noisePatternKey(raw, fp, f.SQLTimestamp.UTC().Truncate(time.Minute))]++
			}
		}
		return false
	case noiseSkip:
		return false
	}
	if !p.active {
		raw.noise = noiseKeep
		return false
	}
	rule, fp, ok := n.eligible(raw, f)
	if !ok {
		raw.noise = noiseKeep
		return false
	}
	minute := f.SQLTimestamp.UTC().Truncate(time.Minute)
	key := noisePatternKey(raw, fp, minute)
	n.pruneCounts(minute)
	raw.noiseRule, raw.noiseFP = rule.ID, fp
	if n.counts[key] < rule.Keep {
		n.counts[key]++
		raw.noise = noiseKeep
		return false
	}
	raw.noise = noiseFold
	return true
}

func (n *noiseState) pruneCounts(now time.Time) {
	if len(n.counts) < noiseCounterCap/2 && len(n.counts)%1024 != 0 {
		return
	}
	cut := now.Add(-noiseCounterMinutes * time.Minute).Unix()
	for k := range n.counts {
		i := strings.LastIndexByte(k, '\x1f')
		if m, err := strconv.ParseInt(k[i+1:], 10, 64); err == nil && m < cut {
			delete(n.counts, k)
		}
	}
	if len(n.counts) >= noiseCounterCap {
		n.counts = map[string]int{}
	}
}

// add adds the folded row to its summary. args: the row's INSERT values (in activityInsertColumns order; excluding additional_info).
func (p *noisePlan) add(raw *RawLog, f noiseFacts, args []any) {
	minute := f.SQLTimestamp.UTC().Truncate(time.Minute)
	key := noisePatternKey(raw, raw.noiseFP, minute)
	sk := key + "\x1f" + strconv.Itoa(raw.kPart)
	s := p.segs[sk]
	if s == nil {
		var rule noiseRule
		for _, r := range p.st.cfg.Rules {
			if r.ID == raw.noiseRule {
				rule = r
			}
		}
		pat := noisefp.Normalize(raw.SqlQuery)
		if len(pat) > noiseSampleChars {
			pat = pat[:noiseSampleChars]
		}
		s = &noiseSeg{key: key, part: raw.kPart, rule: rule, fp: raw.noiseFP, pattern: pat, minute: minute, args: append([]any(nil), args...), ai: raw.AdditionalInfo,
			first: f.SQLTimestamp, last: f.SQLTimestamp, o1: raw.kOff, i1: raw.kIdx, o2: raw.kOff, i2: raw.kIdx, s1: raw.kSeq, s2: raw.kSeq}
		if s.rule.ID == 0 {
			s.rule.ID = raw.noiseRule
		}
		p.segs[sk] = s
		p.order = append(p.order, sk)
	}
	s.n++
	if f.SQLTimestamp.Before(s.first) {
		s.first = f.SQLTimestamp
	}
	if f.SQLTimestamp.After(s.last) {
		s.last = f.SQLTimestamp
	}
	if posLEs(raw.kOff, raw.kSeq, raw.kIdx, s.o1, s.s1, s.i1) {
		s.o1, s.s1, s.i1 = raw.kOff, raw.kSeq, raw.kIdx
	}
	if posLEs(s.o2, s.s2, s.i2, raw.kOff, raw.kSeq, raw.kIdx) {
		s.o2, s.s2, s.i2 = raw.kOff, raw.kSeq, raw.kIdx
	}
}

// noiseSummaryID is the stable identity of the summary row (pattern + partition + the position of the first folded message; the sequence number on Kinesis).
func noiseSummaryID(segKey string, o1 int64, s1 string, i1 int) uuid.UUID {
	pos := strconv.FormatInt(o1, 10)
	if s1 != "" {
		pos = "s" + s1
	}
	sum := sha256.Sum256([]byte("qs-summary/v1\x1e" + segKey + "\x1e" + pos + "#" + strconv.Itoa(i1)))
	var id uuid.UUID
	copy(id[:], sum[:16])
	id[6] = (id[6] & 0x0f) | 0x80 // version 8 (custom)
	id[8] = (id[8] & 0x3f) | 0x80
	return id
}

// summaryAI is the summary row's additional_info value: starts with '{"qs_summary":{...}'; the keys of the original row are preserved.
func summaryAI(meta noiseSummaryMeta, orig string) string {
	b, _ := json.Marshal(meta)
	head := noiseSummaryPrefix + string(b)
	o := strings.TrimSpace(orig)
	switch {
	case o == "" || o == "{}":
		return head + "}"
	case strings.HasPrefix(o, "{") && strings.HasSuffix(o, "}"):
		return head + "," + o[1:]
	default:
		ob, _ := json.Marshal(o)
		return head + `,"orig":` + string(ob) + "}"
	}
}

// summaries are the INSERT values of the plan's summary rows (in the order withAI + event_count). idIndex: the place of log_id within args.
func (p *noisePlan) summaries() [][]any {
	out := make([][]any, 0, len(p.order))
	for _, sk := range p.order {
		s := p.segs[sk]
		args := append([]any(nil), s.args...)
		args[0] = noiseSummaryID(sk, s.o1, s.s1, s.i1)
		meta := noiseSummaryMeta{V: 1, Rule: s.rule.ID, FP: s.fp, Pattern: s.pattern, Minute: s.minute.UTC().Format(time.RFC3339), N: s.n,
			First: s.first.UTC().Format("2006-01-02T15:04:05.000Z"), Last: s.last.UTC().Format("2006-01-02T15:04:05.000Z"), Keep: s.rule.Keep,
			Part: s.part, O1: s.o1, I1: s.i1, O2: s.o2, I2: s.i2, Key: s.key, S1: s.s1, S2: s.s2}
		args = append(args, summaryAI(meta, s.ai), uint32(min(s.n, uint64(^uint32(0)))))
		out = append(out, args)
	}
	return out
}

// folded is the number of folded events in the plan (for the log).
func (p *noisePlan) folded() (rows uint64, segs int) {
	for _, s := range p.segs {
		rows += s.n
	}
	return rows, len(p.segs)
}

// noiseCommittedAt: records the last durably written position in a partition of a non-Kafka source (Event Hub) (next = last + 1).
func (w *IngestionWorker) noiseCommittedAt(part int, next int64) {
	if w.noise == nil {
		return
	}
	if nx, ok := w.noise.next[part]; !ok || next > nx {
		w.noise.next[part] = next
	}
}

// noiseCommittedSeq: records the sequence number of the last durably written (checkpointed) record in a Kinesis partition.
func (w *IngestionWorker) noiseCommittedSeq(part int, seq string) {
	if w.noise == nil || seq == "" {
		return
	}
	if w.noise.lastSeq == nil {
		w.noise.lastSeq = map[int]string{}
	}
	if last, ok := w.noise.lastSeq[part]; !ok || seqCmp(seq, last) > 0 {
		w.noise.lastSeq[part] = seq
	}
}

// committed records the partition positions of the committed messages (if the next batch continues from where it left off in the same partition it is not fresh).
func (w *IngestionWorker) noiseCommitted(msgs []kafka.Message) {
	if w.noise == nil {
		return
	}
	for _, m := range msgs {
		if nx, ok := w.noise.next[m.Partition]; !ok || m.Offset+1 > nx {
			w.noise.next[m.Partition] = m.Offset + 1
		}
	}
}

// stripSummaryMarker: the extra fields from a producer cannot have a "qs_summary" key (so a summary row cannot be imitated).
func stripSummaryMarker(ai string) string {
	if !strings.Contains(ai, "qs_summary") {
		return ai
	}
	var m map[string]any
	if json.Unmarshal([]byte(ai), &m) != nil {
		return strings.ReplaceAll(ai, "qs_summary", "qs_summary_")
	}
	delete(m, "qs_summary")
	b, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	return string(b)
}

// ---- ClickHouse recovery queries ----

type chNoiseLookup struct{ conn driver.Conn }

func (l chNoiseLookup) summaries(ctx context.Context, from, to time.Time) ([]noiseSummaryRef, error) {
	rows, err := l.conn.Query(ctx, `SELECT additional_info FROM global_db_activity_logs
		WHERE sql_timestamp >= ? AND sql_timestamp < ? AND request_type = 'DB_SQL' AND event_count > 1 AND startsWith(additional_info, '`+noiseSummaryPrefix+`')`, from.UTC(), to.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []noiseSummaryRef
	for rows.Next() {
		var ai string
		if err := rows.Scan(&ai); err != nil {
			return nil, err
		}
		var env struct {
			S noiseSummaryMeta `json:"qs_summary"`
		}
		if json.Unmarshal([]byte(ai), &env) != nil || env.S.V == 0 {
			continue
		}
		out = append(out, noiseSummaryRef{Key: env.S.Key, Part: env.S.Part, O1: env.S.O1, O2: env.S.O2, I1: env.S.I1, I2: env.S.I2, S1: env.S.S1, S2: env.S.S2})
	}
	return out, rows.Err()
}

func (l chNoiseLookup) existing(ctx context.Context, from, to time.Time, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	for start := 0; start < len(ids); start += 2000 {
		end := min(start+2000, len(ids))
		rows, err := l.conn.Query(ctx, `SELECT log_id FROM global_db_activity_logs WHERE sql_timestamp >= ? AND sql_timestamp < ? AND log_id IN (?)`,
			from.UTC(), to.UTC(), ids[start:end])
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
