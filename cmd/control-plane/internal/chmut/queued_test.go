// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chmut

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

func TestParseQueued(t *testing.T) {
	cases := []struct {
		q    string
		ok   bool
		want Queued
	}{
		{"ALTER TABLE `db1`.`t 1` DROP PARTITION ID '202612'", true, Queued{DB: "db1", Table: "t 1", Kind: "DROP PARTITION"}},
		{"alter table global_db_activity_logs drop partition id '202501' settings mutations_sync = 2", true, Queued{Table: "global_db_activity_logs", Kind: "DROP PARTITION"}},
		{"ALTER TABLE t ON CLUSTER c DROP PARTITION 202612", true, Queued{Table: "t", Kind: "DROP PARTITION", OnCluster: true}},
		{"TRUNCATE TABLE dash_tuple_hourly", true, Queued{Table: "dash_tuple_hourly", Kind: "TRUNCATE"}},
		{"TRUNCATE TABLE IF EXISTS bench.t1", true, Queued{DB: "bench", Table: "t1", Kind: "TRUNCATE"}},
		{"truncate t", true, Queued{Table: "t", Kind: "TRUNCATE"}},
		{"OPTIMIZE TABLE qs_group_objects FINAL", true, Queued{Table: "qs_group_objects", Kind: "OPTIMIZE"}},
		{"OPTIMIZE TABLE `d`.`x` FINAL", true, Queued{DB: "d", Table: "x", Kind: "OPTIMIZE"}},
		// Not queued statements.
		{"ALTER TABLE t DELETE WHERE 1", false, Queued{}},
		{"SELECT 'TRUNCATE TABLE t'", false, Queued{}},
		{"INSERT INTO t SELECT 1", false, Queued{}},
	}
	for _, c := range cases {
		got, ok := ParseQueued(c.q)
		if ok != c.ok || ok && got != c.want {
			t.Errorf("ParseQueued(%q) = %+v, %v; want %+v, %v", c.q, got, ok, c.want, c.ok)
		}
	}
}

func TestAsyncQueued(t *testing.T) {
	for in, want := range map[string]string{
		"ALTER TABLE t DROP PARTITION ID 'p'":                                 "ALTER TABLE t DROP PARTITION ID 'p'",
		"ALTER TABLE t DROP PARTITION ID 'p' SETTINGS alter_sync = 2":         "ALTER TABLE t DROP PARTITION ID 'p' SETTINGS alter_sync = 0",
		"OPTIMIZE TABLE t FINAL SETTINGS replication_alter_partitions_sync=1": "OPTIMIZE TABLE t FINAL SETTINGS replication_alter_partitions_sync=0",
	} {
		if got := AsyncQueued(in); got != want {
			t.Errorf("AsyncQueued(%q) = %q; want %q", in, got, want)
		}
	}
	if QueuedSettings()["alter_sync"] != 0 {
		t.Fatalf("settings: %v", QueuedSettings())
	}
}

func TestParseLightweightDelete(t *testing.T) {
	cases := []struct {
		q    string
		ok   bool
		want Stmt
	}{
		// Nothing stated: the server's default (lightweight_deletes_sync = 2, every replica) is what the caller got before, so it is still waited for.
		{"DELETE FROM threat_signals WHERE kind = 'x' AND calib < 3", true, Stmt{Table: "threat_signals", Verb: "DELETE", Sync: 2, Light: true}},
		{"delete from `d`.`t` where 1", true, Stmt{DB: "d", Table: "t", Verb: "DELETE", Sync: 2, Light: true}},
		{"DELETE FROM t ON CLUSTER c WHERE 1", true, Stmt{Table: "t", Verb: "DELETE", Sync: 2, Light: true}},
		{"DELETE FROM t IN PARTITION '202612' WHERE 1", true, Stmt{Table: "t", Verb: "DELETE", Sync: 2, Light: true}},
		{"DELETE FROM t WHERE 1 SETTINGS lightweight_deletes_sync = 1", true, Stmt{Table: "t", Verb: "DELETE", Sync: 1, Light: true}},
		{"DELETE FROM t WHERE 1 SETTINGS lightweight_deletes_sync = 0", true, Stmt{Table: "t", Verb: "DELETE", Sync: 0, Light: true}},
		{"DELETE FROM t", false, Stmt{}},
		{"SELECT 'DELETE FROM t WHERE 1'", false, Stmt{}},
	}
	for _, c := range cases {
		got, ok := Parse(c.q)
		if ok != c.ok || ok && got != c.want {
			t.Errorf("Parse(%q) = %+v, %v; want %+v, %v", c.q, got, ok, c.want, c.ok)
		}
	}
	if got := AsyncLight("DELETE FROM t WHERE 1 SETTINGS lightweight_deletes_sync = 2"); got != "DELETE FROM t WHERE 1 SETTINGS lightweight_deletes_sync = 0" {
		t.Fatalf("a stated setting must be set to 0: %q", got)
	}
	if got := AsyncLight("DELETE FROM t WHERE 1"); got != "DELETE FROM t WHERE 1" {
		t.Fatalf("no SETTINGS clause may be appended to DELETE FROM: %q", got)
	}
	s := LightSettings()
	if s["lightweight_deletes_sync"] != 0 || s["mutations_sync"] != 0 {
		t.Fatalf("settings: %v", s)
	}
}

