// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chmut

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

func TestParse(t *testing.T) {
	cases := []struct {
		q    string
		ok   bool
		want Stmt
	}{
		{"ALTER TABLE activity_event_states_v2 DELETE WHERE ts5_sql >= '2026-12-01' SETTINGS mutations_sync = 2", true, Stmt{Table: "activity_event_states_v2", Verb: "DELETE", Sync: 2}},
		{"  alter table dash_slow delete where day = toDate('2026-12-01') settings mutations_sync=1", true, Stmt{Table: "dash_slow", Verb: "DELETE", Sync: 1}},
		{"ALTER TABLE `my db`.`t 1` UPDATE a = 1 WHERE 1 SETTINGS mutations_sync = 2", true, Stmt{DB: "my db", Table: "t 1", Verb: "UPDATE", Sync: 2}},
		{"ALTER TABLE db1.t2 MATERIALIZE COLUMN has_sql IN PARTITION ID '202612' SETTINGS mutations_sync = 2", true, Stmt{DB: "db1", Table: "t2", Verb: "MATERIALIZE", Sync: 2}},
		{"ALTER TABLE t ON CLUSTER c DELETE WHERE 1", true, Stmt{Table: "t", Verb: "DELETE"}},
		{"ALTER TABLE guardium_policies UPDATE last_sync_at = ?, updated_at = ? WHERE policy_name = ?", true, Stmt{Table: "guardium_policies", Verb: "UPDATE"}},
		{"ALTER TABLE t DELETE WHERE x IN (SELECT 1 SETTINGS mutations_sync = 2)", true, Stmt{Table: "t", Verb: "DELETE", Sync: 2}},
		// Not mutations: partition operations and schema changes are left alone.
		{"ALTER TABLE t DROP PARTITION ID '202612' SETTINGS mutations_sync = 2", false, Stmt{}},
		{"ALTER TABLE t DETACH PARTITION ID '202612'", false, Stmt{}},
		{"ALTER TABLE t ATTACH PARTITION ID '202612'", false, Stmt{}},
		{"ALTER TABLE t ADD COLUMN x UInt8", false, Stmt{}},
		{"INSERT INTO t SELECT 1", false, Stmt{}},
		{"SELECT 'ALTER TABLE t DELETE WHERE 1'", false, Stmt{}},
	}
	for _, c := range cases {
		got, ok := Parse(c.q)
		if ok != c.ok || ok && got != c.want {
			t.Errorf("Parse(%q) = %+v, %v; want %+v, %v", c.q, got, ok, c.want, c.ok)
		}
	}
}

func TestAsync(t *testing.T) {
	for in, want := range map[string]string{
		"ALTER TABLE t DELETE WHERE 1 SETTINGS mutations_sync = 2":      "ALTER TABLE t DELETE WHERE 1 SETTINGS mutations_sync = 0",
		"ALTER TABLE t DELETE WHERE 1 SETTINGS mutations_sync=1":        "ALTER TABLE t DELETE WHERE 1 SETTINGS mutations_sync=0",
		"ALTER TABLE t DELETE WHERE 1":                                  "ALTER TABLE t DELETE WHERE 1 SETTINGS mutations_sync = 0",
		"ALTER TABLE t DELETE WHERE 1;\n":                               "ALTER TABLE t DELETE WHERE 1 SETTINGS mutations_sync = 0",
		"ALTER TABLE t DELETE WHERE 1 SETTINGS MUTATIONS_SYNC = 2, x=1": "ALTER TABLE t DELETE WHERE 1 SETTINGS MUTATIONS_SYNC = 0, x=1",
	} {
		if got := Async(in); got != want {
			t.Errorf("Async(%q) = %q; want %q", in, got, want)
		}
		if strings.Contains(Async(in), "= 2") || strings.Contains(Async(in), "=1") && !strings.Contains(Async(in), "x=1") {
			t.Errorf("Async(%q) still waits: %q", in, Async(in))
		}
	}
}

