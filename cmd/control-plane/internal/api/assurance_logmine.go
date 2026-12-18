// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/sensitive"
	"github.com/qubesight/control-plane/internal/sqlmine"
)

// Sensitive data discovery from the logs.
//
// Two kinds of evidence are extracted from the SQL (and MongoDB/Couchbase command) texts in the audit logs, without connecting to the server or entering an account:
//   - column name: the columns the statements refer to are tested with column name rules (SELECT card_no, tckn FROM customers -> card/identity column);
//   - value: constants that can be bound to a column (WHERE tckn = '...', INSERT (columns) VALUES (...), UPDATE SET ..., JSON fields) are tested with value rules
//     (regex, list, Luhn/T.C. identity/IBAN checksum algorithms); those that cannot be bound to a column only with the rules that have checksum algorithms.
//
// Raw SQL and raw values are not stored: only the column name, the rule, the match count/ratio and the masked shape. The analysis samples at most N unique statements per object in a window
// looking back from the data's newest event (limited by a row count budget); so the same statement running thousands of times does not inflate the numbers. Since the sample can
// change from run to run the evidence is sticky: it is refreshed as long as it is seen, and in runs where it is not seen it is kept for evidenceRetention so that the catalogue does not flicker; when rules or
// settings change (or when a manual "re-analyse from scratch" is requested) the evidence of the examined objects is recomputed from scratch. The findings are added to the catalogue as "log" evidence under the same (database, object)
// key as the daily inventory; priority: manual > scan > name rule + log evidence > log only.

const settingLogMine = "sensitive_log_discovery_settings"

var (
	errLogMineBusy = errors.New("log analizi zaten çalışıyor")
	errLogMineNoDB = errors.New("loglardan keşif için PostgreSQL ve ClickHouse gerekli")
)

// LogMineSettings are the settings of discovery from the logs.
type LogMineSettings struct {
	Enabled          bool `json:"enabled"`            // scheduled automatic analysis
	IntervalHours    int  `json:"interval_hours"`     // analysis frequency
	WindowDays       int  `json:"window_days"`        // the most days to look back from the newest event
	MaxRows          int  `json:"max_rows"`           // the most events scanned in one analysis (the window is narrowed if needed)
	SamplesPerObject int  `json:"samples_per_object"` // the most unique statements examined per object
	MaxObjects       int  `json:"max_objects"`        // the most objects examined in one analysis
}

// DefaultLogMineSettings are the default settings.
func DefaultLogMineSettings() LogMineSettings {
	return LogMineSettings{Enabled: true, IntervalHours: 6, WindowDays: 400, MaxRows: 30_000_000, SamplesPerObject: 48, MaxObjects: 20000}
}

// Validate checks the settings.
func (c LogMineSettings) Validate() error {
	switch {
	case c.IntervalHours < 1 || c.IntervalHours > 24*7:
		return errors.New("analiz aralığı 1-168 saat olmalı")
	case c.WindowDays < 1 || c.WindowDays > 3650:
		return errors.New("pencere 1-3650 gün olmalı")
	case c.MaxRows < 100_000 || c.MaxRows > 500_000_000:
		return errors.New("en çok satır 100 bin - 500 milyon olmalı")
	case c.SamplesPerObject < 8 || c.SamplesPerObject > 256:
		return errors.New("nesne başına ifade 8-256 olmalı")
	case c.MaxObjects < 100 || c.MaxObjects > 100000:
		return errors.New("en çok nesne 100-100000 olmalı")
	}
	return nil
}

// LogMineRun is an analysis run.
type LogMineRun struct {
	ID               int64          `json:"id"`
	Trigger          string         `json:"trigger"`
	StartedBy        string         `json:"started_by"`
	StartedAt        time.Time      `json:"started_at"`
	FinishedAt       *time.Time     `json:"finished_at"`
	Status           string         `json:"status"` // running | ok | partial | failed | unchanged
	WindowFrom       *time.Time     `json:"window_from"`
	WindowTo         *time.Time     `json:"window_to"`
	RowsScanned      int64          `json:"rows_scanned"`
	Statements       int            `json:"statements"`
	Objects          int            `json:"objects"`
	Findings         int            `json:"findings"`
	SensitiveObjects int            `json:"sensitive_objects"`
	Error            string         `json:"error"`
	Details          map[string]any `json:"details"`
}

// LogMiner is the sensitive data discovery service from the logs.
type LogMiner struct {
	a *Assurance

	mu      sync.Mutex
	running bool
	base    context.Context
	now     func() time.Time

	// hookAfterSlice is used only in tests: called after each slice is processed.
	hookAfterSlice func(i int)
}

// NewLogMiner creates the service (does not start it).
func NewLogMiner(a *Assurance) *LogMiner {
	return &LogMiner{a: a, base: context.Background(), now: time.Now}
}

func (m *LogMiner) db() *sql.DB { return m.a.pg() }

func (m *LogMiner) ready() bool {
	return m.db() != nil && m.a.GM != nil && m.a.GM.Repo != nil && m.a.GM.Repo.Conn != nil
}

func (m *LogMiner) logf(format string, args ...any) {
	log.Printf("[sensitive-logmine] "+format, args...)
}

// ---- ayarlar ----

// storedSettings reads the saved settings (the default if there is no record). A read error is reported separately: when the scheduler cannot read the setting it must not
// run with the defaults (on, heavily limited). A corrupt or invalid record returns to the default limits but the administrator's "off" preference is kept.
func (m *LogMiner) storedSettings(ctx context.Context) (LogMineSettings, error) {
	c := DefaultLogMineSettings()
	db := m.db()
	if db == nil {
		return c, errLogMineNoDB
	}
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingLogMine).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	var stored LogMineSettings
	if json.Unmarshal(raw, &stored) != nil || stored.Validate() != nil {
		var probe struct {
			Enabled *bool `json:"enabled"`
		}
		if json.Unmarshal(raw, &probe) == nil && probe.Enabled != nil {
			c.Enabled = *probe.Enabled
		}
		return c, nil
	}
	return stored, nil
}

// Settings returns the saved settings (the default if there are none or they cannot be read).
func (m *LogMiner) Settings(ctx context.Context) LogMineSettings {
	c, _ := m.storedSettings(ctx)
	return c
}

// logMineValidationError is a setting error the client can correct (HTTP 400); other errors are server errors.
type logMineValidationError struct{ msg string }

func (e logMineValidationError) Error() string { return e.msg }

// SaveSettings validates and saves the settings.
func (m *LogMiner) SaveSettings(ctx context.Context, c LogMineSettings) error {
	if err := c.Validate(); err != nil {
		return logMineValidationError{err.Error()}
	}
	db := m.db()
	if db == nil {
		return errLogMineNoDB
	}
	b, _ := json.Marshal(c)
	_, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingLogMine, string(b))
	return err
}

// ---- run records ----

const logRunCols = `id, trigger, started_by, started_at, finished_at, status, window_from, window_to, rows_scanned, statements, objects, findings, sensitive_objects, error, details`

