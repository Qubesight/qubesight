// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chmut

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// Queued statements: DROP/DETACH PARTITION, TRUNCATE, OPTIMIZE, ATTACH/REPLACE PARTITION ... FROM and the metadata ALTERs (ADD/DROP/MODIFY COLUMN, INDEX, TTL, ORDER BY, SETTING ...)
// on a replicated table go through the replication log and the server waits for the log entry according to alter_sync (alias replication_alter_partitions_sync): 0 = no wait,
// 1 = this replica, 2 = every replica, 3 = every active replica
// (https://clickhouse.com/docs/reference/settings/session-settings/alter.md#alter_sync: "how ALTER, OPTIMIZE or TRUNCATE queries wait for their operations to complete").
// That wait lives on the server and the client cannot end it (the same property as the mutation wait of the 14 December incident: a log entry that cannot run, for example behind
// a part nobody has, keeps the statement for ever and its memory with it; replication_wait_for_inactive_replica_timeout only bounds the wait for INACTIVE replicas,
// https://clickhouse.com/docs/reference/settings/session-settings/other.md#replication_wait_for_inactive_replica_timeout). The rule is therefore the one of Do: the server never
// waits. The statement is sent with alter_sync = 0 (the caller of DoQueued sends it as a query setting, see Settings) and completion is observed from this side, within the
// caller's deadline and the hard cap (MaxWait):
//
//   - a table that is not replicated has no replication log: the statement was synchronous and has already finished when the submit returns;
//   - a replicated table: the replication queue of THIS replica is read before the submit (B) and again once the replica has copied our log entry into its queue (system.replicas:
//     log_pointer is "the maximum entry number the replica copied to its execution queue, plus one", log_max_index "the maximum entry number in the log"
//     (https://clickhouse.com/docs/operations/system-tables/replicas), so log_pointer > log_max_index read after the submit means our entry, created before the submit returned,
//     is in the queue). The entries of the statement's kind (DROP_RANGE/REPLACE_RANGE, MERGE_PARTS, ALTER_METADATA; system.replication_queue.type) that are in the queue now and
//     were not in B form the watch set S: it holds our entry (when it has not run yet) and whatever else was pulled meanwhile, and it is FIXED. The statement is done when no
//     entry of S is left in the queue (an executed entry leaves the queue). That is what alter_sync = 1 waited for, with two differences that matter on a busy table: an older entry
//     of the same kind that is stuck does not hold the wait (it was in B), and entries that arrive after the snapshot (the merges of a table under constant ingest) do not extend it.
//
// An entry of S that never runs ends the call with a *PendingError (Op set, FailReason = last_exception of the entry); the log entry stays valid on the server.

// Queued is a recognised queued statement.
type Queued struct {
	DB        string // "" = the connection's current database
	Table     string
	Kind      string // "DROP PARTITION", "DETACH PARTITION", "TRUNCATE", "OPTIMIZE", "ATTACH PARTITION FROM", "REPLACE PARTITION", "ALTER"
	OnCluster bool   // the statement carries ON CLUSTER: the initiator also waits for the other hosts (distributed_ddl_task_timeout), see Settings
}

var (
	nameRE  = `(` + identPart + `)(?:\s*\.\s*(` + identPart + `))?`
	onClRE  = `(?:\s+(ON\s+CLUSTER)\s+\S+)?`
	headRE  = `(?is)^\s*ALTER\s+TABLE\s+` + nameRE + onClRE + `\s+`
	dropRE  = regexp.MustCompile(headRE + `(DROP|DETACH)\s+(?:PARTITION|PART)\b`)
	fromRE  = regexp.MustCompile(headRE + `(ATTACH|REPLACE)\s+PARTITION\b.+?\bFROM\s+` + identPart)
	metaRE  = regexp.MustCompile(headRE + `(ADD|DROP|MODIFY|RENAME|COMMENT|REMOVE|RESET)\s+(?:COLUMN|INDEX|CONSTRAINT|PROJECTION|STATISTICS|TTL|ORDER\s+BY|SAMPLE\s+BY|SETTING|COMMENT|QUERY|DEFAULT)\b`)
	truncRE = regexp.MustCompile(`(?is)^\s*TRUNCATE\s+(?:TABLE\s+)?(?:IF\s+EXISTS\s+)?` + nameRE + onClRE + `(?:\s|;|$)`)
	optRE   = regexp.MustCompile(`(?is)^\s*OPTIMIZE\s+TABLE\s+(?:IF\s+EXISTS\s+)?` + nameRE + onClRE + `(?:\s|;|$)`)

	alterSyncRE = regexp.MustCompile(`(?i)(\b(?:alter_sync|replication_alter_partitions_sync)\s*=\s*)[0-9]`)
)