func TestVerbOf(t *testing.T) {
	for in, want := range map[string]string{"DELETE WHERE x": "DELETE", "update a = 1 WHERE 1": "UPDATE", "MATERIALIZE COLUMN c": "MATERIALIZE", "": "",
		"(DELETE WHERE x = 'a')": "DELETE", " (UPDATE a = 1 WHERE (b))": "UPDATE", "(MATERIALIZE INDEX IF EXISTS i IN PARTITION ID '202609')": "MATERIALIZE"} {
		if got := VerbOf(in); got != want {
			t.Errorf("VerbOf(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestPendingErrorMatches(t *testing.T) {
	e := error(&PendingError{Table: "t", IDs: []string{"0000000001"}, Submitted: true, Waited: time.Minute, Cause: context.DeadlineExceeded})
	if !errors.Is(e, ErrPending) || !errors.Is(e, context.DeadlineExceeded) {
		t.Fatalf("a caller deadline must still match context.DeadlineExceeded and ErrPending: %v", e)
	}
	w := fmt.Errorf("özet silinemedi: %w", e)
	if !errors.Is(w, ErrPending) {
		t.Fatal("a wrapped PendingError must match ErrPending")
	}
	if !strings.Contains(e.Error(), "stays queued") {
		t.Fatalf("message: %v", e)
	}
}

func TestMaxWaitEnv(t *testing.T) {
	t.Setenv("QUBESIGHT_CH_MUTATION_WAIT_SEC", "")
	if MaxWait() != 30*time.Minute {
		t.Fatalf("default = %v", MaxWait())
	}
	t.Setenv("QUBESIGHT_CH_MUTATION_WAIT_SEC", "90")
	if MaxWait() != 90*time.Second {
		t.Fatalf("env = %v", MaxWait())
	}
	t.Setenv("QUBESIGHT_CH_MUTATION_WAIT_SEC", "nonsense")
	if MaxWait() != 30*time.Minute {
		t.Fatalf("bad env must fall back: %v", MaxWait())
	}
}

// ---- fake server ----

type fakeRows struct {
	driver.Rows
	data [][]any
	i    int
}

func (r *fakeRows) Next() bool { r.i++; return r.i <= len(r.data) }
func (r *fakeRows) Close() error {
	return nil
}
func (r *fakeRows) Err() error { return nil }
func (r *fakeRows) Scan(dest ...any) error {
	row := r.data[r.i-1]
	for i, d := range dest {
		assign(d, row[i])
	}
	return nil
}

type fakeRow struct {
	vals []any
	err  error
}

func (r fakeRow) Err() error { return r.err }
func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for i, d := range dest {
		assign(d, r.vals[i])
	}
	return nil
}
func (r fakeRow) ScanStruct(any) error { return nil }

func assign(d, v any) {
	switch p := d.(type) {
	case *string:
		*p = v.(string)
	case *uint64:
		*p = v.(uint64)
	default:
		panic(fmt.Sprintf("fake: unsupported dest %T", d))
	}
}

// fakeServer scripts system.mutations: ids visible per call of the id query, the number of "undone" answers before the mutation completes, the pending list.
type fakeServer struct {
	mu        sync.Mutex
	execs     []string
	idCalls   int
	idsAfter  []string // ids returned from the 2nd id query on (the first one is the "before" read)
	before    []string
	undone    int // state polls that answer "unfinished" before done; -1 = for ever
	stateN    int
	pending   []Pending
	pendErr   error
	fail      string
	submitErr error
}

func (f *fakeServer) Exec(_ context.Context, q string, _ ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, q)
	return f.submitErr
}

func (f *fakeServer) Query(_ context.Context, q string, _ ...any) (driver.Rows, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case strings.Contains(q, "SELECT DISTINCT mutation_id"):
		f.idCalls++
		ids := f.before
		if f.idCalls > 1 {
			ids = append(append([]string{}, f.before...), f.idsAfter...)
		}
		var data [][]any
		for _, id := range ids {
			data = append(data, []any{id})
		}
		return &fakeRows{data: data}, nil
	case strings.Contains(q, "SELECT database, table, mutation_id"):
		if f.pendErr != nil {
			return nil, f.pendErr
		}
		var data [][]any
		for _, p := range f.pending {
			data = append(data, []any{p.DB, p.Table, p.ID, p.Command, uint64(p.Created.Unix()), p.PartsToDo, p.FailReason})
		}
		return &fakeRows{data: data}, nil
	}
	return nil, errors.New("fake: unexpected query " + q)
}

func (f *fakeServer) QueryRow(_ context.Context, q string, _ ...any) driver.Row {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case strings.Contains(q, "system.clusters"):
		return fakeRow{vals: []any{uint64(0)}}
	case strings.Contains(q, "countIf(NOT is_done)"):
		f.stateN++
		if f.undone < 0 || f.stateN <= f.undone {
			return fakeRow{vals: []any{uint64(1), f.fail}}
		}
		return fakeRow{vals: []any{uint64(0), ""}}
	}
	return fakeRow{err: errors.New("fake: unexpected query row " + q)}
}