func logRunFrom(sc interface{ Scan(...any) error }) (LogMineRun, error) {
	var r LogMineRun
	var fin, wf, wt sql.NullTime
	var details []byte
	if err := sc.Scan(&r.ID, &r.Trigger, &r.StartedBy, &r.StartedAt, &fin, &r.Status, &wf, &wt, &r.RowsScanned, &r.Statements, &r.Objects, &r.Findings, &r.SensitiveObjects, &r.Error, &details); err != nil {
		return r, err
	}
	r.StartedAt = r.StartedAt.UTC()
	ts := func(n sql.NullTime) *time.Time {
		if !n.Valid {
			return nil
		}
		v := n.Time.UTC()
		return &v
	}
	r.FinishedAt, r.WindowFrom, r.WindowTo = ts(fin), ts(wf), ts(wt)
	r.Details = map[string]any{}
	_ = json.Unmarshal(details, &r.Details)
	return r, nil
}

// LastRun returns the latest run (nil if there is no run at all).
func (m *LogMiner) LastRun(ctx context.Context) (*LogMineRun, error) {
	db := m.db()
	if db == nil {
		return nil, errLogMineNoDB
	}
	r, err := logRunFrom(db.QueryRowContext(ctx, `SELECT `+logRunCols+` FROM log_mining_runs ORDER BY id DESC LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// ConsecutiveFailures gives how many consecutive runs, counting back from the newest run, ended in failure, and the newest failed run (a "no change"/successful run resets the counter;
// runs in progress are skipped).
func (m *LogMiner) ConsecutiveFailures(ctx context.Context) (int, *LogMineRun, error) {
	runs, err := m.ListRuns(ctx, 50)
	if err != nil {
		return 0, nil, err
	}
	n := 0
	var last *LogMineRun
	for i := range runs {
		switch runs[i].Status {
		case "running":
			continue
		case "failed":
			n++
			if last == nil {
				last = &runs[i]
			}
			continue
		}
		break
	}
	return n, last, nil
}

// ListRuns returns the latest runs.
func (m *LogMiner) ListRuns(ctx context.Context, limit int) ([]LogMineRun, error) {
	db := m.db()
	if db == nil {
		return nil, errLogMineNoDB
	}
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	rows, err := db.QueryContext(ctx, `SELECT `+logRunCols+` FROM log_mining_runs ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LogMineRun{}
	for rows.Next() {
		r, err := logRunFrom(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---- running ----

func (m *LogMiner) acquire() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running {
		return false
	}
	m.running = true
	return true
}

func (m *LogMiner) release() {
	m.mu.Lock()
	m.running = false
	m.mu.Unlock()
}

// Running says whether an analysis is in progress.
func (m *LogMiner) Running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running
}

func (m *LogMiner) newRun(ctx context.Context, trigger, by string) (int64, error) {
	var id int64
	err := m.db().QueryRowContext(ctx, `INSERT INTO log_mining_runs (trigger, started_by) VALUES ($1, $2) RETURNING id`, trigger, by).Scan(&id)
	return id, err
}

// logMineLockKey is the key of the PostgreSQL advisory lock for the single analysis in the cluster.
const logMineLockKey = int64(0x51534c4d494e45)

// lockHeartbeat is the probe interval of the session holding the cluster lock (tests shorten it).
var lockHeartbeat = 20 * time.Second

// errClusterLockLost: the PostgreSQL session holding the cluster lock dropped; since the lock is gone another instance may start an analysis, so this run is abandoned.
var errClusterLockLost = errors.New("küme kilidi kayboldu (PostgreSQL bağlantısı koptu)")

// clusterLock is the PostgreSQL session-level advisory lock that limits the analysis to a single process in the cluster. The lock is held on a pinned connection; it is probed periodically so that the connection
// does not silently drop while idle (connection pooler, network device, idle session timeout); a drop is reported with Lost(). If the process dies the lock drops with the connection.
type clusterLock struct {
	conn *sql.Conn
	stop chan struct{}
	lost chan struct{}
	once sync.Once
}

// Lost is closed when the session holding the lock drops.
func (l *clusterLock) Lost() <-chan struct{} { return l.lost }

// Release releases the lock and returns the connection to the pool (multiple calls are safe).
func (l *clusterLock) Release() {
	l.once.Do(func() {
		close(l.stop)
		_, _ = l.conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, logMineLockKey)
		_ = l.conn.Close()
	})
}

func (l *clusterLock) heartbeat() {
	t := time.NewTicker(lockHeartbeat)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := l.conn.PingContext(pctx)
			cancel()
			if err != nil {
				select {
				case <-l.stop:
				default:
					close(l.lost)
				}
				return
			}
		}
	}
}

// lockCluster tries to take the cluster lock. ok=false: another control-plane instance is running the analysis.
func (m *LogMiner) lockCluster(ctx context.Context) (*clusterLock, bool, error) {
	conn, err := m.db().Conn(ctx)
	if err != nil {
		return nil, false, err
	}
	var got bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, logMineLockKey).Scan(&got); err != nil {
		_ = conn.Close()
		return nil, false, err
	}
	if !got {
		_ = conn.Close()
		return nil, false, nil
	}
	l := &clusterLock{conn: conn, stop: make(chan struct{}), lost: make(chan struct{})}
	go l.heartbeat()
	return l, true, nil
}

// begin takes the in-process and cluster-level lock and opens the run record. The run context derives from runBase and is cancelled if the cluster lock is lost; the returned unlock must be called when the run ends.
// callCtx is only for the database operations in this call (the run continues after the HTTP request ends).
func (m *LogMiner) begin(callCtx, runBase context.Context, trigger, by string) (id int64, runCtx context.Context, unlock func(), err error) {
	if !m.ready() {
		return 0, nil, nil, errLogMineNoDB
	}
	if !m.acquire() {
		return 0, nil, nil, errLogMineBusy
	}
	lock, ok, err := m.lockCluster(callCtx)
	if err != nil {
		m.release()
		return 0, nil, nil, err
	}
	if !ok {
		m.release()
		return 0, nil, nil, errLogMineBusy
	}
	rc, cancel := context.WithCancelCause(runBase)
	go func() {
		select {
		case <-lock.Lost():
			cancel(errClusterLockLost)
		case <-rc.Done():
		}
	}()
	unlock = func() {
		cancel(nil)
		lock.Release()
		m.release()
	}
	id, err = m.newRun(callCtx, trigger, by)
	if err != nil {
		unlock()
		return 0, nil, nil, err
	}
	return id, rc, unlock, nil
}

// RunNow runs the analysis and waits for it to finish (for the scheduler, tests and the command line). force: re-analyse even if there is no change.
func (m *LogMiner) RunNow(ctx context.Context, trigger, by string, force bool) (LogMineRun, error) {
	id, rc, unlock, err := m.begin(ctx, ctx, trigger, by)
	if err != nil {
		return LogMineRun{}, err
	}
	defer unlock()
	m.execute(rc, id, trigger, by, force)
	return logRunFrom(m.db().QueryRowContext(context.Background(), `SELECT `+logRunCols+` FROM log_mining_runs WHERE id=$1`, id))
}

// StartAsync starts the analysis in the background and returns the run id.
func (m *LogMiner) StartAsync(ctx context.Context, trigger, by string, force bool) (int64, error) {
	m.mu.Lock()
	base := m.base
	m.mu.Unlock()
	id, rc, unlock, err := m.begin(ctx, base, trigger, by)
	if err != nil {
		return 0, err
	}
	go func() {
		defer unlock()
		m.execute(rc, id, trigger, by, force)
	}()
	return id, nil
}

type runStats struct {
	status                              string
	from, to                            int64
	rows                                int64
	statements, objects, findings, sens int
	err, signature                      string
	details                             map[string]any
}

// logRunBudget is the longest time of an analysis (if exceeded the run ends as "partial"); tests shorten it.
var logRunBudget = 25 * time.Minute

