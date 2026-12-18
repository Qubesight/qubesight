// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package chmut runs ClickHouse mutations (ALTER TABLE ... DELETE / UPDATE / MATERIALIZE ...) without ever waiting for them on the server.
//
// Why (lab incident, December 14): a replication queue entry that could never be fetched (NO_REPLICA_HAS_PART) kept the mutations of a table unassigned.
// The product's rollup repair issued `ALTER TABLE ... DELETE ... SETTINGS mutations_sync = 2` every 30-60 minutes and the server waited for the mutation
// for ever: the Go side gave up (context deadline), the server-side query did not (KILL QUERY only sets is_cancelled, the wait loop ignores it). Seven such
// queries piled up, the per-user memory counter of ClickHouse drifted to its limit (max_memory_usage_for_user) and every query of the user failed with code 241
// while the server's real memory was nearly empty: ingestion stopped for 4.5 hours.
//
// The rule implemented here:
//   - A mutation is submitted with mutations_sync = 0 (the statement returns as soon as the mutation is recorded). Whatever the caller asked for in the statement
//     (mutations_sync = 1 or 2) is honoured by POLLING system.mutations from this side, with the caller's own context deadline and a hard cap
//     (QUBESIGHT_CH_MUTATION_WAIT_SEC, default 1800 s). 1 polls this replica, 2 polls every replica of the cluster (clusterAllReplicas, as the other cluster-wide reads do).
//     Nothing waits on the server: when the deadline passes the caller gets a *PendingError and the mutation stays queued (it is valid; it finishes when the table heals).
//   - A background job opts into NoStack(ctx, name): it does not submit a new mutation for a table while an earlier UNFINISHED mutation of the same kind (DELETE, UPDATE, ...)
//     exists for it. The call returns a *PendingError with Submitted=false and the skip is logged once per state change, not every round.
//
// The same rule covers the statements whose wait is not a mutation wait but is just as unbounded on the server (queued.go): lightweight DELETE FROM (lightweight_deletes_sync,
// default 2 = every replica) is parsed here as a mutation; DROP PARTITION, TRUNCATE and OPTIMIZE (alter_sync) are submitted with alter_sync = 0 and followed by polling the replication log.
//
// The package has no dependency on the rest of the product (chmem wraps the connection and calls Do).
package chmut

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Conn is the part of the ClickHouse driver connection the package needs.
type Conn interface {
	Exec(ctx context.Context, query string, args ...any) error
	Query(ctx context.Context, query string, args ...any) (driver.Rows, error)
	QueryRow(ctx context.Context, query string, args ...any) driver.Row
}

// ErrPending: a mutation has not finished (it is still queued on the server). Test with errors.Is.
var ErrPending = errors.New("clickhouse mutation not finished")

// errWaitCap is the cause of a PendingError whose wait ran into the hard cap (no caller deadline came first).
var errWaitCap = errors.New("mutation wait cap reached")

// PendingError: the mutation was not completed in the time allowed (Submitted=true: it was submitted and keeps running on the server) or
// was not submitted at all because an earlier unfinished mutation of the same kind exists (Submitted=false, NoStack callers).
type PendingError struct {
	Op         string // "" = a mutation; otherwise the statement kind of a queued statement (DROP PARTITION, TRUNCATE, OPTIMIZE)
	Table      string
	IDs        []string // the mutation ids that were waited for (Submitted) or the earlier unfinished ones (not Submitted)
	Waited     time.Duration
	Submitted  bool
	FailReason string // latest_fail_reason of an unfinished mutation, if any
	Cause      error
}

func (e *PendingError) Error() string { _, en := e.Texts(); return en }

// Texts is the message in both languages (the English one is Error()). The API layer shows the pair to the user; the package itself stays free of the product's localisation code.
func (e *PendingError) Texts() (tr, en string) {
	what := "mutation"
	whatTR := "mutasyon"
	if e.Op != "" {
		what, whatTR = e.Op+" statement", e.Op+" ifadesi"
	}
	ids := ""
	idsTR := ""
	if len(e.IDs) > 0 {
		ids = " (ids " + strings.Join(e.IDs, ",") + ")"
		idsTR = " (kimlikler " + strings.Join(e.IDs, ",") + ")"
	}
	if e.Submitted {
		en = fmt.Sprintf("ClickHouse %s on %s did not finish within %s%s; it stays queued on the server and is not waited for any more", what, e.Table, e.Waited.Round(time.Second), ids)
		tr = fmt.Sprintf("ClickHouse %s (%s tablosu) %s içinde bitmedi%s; sunucuda kuyrukta kalır ve artık beklenmez", whatTR, e.Table, e.Waited.Round(time.Second), idsTR)
	} else {
		en = fmt.Sprintf("ClickHouse %s on %s not submitted: an earlier unfinished mutation exists%s", what, e.Table, ids)
		tr = fmt.Sprintf("ClickHouse %s (%s tablosu) gönderilmedi: bitmemiş önceki bir mutasyon var%s", whatTR, e.Table, idsTR)
	}
	if e.FailReason != "" {
		en += "; last failure: " + short(e.FailReason, 200)
		tr += "; son hata: " + short(e.FailReason, 200)
	}
	return tr, en
}

