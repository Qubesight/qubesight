// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package chmem supplies ClickHouse query memory settings based on the server's real memory ceiling and does not fail a query that hits the memory limit:
// it waits and retries with less memory (fewer threads, smaller blocks, earlier spill to disk).
//
// Why: fixed numbers (6 GB per query, 1 GB spill to disk) did not fit every environment. In the lab, ClickHouse's total ceiling was 4.2 GB while the query ceiling was 6 GB:
// the query ceiling never came into play, and a heavy query filled the whole server's memory and failed with "MEMORY_LIMIT_EXCEEDED" (October 25, during the dashboard
// computations after the conversion). The ceiling is now read from the server on every install (max_server_memory_usage: container memory x ratio) and the settings are scaled to it.
//
// Levels:
//   - 0 (normal): a query may use 55% of the ceiling; grouping and sorting spill to disk after 20% of the ceiling.
//   - 1: threads are halved, blocks shrink, the spill-to-disk threshold is 8% of the ceiling, joins are partial (grace hash).
//   - 2: a single thread, the smallest blocks, spill threshold 2% of the ceiling (at least 32 MB).
//
// Retry is done only for REPEATABLE queries: reads (SELECT/WITH/SHOW/DESCRIBE/EXISTS) and writes the caller marks with Idempotent.
// A partially completed INSERT ... SELECT may have written some blocks; with aggregating summary tables, repeating it would count twice. So aggregating writes
// are handled by their own methods (repair the partial one, proceed with a smaller slice); they obtain the level with WithLevel.
package chmem

import (
	"context"
	"errors"
	"fmt"
	"log"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/chmut"
)

// MaxLevel is the level with the lowest memory.
const MaxLevel = 2

// IsMemoryErr reports whether the error is a ClickHouse memory limit (query, user or server ceiling).
func IsMemoryErr(err error) bool {
	if err == nil {
		return false
	}
	var stuck *UserMemoryStuckError
	if errors.As(err, &stuck) {
		return false // the per-user counter is stuck: a lower memory tier cannot help (usermem.go)
	}
	var ex *clickhouse.Exception
	if errors.As(err, &ex) && ex.Code == 241 {
		return true
	}
	m := err.Error()
	return strings.Contains(m, "code: 241") || strings.Contains(m, "MEMORY_LIMIT_EXCEEDED") || strings.Contains(m, "Memory limit")
}

// Budget is the server's memory ceiling (bytes) and the default number of threads per query.
type Budget struct {
	ServerCap uint64
	Threads   uint64
}

// Settings are the level's ClickHouse settings. If the ceiling is unknown (0), memory numbers are not supplied: the server's own settings apply.
func (b Budget) Settings(level int) clickhouse.Settings {
	if level < 0 {
		level = 0
	}
	if level > MaxLevel {
		level = MaxLevel
	}
	s := clickhouse.Settings{}
	pct := func(p uint64, floor uint64) uint64 {
		v := b.ServerCap / 100 * p
		if v < floor {
			v = floor
		}
		return v
	}
	const mib = 1 << 20
	if b.ServerCap > 0 {
		limitPct, spillPct := map[int]uint64{0: 55, 1: 60, 2: 70}[level], map[int]uint64{0: 20, 1: 8, 2: 2}[level]
		s["max_memory_usage"] = pct(limitPct, 256*mib)
		s["max_bytes_before_external_group_by"] = pct(spillPct, 32*mib)
		s["max_bytes_before_external_sort"] = pct(spillPct, 32*mib)
	} else if level > 0 {
		spill := map[int]uint64{1: 256 * mib, 2: 64 * mib}[level]
		s["max_bytes_before_external_group_by"] = spill
		s["max_bytes_before_external_sort"] = spill
	}
	switch level {
	case 1:
		threads := b.Threads / 2
		if threads < 1 {
			threads = 1
		}
		s["max_threads"] = threads
		s["max_block_size"] = 16384
		s["join_algorithm"] = "grace_hash,hash"
		s["grace_hash_join_initial_buckets"] = 16
		s["aggregation_memory_efficient_merge_threads"] = 1
		s["max_insert_threads"] = 1
	case 2:
		s["max_threads"] = uint64(1)
		s["max_block_size"] = 4096
		s["join_algorithm"] = "grace_hash,partial_merge,hash"
		s["grace_hash_join_initial_buckets"] = 64
		s["aggregation_memory_efficient_merge_threads"] = 1
		s["max_insert_threads"] = 1
		s["min_insert_block_size_rows"] = 65536
		s["min_insert_block_size_bytes"] = 64 * mib
	}
	return s
}

