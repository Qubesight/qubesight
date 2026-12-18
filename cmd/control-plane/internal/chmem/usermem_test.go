// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chmem

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// The message of the lab incident (December 14): the per-user counter at 12.5 GiB with a 12 GiB limit.
const userLimitMsg = "code: 241, message: Memory limit (for user) exceeded: would use 12.51 GiB (attempt to allocate chunk of 4194304 bytes), maximum: 12.00 GiB."

// The three memory-limit texts of ClickHouse 26.8, copied from a real server (the 24.3 ones are userLimitMsg and its two siblings below).
const (
	userLimitMsg268  = "code: 241, message: User memory limit exceeded: would use 96.83 MiB (attempt to allocate chunk of 64.00 MiB), maximum: 57.22 MiB. OvercommitTracker decision: Query was selected to stop by OvercommitTracker: While executing AggregatingTransform."
	queryLimitMsg268 = "code: 241, message: Query memory limit exceeded: would use 96.73 MiB (attempt to allocate chunk of 64.00 MiB), maximum: 95.37 MiB: While executing AggregatingTransform."
	totalLimitMsg268 = "code: 241, message: (total) memory limit exceeded: would use 3.45 GiB (attempt to allocate chunk of 2.00 GiB), current RSS: 1.85 GiB, maximum: 3.20 GiB. OvercommitTracker decision: Query was selected to stop by OvercommitTracker."
)

// 26.8 renamed the three texts; the classification must hold on both server lines.
func TestUserLimitClassificationOnBothServerLines(t *testing.T) {
	for _, c := range []struct {
		name         string
		msg          string
		user, memory bool
	}{
		{"24.3 user", userLimitMsg, true, true},
		{"24.3 query", "code: 241, message: Memory limit (for query) exceeded: would use 6.01 GiB (attempt to allocate chunk of 1048576 bytes), maximum: 6.00 GiB.", false, true},
		{"24.3 total", "code: 241, message: Memory limit (total) exceeded: would use 3.80 GiB (attempt to allocate chunk of 1048576 bytes), maximum: 3.78 GiB.", false, true},
		{"26.8 user", userLimitMsg268, true, true},
		{"26.8 query", queryLimitMsg268, false, true},
		{"26.8 total", totalLimitMsg268, false, true},
		{"not a memory error", "code: 60, message: Unknown table", false, false},
	} {
		err := errors.New(c.msg)
		if got := isUserLimit(err); got != c.user {
			t.Errorf("%s: isUserLimit=%v, want %v", c.name, got, c.user)
		}
		if got := IsMemoryErr(err); got != c.memory {
			t.Errorf("%s: IsMemoryErr=%v, want %v", c.name, got, c.memory)
		}
	}
	if got := userLimitOf(errors.New(userLimitMsg268)); got < 59_000_000 || got > 61_000_000 { // 57.22 MiB
		t.Errorf("limit read from the 26.8 text: %d", got)
	}
}