// A lightweight DELETE FROM is polled like any mutation; the text that reaches the server carries no SETTINGS clause of ours.
func TestDoLightweightDeleteIsPolledAndNotRewrittenWithASettingsClause(t *testing.T) {
	fastPolls(t)
	f := &fakeServer{before: []string{"0000000003"}, idsAfter: []string{"0000000004"}, undone: 2}
	const q = "DELETE FROM threat_signals WHERE kind = 'x'"
	if err := run(f, context.Background(), q); err != nil {
		t.Fatal(err)
	}
	if len(f.execs) != 1 || f.execs[0] != q {
		t.Fatalf("the statement must reach the server unchanged: %q", f.execs)
	}
	if f.stateN != 3 {
		t.Fatalf("polled %d times, want 3 (2 unfinished + 1 done)", f.stateN)
	}
}

func TestLightweightDeleteThatNeverFinishesEndsAsPending(t *testing.T) {
	fastPolls(t)
	t.Setenv("QUBESIGHT_CH_MUTATION_WAIT_SEC", "1")
	f := &fakeServer{idsAfter: []string{"0000000001"}, undone: -1}
	err := run(f, context.Background(), "DELETE FROM threat_signals WHERE kind = 'x'")
	var pe *PendingError
	if !errors.As(err, &pe) || !errors.Is(err, ErrPending) || !pe.Submitted {
		t.Fatalf("err = %v", err)
	}
}

// ---- queued statements ----

type simEntry struct{ name, typ, exc string }

// simLog is a scripted replication log of ONE replica: system.replicas (count, log_max_index, log_pointer, is_readonly, is_session_expired) and system.replication_queue.
// queueFn(n) is what the n-th read of the queue returns (read 0 is the one before the submit); pointerFn(n) the n-th read of log_pointer (1-based).
type simLog struct {
	mu         sync.Mutex
	execs      []string // every statement the server received (the submit and the PULL)
	submitErr  error
	pullErr    error
	replicated bool
	logMax     uint64
	pointerFn  func(n int) (pointer, readonly, expired uint64)
	queueFn    func(n int) []simEntry
	readErr    error // every read fails
	repErr     error // only the first read (system.replicas count) fails
	pointerN   int
	queueN     int
	queueTypes [][]string
}

func (f *simLog) Exec(_ context.Context, q string, _ ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, q)
	if strings.Contains(q, " PULL") {
		return f.pullErr
	}
	return f.submitErr
}

func (f *simLog) submits() (n int) {
	for _, q := range f.execs {
		if !strings.Contains(q, " PULL") {
			n++
		}
	}
	return
}

func (f *simLog) pulls() (n int) { return len(f.execs) - f.submits() }

func (f *simLog) Query(_ context.Context, q string, args ...any) (driver.Rows, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return nil, f.readErr
	}
	if !strings.Contains(q, "system.replication_queue") {
		return nil, errors.New("fake: unexpected Query " + q)
	}
	var data [][]any
	for _, e := range f.queueFn(f.queueN) {
		data = append(data, []any{e.name, e.exc})
	}
	f.queueN++
	if len(args) > 0 {
		if ts, ok := args[len(args)-1].([]string); ok {
			f.queueTypes = append(f.queueTypes, ts)
		}
	}
	return &fakeRows{data: data}, nil
}