type ctxKey int

const (
	keyLevel ctxKey = iota
	keyIdempotent
	keyExtra
)

// WithLevel asks that queries in this context start at no lower than this level (e.g. slices reduced after a memory error).
func WithLevel(ctx context.Context, level int) context.Context {
	return context.WithValue(ctx, keyLevel, level)
}

// LevelOf is the starting level the context asks for.
func LevelOf(ctx context.Context) int {
	l, _ := ctx.Value(keyLevel).(int)
	return l
}

// Idempotent declares that writes in this context are repeatable (writing the same data a second time does not change the result: set union,
// overwriting export ...). On a memory error these writes are also retried with less memory.
func Idempotent(ctx context.Context) context.Context {
	return context.WithValue(ctx, keyIdempotent, true)
}

// WithSettings adds non-memory ClickHouse settings to the query (e.g. max_query_size). Use this instead of clickhouse.WithSettings: the wrapper
// sets up the settings itself on every query, and clickhouse.Context's settings map cannot be merged (a new one replaces the old one).
func WithSettings(ctx context.Context, s clickhouse.Settings) context.Context {
	merged := clickhouse.Settings{}
	if prev, ok := ctx.Value(keyExtra).(clickhouse.Settings); ok {
		for k, v := range prev {
			merged[k] = v
		}
	}
	for k, v := range s {
		merged[k] = v
	}
	return context.WithValue(ctx, keyExtra, merged)
}