// ParseQueued recognises the queued statements; a mutation (ALTER ... DELETE/UPDATE/MATERIALIZE/CLEAR/APPLY) is not one of them, see Parse (checked first by the caller).
func ParseQueued(q string) (Queued, bool) {
	if m := dropRE.FindStringSubmatch(q); m != nil {
		k := Queued{Kind: strings.ToUpper(m[4]) + " PARTITION", OnCluster: m[3] != ""}
		k.DB, k.Table = splitName(m[1], m[2])
		return k, true
	}
	if m := fromRE.FindStringSubmatch(q); m != nil {
		k := Queued{Kind: strings.ToUpper(m[4]) + " PARTITION", OnCluster: m[3] != ""}
		if k.Kind == "ATTACH PARTITION" {
			k.Kind = "ATTACH PARTITION FROM"
		}
		k.DB, k.Table = splitName(m[1], m[2])
		return k, true
	}
	if m := metaRE.FindStringSubmatch(q); m != nil {
		k := Queued{Kind: "ALTER", OnCluster: m[3] != ""}
		k.DB, k.Table = splitName(m[1], m[2])
		return k, true
	}
	for _, c := range []struct {
		re   *regexp.Regexp
		kind string
	}{{truncRE, "TRUNCATE"}, {optRE, "OPTIMIZE"}} {
		if m := c.re.FindStringSubmatch(q); m != nil {
			k := Queued{Kind: c.kind, OnCluster: m[3] != ""}
			k.DB, k.Table = splitName(m[1], m[2])
			return k, true
		}
	}
	return Queued{}, false
}

// QueuedSettings are the query settings that make a queued statement return as soon as its log entry exists (Settings adds the bound of an ON CLUSTER statement).
func QueuedSettings() map[string]any { return map[string]any{"alter_sync": 0} }

// Settings: alter_sync = 0 and, for an ON CLUSTER statement, distributed_ddl_task_timeout set to what the caller can still wait (default 180 s, negative = infinite,
// https://clickhouse.com/docs/reference/settings/session-settings/distributed-ddl.md#distributed_ddl_task_timeout; past it the server answers TIMEOUT_EXCEEDED and goes on in the background).
func (k Queued) Settings(ctx context.Context) map[string]any {
	s := QueuedSettings()
	if k.OnCluster {
		s["distributed_ddl_task_timeout"] = ClusterDDLTimeoutSec(ctx)
	}
	return s
}

// ddlOnClusterRE: a DDL statement that is sent to every host of a cluster (the initiator waits for the hosts, up to distributed_ddl_task_timeout).
var ddlOnClusterRE = regexp.MustCompile(`(?is)^\s*(?:CREATE|DROP|ALTER|RENAME|EXCHANGE|ATTACH|DETACH|TRUNCATE|OPTIMIZE|SYSTEM|GRANT|REVOKE)\b.{0,600}?\bON\s+CLUSTER\b`)

// OnClusterDDL: q is a DDL statement with ON CLUSTER.
func OnClusterDDL(q string) bool { return ddlOnClusterRE.MatchString(q) }

// defaultDDLWait is the server's own default of distributed_ddl_task_timeout.
const defaultDDLWait = 180 * time.Second