func (f *simLog) QueryRow(_ context.Context, q string, _ ...any) driver.Row {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return fakeRow{err: f.readErr}
	}
	switch {
	case strings.Contains(q, "SELECT count() FROM system.replicas"):
		if f.repErr != nil {
			return fakeRow{err: f.repErr}
		}
		n := uint64(0)
		if f.replicated {
			n = 1
		}
		return fakeRow{vals: []any{n}}
	case strings.Contains(q, "max(toUInt64(log_max_index))"):
		return fakeRow{vals: []any{f.logMax}}
	case strings.Contains(q, "max(toUInt64(log_pointer))"):
		f.pointerN++
		p, ro, ex := f.pointerFn(f.pointerN)
		return fakeRow{vals: []any{p, ro, ex}}
	}
	return fakeRow{err: errors.New("fake: unexpected query row " + q)}
}

// caughtUpAfter: the pointer lags (= log_max_index) for the first n reads and has passed it afterwards.
func caughtUpAfter(maxIdx uint64, n int) func(int) (uint64, uint64, uint64) {
	return func(i int) (uint64, uint64, uint64) {
		if i <= n {
			return maxIdx, 0, 0
		}
		return maxIdx + 1, 0, 0
	}
}

// frames: the n-th queue read returns frames[n]; the last frame repeats.
func frames(fr ...[]simEntry) func(int) []simEntry {
	return func(n int) []simEntry {
		if n >= len(fr) {
			n = len(fr) - 1
		}
		return fr[n]
	}
}

func runQueued(f *simLog, ctx context.Context, q string) error {
	k, ok := ParseQueued(q)
	if !ok {
		panic("not a queued statement: " + q)
	}
	return DoQueued(ctx, f, k, q, func(ctx context.Context, aq string) error { return f.Exec(ctx, aq) })
}

const dropQ = "ALTER TABLE global_db_activity_logs DROP PARTITION ID '202501' SETTINGS alter_sync = 2"

func dr(n string) simEntry { return simEntry{name: n, typ: "DROP_RANGE"} }
func mp(n string) simEntry { return simEntry{name: n, typ: "MERGE_PARTS"} }

// A table without a replication log: the statement was synchronous, nothing is polled and no PULL is sent.
func TestDoQueuedOnAnUnreplicatedTableReturnsAfterTheSubmit(t *testing.T) {
	fastPolls(t)
	f := &simLog{}
	if err := runQueued(f, context.Background(), dropQ); err != nil {
		t.Fatal(err)
	}
	if f.pointerN != 0 || f.queueN != 0 || f.pulls() != 0 {
		t.Fatalf("polled: pointer %d queue %d pulls %d", f.pointerN, f.queueN, f.pulls())
	}
	if len(f.execs) != 1 || !strings.Contains(f.execs[0], "alter_sync = 0") {
		t.Fatalf("the server must receive alter_sync = 0: %q", f.execs)
	}
}

// Replicated: wait until the pointer has passed our entry, then until the entries that appeared since the snapshot have left the queue.
func TestDoQueuedWaitsForTheLogPointerAndOurEntry(t *testing.T) {
	fastPolls(t)
	f := &simLog{replicated: true, logMax: 40, pointerFn: caughtUpAfter(40, 2),
		queueFn: frames(nil, []simEntry{dr("queue-0000000050")}, []simEntry{dr("queue-0000000050")}, nil)}
	if err := runQueued(f, context.Background(), dropQ); err != nil {
		t.Fatal(err)
	}
	if f.pointerN != 3 {
		t.Fatalf("pointer reads = %d, want 3 (2 lagging, then passed)", f.pointerN)
	}
	if f.queueN != 4 {
		t.Fatalf("queue reads = %d, want 4 (before the submit, the watch set, 2 rounds)", f.queueN)
	}
	if got := strings.Join(f.queueTypes[0], ","); got != "DROP_RANGE,REPLACE_RANGE" {
		t.Fatalf("queue entry types: %v", f.queueTypes)
	}
	if f.pulls() != 1 || f.submits() != 1 || !strings.Contains(f.execs[0], "alter_sync = 0") || !strings.Contains(f.execs[1], "SYSTEM SYNC REPLICA `global_db_activity_logs` PULL") {
		t.Fatalf("statements: %q", f.execs)
	}
}