const (
	// evidenceRetention: evidence is kept this many days from the moment it was last seen. Since the sample changes from run to run evidence not seen in one run is not deleted at once
	// (so the catalogue does not flicker); the evidence of objects that leave the window is also removed after this period.
	evidenceRetentionDays = 60
	// Memory limits: the upper bound set aside for (approximately) one slice response and for the accumulation of the whole run; max_memory_usage per query is also applied on the ClickHouse side.
	sliceResultBudget = int64(384 << 20)
	avgStatementBytes = int64(600)
	maxAccBytes       = int64(768 << 20)
)

// sliceLimit is the most objects in a slice whose per-object statement samples fit into the memory budget (at least 500, at most MaxObjects).
func sliceLimit(cfg LogMineSettings) int {
	l := cfg.MaxObjects
	if by := int(sliceResultBudget / (int64(cfg.SamplesPerObject) * avgStatementBytes)); by < l {
		l = by
	}
	if l < 500 && cfg.MaxObjects >= 500 {
		l = 500
	}
	return l
}

// analysisVersion is incremented every time the parsing/attribution/threshold logic changes: since it enters the signature the next run recomputes the evidence from scratch and no (sticky) evidence produced by the old logic remains.
const analysisVersion = 2

// persistScope is how much of the old evidence a run will delete.
type persistScope int

const (
	persistAccumulate persistScope = iota // only expired evidence is deleted (evidence is sticky)
	persistEvaluated                      // evidence of the examined objects that is not reproduced in this run is also deleted
	persistAll                            // all evidence not produced in this run is deleted (the parsing logic changed: evidence produced by the old logic is not trusted)
)

// signatureConfig gives the settings + rules part of the signature (without the "lastEvent:eventCount:" prefix).
func signatureConfig(sig string) string {
	parts := strings.SplitN(sig, ":", 3)
	if len(parts) < 3 {
		return ""
	}
	return parts[2]
}

// signatureVersion is the parsing version in the signature ("v2:..."); old signatures without a version prefix count as 1.
func signatureVersion(sig string) int {
	cfg := signatureConfig(sig)
	if !strings.HasPrefix(cfg, "v") {
		return 1
	}
	rest := cfg[1:]
	if i := strings.IndexByte(rest, ':'); i > 0 {
		if n, err := strconv.Atoi(rest[:i]); err == nil {
			return n
		}
	}
	return 1
}

// dayBucket is the row count of a UTC day (the Unix day number).
type dayBucket struct{ day, n int64 }

type minePlan struct {
	fromMS, toMS int64
	rows         int64
	slices       [][2]int64 // [start, end) ms; newest first
	signature    string
}

const (
	msPerDay     = int64(86400000)
	sliceMaxDays = 31
)

// Slice thresholds (tests shorten them): consecutive days merge into a single slice up to this row count; a single day exceeding it is split into hourly slices.
var (
	sliceTargetRows  = int64(2_000_000)
	hourSliceDayRows = int64(6_000_000)
)

// plan determines the analysis window and its slices: from the data horizon (the newest event) backwards, at most WindowDays days and MaxRows rows. If the newest day itself exceeds the budget the day is split into hours.
func (m *LogMiner) plan(ctx context.Context, cfg LogMineSettings) (*minePlan, error) {
	conn := m.a.GM.Repo.Conn
	var mx time.Time
	if err := conn.QueryRow(ctx, `SELECT max(sql_timestamp) FROM global_db_activity_logs WHERE request_type = 'DB_SQL'`).Scan(&mx); err != nil {
		return nil, err
	}
	p := &minePlan{}
	if mx.Unix() <= 0 {
		return p, nil
	}
	horizon := mx.UnixMilli()
	if now := m.a.GM.chNowMs(ctx); horizon > now+msPerDay { // a corrupt/future-dated stamp must not shift the window
		horizon = now
	}
	p.toMS = horizon + 1
	p.fromMS = p.toMS - int64(cfg.WindowDays)*msPerDay
	rows, err := conn.Query(ctx, `SELECT intDiv(toUnixTimestamp(sql_timestamp), 86400) AS d, count() FROM global_db_activity_logs
		WHERE sql_timestamp >= fromUnixTimestamp64Milli(?) AND sql_timestamp < fromUnixTimestamp64Milli(?) AND request_type = 'DB_SQL' AND objects != ''
		GROUP BY d ORDER BY d DESC`, p.fromMS, p.toMS)
	if err != nil {
		return nil, err
	}
	var days []dayBucket
	var total int64
	for rows.Next() {
		var d uint32
		var n uint64
		if err := rows.Scan(&d, &n); err != nil {
			rows.Close()
			return nil, err
		}
		if total+int64(n) > int64(cfg.MaxRows) {
			if len(days) == 0 { // the newest day itself exceeds the budget: split into hours
				rows.Close()
				return m.planHours(ctx, p, int64(d), cfg)
			}
			break // the row budget is full: older days stay out of the analysis
		}
		days = append(days, dayBucket{int64(d), int64(n)})
		total += int64(n)
	}
	err = rows.Err()
	rows.Close()
	if err != nil { // half-read days must not silently narrow the window and the signature
		return nil, err
	}
	p.rows = total
	if len(days) == 0 {
		return p, nil
	}
	p.slices = buildSlices(days, p.fromMS, p.toMS)
	// The real start of the window: the oldest included day
	oldest := days[len(days)-1].day * msPerDay
	if oldest > p.fromMS {
		p.fromMS = oldest
	}
	return p, nil
}