func (e *PendingError) Is(target error) bool { return target == ErrPending }
func (e *PendingError) Unwrap() error        { return e.Cause }

// ---- statement parsing ----

// Stmt is a recognised mutation statement.
type Stmt struct {
	DB    string // "" = the connection's current database
	Table string
	Verb  string // DELETE, UPDATE, MATERIALIZE, CLEAR, APPLY
	Sync  int    // the mutations_sync the caller asked for (0 when not stated; a lightweight DELETE FROM that states nothing waits on every replica, so 2)
	Light bool   // a lightweight DELETE FROM (its server-side wait is lightweight_deletes_sync, not a clause of the statement text)
}

var (
	identPart = "(?:`[^`]+`|\"[^\"]+\"|[A-Za-z_][A-Za-z0-9_]*)"
	mutRE     = regexp.MustCompile(`(?is)^\s*ALTER\s+TABLE\s+(` + identPart + `)(?:\s*\.\s*(` + identPart + `))?\s+(?:ON\s+CLUSTER\s+\S+\s+)?(DELETE|UPDATE|MATERIALIZE|CLEAR|APPLY)\b`)
	// lightRE: lightweight DELETE FROM [db.]t [ON CLUSTER c] [IN PARTITION p] WHERE ...
	lightRE   = regexp.MustCompile(`(?is)^\s*DELETE\s+FROM\s+(` + identPart + `)(?:\s*\.\s*(` + identPart + `))?\s+(?:ON\s+CLUSTER\s+\S+\s+)?(?:IN\s+PARTITION\s+.+?\s+)?WHERE\b`)
	syncRE    = regexp.MustCompile(`(?i)\bSETTINGS\b[^;]*?\b(?:lightweight_deletes_sync|mutations_sync)\s*=\s*([0-9])`)
	syncSetRE = regexp.MustCompile(`(?i)(\b(?:lightweight_deletes_sync|mutations_sync)\s*=\s*)[0-9]`)
)

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '`' || s[0] == '"') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}

// Parse recognises ALTER TABLE [db.]t (DELETE|UPDATE|MATERIALIZE|CLEAR|APPLY) ... statements; DROP/DETACH/ATTACH PARTITION and schema changes are not mutations.
func Parse(q string) (Stmt, bool) {
	if m := lightRE.FindStringSubmatch(q); m != nil {
		st := Stmt{Verb: "DELETE", Light: true, Sync: 2}
		st.DB, st.Table = splitName(m[1], m[2])
		if s := syncRE.FindStringSubmatch(q); s != nil {
			st.Sync, _ = strconv.Atoi(s[1])
		}
		return st, true
	}
	m := mutRE.FindStringSubmatch(q)
	if m == nil {
		return Stmt{}, false
	}
	st := Stmt{Verb: strings.ToUpper(m[3])}
	st.DB, st.Table = splitName(m[1], m[2])
	if s := syncRE.FindStringSubmatch(q); s != nil {
		st.Sync, _ = strconv.Atoi(s[1])
	}
	return st, true
}

// splitName: the (db, table) of the one or two identifier parts a statement carries.
func splitName(first, second string) (db, table string) {
	if second != "" {
		return unquote(first), unquote(second)
	}
	return "", unquote(first)
}

// Async rewrites the statement so that the server does not wait for the mutation (mutations_sync = 0).
func Async(q string) string {
	if syncSetRE.MatchString(q) {
		return syncSetRE.ReplaceAllString(q, "${1}0")
	}
	return strings.TrimRight(strings.TrimSpace(q), "; \n\t") + " SETTINGS mutations_sync = 0"
}