// ClusterDDLTimeoutSec: the distributed_ddl_task_timeout to send with an ON CLUSTER statement: the time left until the caller's deadline, capped by the server's default of 180 s
// and by MaxWait, at least 1 s. (An explicit bound also replaces a profile that sets the setting negative = infinite.)
func ClusterDDLTimeoutSec(ctx context.Context) int {
	left := defaultDDLWait
	if m := MaxWait(); m < left {
		left = m
	}
	if dl, ok := ctx.Deadline(); ok {
		if r := time.Until(dl); r < left {
			left = r
		}
	}
	if s := int((left + time.Second - 1) / time.Second); s >= 1 {
		return s
	}
	return 1
}

// AsyncQueued sets an alter_sync / replication_alter_partitions_sync the caller wrote into the text to 0 (a setting in the text beats a query setting); nothing is appended.
func AsyncQueued(q string) string { return alterSyncRE.ReplaceAllString(q, "${1}0") }

// queueTypes: the replication_queue entry types that mean "this statement is still to be executed here".
func (k Queued) queueTypes() []string {
	switch k.Kind {
	case "OPTIMIZE":
		return []string{"MERGE_PARTS"}
	case "ALTER":
		return []string{"ALTER_METADATA"}
	case "ATTACH PARTITION FROM", "REPLACE PARTITION":
		return []string{"REPLACE_RANGE"}
	}
	return []string{"DROP_RANGE", "REPLACE_RANGE"} // DROP/DETACH PARTITION, TRUNCATE
}

// logScope is one replicated table of this server: where its log and queue are read.
type logScope struct {
	c      Conn
	dbCond string
	args   []any // the database argument(s) of dbCond
	table  string
	types  []string // the queue entry types watched; nil = every type
}

func newScope(c Conn, db, table string, types []string) logScope {
	cond, args := dbArg(db)
	return logScope{c: c, dbCond: cond, args: args, table: table, types: types}
}

func (s logScope) with(extra ...any) []any { return append(append([]any{}, s.args...), extra...) }

// replicas: how many replica rows of the table this server has (0 = not replicated).
func (s logScope) replicas(ctx context.Context) (n uint64, err error) {
	err = s.c.QueryRow(ctx, `SELECT count() FROM system.replicas WHERE `+s.dbCond+` AND table = ?`, s.with(s.table)...).Scan(&n)
	return
}

// logMax: the highest entry number of the replication log (system.replicas.log_max_index).
func (s logScope) logMax(ctx context.Context) (n uint64, err error) {
	err = s.c.QueryRow(ctx, `SELECT max(toUInt64(log_max_index)) FROM system.replicas WHERE `+s.dbCond+` AND table = ?`, s.with(s.table)...).Scan(&n)
	return
}

// logPointer: the entry number this replica has copied to its queue, plus one, and whether the replica is healthy enough for the "0 and 0 = empty log" reading.
func (s logScope) logPointer(ctx context.Context) (pointer uint64, healthy bool, err error) {
	var ro, expired uint64
	err = s.c.QueryRow(ctx, `SELECT max(toUInt64(log_pointer)), max(toUInt64(is_readonly)), max(toUInt64(is_session_expired)) FROM system.replicas WHERE `+s.dbCond+` AND table = ?`, s.with(s.table)...).Scan(&pointer, &ro, &expired)
	return pointer, ro == 0 && expired == 0, err
}

// queue: the entries of the watched types in this replica's queue, node_name -> last_exception.
func (s logScope) queue(ctx context.Context) (map[string]string, error) {
	q := `SELECT node_name, last_exception FROM system.replication_queue WHERE ` + s.dbCond + ` AND table = ?`
	args := s.with(s.table)
	if len(s.types) > 0 {
		q += ` AND type IN (?)`
		args = append(args, s.types)
	}
	rows, err := s.c.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var name, exc string
		if err := rows.Scan(&name, &exc); err != nil {
			return nil, err
		}
		out[name] = exc
	}
	return out, rows.Err()
}