func fastPolls(t *testing.T) {
	t.Helper()
	a, b, c := pollFirst, pollMax, findGrace
	pollFirst, pollMax, findGrace = time.Millisecond, 5*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { pollFirst, pollMax, findGrace = a, b, c })
	clusterSrc.Lock()
	clusterSrc.at, clusterSrc.has = time.Time{}, false
	clusterSrc.Unlock()
}

func run(f *fakeServer, ctx context.Context, q string) error {
	st, ok := Parse(q)
	if !ok {
		panic("not a mutation: " + q)
	}
	return Do(ctx, f, st, q, func(ctx context.Context, aq string) error { return f.Exec(ctx, aq) })
}

const delQ = "ALTER TABLE activity_event_states_v2 DELETE WHERE ts5_sql >= '2026-12-01' SETTINGS mutations_sync = 2"

// The statement that reaches the server never waits (mutations_sync = 0); completion is polled from the Go side.
func TestDoSubmitsAsynchronouslyAndPollsUntilDone(t *testing.T) {
	fastPolls(t)
	f := &fakeServer{before: []string{"0000000007"}, idsAfter: []string{"0000000008"}, undone: 3}
	if err := run(f, context.Background(), delQ); err != nil {
		t.Fatal(err)
	}
	if len(f.execs) != 1 || !strings.HasSuffix(f.execs[0], "SETTINGS mutations_sync = 0") {
		t.Fatalf("the server must receive an asynchronous statement: %q", f.execs)
	}
	if f.stateN != 4 {
		t.Fatalf("polled %d times, want 4 (3 unfinished + 1 done)", f.stateN)
	}
}

