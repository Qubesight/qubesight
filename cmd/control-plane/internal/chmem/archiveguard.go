// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chmem

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
)

// Statements that read the archive (the s3(...) table function) are also terminated ON THE SERVER when the context is cancelled (2.0.139 round 14).
//
// Lab observation (node 2: the name "minio" does not resolve): every count that asked for an archive day waited 60 s and failed with "deadline exceeded", and 9 statements were still
// sitting on the server an hour later reading 0 rows (one of them ran 8022 s on December 8 and ended with 499). The cause: ClickHouse 24.3's S3 client enters its own retry
// loop on a connection error; max_execution_time (not checked inside the loop), s3_retry_attempts and s3_max_single_read_retries do NOT shorten this loop
// (measured locally: an s3() call to localhost:1 was still going after 60 s with each of these settings) and on context cancellation clickhouse-go only closes
// the client connection; the statement on the server continues. The only reliable termination is KILL QUERY (measured: it finishes within 1 s).
//
// So every statement that reads the archive is given a query id; if the statement has not completed before the context ends (cancellation or timeout),
// KILL QUERY is sent from a separate connection: the statement outlives the request by at most a few seconds. Nothing is sent for a statement that completes.

var archiveReadRE = regexp.MustCompile(`(?i)\bs3\s*\(`)

// backupRE: BACKUP/RESTORE statements also write an s3 target but are not archive reads (it is normal for them to take long; they run ASYNC and are observed and cancelled by internal/chbackup).
var backupRE = regexp.MustCompile(`(?is)^\s*(BACKUP|RESTORE)\b`)

// ArchiveRead is whether the statement reads archive (s3) files.
func ArchiveRead(q string) bool { return archiveReadRE.MatchString(q) && !backupRE.MatchString(q) }

// 2.0.140 (witness-archive-wp0.md, measurement record): in ClickHouse 24.3.18, s3_retry_attempts, s3_max_single_read_retries, s3_*_timeout_ms and max_execution_time do NOT terminate a statement
// stuck on a dead store (unresolvable name, closed port, dropped packets, TLS error, store dying mid-read: none finished within 300-420 s). max_execution_time works only
// when the store is alive but slow. Therefore: (1) while the store is unreachable, an archive statement is NEVER sent (SetArchiveGate: a reachability gate, a per-statement in-memory
// decision), (2) the moment the gate closes, all running archive statements are terminated immediately with ASYNC KILL (KillArchive; since the latency is ~0.7 times the statement's age,
// killing early is essential), (3) each statement gets a max_execution_time derived from its own context deadline (NOT from the profile: the value in the profile also cut the KILL statement short) and a context
// without a deadline is given one, (4) statements that exceed their budget are swept once a minute (SweepArchive).

// QueryIDPrefix: the query id of every statement that reads the archive (s3) starts with this prefix.
const QueryIDPrefix = "qs-arch-"

// DefaultArchiveBudget: the duration given to an archive statement whose context has no deadline.
const DefaultArchiveBudget = 15 * time.Minute

// archiveGrace: the margin the sweeper waits after the budget expires before killing the statement (the client side tries its own KILL first).
const archiveGrace = 15 * time.Second

// OrphanArchiveAge: the age at which an archive statement not in this process's registry (another process's, or a dead client's) is swept.
const OrphanArchiveAge = 60 * time.Minute

// ErrArchiveUnreachable is the error value carrying the gate's "store unreachable" decision (matched with errors.Is).
var ErrArchiveUnreachable = errors.New("archive store unreachable")

// Gate: called before sending an archive statement; if it does not return nil, the statement does NOT GO to ClickHouse and this error is returned.
type Gate func(ctx context.Context) error

var (
	nodeTag    atomic.Value // string: the node tag put into the query id (the cluster sweep kills only its own statements)
	inflightMu sync.Mutex
	inflight   = map[string]time.Time{} // query id -> budget end (archive statements running in this process)
)

// SetNodeTag puts a node tag into query ids (so that, in a cluster definition, they do not get mixed up with statements on other replicas).
func SetNodeTag(t string) {
	var b strings.Builder
	for _, r := range strings.ToLower(t) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	s := b.String()
	if len(s) > 16 {
		s = s[:16]
	}
	nodeTag.Store(s)
}

func tag() string {
	s, _ := nodeTag.Load().(string)
	if s == "" {
		return ""
	}
	return s + "-"
}