// An older entry of the same kind that is stuck (it was in the queue before the submit) does not hold the wait: the old rule "no DROP_RANGE in the queue" would run into the cap.
func TestDoQueuedIsNotHeldByAnOlderStuckEntry(t *testing.T) {
	fastPolls(t)
	stuck := simEntry{name: "queue-0000000001", typ: "DROP_RANGE", exc: "NO_REPLICA_HAS_PART"}
	f := &simLog{replicated: true, logMax: 9, pointerFn: caughtUpAfter(9, 0),
		queueFn: frames([]simEntry{stuck}, []simEntry{stuck, dr("queue-0000000007")}, []simEntry{stuck})}
	t.Setenv("QUBESIGHT_CH_MUTATION_WAIT_SEC", "3")
	start := time.Now()
	if err := runQueued(f, context.Background(), dropQ); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
}

// OPTIMIZE on a table under constant ingest: a new MERGE_PARTS entry appears every round. The watch set is fixed when our entry is seen, so the wait ends with that entry
// (the old rule, "no merge entry queued and no merge running", is never true on such a table).
func TestDoQueuedOptimizeEndsWithItsOwnEntryUnderConstantMerges(t *testing.T) {
	fastPolls(t)
	var fr [][]simEntry
	fr = append(fr, []simEntry{mp("queue-0000000001")})                                                 // before the submit: an old merge that stays
	fr = append(fr, []simEntry{mp("queue-0000000001"), mp("queue-0000000100"), mp("queue-0000000101")}) // ours and one more, pulled together
	for i := 0; i < 50; i++ {
		// every later round: ours and the first are gone, a fresh merge from the ingest is in the queue
		fr = append(fr, []simEntry{mp("queue-0000000001"), mp(fmt.Sprintf("queue-%010d", 200+i))})
	}
	f := &simLog{replicated: true, logMax: 77, pointerFn: caughtUpAfter(77, 0), queueFn: frames(fr...)}
	t.Setenv("QUBESIGHT_CH_MUTATION_WAIT_SEC", "3")
	if err := runQueued(f, context.Background(), "OPTIMIZE TABLE qs_group_objects FINAL"); err != nil {
		t.Fatal(err)
	}
	if f.queueN != 3 {
		t.Fatalf("queue reads = %d, want 3 (before the submit, the watch set, then done on the next read)", f.queueN)
	}
	if got := strings.Join(f.queueTypes[0], ","); got != "MERGE_PARTS" {
		t.Fatalf("queue entry types: %v", f.queueTypes)
	}
}