// readOnly reports whether the statement is a query that does not write data.
func readOnly(q string) bool {
	q = strings.TrimLeft(q, " \t\r\n(")
	for strings.HasPrefix(q, "--") || strings.HasPrefix(q, "/*") {
		if strings.HasPrefix(q, "--") {
			if i := strings.IndexByte(q, '\n'); i >= 0 {
				q = strings.TrimLeft(q[i+1:], " \t\r\n(")
				continue
			}
			return false
		}
		if i := strings.Index(q, "*/"); i >= 0 {
			q = strings.TrimLeft(q[i+2:], " \t\r\n(")
			continue
		}
		return false
	}
	if len(q) > 9 {
		q = q[:9]
	}
	u := strings.ToUpper(q)
	for _, p := range []string{"SELECT", "WITH", "SHOW", "DESCRIBE", "DESC ", "EXISTS", "EXPLAIN"} {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	return false
}

// retryWaits: the wait before each level-by-level retry. Memory is often full because of other concurrent queries; waiting gives them a
// chance to finish. The last attempt is at the lowest level, after the longest wait.
var retryWaits = []time.Duration{time.Second, 3 * time.Second, 15 * time.Second}

// levelSettings and onRetry are points tests can substitute.
var (
	levelSettings = func(b Budget, level int) clickhouse.Settings { return b.Settings(level) }
	onRetry       func(level int)
)

// Conn is a ClickHouse connection wrapper that sets up memory settings and retries on a memory error.
type Conn struct {
	driver.Conn
	mu     sync.Mutex
	budget Budget
	known  bool
	probed time.Time
	// checked: last cheap restart check; started: server start time the budget was read under; reprobe: a check failed, so the next success re-reads.
	checked time.Time
	started time.Time
	reprobe bool
	gate    atomic.Pointer[Gate] // reachability gate for archive statements (archiveguard.go)
	// killHook replaces the KILL QUERY round trip of the archive guard (tests only).
	killHook func(ctx context.Context, qid string) error
	// settings: which query settings the server has (version differences), see settingKnown.
	settingsMu    sync.Mutex
	settingsKnown map[string]settingProbe
}

type settingProbe struct {
	known bool
	at    time.Time
}

// settingKnown reports whether the server has the query setting. A setting of a newer server (lightweight_deletes_sync is not one of 24.3: sent there, the statement fails with
// "Unknown setting") must only be sent where it exists. The answer is kept for budgetRefresh (the server can be replaced by a newer version underneath a running process); a
// server that cannot be asked counts as knowing it, so the setting is sent and the server's own error says what is wrong.
func (c *Conn) settingKnown(ctx context.Context, name string) bool {
	c.settingsMu.Lock()
	if p, ok := c.settingsKnown[name]; ok && time.Since(p.at) < budgetRefresh {
		c.settingsMu.Unlock()
		return p.known
	}
	c.settingsMu.Unlock()
	var n uint64
	if err := c.Conn.QueryRow(ctx, "SELECT count() FROM system.settings WHERE name = ?", name).Scan(&n); err != nil {
		return true
	}
	c.settingsMu.Lock()
	if c.settingsKnown == nil {
		c.settingsKnown = map[string]settingProbe{}
	}
	c.settingsKnown[name] = settingProbe{known: n > 0, at: time.Now()}
	c.settingsMu.Unlock()
	return n > 0
}

// Wrap wraps the connection.
func Wrap(c driver.Conn) driver.Conn {
	if c == nil {
		return nil
	}
	if _, ok := c.(*Conn); ok {
		return c
	}
	return &Conn{Conn: c}
}

// budgetRefresh: the ceiling can change (the capacity setting was changed and ClickHouse restarted); it is re-read every few minutes.
const budgetRefresh = 5 * time.Minute

// restartCheckEvery: how often a cheap "did the server restart" check runs inside the refresh window. A restart is how new container limits reach
// ClickHouse (./install.sh --resize-clickhouse recreates it), and without the check the old thread and block-size budget stayed in use for up to
// budgetRefresh (lab round 10, R10-3: first search 40 s after the resize still ran with 2 threads).
const restartCheckEvery = 10 * time.Second

// restartSlack: server start times closer than this are the same start (uptime() has second resolution and the two reads are not simultaneous).
const restartSlack = 15 * time.Second

// Budget is the server's current memory ceiling; if it cannot be read, it returns the last known one (zero if never known).
// The ceiling is re-read every budgetRefresh, and at once when the server start time changed or the connection was lost and came back.
func (c *Conn) Budget(ctx context.Context) Budget {
	c.mu.Lock()
	if c.known && time.Since(c.probed) < budgetRefresh || !c.probed.IsZero() && time.Since(c.probed) < 30*time.Second {
		if !c.known || c.started.IsZero() || time.Since(c.checked) < restartCheckEvery {
			b := c.budget
			c.mu.Unlock()
			return b
		}
		c.checked = time.Now()
		c.mu.Unlock()
		if !c.serverRestarted(ctx) {
			c.mu.Lock()
			b := c.budget
			c.mu.Unlock()
			return b
		}
		c.mu.Lock()
	}
	c.probed = time.Now()
	c.mu.Unlock()
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var b Budget
	var threads, uptime uint64
	err := c.Conn.QueryRow(pctx, `SELECT
		(SELECT toUInt64OrZero(value) FROM system.server_settings WHERE name = 'max_server_memory_usage'),
		toUInt64(getSetting('max_threads')), toUInt64(uptime())`).Scan(&b.ServerCap, &threads, &uptime)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		return c.budget
	}
	b.Threads = threads
	if b.Threads == 0 {
		b.Threads = 1
	}
	if !c.known || c.budget != b {
		log.Printf("[chmem] ClickHouse memory ceiling %d MB, %d threads per query: the query settings follow it", b.ServerCap>>20, b.Threads)
	}
	c.budget, c.known = b, true
	c.started, c.reprobe, c.checked = time.Now().Add(-time.Duration(uptime)*time.Second), false, time.Now()
	return b
}