type noGateKey struct{}

// WithoutArchiveGate: archive statements sent with this context are not blocked by the reachability gate of the CONFIGURED store (query id, budget and KILL remain).
// Only for statements that explicitly probe a different store (a candidate target, "test"): the gate reports the current store's state (it is closed
// during the "archive is being moved" window), and if it blocked probing the candidate the move could never get past the node check (2.0.140 lab).
func WithoutArchiveGate(ctx context.Context) context.Context {
	return context.WithValue(ctx, noGateKey{}, true)
}

// SetArchiveGate sets up the gate for archive statements on this connection (nil: no gate).
func (c *Conn) SetArchiveGate(g Gate) {
	if g == nil {
		c.gate.Store(nil)
		return
	}
	c.gate.Store(&g)
}

// killTimeout: the time limit of sending KILL QUERY itself.
const killTimeout = 5 * time.Second

// guard: if the statement reads the archive, (1) if the gate is closed it returns an error (the statement is not sent), (2) it returns a context carrying the query id + max_execution_time and a done
// function to be called at the end; if the statement has not completed before the context ends, KILL QUERY is sent from a separate connection. For a statement that does not read the archive, the context is returned unchanged.
func (c *Conn) guard(ctx context.Context, q string) (context.Context, func(), error) {
	if !ArchiveRead(q) {
		return ctx, func() {}, nil
	}
	if g := c.gate.Load(); g != nil && ctx.Value(noGateKey{}) == nil {
		if err := (*g)(ctx); err != nil {
			return ctx, func() {}, err
		}
	}
	cancelBudget := func() {}
	dl, ok := ctx.Deadline()
	if !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultArchiveBudget)
		cancelBudget = cancel
		dl = time.Now().Add(DefaultArchiveBudget)
	}
	qid := QueryIDPrefix + tag() + uuid.NewString()
	// max_execution_time (s): works only when the store is alive but slow (does not break the loop on a dead store); at least 1 s.
	secs := int64(time.Until(dl).Seconds()) + 1
	if secs < 1 {
		secs = 1
	}
	gctx := clickhouse.Context(WithSettings(ctx, clickhouse.Settings{"max_execution_time": secs, "timeout_overflow_mode": "throw"}), clickhouse.WithQueryID(qid))
	inflightMu.Lock()
	inflight[qid] = dl
	inflightMu.Unlock()
	stop := make(chan struct{})
	var once sync.Once
	// mu orders the two ways the guard learns the outcome: the context ending (goroutine below) and the caller finishing (done). Whichever comes first
	// decides: if done runs first and the context is still alive (deadline not passed) the statement completed and no KILL is sent; if the context has ended by then (or the
	// goroutine sees it end first) the statement did not complete in time and KILL is ALWAYS sent. The decision no longer depends on which channel a select picks.
	var mu sync.Mutex
	finished, kill := false, false
	go func() {
		select {
		case <-stop:
		case <-ctx.Done():
		}
		mu.Lock()
		if !finished {
			finished, kill = true, true
		}
		k := kill
		mu.Unlock()
		if k {
			// Own short, independent context: the statement's context is dead.
			kctx, cancel := context.WithTimeout(context.Background(), killTimeout)
			defer cancel()
			_ = c.killQuery(kctx, qid)
		}
	}()
	return gctx, func() {
		mu.Lock()
		if !finished {
			// The driver ends a call on its own socket deadline, which is the context deadline: that timer can fire a few microseconds BEFORE the context
			// marks itself done, so ctx.Err() may still be nil although the budget is over (lab, December 14: the KILL was skipped in about one run of ten and an s3()
			// statement outlived its request for ever). A call that returns at or after the deadline did not complete in time, whatever ctx.Err() says.
			finished, kill = true, ctx.Err() != nil || !time.Now().Before(dl)
		}
		mu.Unlock()
		once.Do(func() {
			close(stop)
			inflightMu.Lock()
			delete(inflight, qid)
			inflightMu.Unlock()
			cancelBudget()
		})
	}, nil
}

// killQuery sends KILL QUERY for one statement (killHook replaces it in tests).
func (c *Conn) killQuery(ctx context.Context, qid string) error {
	if c.killHook != nil {
		return c.killHook(ctx, qid)
	}
	return c.Conn.Exec(ctx, "KILL QUERY WHERE query_id = ? ASYNC", qid)
}