// AsyncLight is Async for a lightweight DELETE FROM: a setting the caller wrote in the text is set to 0; nothing is appended (a SETTINGS clause on DELETE FROM is not
// accepted by every server version): the caller of Do sends lightweight_deletes_sync = 0 and mutations_sync = 0 as query settings instead (see LightSettings).
func AsyncLight(q string) string {
	if syncSetRE.MatchString(q) {
		return syncSetRE.ReplaceAllString(q, "${1}0")
	}
	return q
}

// LightSettings are the query settings that make a lightweight DELETE FROM return as soon as the mutation is recorded.
func LightSettings() map[string]any {
	return map[string]any{"lightweight_deletes_sync": 0, "mutations_sync": 0}
}

// VerbOf: the kind of a mutation command as system.mutations prints it ("DELETE WHERE ...", "UPDATE x = 1 WHERE ...", "MATERIALIZE COLUMN ...").
func VerbOf(command string) string {
	command = strings.TrimSpace(command)
	if strings.HasPrefix(command, "(") && strings.HasSuffix(command, ")") { // 25/26 print "(DELETE WHERE ...)", up to 24.x it was "DELETE WHERE ..."
		command = strings.TrimSpace(command[1 : len(command)-1])
	}
	f := strings.Fields(command)
	if len(f) == 0 {
		return ""
	}
	return strings.ToUpper(f[0])
}

// ---- configuration ----

const defaultMaxWait = 30 * time.Minute

// MaxWait is the hard cap of a poll (QUBESIGHT_CH_MUTATION_WAIT_SEC, default 1800 s); a caller deadline shorter than this wins.
func MaxWait() time.Duration {
	if v := strings.TrimSpace(os.Getenv("QUBESIGHT_CH_MUTATION_WAIT_SEC")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	}
	return defaultMaxWait
}

// Test hooks.
var (
	pollFirst = 250 * time.Millisecond
	pollMax   = 2 * time.Second
	// findGrace: how long a submitted mutation may take to show up in system.mutations of the replica we ask (a replicated table records it in Keeper first).
	findGrace = 15 * time.Second
)

// ClusterName: the ClickHouse cluster of an Enterprise cluster install (QUBESIGHT_CH_CLUSTER, default "qubesight").
func ClusterName() string {
	if v := strings.TrimSpace(os.Getenv("QUBESIGHT_CH_CLUSTER")); v != "" {
		return v
	}
	return "qubesight"
}

var clusterSrc struct {
	sync.Mutex
	at  time.Time
	has bool
}

// clusterAvailable: the cluster is defined in system.clusters (cached for 5 minutes; a failed read means "not available" and is not cached).
func clusterAvailable(ctx context.Context, c Conn) bool {
	clusterSrc.Lock()
	if time.Since(clusterSrc.at) < 5*time.Minute {
		has := clusterSrc.has
		clusterSrc.Unlock()
		return has
	}
	clusterSrc.Unlock()
	var n uint64
	if err := c.QueryRow(ctx, `SELECT count() FROM system.clusters WHERE cluster = ?`, ClusterName()).Scan(&n); err != nil {
		return false
	}
	clusterSrc.Lock()
	clusterSrc.at, clusterSrc.has = time.Now(), n >= 1
	clusterSrc.Unlock()
	return n >= 1
}

// Source is the FROM source of a system table: every replica of the cluster when one is defined, this node otherwise. The second result tells whether it spans the cluster.
func Source(ctx context.Context, c Conn, systemTable string, allReplicas bool) (string, bool) {
	if allReplicas && clusterAvailable(ctx, c) {
		return fmt.Sprintf("clusterAllReplicas('%s', %s)", strings.ReplaceAll(ClusterName(), "'", ""), systemTable), true
	}
	return systemTable, false
}

const clusterSettings = " SETTINGS skip_unavailable_shards = 1, connect_timeout_with_failover_ms = 3000"

// ---- no-stack opt-in ----

type noStackKey struct{}

// NoStack makes the mutations run with ctx skip themselves (PendingError, Submitted=false) while an earlier unfinished mutation of the same kind exists on the table.
// job names the caller in the log. Background jobs use it; a user's explicit action does not.
func NoStack(ctx context.Context, job string) context.Context {
	return context.WithValue(ctx, noStackKey{}, job)
}

func noStackJob(ctx context.Context) (string, bool) {
	j, ok := ctx.Value(noStackKey{}).(string)
	return j, ok
}

// ---- pending mutations ----

// Pending is an unfinished mutation.
type Pending struct {
	DB, Table  string
	ID         string
	Command    string
	Created    time.Time
	PartsToDo  uint64
	FailReason string
}

// Verb is the kind of the mutation.
func (p Pending) Verb() string { return VerbOf(p.Command) }