// serverRestarted is the cheap check: one uptime() read. True when the server started at a different time than the one the budget was read under, or
// when an earlier check could not reach it (connection lost; whatever answers now may be a different server).
func (c *Conn) serverRestarted(ctx context.Context) bool {
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	var up uint64
	err := c.Conn.QueryRow(pctx, `SELECT toUInt64(uptime())`).Scan(&up)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.reprobe = true
		return false
	}
	started := time.Now().Add(-time.Duration(up) * time.Second)
	d := started.Sub(c.started)
	if d < 0 {
		d = -d
	}
	return c.reprobe || d > restartSlack
}

// Threads limits the query's thread count (so that background jobs do not choke the server). "SETTINGS max_threads" is not written into the query text:
// a setting in the text overrides everything and would prevent retrying with fewer threads after a memory error.
func Threads(ctx context.Context, n uint64) context.Context {
	return WithSettings(ctx, clickhouse.Settings{"max_threads": n})
}

// prepare puts the level's settings (and the caller's extra settings) into the context. The caller's setting wins; only the level's lower memory
// and thread counts (on retry) take precedence over the caller's. q is the statement: one that reads whole rows through a FINAL merge gets a bounded
// block size even at the normal level (finalBlockRows).
func (c *Conn) prepare(ctx context.Context, level int, q string) context.Context {
	return clickhouse.Context(ctx, clickhouse.WithSettings(c.settingsFor(ctx, level, q)))
}

func (c *Conn) settings(ctx context.Context, level int) clickhouse.Settings {
	return c.settingsFor(ctx, level, "")
}

// finalRE: a FINAL modifier (ReplacingMergeTree read that deduplicates by merging the parts' rows). A literal "final" inside a string only makes the bound
// apply to a statement that did not need it, which costs nothing measurable.
var finalRE = regexp.MustCompile(`(?i)\bFINAL\b`)

// Per row of block ClickHouse holds about 100-120 KB when a FINAL read merges several parts of a wide table (global_db_activity_logs: the SQL text
// column alone is 1.1 KB per row, and every part range and thread keeps blocks in flight; lab, 7.5 M rows: 1.57 GiB at 16384 rows, 468 MiB at 4096,
// and at the default 65,409 a single 2 GiB allocation). The block size is therefore derived from the ceiling and the thread count, not fixed.
const finalRowBudget = 256 << 10

// finalBlockRows is the block size (rows) for a FINAL read: a quarter of the ceiling shared by the threads, 256 KiB of ceiling per row of block.
// 0: no ceiling known, the server's own setting applies.
func (b Budget) finalBlockRows() uint64 {
	if b.ServerCap == 0 {
		return 0
	}
	th := b.Threads
	if th < 1 {
		th = 1
	}
	rows := b.ServerCap / (finalRowBudget * th)
	if rows < 2048 {
		rows = 2048
	}
	if rows > 65409 {
		rows = 65409
	}
	return rows
}

func (c *Conn) settingsFor(ctx context.Context, level int, q string) clickhouse.Settings {
	b := c.Budget(ctx)
	s := levelSettings(b, level)
	if q != "" && finalRE.MatchString(q) {
		if rows := b.finalBlockRows(); rows > 0 {
			if cur, ok := asUint(s["max_block_size"]); !ok || rows < cur {
				s["max_block_size"] = rows
			}
		}
	}
	if extra, ok := ctx.Value(keyExtra).(clickhouse.Settings); ok {
		for k, v := range extra {
			if cur, ok := s[k]; ok && level > 0 && lower(cur, v) {
				continue
			}
			s[k] = v
		}
	}
	// More threads than ClickHouse itself would pick (its max_threads is the cores it sees) cost memory in every stream and gain nothing: the callers'
	// Threads(ctx, 4) is a limit, not a request for more (lab: 2 cores, 4 threads).
	if th, ok := asUint(s["max_threads"]); ok && b.Threads > 0 && th > b.Threads {
		s["max_threads"] = b.Threads
	}
	return s
}