// The wait on the server never ends in the incident; here the mutation never finishes and the call still returns, with a PendingError, at the cap.
func TestDoReturnsAtTheHardCapWhenTheMutationNeverFinishes(t *testing.T) {
	fastPolls(t)
	t.Setenv("QUBESIGHT_CH_MUTATION_WAIT_SEC", "1")
	f := &fakeServer{idsAfter: []string{"0000000001"}, undone: -1, fail: "Code: 234 NO_REPLICA_HAS_PART"}
	start := time.Now()
	err := run(f, context.Background(), delQ)
	if time.Since(start) > 5*time.Second {
		t.Fatalf("returned after %v", time.Since(start))
	}
	var pe *PendingError
	if !errors.As(err, &pe) || !errors.Is(err, ErrPending) || !pe.Submitted || len(pe.IDs) != 1 {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(pe.FailReason, "NO_REPLICA_HAS_PART") {
		t.Fatalf("the latest failure reason must be reported: %q", pe.FailReason)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a cap is not the caller's deadline: %v", err)
	}
}

func TestDoHonoursTheCallersDeadline(t *testing.T) {
	fastPolls(t)
	f := &fakeServer{idsAfter: []string{"0000000001"}, undone: -1}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := run(f, ctx, delQ)
	if time.Since(start) > 3*time.Second || !errors.Is(err, ErrPending) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
}

// A statement with no mutations_sync is only submitted (async), nothing is polled.
func TestDoWithoutSyncDoesNotPoll(t *testing.T) {
	fastPolls(t)
	f := &fakeServer{}
	if err := run(f, context.Background(), "ALTER TABLE guardium_policies UPDATE rules_count = 1 WHERE policy_name = 'p'"); err != nil {
		t.Fatal(err)
	}
	if f.idCalls != 0 || f.stateN != 0 || !strings.HasSuffix(f.execs[0], "SETTINGS mutations_sync = 0") {
		t.Fatalf("idCalls=%d stateN=%d execs=%q", f.idCalls, f.stateN, f.execs)
	}
}

func TestDoReportsAMutationThatNeverShowsUp(t *testing.T) {
	fastPolls(t)
	f := &fakeServer{}
	err := run(f, context.Background(), delQ)
	if err == nil || errors.Is(err, ErrPending) {
		t.Fatalf("a mutation that cannot be confirmed must not be reported as done or as pending: %v", err)
	}
}

func TestDoReturnsSubmitErrorAndDoesNotPoll(t *testing.T) {
	fastPolls(t)
	f := &fakeServer{submitErr: errors.New("boom")}
	if err := run(f, context.Background(), delQ); err == nil || err.Error() != "boom" || f.stateN != 0 {
		t.Fatalf("err = %v, polls = %d", err, f.stateN)
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &b
}

// A background job must not stack a second DELETE on an unfinished one, and must say so once, not every round.
func TestNoStackSkipsWhileAnEarlierMutationIsUnfinished(t *testing.T) {
	fastPolls(t)
	out := captureLog(t)
	Skips = &Notifier{last: map[string]string{}}
	f := &fakeServer{pending: []Pending{{Table: "activity_event_states_v2", ID: "0000000012", Command: "DELETE WHERE ts5_sql >= '2026-12-01'", Created: time.Now().Add(-3 * time.Hour), PartsToDo: 1, FailReason: "NO_REPLICA_HAS_PART"}}}
	ctx := NoStack(context.Background(), "dash-rollup repair")
	for i := 0; i < 5; i++ {
		err := run(f, ctx, delQ)
		var pe *PendingError
		if !errors.As(err, &pe) || pe.Submitted || !errors.Is(err, ErrPending) {
			t.Fatalf("round %d: err = %v", i, err)
		}
	}
	if len(f.execs) != 0 {
		t.Fatalf("nothing may be submitted while an earlier mutation is unfinished: %q", f.execs)
	}
	if n := strings.Count(out.String(), "not submitting a new DELETE mutation"); n != 1 {
		t.Fatalf("the skip must be logged once per state change, logged %d times:\n%s", n, out.String())
	}
	if !strings.Contains(out.String(), "NO_REPLICA_HAS_PART") {
		t.Fatalf("the failure reason must be in the log:\n%s", out.String())
	}
	// The earlier mutation ends: the job proceeds, and that is logged once.
	f.pending = nil
	f.before, f.idsAfter, f.undone = nil, []string{"0000000013"}, 0
	if err := run(f, ctx, delQ); err != nil {
		t.Fatal(err)
	}
	f.idCalls, f.stateN = 0, 0
	if err := run(f, ctx, delQ); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out.String(), "has finished; the job resumes"); n != 1 {
		t.Fatalf("resume must be logged once, logged %d times:\n%s", n, out.String())
	}
}

// The same kind only: an unfinished UPDATE does not stop a DELETE.
func TestNoStackOnlyBlocksTheSameKind(t *testing.T) {
	fastPolls(t)
	captureLog(t)
	Skips = &Notifier{last: map[string]string{}}
	f := &fakeServer{pending: []Pending{{Table: "activity_event_states_v2", ID: "0000000012", Command: "UPDATE a = 1 WHERE 1", Created: time.Now()}}, idsAfter: []string{"0000000013"}}
	if err := run(f, NoStack(context.Background(), "job"), delQ); err != nil {
		t.Fatal(err)
	}
	if len(f.execs) != 1 {
		t.Fatalf("execs = %q", f.execs)
	}
}

// A user's explicit action is not subject to the rule (it is bounded by the wait cap only).
func TestWithoutNoStackAnUnfinishedMutationDoesNotBlock(t *testing.T) {
	fastPolls(t)
	f := &fakeServer{pending: []Pending{{Table: "activity_event_states_v2", ID: "0000000012", Command: "DELETE WHERE 1", Created: time.Now()}}, idsAfter: []string{"0000000013"}}
	if err := run(f, context.Background(), delQ); err != nil {
		t.Fatal(err)
	}
	if len(f.execs) != 1 {
		t.Fatalf("execs = %q", f.execs)
	}
}

// If system.mutations cannot be read the job is not blocked by a monitoring failure.
func TestNoStackFailsOpen(t *testing.T) {
	fastPolls(t)
	f := &fakeServer{pendErr: errors.New("memory limit"), idsAfter: []string{"0000000013"}}
	if err := run(f, NoStack(context.Background(), "job"), delQ); err != nil {
		t.Fatal(err)
	}
}

func TestSkipForSeveralTables(t *testing.T) {
	fastPolls(t)
	captureLog(t)
	Skips = &Notifier{last: map[string]string{}}
	f := &fakeServer{pending: []Pending{{Table: "dash_slow", ID: "0000000003", Command: "DELETE WHERE day = '2026-12-01'", Created: time.Now()}}}
	err := Skip(context.Background(), f, "dash-rollup repair", "", []string{"dash_facts_hourly", "dash_slow"}, "DELETE")
	var pe *PendingError
	if !errors.As(err, &pe) || pe.Submitted || len(pe.IDs) != 1 {
		t.Fatalf("err = %v", err)
	}
}

// A zero-value Notifier (as the EE repair round declares it) must work: the first Observe must not write to a nil map.
func TestNotifierZeroValueIsUsable(t *testing.T) {
	var n Notifier
	if !n.Observe("k", "sig", func() string { return "blocked" }, func() string { return "cleared" }) {
		t.Error("first blocked observation must report a state change")
	}
	if n.Observe("k", "sig", func() string { return "blocked" }, func() string { return "cleared" }) {
		t.Error("the same state must stay silent")
	}
	if !n.Observe("k", "", func() string { return "blocked" }, func() string { return "cleared" }) {
		t.Error("clearing must report a state change")
	}
}