// pull asks the server to copy the log entries to the queue now (SYSTEM SYNC REPLICA ... PULL: "pulls new replication queue entries ... but does not wait for anything to be
// processed", https://clickhouse.com/docs/reference/statements/system#sync-replica). Best effort: an error (an old server, no right) only means the regular pulling is waited for.
func (s logScope) pull(ctx context.Context, db string) bool {
	return s.c.Exec(ctx, "SYSTEM SYNC REPLICA "+qualified(db, s.table)+" PULL") == nil
}

func qualified(db, table string) string {
	if db == "" {
		return quoteIdent(table)
	}
	return quoteIdent(db) + "." + quoteIdent(table)
}

func quoteIdent(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }

// isTimeoutExceeded: the server's TIMEOUT_EXCEEDED (code 159), what an ON CLUSTER statement answers when not every host finished within distributed_ddl_task_timeout.
func isTimeoutExceeded(err error) bool {
	var ex *clickhouse.Exception
	return errors.As(err, &ex) && ex.Code == 159
}

// errWaitOver: the caller's deadline or the hard cap ended a wait (the callers turn it into a *PendingError).
var errWaitOver = errors.New("wait over")

// await waits until the entries of the watched types that are in the queue now and were not in before (S, fixed once log_pointer has passed snapMax) have left the queue.
// emptyOK: the "0 and 0 on a healthy replica" reading (the log has never had an entry) may end the wait (needs a PULL that succeeded). lastFail receives the last_exception of an
// entry that is still waiting. A nil result means done; errWaitOver the end of the allowed time; anything else is a failed read.
func (s logScope) await(wctx context.Context, snapMax uint64, before map[string]string, emptyOK bool, lastFail *string) error {
	read := func(err error, what string) error {
		if wctx.Err() != nil {
			return errWaitOver
		}
		return fmt.Errorf("%s of %s could not be read: %w", what, s.table, err)
	}
	var watch map[string]bool // S
	delay := pollFirst
	for {
		var now map[string]string // the queue as read in this round
		var err error
		if watch == nil {
			pointer, healthy, perr := s.logPointer(wctx)
			if perr != nil {
				return read(perr, "the replication state")
			}
			if pointer > snapMax || emptyOK && healthy && snapMax == 0 && pointer == 0 {
				if now, err = s.queue(wctx); err != nil {
					return read(err, "the replication queue")
				}
				watch = map[string]bool{}
				for name := range now {
					if _, was := before[name]; !was {
						watch[name] = true
					}
				}
			}
		} else if now, err = s.queue(wctx); err != nil {
			return read(err, "the replication queue")
		}
		if watch != nil {
			left := 0
			for name := range watch {
				if exc, ok := now[name]; ok {
					left++
					if exc != "" {
						*lastFail = exc
					}
				}
			}
			if left == 0 {
				return nil
			}
		}
		t := time.NewTimer(delay)
		select {
		case <-wctx.Done():
			t.Stop()
			return errWaitOver
		case <-t.C:
		}
		if delay < pollMax {
			delay *= 2
			if delay > pollMax {
				delay = pollMax
			}
		}
	}
}