// The real server's own text for a per-user limit is recognised (24.3 and 26.8 print different words). A throw-away user with max_memory_usage_for_user is created
// and dropped; the test server's default user has access management (CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1).
func TestLiveUserLimitTextIsRecognised(t *testing.T) {
	admin := liveConn(t)
	ctx := context.Background()
	name := fmt.Sprintf("zzmem_%d", time.Now().UnixNano())
	pw := fmt.Sprintf("pw%d", time.Now().UnixNano())
	if err := admin.Exec(ctx, "CREATE USER "+name+" IDENTIFIED WITH plaintext_password BY '"+pw+"' SETTINGS max_memory_usage_for_user = 60000000, max_memory_usage = 1000000000"); err != nil {
		t.Skip("cannot create a user on this test server:", err)
	}
	t.Cleanup(func() { _ = admin.Exec(context.Background(), "DROP USER IF EXISTS "+name) })
	if err := admin.Exec(ctx, "GRANT SELECT ON *.* TO "+name); err != nil {
		t.Fatal(err)
	}
	user, err := clickhouse.Open(&clickhouse.Options{Addr: []string{os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR")}, Auth: clickhouse.Auth{Database: "default", Username: name, Password: pw}, DialTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer user.Close()
	var n uint64
	err = user.QueryRow(ctx, "SELECT length(groupArray(number)) FROM numbers(30000000) SETTINGS max_bytes_before_external_group_by = 0").Scan(&n)
	if err == nil {
		t.Fatalf("the per-user limit of 60 MB did not stop a query that needs 240 MB (result %d)", n)
	}
	if !IsMemoryErr(err) || !isUserLimit(err) {
		t.Fatalf("the server's per-user limit text is not recognised (memory=%v user=%v): %v", IsMemoryErr(err), isUserLimit(err), err)
	}
	if limit := userLimitOf(err); limit < 50<<20 || limit > 64<<20 {
		t.Fatalf("limit parsed from the real text: %d, want about 57 MiB: %v", limit, err)
	}
}

func TestUserLimitClassification(t *testing.T) {
	const gib = uint64(1 << 30)
	userErr := errors.New(userLimitMsg)
	queryErr := errors.New("code: 241, message: Memory limit (for query) exceeded: would use 6.01 GiB (attempt to allocate chunk of 1048576 bytes), maximum: 6.00 GiB.")
	totalErr := errors.New("code: 241, message: Memory limit (total) exceeded: would use 3.80 GiB (attempt to allocate chunk of 1048576 bytes), maximum: 3.78 GiB.")
	for _, c := range []struct {
		name  string
		err   error
		srv   uint64
		known bool
		stuck bool
	}{
		{"the incident: counter at the limit, server 0.85 GiB", userErr, gib * 85 / 100, true, true},
		{"server just under half of the limit", userErr, 6*gib - 1, true, true},
		{"server at half of the limit: real load, tiers help", userErr, 6 * gib, true, false},
		{"server busy: real load", userErr, 11 * gib, true, false},
		{"server memory unreadable: no claim", userErr, 0, false, false},
		{"query limit is never the user counter", queryErr, gib / 2, true, false},
		{"server limit is never the user counter", totalErr, gib / 2, true, false},
		{"other error", errors.New("connection refused"), 0, true, false},
		{"nil", nil, 0, true, false},
	} {
		stuck, limit := userCounterStuck(c.err, c.srv, c.known)
		if stuck != c.stuck {
			t.Errorf("%s: stuck=%v, want %v", c.name, stuck, c.stuck)
		}
		if c.err == userErr && limit != 12*gib {
			t.Errorf("%s: limit=%d, want 12 GiB", c.name, limit)
		}
	}
	if !isUserLimit(userErr) || isUserLimit(queryErr) || isUserLimit(totalErr) {
		t.Error("isUserLimit must match only the (for user) message")
	}
}

// ---- fake server with a stuck user counter ----

type anyRow struct {
	vals []any
	err  error
}

func (r anyRow) Err() error { return r.err }
func (r anyRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for i, d := range dest {
		switch p := d.(type) {
		case *int64:
			*p = r.vals[i].(int64)
		case *uint64:
			*p = r.vals[i].(uint64)
		case *string:
			*p = r.vals[i].(string)
		default:
			panic(fmt.Sprintf("fake: dest %T", d))
		}
	}
	return nil
}
func (anyRow) ScanStruct(any) error { return nil }

type procRows struct {
	driver.Rows
	data [][]any
	i    int
}

func (r *procRows) Next() bool   { r.i++; return r.i <= len(r.data) }
func (r *procRows) Close() error { return nil }
func (r *procRows) Err() error   { return nil }
func (r *procRows) Scan(dest ...any) error {
	for i, d := range dest {
		switch p := d.(type) {
		case *string:
			*p = r.data[r.i-1][i].(string)
		case *float64:
			*p = r.data[r.i-1][i].(float64)
		case *uint8:
			*p = r.data[r.i-1][i].(uint8)
		case *int64:
			*p = r.data[r.i-1][i].(int64)
		default:
			panic(fmt.Sprintf("fake: dest %T", d))
		}
	}
	return nil
}

type stuckFake struct {
	fakeServer
	mu2         sync.Mutex
	execErr     error
	execs       []string
	tracked     int64
	trackedErr  error
	idCalls     int
	mutationIDs bool // answer the system.mutations polls of chmut
}

func (f *stuckFake) Exec(_ context.Context, q string, _ ...any) error {
	f.mu2.Lock()
	defer f.mu2.Unlock()
	f.execs = append(f.execs, q)
	return f.execErr
}

func (f *stuckFake) QueryRow(ctx context.Context, q string, a ...any) driver.Row {
	switch {
	case strings.Contains(q, "MemoryTracking"):
		return anyRow{vals: []any{f.tracked}, err: f.trackedErr}
	case strings.Contains(q, "system.clusters"):
		return anyRow{vals: []any{uint64(0)}}
	case strings.Contains(q, "countIf(NOT is_done)"):
		return anyRow{vals: []any{uint64(0), ""}}
	case strings.Contains(q, "FROM system.replicas"):
		return anyRow{vals: []any{uint64(0), uint64(0)}} // system.replicas: no row, the table has no replication log
	}
	return f.fakeServer.QueryRow(ctx, q, a...)
}

func (f *stuckFake) Query(_ context.Context, q string, _ ...any) (driver.Rows, error) {
	switch {
	case strings.Contains(q, "FROM system.processes"):
		return &procRows{data: [][]any{
			{"qid-oldest", 34012.0, uint8(1), int64(0), "Alter", "ALTER TABLE activity_event_states_v2 DELETE WHERE ts5_sql >= '2026-12-01' SETTINGS mutations_sync = 2"},
			{"qid-second", 11000.0, uint8(0), int64(1 << 20), "Alter", "ALTER TABLE host_metrics DELETE WHERE 1"},
		}}, nil
	case strings.Contains(q, "SELECT DISTINCT mutation_id"):
		f.idCalls++
		if f.idCalls == 1 {
			return &procRows{}, nil
		}
		return &procRows{data: [][]any{{"0000000001"}}}, nil
	}
	return nil, errors.New("fake: unexpected query " + q)
}

func newStuckFake(tracked int64) (*Conn, *stuckFake) {
	lastStuck.Store(nil)
	f := &stuckFake{fakeServer: fakeServer{cap: 4 << 30, thr: 2, uptime: 100}, tracked: tracked, execErr: errors.New(userLimitMsg)}
	return Wrap(f).(*Conn), f
}

func shortWaits(t *testing.T) *int {
	t.Helper()
	prevWaits, prevHook := retryWaits, onRetry
	retries := 0
	retryWaits = []time.Duration{0, 0, 0}
	onRetry = func(int) { retries++ }
	t.Cleanup(func() { retryWaits, onRetry = prevWaits, prevHook })
	return &retries
}

// The user counter is stuck while the server is nearly empty: ONE attempt, no tier retries, a typed error that names the cause and the oldest queries of the user.
func TestStuckUserCounterIsNotRetriedWithLowerTiers(t *testing.T) {
	retries := shortWaits(t)
	c, f := newStuckFake(int64(850 << 20)) // 0.85 GiB tracked
	err := c.Exec(Idempotent(context.Background()), "INSERT INTO t SELECT 1")
	var se *UserMemoryStuckError
	if !errors.As(err, &se) {
		t.Fatalf("err = %v", err)
	}
	if len(f.execs) != 1 || *retries != 0 {
		t.Fatalf("attempts = %d, tier retries = %d; a lower tier cannot help and must not be tried", len(f.execs), *retries)
	}
	if IsMemoryErr(err) {
		t.Fatal("the stuck finding must not look like a tier-fixable memory error (callers retry on IsMemoryErr)")
	}
	if !IsUserMemoryStuck(err) || se.LimitBytes != 12<<30 || len(se.Oldest) != 2 || se.Oldest[0].ID != "qid-oldest" || !se.Oldest[0].Cancelled {
		t.Fatalf("finding = %+v", se)
	}
	msg := err.Error()
	for _, want := range []string{"qid-oldest", "per-user memory counter stuck", "kullanıcı bellek sayacı takıldı", "12.00 GiB"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q: %s", want, msg)
		}
	}
	if !errors.Is(err, se.Err) || !strings.Contains(se.Err.Error(), "(for user)") {
		t.Errorf("the ClickHouse error must stay reachable: %v", se.Err)
	}
}

// The same error while the server really is busy is ordinary load: the tiers are tried as before.
func TestUserLimitWithABusyServerStillUsesTheTiers(t *testing.T) {
	retries := shortWaits(t)
	c, f := newStuckFake(int64(11 << 30))
	err := c.Exec(Idempotent(context.Background()), "INSERT INTO t SELECT 1")
	if err == nil || IsUserMemoryStuck(err) {
		t.Fatalf("err = %v", err)
	}
	if len(f.execs) != 4 || *retries != 3 {
		t.Fatalf("attempts = %d, retries = %d; want 4 and 3", len(f.execs), *retries)
	}
}

// The reads take the same decision (the incident's reports failed through Select/Query/QueryRow too).
func TestStuckUserCounterOnReads(t *testing.T) {
	shortWaits(t)
	c, _ := newStuckFake(int64(850 << 20))
	// Select/Query/QueryRow take the decision through the same method; the fake does not implement driver.Conn.Select, so the method itself is exercised for reads.
	if se := c.userMemoryStuck(context.Background(), errors.New(userLimitMsg)); se == nil || len(se.Oldest) != 2 {
		t.Fatalf("finding = %+v", se)
	}
	if se := c.userMemoryStuck(context.Background(), errors.New("code: 241, message: Memory limit (for query) exceeded: would use 6.01 GiB, maximum: 6.00 GiB.")); se != nil {
		t.Fatalf("a query-limit error must not be reported as the user counter: %+v", se)
	}
	if se := c.userMemoryStuck(context.Background(), nil); se != nil {
		t.Fatalf("nil error: %+v", se)
	}
}

// With the counter at its limit the diagnosis queries may fail too: a finding from the last two minutes is reused, and without one nothing is claimed.
func TestStuckFindingIsReusedWhenTheDiagnosisFails(t *testing.T) {
	c, f := newStuckFake(int64(850 << 20))
	if se := c.userMemoryStuck(context.Background(), errors.New(userLimitMsg)); se == nil {
		t.Fatal("first finding expected")
	}
	f.trackedErr = errors.New(userLimitMsg) // even MemoryTracking can no longer be read
	if se := c.userMemoryStuck(context.Background(), errors.New(userLimitMsg)); se == nil || se.Oldest[0].ID != "qid-oldest" {
		t.Fatalf("the recent finding must be reused: %+v", se)
	}
	lastStuck.Store(&stuckState{at: time.Now().Add(-3 * time.Minute), err: &UserMemoryStuckError{}})
	if se := c.userMemoryStuck(context.Background(), errors.New(userLimitMsg)); se != nil {
		t.Fatalf("an old finding must not be reused and an unreadable server decides nothing: %+v", se)
	}
}

// A mutation never waits on the server: the statement that reaches ClickHouse has mutations_sync = 0 whatever the caller wrote; completion is polled.
func TestExecSendsMutationsAsynchronously(t *testing.T) {
	c, f := newStuckFake(0)
	f.execErr = nil
	err := c.Exec(context.Background(), "ALTER TABLE activity_event_states_v2 DELETE WHERE ts5_sql >= '2026-12-01' SETTINGS mutations_sync = 2")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.execs) != 1 || !strings.HasSuffix(f.execs[0], "SETTINGS mutations_sync = 0") || strings.Contains(f.execs[0], "mutations_sync = 2") {
		t.Fatalf("statement sent: %q", f.execs)
	}
	// A partition operation is not a mutation: its text is sent as written, but it takes the other bounded path (queued.go, covered in queued_wire_test.go).
	f.execs = nil
	if err := c.Exec(context.Background(), "ALTER TABLE t DROP PARTITION ID '202612' SETTINGS mutations_sync = 2"); err != nil {
		t.Fatal(err)
	}
	if len(f.execs) != 1 || !strings.Contains(f.execs[0], "mutations_sync = 2") {
		t.Fatalf("a partition drop is not rewritten as a mutation: %q", f.execs)
	}
}