func dbArg(db string) (string, []any) {
	if db == "" {
		return "database = currentDatabase()", nil
	}
	return "database = ?", []any{db}
}

// ListPending returns the unfinished mutations of the given tables (any replica of the cluster that has not finished counts), oldest first. verb "" = every kind.
func ListPending(ctx context.Context, c Conn, db string, tables []string, verb string) ([]Pending, error) {
	if len(tables) == 0 {
		return nil, nil
	}
	src, cluster := Source(ctx, c, "system.mutations", true)
	dbCond, args := dbArg(db)
	q := `SELECT database, table, mutation_id, command, toUInt64(toUnixTimestamp(create_time)), toUInt64(parts_to_do), latest_fail_reason FROM ` + src +
		` WHERE ` + dbCond + ` AND table IN (?) AND NOT is_done ORDER BY create_time, mutation_id`
	if cluster {
		q += clusterSettings
	}
	rows, err := c.Query(ctx, q, append(args, tables)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	var out []Pending
	for rows.Next() {
		var p Pending
		var ts uint64
		if err := rows.Scan(&p.DB, &p.Table, &p.ID, &p.Command, &ts, &p.PartsToDo, &p.FailReason); err != nil {
			return nil, err
		}
		p.Created = time.Unix(int64(ts), 0)
		k := p.DB + "." + p.Table + "/" + p.ID
		if seen[k] {
			continue // the same replicated mutation, reported by each replica
		}
		seen[k] = true
		if verb == "" || p.Verb() == verb {
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

// Notifier logs a skip once per state change (blocked -> still blocked with the same mutations is silent; blocked -> clear is logged once).
type Notifier struct {
	mu   sync.Mutex
	last map[string]string
}

// Skips is the process-wide notifier of NoStack callers.
var Skips = &Notifier{last: map[string]string{}}

// Observe records the state of (key). sig identifies the blocking mutations ("" = nothing blocks). It returns true when the state changed.
func (n *Notifier) Observe(key, sig string, blocked func() string, cleared func() string) bool {
	n.mu.Lock()
	if n.last == nil {
		n.last = map[string]string{}
	}
	prev, had := n.last[key]
	if sig == "" {
		delete(n.last, key)
	} else {
		n.last[key] = sig
	}
	n.mu.Unlock()
	switch {
	case sig != "" && (!had || prev != sig):
		log.Print(blocked())
		return true
	case sig == "" && had:
		log.Print(cleared())
		return true
	}
	return false
}

func pendingSig(ps []Pending) string {
	ids := make([]string, 0, len(ps))
	for _, p := range ps {
		ids = append(ids, p.Table+"/"+p.ID)
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

func pendingIDs(ps []Pending) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.ID)
	}
	return out
}

func oldest(ps []Pending) (Pending, bool) {
	if len(ps) == 0 {
		return Pending{}, false
	}
	return ps[0], true
}

func firstFail(ps []Pending) string {
	for _, p := range ps {
		if p.FailReason != "" {
			return p.FailReason
		}
	}
	return ""
}

// Skip checks, for a NoStack job, whether an earlier unfinished mutation of the same kind blocks a new one on these tables. When it does the returned error is a
// *PendingError (Submitted=false) and the skip is logged once per state change. A failed check (system.mutations unreadable) lets the job go on: bounded waiting still protects it.
func Skip(ctx context.Context, c Conn, job, db string, tables []string, verb string) error {
	ps, err := ListPending(ctx, c, db, tables, verb)
	if err != nil {
		return nil
	}
	key := job + "|" + db + "|" + strings.Join(tables, ",") + "|" + verb
	Skips.Observe(key, pendingSig(ps), func() string {
		o, _ := oldest(ps)
		return fmt.Sprintf("[chmut] %s: not submitting a new %s mutation on %s: an earlier one has not finished (%d unfinished, oldest id %s on %s, %s old, %d parts to do%s). The round is skipped; it resumes by itself when the earlier mutation ends",
			job, verbOrAny(verb), strings.Join(tables, ","), len(ps), o.ID, o.Table, time.Since(o.Created).Round(time.Minute), o.PartsToDo, failSuffix(o.FailReason))
	}, func() string {
		return fmt.Sprintf("[chmut] %s: the earlier %s mutation on %s has finished; the job resumes", job, verbOrAny(verb), strings.Join(tables, ","))
	})
	if len(ps) == 0 {
		return nil
	}
	return &PendingError{Table: strings.Join(tables, ","), IDs: pendingIDs(ps), Submitted: false, FailReason: firstFail(ps)}
}

func verbOrAny(v string) string {
	if v == "" {
		return "any"
	}
	return v
}

func failSuffix(r string) string {
	if r == "" {
		return ""
	}
	return ", last failure: " + short(r, 160)
}

func short(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// ---- submit and wait ----

// Do runs a mutation statement. submit sends the statement text it is given (chmem runs it with its memory tiers); Do hands it the asynchronous form.
// The caller's mutations_sync (1 = this replica, 2 = all replicas) is honoured by polling; see the package comment.
func Do(ctx context.Context, c Conn, st Stmt, q string, submit func(ctx context.Context, q string) error) error {
	if job, ok := noStackJob(ctx); ok {
		if err := Skip(ctx, c, job, st.DB, []string{st.Table}, st.Verb); err != nil {
			return err
		}
	}
	async := Async(q)
	if st.Light {
		async = AsyncLight(q)
	}
	if st.Sync == 0 {
		return submit(ctx, async)
	}
	before, err := mutationIDs(ctx, c, st.DB, st.Table, false)
	if err != nil {
		return fmt.Errorf("mutation ids of %s could not be read before submitting: %w", st.Table, err)
	}
	started := time.Now()
	if err := submit(ctx, async); err != nil {
		return err
	}
	return wait(ctx, c, st, before, started)
}

func mutationIDs(ctx context.Context, c Conn, db, table string, cluster bool) (map[string]bool, error) {
	src, span := Source(ctx, c, "system.mutations", cluster)
	dbCond, args := dbArg(db)
	q := `SELECT DISTINCT mutation_id FROM ` + src + ` WHERE ` + dbCond + ` AND table = ?`
	if span {
		q += clusterSettings
	}
	rows, err := c.Query(ctx, q, append(args, table)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids[id] = true
	}
	return ids, rows.Err()
}

// wait polls until the mutations that appeared after `before` are done on every replica asked (sync 2) or on this one (sync 1).
func wait(ctx context.Context, c Conn, st Stmt, before map[string]bool, started time.Time) error {
	limit := MaxWait()
	wctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	span := st.Sync >= 2
	var ids []string
	delay := pollFirst
	var lastFail string
	sleep := func() bool {
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-wctx.Done():
			return false
		case <-t.C:
		}
		if delay < pollMax {
			delay *= 2
			if delay > pollMax {
				delay = pollMax
			}
		}
		return true
	}
	pending := func() error {
		cause := ctx.Err() // the caller's own deadline or cancellation; otherwise the hard cap ended the wait
		if cause == nil {
			cause = errWaitCap
		}
		return &PendingError{Table: st.Table, IDs: ids, Waited: time.Since(started), Submitted: true, FailReason: lastFail, Cause: cause}
	}
	for len(ids) == 0 {
		now, err := mutationIDs(wctx, c, st.DB, st.Table, false)
		if err != nil {
			if wctx.Err() != nil {
				return pending()
			}
			return fmt.Errorf("mutation ids of %s could not be read: %w", st.Table, err)
		}
		for id := range now {
			if !before[id] {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		if len(ids) > 0 {
			break
		}
		if time.Since(started) > findGrace {
			return fmt.Errorf("the mutation submitted on %s did not show up in system.mutations within %s; completion cannot be confirmed (it may still run)", st.Table, findGrace)
		}
		if !sleep() {
			return pending()
		}
	}
	for {
		undone, fail, err := mutationState(wctx, c, st.DB, st.Table, ids, span)
		if err != nil {
			if wctx.Err() != nil {
				return pending()
			}
			return fmt.Errorf("mutation state of %s could not be read: %w", st.Table, err)
		}
		if fail != "" {
			lastFail = fail
		}
		// Nothing unfinished (a finished mutation that was already dropped from the list, ClickHouse keeps the last 100, counts as done).
		if undone == 0 {
			return nil
		}
		if !sleep() {
			return pending()
		}
	}
}

func mutationState(ctx context.Context, c Conn, db, table string, ids []string, cluster bool) (undone uint64, fail string, err error) {
	src, span := Source(ctx, c, "system.mutations", cluster)
	dbCond, args := dbArg(db)
	q := `SELECT countIf(NOT is_done), anyIf(latest_fail_reason, latest_fail_reason != '') FROM ` + src + ` WHERE ` + dbCond + ` AND table = ? AND mutation_id IN (?)`
	if span {
		q += clusterSettings
	}
	err = c.QueryRow(ctx, q, append(args, table, ids)...).Scan(&undone, &fail)
	return
}