func TestDoQueuedTruncateAndTheNewKindsWatchTheirOwnEntryTypes(t *testing.T) {
	fastPolls(t)
	for q, want := range map[string]string{
		"TRUNCATE TABLE dash_tuple_hourly":                              "DROP_RANGE,REPLACE_RANGE",
		"ALTER TABLE t DETACH PARTITION ID '202612'":                    "DROP_RANGE,REPLACE_RANGE",
		"ALTER TABLE t ADD COLUMN IF NOT EXISTS x UInt8":                "ALTER_METADATA",
		"ALTER TABLE t MODIFY TTL d + INTERVAL 1 DAY":                   "ALTER_METADATA",
		"ALTER TABLE t ATTACH PARTITION ID '202612' FROM t_conv_tmp":    "REPLACE_RANGE",
		"ALTER TABLE t REPLACE PARTITION ID '202612' FROM t_conv_tmp":   "REPLACE_RANGE",
		"ALTER TABLE t DROP COLUMN IF EXISTS x":                         "ALTER_METADATA",
		"ALTER TABLE t ADD INDEX IF NOT EXISTS i a TYPE bloom_filter 4": "ALTER_METADATA",
		"ALTER TABLE `d`.`t` REMOVE TTL":                                "ALTER_METADATA",
	} {
		f := &simLog{replicated: true, logMax: 7, pointerFn: caughtUpAfter(7, 0), queueFn: frames(nil)}
		if err := runQueued(f, context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if got := strings.Join(f.queueTypes[0], ","); got != want {
			t.Errorf("%s: watched types %q, want %q", q, got, want)
		}
	}
}

// The wait the server could never end (an entry that cannot run): here the call returns at the hard cap with a PendingError that names the statement and carries the
// server's reason.
func TestDoQueuedReturnsAtTheHardCapWhenTheEntryNeverRuns(t *testing.T) {
	fastPolls(t)
	t.Setenv("QUBESIGHT_CH_MUTATION_WAIT_SEC", "1")
	ours := simEntry{name: "queue-0000000009", typ: "DROP_RANGE", exc: "Code: 234. NO_REPLICA_HAS_PART"}
	f := &simLog{replicated: true, logMax: 5, pointerFn: caughtUpAfter(5, 0), queueFn: frames(nil, []simEntry{ours})}
	start := time.Now()
	err := runQueued(f, context.Background(), dropQ)
	if time.Since(start) > 5*time.Second {
		t.Fatalf("returned after %v", time.Since(start))
	}
	var pe *PendingError
	if !errors.As(err, &pe) || !errors.Is(err, ErrPending) || !pe.Submitted || pe.Op != "DROP PARTITION" {
		t.Fatalf("err = %v", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a cap is not the caller's deadline: %v", err)
	}
	if !strings.Contains(err.Error(), "DROP PARTITION statement on global_db_activity_logs did not finish") || !strings.Contains(err.Error(), "NO_REPLICA_HAS_PART") {
		t.Fatalf("message: %v", err)
	}
}

func TestDoQueuedHonoursTheCallersDeadline(t *testing.T) {
	fastPolls(t)
	f := &simLog{replicated: true, logMax: 5, pointerFn: func(int) (uint64, uint64, uint64) { return 5, 0, 0 }, queueFn: frames(nil)}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := runQueued(f, ctx, dropQ)
	if time.Since(start) > 3*time.Second || !errors.Is(err, ErrPending) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
}

func TestDoQueuedReturnsSubmitErrorAndDoesNotPoll(t *testing.T) {
	fastPolls(t)
	f := &simLog{replicated: true, submitErr: errors.New("boom"), queueFn: frames(nil)}
	if err := runQueued(f, context.Background(), dropQ); err == nil || err.Error() != "boom" || f.pointerN != 0 || f.pulls() != 0 {
		t.Fatalf("err = %v, polls = %d", err, f.pointerN)
	}
}

// Read before the submit fails: the statement is NOT sent and the error says so.
func TestDoQueuedDoesNotSubmitWhenTheStateBeforeIsUnreadable(t *testing.T) {
	fastPolls(t)
	f := &simLog{replicated: true, repErr: errors.New("connection reset"), queueFn: frames(nil)}
	err := runQueued(f, context.Background(), dropQ)
	if err == nil || errors.Is(err, ErrPending) || !strings.Contains(err.Error(), "NOT submitted") || len(f.execs) != 0 {
		t.Fatalf("err = %v execs = %q", err, f.execs)
	}
}

func TestDoQueuedReportsAnUnreadableQueueAfterTheSubmitAsAnErrorNotAsDone(t *testing.T) {
	fastPolls(t)
	calls := 0
	f := &simLog{replicated: true, logMax: 5, pointerFn: caughtUpAfter(5, 0)}
	f.queueFn = func(n int) []simEntry { calls++; return nil }
	f2 := &failingQueue{simLog: f}
	k, _ := ParseQueued(dropQ)
	err := DoQueued(context.Background(), f2, k, dropQ, func(ctx context.Context, aq string) error { return f.Exec(ctx, aq) })
	if err == nil || errors.Is(err, ErrPending) || !strings.Contains(err.Error(), "could not be read") {
		t.Fatalf("err = %v", err)
	}
}

// failingQueue: the first queue read (before the submit) works, every later one fails.
type failingQueue struct {
	*simLog
	reads int
}

func (f *failingQueue) Query(ctx context.Context, q string, args ...any) (driver.Rows, error) {
	f.reads++
	if f.reads > 1 {
		return nil, errors.New("connection reset")
	}
	return f.simLog.Query(ctx, q, args...)
}

// Nothing was ever written to the log (a first statement on an empty table that creates no entry): log_max_index and log_pointer are both 0 on a healthy replica. That is
// "done" once the PULL has shown that no entry is on its way; without the PULL, or on a read-only replica, it is not.
func TestDoQueuedAnEmptyLogOnAHealthyReplicaIsDone(t *testing.T) {
	fastPolls(t)
	zero := func(int) (uint64, uint64, uint64) { return 0, 0, 0 }
	f := &simLog{replicated: true, logMax: 0, pointerFn: zero, queueFn: frames(nil)}
	if err := runQueued(f, context.Background(), "TRUNCATE TABLE t"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUBESIGHT_CH_MUTATION_WAIT_SEC", "1")
	for name, f := range map[string]*simLog{
		"no pull":    {replicated: true, pullErr: errors.New("syntax"), pointerFn: zero, queueFn: frames(nil)},
		"read only":  {replicated: true, pointerFn: func(int) (uint64, uint64, uint64) { return 0, 1, 0 }, queueFn: frames(nil)},
		"no session": {replicated: true, pointerFn: func(int) (uint64, uint64, uint64) { return 0, 0, 1 }, queueFn: frames(nil)},
	} {
		if err := runQueued(f, context.Background(), "TRUNCATE TABLE t"); !errors.Is(err, ErrPending) {
			t.Errorf("%s: err = %v, want pending", name, err)
		}
	}
}

func TestParseQueuedNewKinds(t *testing.T) {
	cases := []struct {
		q    string
		ok   bool
		want Queued
	}{
		{"ALTER TABLE t DETACH PARTITION ID '202612'", true, Queued{Table: "t", Kind: "DETACH PARTITION"}},
		{"ALTER TABLE `d`.`t` DETACH PART 'all_1_1_0'", true, Queued{DB: "d", Table: "t", Kind: "DETACH PARTITION"}},
		{"ALTER TABLE t ON CLUSTER c DROP PARTITION 1", true, Queued{Table: "t", Kind: "DROP PARTITION", OnCluster: true}},
		{"ALTER TABLE x.tmp ATTACH PARTITION ID '202612' FROM x.t", true, Queued{DB: "x", Table: "tmp", Kind: "ATTACH PARTITION FROM"}},
		{"ALTER TABLE tmp REPLACE PARTITION '202612' FROM t", true, Queued{Table: "tmp", Kind: "REPLACE PARTITION"}},
		{"ALTER TABLE tmp ON CLUSTER c ATTACH PARTITION 1 FROM t", true, Queued{Table: "tmp", Kind: "ATTACH PARTITION FROM", OnCluster: true}},
		{"ALTER TABLE global_db_activity_logs ADD COLUMN IF NOT EXISTS signature_hash String, ADD COLUMN IF NOT EXISTS source String", true, Queued{Table: "global_db_activity_logs", Kind: "ALTER"}},
		{"ALTER TABLE t ADD INDEX IF NOT EXISTS idx session_id TYPE bloom_filter GRANULARITY 4", true, Queued{Table: "t", Kind: "ALTER"}},
		{"ALTER TABLE t DROP COLUMN IF EXISTS c", true, Queued{Table: "t", Kind: "ALTER"}},
		{"ALTER TABLE t REMOVE TTL", true, Queued{Table: "t", Kind: "ALTER"}},
		{"ALTER TABLE mv MODIFY QUERY SELECT 1", true, Queued{Table: "mv", Kind: "ALTER"}},
		{"ALTER TABLE t ON CLUSTER c MODIFY TTL d + INTERVAL 1 DAY", true, Queued{Table: "t", Kind: "ALTER", OnCluster: true}},
		{"TRUNCATE TABLE t ON CLUSTER c", true, Queued{Table: "t", Kind: "TRUNCATE", OnCluster: true}},
		{"OPTIMIZE TABLE t ON CLUSTER c FINAL", true, Queued{Table: "t", Kind: "OPTIMIZE", OnCluster: true}},
		// Not queued: the attach of the detached directory is local, the mutations have their own path, the other ALTERs are local operations.
		{"ALTER TABLE t ATTACH PARTITION ID '202612'", false, Queued{}},
		{"ALTER TABLE t DROP DETACHED PARTITION ID '202612'", false, Queued{}},
		{"ALTER TABLE t UPDATE a = 1 WHERE 1", false, Queued{}},
		{"ALTER TABLE t FREEZE", false, Queued{}},
		{"SELECT 'ALTER TABLE t ADD COLUMN x UInt8'", false, Queued{}},
	}
	for _, c := range cases {
		got, ok := ParseQueued(c.q)
		if ok != c.ok || ok && got != c.want {
			t.Errorf("ParseQueued(%q) = %+v, %v; want %+v, %v", c.q, got, ok, c.want, c.ok)
		}
	}
}

// An ON CLUSTER statement also waits, on the initiator, for the other hosts (distributed_ddl_task_timeout, default 180 s, a negative value is infinite): the bound it is sent
// with never exceeds what the caller can still wait.
func TestQueuedSettingsBoundTheClusterWait(t *testing.T) {
	k, _ := ParseQueued("ALTER TABLE t ON CLUSTER c DROP PARTITION 1")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s := k.Settings(ctx)
	if s["alter_sync"] != 0 {
		t.Fatalf("settings: %v", s)
	}
	if n, _ := s["distributed_ddl_task_timeout"].(int); n < 19 || n > 20 {
		t.Fatalf("distributed_ddl_task_timeout = %v for a 20 s deadline", s["distributed_ddl_task_timeout"])
	}
	if n := ClusterDDLTimeoutSec(context.Background()); n != 180 {
		t.Fatalf("no deadline: %d, want the server's default 180", n)
	}
	t.Setenv("QUBESIGHT_CH_MUTATION_WAIT_SEC", "7")
	if n := ClusterDDLTimeoutSec(context.Background()); n != 7 {
		t.Fatalf("no deadline: %d, want the cap 7", n)
	}
	expired, c2 := context.WithTimeout(context.Background(), -time.Second)
	defer c2()
	if n := ClusterDDLTimeoutSec(expired); n != 1 {
		t.Fatalf("expired deadline: %d, want 1", n)
	}
	plain, _ := ParseQueued(dropQ)
	if _, has := plain.Settings(ctx)["distributed_ddl_task_timeout"]; has {
		t.Fatal("a statement without ON CLUSTER must not carry the setting")
	}
}

// TIMEOUT_EXCEEDED (159) from an ON CLUSTER statement: not every host answered; the statement keeps running in the background, so the call ends as pending, not as a failure.
func TestDoQueuedOnClusterTimeoutIsPending(t *testing.T) {
	fastPolls(t)
	f := &simLog{replicated: true, queueFn: frames(nil)}
	k, _ := ParseQueued("ALTER TABLE t ON CLUSTER c DROP PARTITION 1")
	err := DoQueued(context.Background(), f, k, "ALTER TABLE t ON CLUSTER c DROP PARTITION 1", func(context.Context, string) error {
		return &clickhouse.Exception{Code: 159, Name: "DB::Exception", Message: "Watching task is executing longer than distributed_ddl_task_timeout"}
	})
	var pe *PendingError
	if !errors.As(err, &pe) || !pe.Submitted || pe.Op != "DROP PARTITION" || f.pointerN != 0 {
		t.Fatalf("err = %v", err)
	}
	// the same code from a statement without ON CLUSTER is an ordinary failure
	k2, _ := ParseQueued(dropQ)
	err = DoQueued(context.Background(), f, k2, dropQ, func(context.Context, string) error { return &clickhouse.Exception{Code: 159} })
	if err == nil || errors.Is(err, ErrPending) {
		t.Fatalf("err = %v", err)
	}
}

// ---- SYSTEM SYNC REPLICA ----

func TestSyncReplicaUnreplicatedIsLevel(t *testing.T) {
	fastPolls(t)
	f := &simLog{queueFn: frames(nil)}
	if err := SyncReplica(context.Background(), f, "", "t", false); err != nil || len(f.execs) != 0 {
		t.Fatalf("err = %v execs = %q", err, f.execs)
	}
}

// LIGHTWEIGHT meaning with a fixed watch set: the entries of the lightweight types that were queued after the pull; new ones arriving later do not extend the wait.
func TestSyncReplicaWatchesTheEntriesQueuedAfterThePullOnly(t *testing.T) {
	fastPolls(t)
	var fr [][]simEntry
	fr = append(fr, []simEntry{{name: "queue-1", typ: "GET_PART"}, {name: "queue-2", typ: "GET_PART"}})
	for i := 0; i < 30; i++ { // queue-1 goes, queue-2 stays two rounds, a new GET_PART arrives in every round
		q := []simEntry{{name: fmt.Sprintf("queue-%d", 10+i), typ: "GET_PART"}}
		if i < 2 {
			q = append(q, simEntry{name: "queue-2", typ: "GET_PART"})
		}
		fr = append(fr, q)
	}
	f := &simLog{replicated: true, logMax: 30, pointerFn: caughtUpAfter(30, 1), queueFn: frames(fr...)}
	t.Setenv("QUBESIGHT_CH_MUTATION_WAIT_SEC", "3")
	if err := SyncReplica(context.Background(), f, "", "t", false); err != nil {
		t.Fatal(err)
	}
	if len(f.execs) != 1 || f.execs[0] != "SYSTEM SYNC REPLICA `t` PULL" {
		t.Fatalf("statements: %q", f.execs)
	}
	if got := strings.Join(f.queueTypes[0], ","); got != "GET_PART,ATTACH_PART,DROP_RANGE,REPLACE_RANGE,DROP_PART" {
		t.Fatalf("types: %v", f.queueTypes)
	}
	// strict: every type (no type filter)
	g := &simLog{replicated: true, logMax: 30, pointerFn: caughtUpAfter(30, 0), queueFn: frames(nil)}
	if err := SyncReplica(context.Background(), g, "db1", "t", true); err != nil || len(g.queueTypes) != 0 || g.execs[0] != "SYSTEM SYNC REPLICA `db1`.`t` PULL" {
		t.Fatalf("strict: err %v types %v execs %q", err, g.queueTypes, g.execs)
	}
}

func TestSyncReplicaThatNeverLevelsEndsAsPendingWithTheServersReason(t *testing.T) {
	fastPolls(t)
	t.Setenv("QUBESIGHT_CH_MUTATION_WAIT_SEC", "1")
	e := simEntry{name: "queue-1", typ: "GET_PART", exc: "NO_REPLICA_HAS_PART"}
	f := &simLog{replicated: true, logMax: 3, pointerFn: caughtUpAfter(3, 0), queueFn: frames([]simEntry{e})}
	err := SyncReplica(context.Background(), f, "", "t", false)
	var pe *PendingError
	if !errors.As(err, &pe) || pe.Op != "SYNC REPLICA" || !strings.Contains(err.Error(), "NO_REPLICA_HAS_PART") {
		t.Fatalf("err = %v", err)
	}
}

// A server without PULL answers with a syntax error (code 62): returned as it is so that the caller can fall back.
func TestSyncReplicaReturnsThePullErrorOfAnOldServer(t *testing.T) {
	fastPolls(t)
	f := &simLog{replicated: true, logMax: 3, pullErr: &clickhouse.Exception{Code: 62, Message: "Syntax error"}, queueFn: frames(nil), pointerFn: caughtUpAfter(3, 0)}
	err := SyncReplica(context.Background(), f, "", "t", false)
	var ex *clickhouse.Exception
	if !errors.As(err, &ex) || ex.Code != 62 {
		t.Fatalf("err = %v", err)
	}
}

func TestPendingErrorTextsInBothLanguages(t *testing.T) {
	e := &PendingError{Op: "DROP PARTITION", Table: "t", Submitted: true, Waited: 90 * time.Second}
	tr, en := e.Texts()
	if en != e.Error() || !strings.Contains(en, "DROP PARTITION statement on t did not finish within 1m30s") {
		t.Fatalf("en: %q", en)
	}
	if !strings.Contains(tr, "DROP PARTITION ifadesi") || !strings.Contains(tr, "t tablosu") || !strings.Contains(tr, "bitmedi") {
		t.Fatalf("tr: %q", tr)
	}
	m := &PendingError{Table: "t", IDs: []string{"0000000001"}, Submitted: false, FailReason: "NO_REPLICA_HAS_PART"}
	tr, en = m.Texts()
	if !strings.Contains(en, "mutation on t not submitted") || !strings.Contains(tr, "mutasyon") || !strings.Contains(tr, "NO_REPLICA_HAS_PART") || !strings.Contains(en, "NO_REPLICA_HAS_PART") {
		t.Fatalf("tr %q en %q", tr, en)
	}
}