// planHours: if the newest day itself exceeds the row budget, splits that day into hours and takes from the newest hours until the budget is full (at least one hour).
func (m *LogMiner) planHours(ctx context.Context, p *minePlan, day int64, cfg LogMineSettings) (*minePlan, error) {
	from, to := day*msPerDay, day*msPerDay+msPerDay
	if from < p.fromMS {
		from = p.fromMS
	}
	if to > p.toMS {
		to = p.toMS
	}
	rows, err := m.a.GM.Repo.Conn.Query(ctx, `SELECT intDiv(toUnixTimestamp(sql_timestamp), 3600) AS h, count() FROM global_db_activity_logs
		WHERE sql_timestamp >= fromUnixTimestamp64Milli(?) AND sql_timestamp < fromUnixTimestamp64Milli(?) AND request_type = 'DB_SQL' AND objects != ''
		GROUP BY h ORDER BY h DESC`, from, to)
	if err != nil {
		return nil, err
	}
	var total int64
	oldest := int64(-1)
	for rows.Next() {
		var h uint32
		var n uint64
		if err := rows.Scan(&h, &n); err != nil {
			rows.Close()
			return nil, err
		}
		if total > 0 && total+int64(n) > int64(cfg.MaxRows) {
			break
		}
		start, end := int64(h)*3600000, int64(h)*3600000+3600000
		if start < from {
			start = from
		}
		if end > to {
			end = to
		}
		p.slices = append(p.slices, [2]int64{start, end})
		total += int64(n)
		oldest = start
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	p.rows = total
	if oldest >= 0 {
		p.fromMS = oldest
	}
	return p, nil
}

// buildSlices splits the day buckets (newest first) into query slices: consecutive days merge up to ~sliceTargetRows rows; a very busy day is split into hourly slices.
func buildSlices(days []dayBucket, fromMS, toMS int64) [][2]int64 {
	clip := func(a, b int64) [2]int64 {
		if a < fromMS {
			a = fromMS
		}
		if b > toMS {
			b = toMS
		}
		return [2]int64{a, b}
	}
	var out [][2]int64
	i := 0
	for i < len(days) {
		d := days[i]
		if d.n > hourSliceDayRows {
			start := d.day * msPerDay
			for h := int64(23); h >= 0; h-- {
				out = append(out, clip(start+h*3600000, start+(h+1)*3600000))
			}
			i++
			continue
		}
		rowsInSlice, j := int64(0), i
		for j < len(days) && j-i < sliceMaxDays && days[j].n <= hourSliceDayRows && (rowsInSlice+days[j].n <= sliceTargetRows || j == i) {
			rowsInSlice += days[j].n
			j++
		}
		// slice: the start of the oldest day .. the end of the newest day (including the empty days in between)
		out = append(out, clip(days[j-1].day*msPerDay, (days[i].day+1)*msPerDay))
		i = j
	}
	return out
}

// rawObject are the samples returned for an object in a slice.
type rawObject struct {
	db, asset, engine, obj string
	stmts                  []string
	events                 uint64
}

const systemObjectPrefilter = `NOT match(lower(obj), '^(pg_|information_schema|performance_schema|#|@|__)|(^|\\.)(sys|pg_catalog|information_schema|performance_schema|mysql|master|msdb|tempdb|model)\\.')`

func (m *LogMiner) fetchSlice(ctx context.Context, fromMS, toMS int64, cfg LogMineSettings, limit int) ([]rawObject, error) {
	// Samples are truncated to at most 3000 bytes (long statements are not discarded, their beginning is used). MongoDB events with multiple collections ($lookup...) are skipped: the fields of the JSON command would be written to each
	// collection without knowing which one they belong to. The thread count, time and memory are limited so as not to strain ClickHouse.
	q := `SELECT db_name, asset, engine, obj, groupUniqArray(` + strconv.Itoa(cfg.SamplesPerObject) + `)(q) AS stmts, count() AS events
		FROM (
			SELECT db_name, asset, engine, substring(sql_query, 1, 3000) AS q, ` + canonObjsJoin("engine", "objs") + ` AS obj, length(objs) AS nobjs
			FROM (
				SELECT db_name, sql_query, ` + assetExpr + ` AS asset, ` + engineExpr + ` AS engine, ` + objectsListExpr + ` AS objs
				FROM global_db_activity_logs
				WHERE sql_timestamp >= fromUnixTimestamp64Milli(?) AND sql_timestamp < fromUnixTimestamp64Milli(?)
				  AND request_type = 'DB_SQL' AND objects != '' AND sql_query != '' AND length(sql_query) >= 12))
		WHERE ` + systemObjectPrefilter + ` AND NOT (engine = 'MONGODB' AND nobjs > 1)
		GROUP BY db_name, asset, engine, obj
		ORDER BY events DESC
		LIMIT ?
		SETTINGS max_execution_time = 600`
	rows, err := m.a.GM.Repo.Conn.Query(chmem.Threads(ctx, 4), q, fromMS, toMS, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []rawObject
	for rows.Next() {
		var o rawObject
		if err := rows.Scan(&o.db, &o.asset, &o.engine, &o.obj, &o.stmts, &o.events); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// fetchSliceResilient: if a slice cannot be read (e.g. the ClickHouse memory limit) it splits the slice in two and retries with half the sample count (at most 3 levels); otherwise
// the same error would repeat in every run. The half slices are merged by object key on the caller side.
func (m *LogMiner) fetchSliceResilient(ctx context.Context, fromMS, toMS int64, cfg LogMineSettings, limit, depth int) ([]rawObject, error) {
	objs, err := m.fetchSlice(ctx, fromMS, toMS, cfg, limit)
	if err == nil || ctx.Err() != nil || depth >= 3 || toMS-fromMS < 120000 {
		return objs, err
	}
	m.logf("could not read the slice (%v); splitting it in two and retrying", truncate(err.Error(), 200))
	mid := fromMS + (toMS-fromMS)/2
	half := cfg
	if half.SamplesPerObject > 16 {
		half.SamplesPerObject /= 2
	}
	newer, err := m.fetchSliceResilient(ctx, mid, toMS, half, limit, depth+1)
	if err != nil {
		return nil, err
	}
	older, err := m.fetchSliceResilient(ctx, fromMS, mid, half, limit, depth+1)
	if err != nil {
		return nil, err
	}
	return append(newer, older...), nil
}

// objAcc is the unique statement samples for an object, merged across slices.
type objAcc struct {
	db, obj, engine, asset string
	events                 int64
	stmts                  []string
	bytes                  int64 // total size of the statement texts (for the memory budget)
	seen                   map[uint64]bool
}

func stmtHash(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

func (o *objAcc) add(stmts []string, cap int) {
	for _, s := range stmts {
		if len(o.stmts) >= cap {
			return
		}
		h := stmtHash(s)
		if o.seen[h] {
			continue
		}
		o.seen[h] = true
		o.stmts = append(o.stmts, s)
		o.bytes += int64(len(s))
	}
}

// logFinding is an evidence row for an object/column.
type logFinding struct {
	DB, Obj, Column, RuleID, RuleName, Label, Level string
	Score, Sampled, Matches, Statements             int
	How, Matched, Engine, Asset                     string
	Ratio                                           float64
	Regulations                                     []string
}

// strongSingle: rules whose structure is strong evidence by itself; they give a finding with a single value in the log (the others want at least two different matches).
var strongSingle = []string{"val_email", "val_private_key", "val_conn_string", "val_aws_key", "val_jwt", "val_password_hash", "val_iban"}

// logScanners builds two scanners for the log analysis: the full rule set (constants bound to a column) and only the rules with checksum algorithms
// (constants that cannot be bound to a column: such as INSERT without a column list; light regexes with a high false positive risk without a name hint are not used).
func logScanners(rules []sensitive.Rule) (full, strict *sensitive.Scanner, bad []error) {
	full, bad = sensitive.NewScanner(rules)
	full.WithAbsoluteMinMatches(2, strongSingle...)
	var validated []sensitive.Rule
	for _, r := range rules {
		if r.EffectiveTarget() == sensitive.TargetValue && r.Validator != "" && len(r.NameHints) == 0 {
			validated = append(validated, r)
		}
	}
	strict, _ = sensitive.NewScanner(validated)
	strict.WithAbsoluteMinMatches(2, "val_iban")
	return full, strict, bad
}

type colAcc struct {
	name  string
	stmts int
	vals  []string
	seen  map[string]bool
}

func parseOptions(engine string) sqlmine.Options {
	switch strings.ToUpper(engine) {
	case "MYSQL": // including MariaDB: double-quoted text is a string, '#' is a comment
		return sqlmine.Options{BackslashEscapes: true, DoubleQuotedStrings: true, HashComments: true}
	case "MONGODB", "COUCHBASE":
		return sqlmine.Options{BackslashEscapes: true, JSON: true}
	}
	return sqlmine.Options{}
}

const maxValuesPerColumn = 200

// plausibleColumnName: does the name the parser produced look like a column name? In no dialect or command should a value be stored as a column name: long texts with spaces,
// those containing punctuation/e-mail/URL and long digit strings (card, identity number, dynamic JSON keys) are eliminated.
func plausibleColumnName(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	letters, spaces, run, maxRun := 0, 0, 0, 0
	for _, r := range name {
		switch {
		case unicode.IsLetter(r):
			letters++
			run = 0
		case unicode.IsDigit(r):
			if run++; run > maxRun {
				maxRun = run
			}
		case r == ' ':
			spaces++
			run = 0
		case r == '_' || r == '.' || r == '-' || r == '$' || r == '#':
			run = 0
		default:
			return false
		}
	}
	return letters > 0 && spaces <= 2 && maxRun < 6
}

// analyzeObject produces the evidence rows from the object's sample statements (pure logic; does not write to the database).
func analyzeObject(full, strict *sensitive.Scanner, o *objAcc) []logFinding {
	n := len(o.stmts)
	if n == 0 {
		return nil
	}
	last := strings.ToLower(lastSegment(o.obj))
	opts := parseOptions(o.engine)
	cols := map[string]*colAcc{}
	get := func(name string) *colAcc {
		k := strings.ToLower(name)
		c := cols[k]
		if c == nil {
			c = &colAcc{name: name, seen: map[string]bool{}}
			cols[k] = c
		}
		return c
	}
	var free []string
	freeSeen := map[string]bool{}
	for _, st := range o.stmts {
		ex := sqlmine.Parse(st, opts)
		var match []sqlmine.TableRef
		distinct := map[string]bool{}
		for _, t := range ex.Tables {
			distinct[strings.ToLower(t.Table)] = true
			if strings.EqualFold(t.Table, last) {
				match = append(match, t)
			}
		}
		attributable := func(c sqlmine.ColumnRef) bool {
			if c.Qualifier != "" {
				for _, t := range match {
					if strings.EqualFold(c.Qualifier, t.Alias) || strings.EqualFold(c.Qualifier, t.Table) || strings.EqualFold(c.Qualifier, t.Name) {
						return true
					}
				}
				return false
			}
			if len(ex.Tables) == 0 {
				return ex.JSON // JSON commands have no table: the fields belong to the command's target object; if no table was found in SQL (EXEC/CALL...) the column cannot be bound to an object
			}
			return len(distinct) == 1 && len(match) > 0
		}
		inStmt := map[string]bool{}
		touch := func(c *colAcc) {
			k := strings.ToLower(c.name)
			if !inStmt[k] {
				inStmt[k] = true
				c.stmts++
			}
		}
		for _, c := range ex.Columns {
			if plausibleColumnName(c.Name) && attributable(c) {
				touch(get(c.Name))
			}
		}
		for _, v := range ex.Values {
			if !plausibleColumnName(v.Column.Name) || !attributable(v.Column) {
				continue
			}
			c := get(v.Column.Name)
			touch(c)
			if !c.seen[v.Value] && len(c.vals) < maxValuesPerColumn {
				c.seen[v.Value] = true
				c.vals = append(c.vals, v.Value)
			}
		}
		if (len(distinct) == 1 && len(match) > 0) || len(distinct) == 0 {
			for _, l := range ex.Literals {
				if !freeSeen[l] && len(free) < maxValuesPerColumn {
					freeSeen[l] = true
					free = append(free, l)
				}
			}
		}
	}

	names := make([]string, 0, len(cols))
	for k := range cols {
		names = append(names, k)
	}
	sort.Strings(names)
	var out []logFinding
	for _, k := range names {
		c := cols[k]
		res := full.Evaluate(sensitive.ColumnMeta{Name: c.name, Type: "text", Kind: sensitive.ColText}, c.vals)
		if res.Level == sensitive.LevelNone {
			continue
		}
		for _, ev := range res.Evidence {
			f := logFinding{DB: o.db, Obj: o.obj, Column: truncate(c.name, 255), RuleID: ev.RuleID, RuleName: ev.Rule, Label: ev.Label, Level: res.Level, Score: res.Score, How: ev.How,
				Regulations: ev.Regulations, Engine: o.engine, Asset: o.asset, Statements: n}
			if ev.How == "name" {
				f.Matches, f.Sampled, f.Matched = c.stmts, n, ev.Matched
				f.Ratio = float64(int(1000*float64(c.stmts)/float64(n)+0.5)) / 10
			} else {
				f.Sampled, f.Matches, f.Ratio, f.Matched = ev.Sampled, ev.Matches, ev.Ratio, ev.Matched
			}
			out = append(out, f)
		}
	}
	if len(free) > 0 {
		res := strict.Evaluate(sensitive.ColumnMeta{Name: "", Type: "text", Kind: sensitive.ColText}, free)
		if res.Level != sensitive.LevelNone {
			for _, ev := range res.Evidence {
				if ev.How != "value" {
					continue
				}
				out = append(out, logFinding{DB: o.db, Obj: o.obj, Column: "*", RuleID: ev.RuleID, RuleName: ev.Rule, Label: ev.Label, Level: res.Level, Score: res.Score, How: "value",
					Sampled: ev.Sampled, Matches: ev.Matches, Ratio: ev.Ratio, Matched: ev.Matched, Regulations: ev.Regulations, Engine: o.engine, Asset: o.asset, Statements: n})
			}
		}
	}
	return out
}

func rulesFingerprint(rules []sensitive.Rule) string {
	b, _ := json.Marshal(rules)
	h := fnv.New64a()
	_, _ = h.Write(b)
	return strconv.FormatUint(h.Sum64(), 36)
}

func (m *LogMiner) lastOKSignature(ctx context.Context) string {
	var sig string
	_ = m.db().QueryRowContext(ctx, `SELECT signature FROM log_mining_runs WHERE status = 'ok' ORDER BY id DESC LIMIT 1`).Scan(&sig)
	return sig
}

// execute runs an analysis run; writes the result to the run record.
func (m *LogMiner) execute(ctx context.Context, runID int64, trigger, by string, force bool) {
	st := runStats{status: "ok", details: map[string]any{}}
	defer func() {
		// An unexpected crash finalises the run as failed (does not bring the process down, and is not recorded as "ok" either).
		if rec := recover(); rec != nil {
			m.logf("analysis crashed: %v", rec)
			st.status, st.err = "failed", fmt.Sprintf("iç hata: %v", rec)
		}
		m.finish(context.Background(), runID, trigger, by, st)
	}()

	cfg, err := m.storedSettings(ctx)
	if err != nil {
		st.status, st.err = "failed", "ayarlar okunamadı: "+err.Error()
		return
	}
	rctx, cancel := context.WithTimeout(ctx, logRunBudget)
	defer cancel()
	lockLost := func() bool { return errors.Is(context.Cause(ctx), errClusterLockLost) }
	rules, err := m.a.Sensitive.Rules(rctx)
	if err != nil {
		st.status, st.err = "failed", err.Error()
		return
	}
	full, strict, bad := logScanners(rules)
	if len(bad) > 0 {
		warns := []string{}
		for _, e := range bad {
			warns = append(warns, "kural atlandı: "+e.Error())
		}
		st.details["warnings"] = warns
	}
	p, err := m.plan(rctx, cfg)
	if err != nil {
		st.status, st.err = "failed", "pencere belirlenemedi: "+err.Error()
		return
	}
	st.from, st.to, st.rows = p.fromMS, p.toMS, p.rows
	if len(p.slices) == 0 {
		st.details["note"] = "no_sql"
		return
	}
	cfgSig := fmt.Sprintf("v%d:%d:%d:%d:%d:%s", analysisVersion, cfg.WindowDays, cfg.MaxRows, cfg.SamplesPerObject, cfg.MaxObjects, rulesFingerprint(rules))
	p.signature = fmt.Sprintf("%d:%d:%s", p.toMS, p.rows, cfgSig)
	prev := m.lastOKSignature(rctx)
	if !force && p.signature == prev {
		st.status = "unchanged"
		return
	}
	// Evidence is sticky only if the data changed. If the rules or settings changed (or a manual "re-analyse from scratch" was requested) the evidence of the examined objects is recomputed from scratch;
	// if the parsing logic changed (or there is no previous full run) all the evidence not produced in this run is deleted.
	scope := persistAccumulate
	switch {
	case signatureVersion(prev) != analysisVersion || prev == "":
		scope = persistAll
	case force || signatureConfig(prev) != cfgSig:
		scope = persistEvaluated
	}

	acc := map[string]*objAcc{}
	var order []string
	partial, capped := false, false
	var accBytes int64
	limit := sliceLimit(cfg)
	for i, sl := range p.slices {
		if rctx.Err() != nil {
			partial = true
			st.details["stopped_at_slice"] = i
			break
		}
		objs, err := m.fetchSliceResilient(rctx, sl[0], sl[1], cfg, limit, 0)
		if err != nil {
			if lockLost() {
				break
			}
			if rctx.Err() != nil {
				partial = true
				st.details["stopped_at_slice"] = i
				break
			}
			st.status, st.err = "failed", fmt.Sprintf("dilim %d/%d okunamadı: %v", i+1, len(p.slices), err)
			return
		}
		if m.hookAfterSlice != nil {
			m.hookAfterSlice(i)
		}
		for _, ro := range objs {
			key := ro.db + "\x00" + ro.obj
			o := acc[key]
			if o == nil {
				if len(acc) >= cfg.MaxObjects || sensitive.IsSystemObject(ro.obj) {
					continue
				}
				o = &objAcc{db: ro.db, obj: ro.obj, engine: ro.engine, asset: ro.asset, seen: map[uint64]bool{}}
				acc[key] = o
				order = append(order, key)
			}
			o.events += int64(ro.events)
			if capped {
				continue // the memory budget is full: no new statement sample is taken
			}
			before := o.bytes
			o.add(ro.stmts, cfg.SamplesPerObject)
			if accBytes += o.bytes - before; accBytes > maxAccBytes {
				capped = true
			}
		}
	}
	if lockLost() { // the cluster lock dropped: another instance may have started an analysis, this run's result is not written
		st.status, st.err = "failed", errClusterLockLost.Error()
		return
	}

	var findings []logFinding
	statements := 0
	sensObjs := map[string]bool{}
	for _, key := range order {
		o := acc[key]
		statements += len(o.stmts)
		fs := analyzeObject(full, strict, o)
		if len(fs) > 0 {
			sensObjs[key] = true
		}
		findings = append(findings, fs...)
	}
	st.objects, st.statements, st.findings, st.sens = len(order), statements, len(findings), len(sensObjs)
	evaluated := make([]string, 0, len(order))
	evaluated = append(evaluated, order...)
	if err := m.persist(context.Background(), runID, acc, evaluated, findings, scope); err != nil {
		st.status, st.err = "failed", "bulgular kaydedilemedi: "+err.Error()
		return
	}
	switch {
	case partial:
		st.status = "partial"
		st.details["note"] = "time_budget"
	case capped:
		st.status = "partial"
		st.details["note"] = "memory_cap"
	default:
		st.signature = p.signature
	}
}

// persist writes the findings. scope: see persistScope. Evidence is sticky by default (since the sample changes from run to run evidence not seen is not deleted at once);
// in every case evidence not seen for evidenceRetentionDays days is removed.
func (m *LogMiner) persist(ctx context.Context, runID int64, acc map[string]*objAcc, evaluated []string, findings []logFinding, scope persistScope) error {
	tx, err := m.db().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	const chunk = 300
	for i := 0; i < len(findings); i += chunk {
		end := i + chunk
		if end > len(findings) {
			end = len(findings)
		}
		var sb strings.Builder
		var args []any
		sb.WriteString(`INSERT INTO log_findings (db_name, obj, column_name, rule_id, rule_name, label, level, score, how, sampled, matches, ratio, matched, regulations, engine, asset, statements, run_id, first_seen, last_seen) VALUES `)
		seen := map[string]bool{}
		n := 0
		for _, f := range findings[i:end] {
			key := f.DB + "\x00" + f.Obj + "\x00" + f.Column + "\x00" + f.RuleID
			if seen[key] {
				continue // the same key cannot appear twice in one INSERT
			}
			seen[key] = true
			if n > 0 {
				sb.WriteString(",")
			}
			n++
			b := len(args)
			args = append(args, truncate(f.DB, 255), truncate(f.Obj, 255), truncate(f.Column, 255), truncate(f.RuleID, 64), truncate(f.RuleName, 160), truncate(f.Label, 16), f.Level, f.Score, f.How,
				f.Sampled, f.Matches, f.Ratio, truncate(f.Matched, 60), string(jsonOrEmpty(f.Regulations, "[]")), truncate(f.Engine, 16), truncate(f.Asset, 255), f.Statements, runID)
			sb.WriteString(fmt.Sprintf("($%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d::jsonb,$%d,$%d,$%d,$%d,NOW(),NOW())",
				b+1, b+2, b+3, b+4, b+5, b+6, b+7, b+8, b+9, b+10, b+11, b+12, b+13, b+14, b+15, b+16, b+17, b+18))
		}
		if n == 0 {
			continue
		}
		sb.WriteString(` ON CONFLICT (db_name, obj, column_name, rule_id) DO UPDATE SET rule_name=EXCLUDED.rule_name, label=EXCLUDED.label, level=EXCLUDED.level, score=EXCLUDED.score, how=EXCLUDED.how,
			sampled=EXCLUDED.sampled, matches=EXCLUDED.matches, ratio=EXCLUDED.ratio, matched=EXCLUDED.matched, regulations=EXCLUDED.regulations, engine=EXCLUDED.engine, asset=EXCLUDED.asset,
			statements=EXCLUDED.statements, run_id=EXCLUDED.run_id, last_seen=NOW()`)
		if _, err := tx.ExecContext(ctx, sb.String(), args...); err != nil {
			return err
		}
	}
	if scope == persistAll {
		if _, err := tx.ExecContext(ctx, `DELETE FROM log_findings WHERE run_id <> $1`, runID); err != nil {
			return err
		}
	}
	if scope == persistEvaluated {
		// The evidence of the examined objects that is not reproduced in this run is removed (evidence that became invalid is cleaned); objects not examined are not touched.
		type kv struct {
			D string `json:"d"`
			O string `json:"o"`
		}
		list := make([]kv, 0, len(evaluated))
		for _, key := range evaluated {
			o := acc[key]
			list = append(list, kv{truncate(o.db, 255), truncate(o.obj, 255)})
		}
		for i := 0; i < len(list); i += 2000 {
			end := i + 2000
			if end > len(list) {
				end = len(list)
			}
			b, _ := json.Marshal(list[i:end])
			if _, err := tx.ExecContext(ctx, `DELETE FROM log_findings f USING jsonb_to_recordset($1::jsonb) AS e(d text, o text) WHERE f.db_name = e.d AND f.obj = e.o AND f.run_id <> $2`, string(b), runID); err != nil {
				return err
			}
		}
	}
	// Evidence not seen for a long time is removed.
	if _, err := tx.ExecContext(ctx, `DELETE FROM log_findings WHERE last_seen < NOW() - make_interval(days => $1)`, evidenceRetentionDays); err != nil {
		return err
	}
	// Findings matching the false alarm exceptions are not written (the rule exception: assurance_sensitive_exceptions.go).
	if _, err := purgeLogExceptions(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// finish finalises the run record, writes an audit record and (if the data changed) refreshes the catalogue. The run row is finalised last.
func (m *LogMiner) finish(ctx context.Context, runID int64, trigger, by string, st runStats) {
	if st.status == "ok" || st.status == "partial" {
		rctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		if m.a.Sensitive != nil {
			if _, err := m.a.Sensitive.Reclassify(rctx); err != nil && ctx.Err() == nil {
				m.logf("could not refresh the catalog: %v", err)
			}
		}
		cancel()
	}
	action, outcome, sev := "log_discovery_completed", "success", "info"
	if st.status == "failed" {
		action, outcome, sev = "log_discovery_failed", "failure", "warning"
	}
	if m.a.Audit != nil && st.status != "unchanged" {
		actorRole := "system"
		if by != "" && by != "system" {
			actorRole = "admin"
		}
		m.a.Audit.Enqueue(AuditEvent{Category: AuditCatSensitive, Action: action, Outcome: outcome, Severity: sev, Actor: orDefault(by, "system"), ActorRole: actorRole, AuthMethod: "system",
			TargetType: "log_discovery", TargetID: strconv.FormatInt(runID, 10),
			Details: map[string]any{"trigger": trigger, "status": st.status, "rows": st.rows, "statements": st.statements, "objects": st.objects, "findings": st.findings,
				"sensitive_objects": st.sens, "error": truncate(st.err, 300)}})
	}
	var from, to any
	if st.from > 0 {
		from = time.UnixMilli(st.from).UTC()
	}
	if st.to > 0 {
		to = time.UnixMilli(st.to).UTC()
	}
	_, err := m.db().ExecContext(ctx, `UPDATE log_mining_runs SET finished_at=NOW(), status=$2, window_from=$3, window_to=$4, rows_scanned=$5, statements=$6, objects=$7, findings=$8,
		sensitive_objects=$9, error=$10, signature=$11, details=$12::jsonb WHERE id=$1`,
		runID, st.status, from, to, st.rows, st.statements, st.objects, st.findings, st.sens, truncate(st.err, 1000), st.signature, string(jsonOrEmpty(st.details, "{}")))
	if err != nil {
		m.logf("could not update the run record: %v", err)
	}
	// So that the run history does not grow without bound (analysis results are kept in a separate table).
	_, _ = m.db().ExecContext(ctx, `DELETE FROM log_mining_runs WHERE started_at < NOW() - interval '180 days'`)
	if st.status != "unchanged" {
		m.logf("analysis %s: %d events, %d objects, %d expressions, %d findings (%d sensitive objects) %s", st.status, st.rows, st.objects, st.statements, st.findings, st.sens, truncate(st.err, 200))
	}
}

// ---- scheduler ----

// Start starts the scheduled analysis.
func (m *LogMiner) Start(ctx context.Context) {
	m.mu.Lock()
	m.base = ctx
	m.mu.Unlock()
	go func() {
		m.recoverStale(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(90 * time.Second): // let the summary tables and the catalogue be ready
		}
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			m.tick(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// recoverStale closes the "running" runs left over from the previous process.
// If the cluster lock can be taken no instance is running an analysis; another instance's running run is not disturbed.
func (m *LogMiner) recoverStale(ctx context.Context) {
	if m.db() == nil {
		return
	}
	lock, ok, err := m.lockCluster(ctx)
	if err != nil || !ok {
		return
	}
	defer lock.Release()
	_, _ = m.db().ExecContext(ctx, `UPDATE log_mining_runs SET status='failed', finished_at=NOW(), error='analiz kesintiye uğradı (denetim düzlemi yeniden başladı)' WHERE status='running'`)
}

func (m *LogMiner) tick(ctx context.Context) {
	if ctx.Err() != nil || !m.ready() || m.Running() {
		return
	}
	if restoreHold(ctx, m.db(), "log mining") {
		return
	}
	cfg, err := m.storedSettings(ctx)
	if err != nil || !cfg.Enabled { // if the setting cannot be read it does not run with the defaults (on, heavily limited)
		return
	}
	last, err := m.LastRun(ctx)
	if err != nil {
		return
	}
	if last != nil {
		wait := time.Duration(cfg.IntervalHours) * time.Hour
		if last.Status == "failed" {
			wait = 30 * time.Minute
		}
		ref := last.StartedAt
		if last.FinishedAt != nil {
			ref = *last.FinishedAt
		}
		if m.now().Sub(ref) < wait {
			return
		}
	}
	if _, err := m.RunNow(ctx, "schedule", "system", false); err != nil && !errors.Is(err, errLogMineBusy) && ctx.Err() == nil {
		m.logf("could not start the scheduled analysis: %v", err)
	}
}

// ---- catalogue merge ----

// logOverlayItem is the log-sourced evidence for a catalogue key.
type logOverlayItem struct {
	DB, Obj string
	Result  sensitive.Result
}

// overlay turns the persistent log findings into an object-level classification. The key is the same as the (db_name, obj) in the daily inventory.
func (m *LogMiner) overlay(ctx context.Context) ([]logOverlayItem, error) {
	db := m.db()
	if db == nil {
		return nil, errLogMineNoDB
	}
	rows, err := db.QueryContext(ctx, `SELECT db_name, obj, column_name, rule_id, rule_name, label, score, how, sampled, matches, ratio, regulations FROM log_findings ORDER BY db_name, obj`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type acc struct {
		item   *logOverlayItem
		labels map[string]bool
		regs   map[string]bool
		max    int
	}
	idx := map[string]*acc{}
	var order []string
	for rows.Next() {
		var d, o, col, ruleID, ruleName, label, how string
		var score, sampled, matches int
		var ratio float64
		var regsRaw []byte
		if err := rows.Scan(&d, &o, &col, &ruleID, &ruleName, &label, &score, &how, &sampled, &matches, &ratio, &regsRaw); err != nil {
			return nil, err
		}
		key := d + "\x00" + o
		a := idx[key]
		if a == nil {
			a = &acc{item: &logOverlayItem{DB: d, Obj: o, Result: sensitive.Result{Object: o, Level: sensitive.LevelNone, Labels: []string{}, Regulations: []string{}, Basis: []sensitive.Evidence{}}}, labels: map[string]bool{}, regs: map[string]bool{}}
			idx[key] = a
			order = append(order, key)
		}
		colLabel := col
		if col == "*" {
			colLabel = "(?)"
		}
		ev := sensitive.Evidence{RuleID: "log:" + ruleID, Rule: ruleName, Weight: score, Source: "log"}
		if how == "value" {
			ev.Matched = fmt.Sprintf("%s · %.0f%% (%d/%d)", colLabel, ratio, matches, sampled)
		} else {
			ev.Matched = fmt.Sprintf("%s · %d/%d", colLabel, matches, sampled)
		}
		a.item.Result.Basis = append(a.item.Result.Basis, ev)
		a.labels[label] = true
		var regs []string
		_ = json.Unmarshal(regsRaw, &regs)
		for _, g := range regs {
			a.regs[g] = true
		}
		if score > a.max {
			a.max = score
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]logOverlayItem, 0, len(order))
	for _, key := range order {
		a := idx[key]
		res := &a.item.Result
		score := a.max + 5*(len(a.labels)-1)
		if score > 100 {
			score = 100
		}
		res.Score, res.Level = score, sensitive.LevelForScore(score)
		for l := range a.labels {
			res.Labels = append(res.Labels, l)
		}
		for g := range a.regs {
			res.Regulations = append(res.Regulations, g)
		}
		sort.Strings(res.Labels)
		sort.Strings(res.Regulations)
		sort.SliceStable(res.Basis, func(i, j int) bool { return res.Basis[i].Weight > res.Basis[j].Weight })
		if len(res.Basis) > 12 {
			res.Basis = res.Basis[:12]
		}
		out = append(out, *a.item)
	}
	return out, nil
}

// ---- finding queries and summary ----

// LogFinding is the API view of a log finding.
type LogFinding struct {
	DB          string    `json:"db_name"`
	Obj         string    `json:"object"`
	Column      string    `json:"column"` // "*": the value could not be bound to a column
	RuleID      string    `json:"rule_id"`
	Rule        string    `json:"rule"`
	Label       string    `json:"label"`
	Level       string    `json:"level"`
	Score       int       `json:"score"`
	How         string    `json:"how"` // name | value
	Sampled     int       `json:"sampled"`
	Matches     int       `json:"matches"`
	Ratio       float64   `json:"ratio"`
	Matched     string    `json:"matched"`
	Regulations []string  `json:"regulations"`
	Engine      string    `json:"engine"`
	Asset       string    `json:"asset"`
	Statements  int       `json:"statements"`
	FirstSeen   time.Time `json:"first_seen"`
	LastSeen    time.Time `json:"last_seen"`
}

// LogFindingFilter is the finding list filter.
type LogFindingFilter struct {
	Label, Level, How, Q string
	Limit, Offset        int
}

// ListFindings returns the findings (most sensitive first) paged.
func (m *LogMiner) ListFindings(ctx context.Context, f LogFindingFilter) ([]LogFinding, int64, error) {
	db := m.db()
	if db == nil {
		return nil, 0, errLogMineNoDB
	}
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	var conds []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, strings.ReplaceAll(cond, "$", "$"+strconv.Itoa(len(args))))
	}
	if f.Label != "" {
		add("label = $", f.Label)
	}
	if f.Level != "" {
		add("level = $", f.Level)
	}
	if f.How != "" {
		add("how = $", f.How)
	}
	if q := strings.TrimSpace(f.Q); q != "" {
		args = append(args, "%"+strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)+"%")
		n := strconv.Itoa(len(args))
		conds = append(conds, "(obj ILIKE $"+n+" OR column_name ILIKE $"+n+" OR db_name ILIKE $"+n+")")
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	var total int64
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM log_findings`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`SELECT db_name, obj, column_name, rule_id, rule_name, label, level, score, how, sampled, matches, ratio, matched, regulations, engine, asset, statements, first_seen, last_seen
		FROM log_findings%s ORDER BY score DESC, db_name, obj, column_name, how DESC, rule_id LIMIT %d OFFSET %d`, where, f.Limit, f.Offset), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []LogFinding{}
	for rows.Next() {
		var x LogFinding
		var regs []byte
		if err := rows.Scan(&x.DB, &x.Obj, &x.Column, &x.RuleID, &x.Rule, &x.Label, &x.Level, &x.Score, &x.How, &x.Sampled, &x.Matches, &x.Ratio, &x.Matched, &regs, &x.Engine, &x.Asset, &x.Statements, &x.FirstSeen, &x.LastSeen); err != nil {
			return nil, 0, err
		}
		x.FirstSeen, x.LastSeen = x.FirstSeen.UTC(), x.LastSeen.UTC()
		_ = json.Unmarshal(regs, &x.Regulations)
		if x.Regulations == nil {
			x.Regulations = []string{}
		}
		out = append(out, x)
	}
	return out, total, rows.Err()
}

// LogMineSummary is the summary of the log discovery dashboard.
type LogMineSummary struct {
	Settings       LogMineSettings  `json:"settings"`
	LastRun        *LogMineRun      `json:"last_run"`
	Running        bool             `json:"running"`
	NextRunAt      *time.Time       `json:"next_run_at"`
	Objects        int64            `json:"objects"`         // number of objects with a log finding
	Columns        int64            `json:"columns"`         // number of distinct columns with a log finding
	Findings       int64            `json:"findings"`        // number of evidence rows
	CatalogObjects int64            `json:"catalog_objects"` // objects contributing to the catalogue with log evidence
	LogOnly        int64            `json:"log_only"`        // objects entering the catalogue ONLY from the logs (not found by the name rule/scan)
	ByLabel        map[string]int64 `json:"by_label"`
	ByLevel        map[string]int64 `json:"by_level"`
}

// Summary computes the dashboard's summary.
func (m *LogMiner) Summary(ctx context.Context) (LogMineSummary, error) {
	sum := LogMineSummary{ByLabel: map[string]int64{}, ByLevel: map[string]int64{}, Settings: m.Settings(ctx), Running: m.Running()}
	db := m.db()
	if db == nil {
		return sum, errLogMineNoDB
	}
	last, err := m.LastRun(ctx)
	if err != nil {
		return sum, err
	}
	sum.LastRun = last
	if last != nil && sum.Settings.Enabled {
		ref := last.StartedAt
		if last.FinishedAt != nil {
			ref = *last.FinishedAt
		}
		wait := time.Duration(sum.Settings.IntervalHours) * time.Hour
		if last.Status == "failed" {
			wait = 30 * time.Minute
		}
		next := ref.Add(wait).UTC()
		sum.NextRunAt = &next
	}
	_ = db.QueryRowContext(ctx, `SELECT count(DISTINCT (db_name, obj)), count(DISTINCT (db_name, obj, column_name)) FILTER (WHERE column_name <> '*'), count(*) FROM log_findings`).Scan(&sum.Objects, &sum.Columns, &sum.Findings)
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM sensitive_catalog WHERE basis @> '[{"source":"log"}]'::jsonb`).Scan(&sum.CatalogObjects)
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM sensitive_catalog WHERE source = 'log'`).Scan(&sum.LogOnly)
	for _, q := range []struct {
		col string
		m   map[string]int64
	}{{"label", sum.ByLabel}, {"level", sum.ByLevel}} {
		r, err := db.QueryContext(ctx, `SELECT `+q.col+`, count(DISTINCT (db_name, obj, column_name)) FROM log_findings GROUP BY 1`)
		if err != nil {
			continue
		}
		for r.Next() {
			var k string
			var n int64
			if r.Scan(&k, &n) == nil {
				q.m[k] = n
			}
		}
		r.Close()
	}
	return sum, nil
}

// Reset deletes the log findings (the next analysis runs from scratch, without the change check). It is rejected while another analysis is running (in this or another instance); the deletion and the signature
// cleanup are in a single transaction (if the findings were deleted and the signature stayed, later runs would say "no change").
func (m *LogMiner) Reset(ctx context.Context) error {
	db := m.db()
	if db == nil {
		return errLogMineNoDB
	}
	if !m.acquire() {
		return errLogMineBusy
	}
	defer m.release()
	lock, ok, err := m.lockCluster(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return errLogMineBusy
	}
	defer lock.Release()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE log_mining_runs SET signature = '' WHERE signature <> ''`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM log_findings`); err != nil {
		return err
	}
	return tx.Commit()
}