// DoQueued runs a queued statement. submit sends the text it is given with alter_sync = 0 (chmem sends k.Settings with its memory tiers).
func DoQueued(ctx context.Context, c Conn, k Queued, q string, submit func(ctx context.Context, q string) error) error {
	started := time.Now()
	wctx, cancel := context.WithTimeout(ctx, MaxWait())
	defer cancel()
	s := newScope(c, k.DB, k.Table, k.queueTypes())
	var lastFail string
	pending := func(cause error) error {
		if cause == nil {
			cause = ctx.Err() // the caller's own deadline or cancellation; otherwise the hard cap ended the wait
		}
		if cause == nil {
			cause = errWaitCap
		}
		return &PendingError{Op: k.Kind, Table: k.Table, Waited: time.Since(started), Submitted: true, FailReason: lastFail, Cause: cause}
	}

	// Before the submit: is the table replicated, and what does the queue hold already (B)?
	replicas, err := s.replicas(wctx)
	if err != nil {
		return fmt.Errorf("the replication state of %s could not be read; the %s statement was NOT submitted: %w", k.Table, k.Kind, err)
	}
	if replicas == 0 {
		// not replicated: the statement is synchronous (no log entry, nothing to wait for on other replicas)
		return submit(ctx, AsyncQueued(q))
	}
	before, err := s.queue(wctx)
	if err != nil {
		return fmt.Errorf("the replication queue of %s could not be read; the %s statement was NOT submitted: %w", k.Table, k.Kind, err)
	}
	if err := submit(ctx, AsyncQueued(q)); err != nil {
		if k.OnCluster && (isTimeoutExceeded(err) || ctx.Err() != nil) {
			// (the second case: the bound sent to the server is the time the caller has left, so the caller's own deadline can end the call a moment before the server answers 159)
			// Not every host answered in time: the statement is queued in the distributed DDL queue and runs on in the background; whether OUR replica has our entry is not known.
			return pending(err)
		}
		return err
	}

	// After the submit: our entry exists, so log_max_index is at least its number. The pull only saves the wait for the regular pulling.
	pulled := s.pull(wctx, k.DB)
	snapMax, err := s.logMax(wctx)
	if err == nil {
		err = s.await(wctx, snapMax, before, pulled, &lastFail)
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errWaitOver) || wctx.Err() != nil:
		return pending(nil)
	}
	return err
}

// syncTypes: what SYSTEM SYNC REPLICA ... LIGHTWEIGHT waits for (https://clickhouse.com/docs/reference/statements/system#sync-replica): GET_PART, ATTACH_PART, DROP_RANGE, REPLACE_RANGE
// and DROP_PART entries.
var syncTypes = []string{"GET_PART", "ATTACH_PART", "DROP_RANGE", "REPLACE_RANGE", "DROP_PART"}

// SyncReplica brings this replica level with the replication log without the server waiting: SYSTEM SYNC REPLICA <t> PULL (copies the log into the queue, waits for nothing) and
// then the entries of the lightweight set (every entry when strict) that were in the queue after the pull are waited for from this side, within ctx and the hard cap. This is the
// LIGHTWEIGHT meaning of the statement ("only GET_PART, ATTACH_PART, DROP_RANGE, REPLACE_RANGE and DROP_PART entries") with a fixed watch set: the plain statement waits up to
// receive_timeout (default 300 s) on the server and STRICT "may never succeed if new entries constantly appear in the replication queue" (same page); a fixed set always ends.
// An unreplicated table is level by definition. A server that does not know PULL returns its syntax error (code 62) so that the caller can choose its own fallback.
func SyncReplica(ctx context.Context, c Conn, db, table string, strict bool) error {
	started := time.Now()
	wctx, cancel := context.WithTimeout(ctx, MaxWait())
	defer cancel()
	var types []string
	if !strict {
		types = syncTypes
	}
	s := newScope(c, db, table, types)
	var lastFail string
	pending := func() error {
		cause := ctx.Err()
		if cause == nil {
			cause = errWaitCap
		}
		return &PendingError{Op: "SYNC REPLICA", Table: table, Waited: time.Since(started), Submitted: true, FailReason: lastFail, Cause: cause}
	}
	n, err := s.replicas(wctx)
	if err != nil {
		return fmt.Errorf("the replication state of %s could not be read: %w", table, err)
	}
	if n == 0 {
		return nil
	}
	snapMax, err := s.logMax(wctx)
	if err == nil {
		if err = c.Exec(wctx, "SYSTEM SYNC REPLICA "+qualified(db, table)+" PULL"); err != nil && wctx.Err() == nil {
			return err
		}
	}
	if err == nil {
		err = s.await(wctx, snapMax, map[string]string{}, true, &lastFail)
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errWaitOver) || wctx.Err() != nil:
		return pending()
	}
	return err
}