// KillResult: the result of KillArchive.
type KillResult struct {
	Remaining int           // archive statements (local node) still running at the last poll
	Took      time.Duration // from KILL until the statements disappear
	Err       error
}

// KillArchive terminates ASYNC all archive statements on this node (query id qs-arch-%) and polls until they disappear (at most wait); if any remain, it repeats KILL every 2 s.
// If clusterName is set (a cluster definition exists), ON CLUSTER KILL is also attempted for statements with the same tag (best effort; it does not wait on a closed replica).
func KillArchive(ctx context.Context, conn driver.Conn, clusterName string, wait time.Duration) KillResult {
	t0 := time.Now()
	res := KillResult{}
	ctx = context.WithoutCancel(ctx)
	kill := func() {
		kctx, cancel := context.WithTimeout(ctx, killTimeout)
		defer cancel()
		if err := conn.Exec(kctx, "KILL QUERY WHERE query_id LIKE 'qs-arch-%' ASYNC"); err != nil && res.Err == nil {
			res.Err = err
		}
		if clusterName != "" && tag() != "" {
			cctx, ccancel := context.WithTimeout(clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"distributed_ddl_task_timeout": 3})), killTimeout)
			defer ccancel()
			_ = conn.Exec(cctx, fmt.Sprintf("KILL QUERY ON CLUSTER '%s' WHERE query_id LIKE 'qs-arch-%s%%' ASYNC", strings.ReplaceAll(clusterName, "'", ""), tag()))
		}
	}
	kill()
	dl := time.Now().Add(wait)
	lastKill := time.Now()
	for {
		var n uint64
		pctx, cancel := context.WithTimeout(ctx, killTimeout)
		err := conn.QueryRow(pctx, "SELECT count() FROM system.processes WHERE query_id LIKE 'qs-arch-%'").Scan(&n)
		cancel()
		if err != nil {
			res.Err = err
			break
		}
		res.Remaining = int(n)
		if n == 0 || time.Now().After(dl) {
			break
		}
		if time.Since(lastKill) >= 2*time.Second {
			kill()
			lastKill = time.Now()
		}
		time.Sleep(400 * time.Millisecond)
	}
	res.Took = time.Since(t0)
	return res
}

// SweepArchive kills archive statements that have exceeded their budget (context deadline + margin); also those not in this process's registry if they are older than OrphanArchiveAge.
// Returns: the number of statements killed.
func SweepArchive(ctx context.Context, conn driver.Conn) (int, error) {
	pctx, cancel := context.WithTimeout(ctx, killTimeout)
	defer cancel()
	rows, err := conn.Query(pctx, "SELECT query_id, elapsed FROM system.processes WHERE query_id LIKE 'qs-arch-%'")
	if err != nil {
		return 0, err
	}
	type proc struct {
		id      string
		elapsed float64
	}
	var ps []proc
	for rows.Next() {
		var p proc
		if err := rows.Scan(&p.id, &p.elapsed); err != nil {
			rows.Close()
			return 0, err
		}
		ps = append(ps, p)
	}
	rows.Close()
	now := time.Now()
	killed := 0
	for _, p := range ps {
		inflightMu.Lock()
		dl, mine := inflight[p.id]
		inflightMu.Unlock()
		over := mine && now.After(dl.Add(archiveGrace)) || !mine && time.Duration(p.elapsed*float64(time.Second)) > OrphanArchiveAge
		if !over {
			continue
		}
		kctx, kcancel := context.WithTimeout(context.WithoutCancel(ctx), killTimeout)
		if err := conn.Exec(kctx, "KILL QUERY WHERE query_id = ? ASYNC", p.id); err == nil {
			killed++
		}
		kcancel()
		if killed > 0 {
			log.Printf("[chmem] terminated an archive statement that exceeded its budget: %s (%.0f s)", p.id, p.elapsed)
		}
	}
	return killed, nil
}

// errRow: the row of a QueryRow statement rejected by the gate.
type errRow struct{ err error }

func (r errRow) Err() error           { return r.err }
func (r errRow) Scan(...any) error    { return r.err }
func (r errRow) ScanStruct(any) error { return r.err }

// doneRows: stops the guard when the rows finish/close.
type doneRows struct {
	driver.Rows
	done func()
}

func (r *doneRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.done()
	return false
}

func (r *doneRows) Close() error {
	err := r.Rows.Close()
	r.done()
	return err
}