// lower reports whether a is a number smaller than b.
func lower(a, b any) bool {
	x, okA := asUint(a)
	y, okB := asUint(b)
	return okA && okB && x < y
}

func asUint(v any) (uint64, bool) {
	switch n := v.(type) {
	case int:
		return uint64(n), n >= 0
	case int64:
		return uint64(n), n >= 0
	case uint64:
		return n, true
	case uint32:
		return uint64(n), true
	}
	return 0, false
}

// next returns the level of the next attempt after a memory error; false if no attempts remain or the context has ended.
func next(ctx context.Context, attempt *int, level *int, q string, err error) bool {
	if *attempt >= len(retryWaits) || ctx.Err() != nil {
		return false
	}
	wait := retryWaits[*attempt]
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < wait+time.Second {
		// If time is insufficient, one more attempt is made at the lowest level without waiting.
		if *level >= MaxLevel {
			return false
		}
		wait = 0
	}
	*attempt++
	if *level < MaxLevel {
		*level++
	}
	if onRetry != nil {
		onRetry(*level)
	}
	log.Printf("[chmem] ClickHouse memory limit (%s); after %s, retrying with less memory (tier %d): %s", short(err.Error(), 160), wait, *level, short(q, 120))
	if wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
		}
	}
	return true
}

func short(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// exhausted explains that the last attempt also failed due to memory (the original error is preserved).
func exhausted(err error) error {
	if !IsMemoryErr(err) {
		return err
	}
	return fmt.Errorf("ClickHouse belleği yetmedi; sorgu en düşük bellek kademesinde de tamamlanamadı (sunucunun bellek sınırını büyütün ya da aralığı daraltın): %w", err)
}

func (c *Conn) retryable(ctx context.Context, q string) bool {
	if readOnly(q) {
		return true
	}
	v, _ := ctx.Value(keyIdempotent).(bool)
	return v
}

// Exec runs a write with the level's settings; if it is repeatable, it retries on a memory error.
// insertSelectRE: INSERT INTO t [(columns)] [SETTINGS ...] SELECT|WITH|( ... - a write derived from other tables.
var insertSelectRE = regexp.MustCompile("(?is)^\\s*INSERT\\s+INTO\\s+(?:TABLE\\s+)?[\\w.`\"]+\\s*(?:\\([^)]*\\))?\\s*(?:SETTINGS\\s+[^()]*?\\s+)?\\(?\\s*(?:SELECT|WITH)\\b")

// Exec runs a write with the memory level. For writes derived with INSERT ... SELECT, ClickHouse's block deduplication
// (insert_deduplicate) is turned off: in a replicated table, two blocks with the same content (e.g. the same dashboard summary of two slices under constant-rate traffic, or the summary of a
// day that was deleted and rebuilt) were counted as "already present" and silently dropped (lab, October 27: dashboard summaries undercounted by thousands of events
// per hour). The repeat safety of these writes is ensured by their own logic (slice rollback, log_id sets); if the caller set the setting explicitly, that applies.
// On a single server (non-replicated table, deduplication window 0) it has no effect.
func (c *Conn) Exec(ctx context.Context, q string, args ...any) error {
	if insertSelectRE.MatchString(q) {
		if extra, _ := ctx.Value(keyExtra).(clickhouse.Settings); extra["insert_deduplicate"] == nil {
			ctx = WithSettings(ctx, clickhouse.Settings{"insert_deduplicate": 0})
		}
	}
	ctx, done, gerr := c.guard(ctx, q)
	if gerr != nil {
		return gerr
	}
	defer done()
	ctx = clusterDDLBound(ctx, q)
	if st, ok := chmut.Parse(q); ok {
		// A mutation is never waited for on the server (chmut): it is submitted asynchronously and polled from here, within the caller's deadline.
		return chmut.Do(ctx, c.Conn, st, q, func(ctx context.Context, aq string) error {
			if st.Light {
				// A lightweight DELETE FROM waits by lightweight_deletes_sync (default: every replica), not by a clause of the text: ask for no wait as a query setting.
				ls := chmut.LightSettings()
				if !c.settingKnown(ctx, "lightweight_deletes_sync") {
					delete(ls, "lightweight_deletes_sync") // 24.3: the wait of a lightweight delete is mutations_sync, which is in the set
				}
				ctx = WithSettings(ctx, settingsOf(ls))
			}
			return c.execLevels(ctx, aq, args...)
		})
	}
	if k, ok := chmut.ParseQueued(q); ok {
		// DROP/DETACH PARTITION, TRUNCATE, OPTIMIZE, ATTACH/REPLACE PARTITION ... FROM and the metadata ALTERs: the log-entry wait (alter_sync) is on the server too and cannot be ended
		// from here; same rule, see chmut/queued.go.
		return chmut.DoQueued(ctx, c.Conn, k, q, func(ctx context.Context, aq string) error {
			return c.execLevels(WithSettings(ctx, settingsOf(k.Settings(ctx))), aq, args...)
		})
	}
	return c.execLevels(ctx, q, args...)
}

// clusterDDLBound: an ON CLUSTER statement waits on the initiator for the other hosts until distributed_ddl_task_timeout (default 180 s; a negative value, which a profile can set,
// means for ever: https://clickhouse.com/docs/reference/settings/session-settings/distributed-ddl.md#distributed_ddl_task_timeout). The statement is sent with a bound that never
// exceeds what the caller can still wait; a caller that sets the setting itself keeps its value.
func clusterDDLBound(ctx context.Context, q string) context.Context {
	if !chmut.OnClusterDDL(q) {
		return ctx
	}
	if extra, _ := ctx.Value(keyExtra).(clickhouse.Settings); extra["distributed_ddl_task_timeout"] != nil {
		return ctx
	}
	return WithSettings(ctx, clickhouse.Settings{"distributed_ddl_task_timeout": chmut.ClusterDDLTimeoutSec(ctx)})
}

func settingsOf(m map[string]any) clickhouse.Settings {
	out := clickhouse.Settings{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// execLevels sends a write with the level's settings; a repeatable one is retried with less memory on a memory error.
func (c *Conn) execLevels(ctx context.Context, q string, args ...any) error {
	level, attempt := LevelOf(ctx), 0
	for {
		err := c.Conn.Exec(c.prepare(ctx, level, q), q, args...)
		if se := c.userMemoryStuck(ctx, err); se != nil {
			return se
		}
		if !IsMemoryErr(err) || !c.retryable(ctx, q) || !next(ctx, &attempt, &level, q, err) {
			return exhausted(err)
		}
	}
}

// Select reads the result into the dest slice; on a memory error the slice is emptied and the query retried.
func (c *Conn) Select(ctx context.Context, dest any, q string, args ...any) error {
	ctx, done, gerr := c.guard(ctx, q)
	if gerr != nil {
		return gerr
	}
	defer done()
	level, attempt := LevelOf(ctx), 0
	for {
		resetSlice(dest)
		err := c.Conn.Select(c.prepare(ctx, level, q), dest, q, args...)
		if se := c.userMemoryStuck(ctx, err); se != nil {
			return se
		}
		if !IsMemoryErr(err) || !c.retryable(ctx, q) || !next(ctx, &attempt, &level, q, err) {
			return exhausted(err)
		}
	}
}

func resetSlice(dest any) {
	v := reflect.ValueOf(dest)
	if v.Kind() == reflect.Pointer && !v.IsNil() && v.Elem().Kind() == reflect.Slice {
		v.Elem().SetLen(0)
	}
}

// Query runs the query. A memory error often arrives before the first row, during streaming: if no row has been delivered yet, the query is
// re-run with less memory and the caller does not notice. An error after rows were delivered is returned as is.
func (c *Conn) Query(ctx context.Context, q string, args ...any) (driver.Rows, error) {
	ctx, done, gerr := c.guard(ctx, q)
	if gerr != nil {
		return nil, gerr
	}
	rows, err := c.query(ctx, q, args...)
	if err != nil {
		done()
		return nil, err
	}
	return &doneRows{Rows: rows, done: done}, nil
}

func (c *Conn) query(ctx context.Context, q string, args ...any) (driver.Rows, error) {
	level, attempt := LevelOf(ctx), 0
	for {
		rows, err := c.Conn.Query(c.prepare(ctx, level, q), q, args...)
		if err == nil {
			if !c.retryable(ctx, q) {
				return rows, nil
			}
			return &retryRows{Rows: rows, c: c, ctx: ctx, q: q, args: args, level: level, attempt: attempt}, nil
		}
		if se := c.userMemoryStuck(ctx, err); se != nil {
			return nil, se
		}
		if !IsMemoryErr(err) || !c.retryable(ctx, q) || !next(ctx, &attempt, &level, q, err) {
			return nil, exhausted(err)
		}
	}
}

type retryRows struct {
	driver.Rows
	c         *Conn
	ctx       context.Context
	q         string
	args      []any
	level     int
	attempt   int
	delivered bool
	err       error
}

func (r *retryRows) Next() bool {
	for {
		if r.Rows.Next() {
			r.delivered = true
			return true
		}
		err := r.Rows.Err()
		if r.delivered || !IsMemoryErr(err) {
			return false
		}
		if se := r.c.userMemoryStuck(r.ctx, err); se != nil {
			_ = r.Rows.Close()
			r.err = se
			return false
		}
		_ = r.Rows.Close()
		if !next(r.ctx, &r.attempt, &r.level, r.q, err) {
			r.err = exhausted(err)
			return false
		}
		rows, qerr := r.c.Conn.Query(r.c.prepare(r.ctx, r.level, r.q), r.q, r.args...)
		for qerr != nil {
			if !IsMemoryErr(qerr) || !next(r.ctx, &r.attempt, &r.level, r.q, qerr) {
				r.err = exhausted(qerr)
				return false
			}
			rows, qerr = r.c.Conn.Query(r.c.prepare(r.ctx, r.level, r.q), r.q, r.args...)
		}
		r.Rows = rows
	}
}

func (r *retryRows) Err() error {
	if r.err != nil {
		return r.err
	}
	if err := r.Rows.Err(); err != nil {
		return exhausted(err)
	}
	return nil
}

// QueryRow runs a single-row query; a memory error is seen during Scan and the query is re-run with less memory.
func (c *Conn) QueryRow(ctx context.Context, q string, args ...any) driver.Row {
	ctx, done, gerr := c.guard(ctx, q)
	if gerr != nil {
		return errRow{err: gerr}
	}
	level := LevelOf(ctx)
	return &retryRow{Row: c.Conn.QueryRow(c.prepare(ctx, level, q), q, args...), c: c, ctx: ctx, q: q, args: args, level: level, done: done}
}

type retryRow struct {
	driver.Row
	c       *Conn
	ctx     context.Context
	q       string
	args    []any
	level   int
	attempt int
	done    func() // stops the server-side termination guard for statements that read the archive (coldtier archive guard; archiveguard.go)
}

func (r *retryRow) do(scan func(driver.Row) error) error {
	for {
		err := scan(r.Row)
		if se := r.c.userMemoryStuck(r.ctx, err); se != nil {
			r.done()
			return se
		}
		if !IsMemoryErr(err) || !r.c.retryable(r.ctx, r.q) || !next(r.ctx, &r.attempt, &r.level, r.q, err) {
			r.done()
			return exhausted(err)
		}
		r.Row = r.c.Conn.QueryRow(r.c.prepare(r.ctx, r.level, r.q), r.q, r.args...)
	}
}

func (r *retryRow) Scan(dest ...any) error {
	return r.do(func(row driver.Row) error { return row.Scan(dest...) })
}

func (r *retryRow) ScanStruct(dest any) error {
	return r.do(func(row driver.Row) error { return row.ScanStruct(dest) })
}

func (r *retryRow) Err() error {
	err := r.Row.Err()
	r.done()
	return exhausted(err)
}
