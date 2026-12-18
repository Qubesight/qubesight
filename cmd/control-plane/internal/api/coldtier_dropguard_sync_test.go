// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/qubesight/control-plane/internal/chmut"
)

// syncFake is a replicated ClickHouse replica as far as syncReplicasForTable looks at it (no server).
type syncFake struct {
	driver.Conn
	mu       sync.Mutex
	execs    []string
	pullErr  error
	queueGet int // queue reads that still show the GET_PART entry; -1 = for ever
	queueN   int
}

func (f *syncFake) Exec(_ context.Context, q string, _ ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, q)
	if strings.HasSuffix(q, " PULL") {
		return f.pullErr
	}
	return nil
}

type syncRow struct{ vals []any }

func (r syncRow) Err() error { return nil }
func (r syncRow) Scan(dest ...any) error {
	for i, d := range dest {
		switch p := d.(type) {
		case *uint64:
			*p = r.vals[i].(uint64)
		case *uint8:
			*p = r.vals[i].(uint8)
		case *string:
			*p = r.vals[i].(string)
		}
	}
	return nil
}
func (r syncRow) ScanStruct(any) error { return nil }

func (f *syncFake) QueryRow(_ context.Context, q string, _ ...any) driver.Row {
	switch {
	case strings.Contains(q, "SELECT count() FROM system.replicas"):
		return syncRow{[]any{uint64(1)}}
	case strings.Contains(q, "SELECT toUInt64(log_max_index)"), strings.Contains(q, "max(toUInt64(log_max_index))"):
		return syncRow{[]any{uint64(40)}}
	case strings.Contains(q, "max(toUInt64(log_pointer))"):
		return syncRow{[]any{uint64(41), uint64(0), uint64(0)}}
	case strings.Contains(q, "toUInt64(log_pointer), toUInt64(absolute_delay)"):
		return syncRow{[]any{uint64(41), uint64(0), uint8(0), uint8(0), "", uint64(2), uint64(2)}}
	case strings.Contains(q, "parts_to_check"):
		return syncRow{[]any{uint64(0)}}
	case strings.Contains(q, "FROM system.replication_queue"): // replicaMonthQueue
		return syncRow{[]any{uint64(0)}}
	}
	panic("unexpected QueryRow: " + q)
}

type syncRows struct {
	driver.Rows
	names []string
	i     int
}

func (r *syncRows) Next() bool { r.i++; return r.i <= len(r.names) }
func (r *syncRows) Close() error {
	return nil
}
func (r *syncRows) Err() error { return nil }
func (r *syncRows) Scan(dest ...any) error {
	*(dest[0].(*string)) = r.names[r.i-1]
	*(dest[1].(*string)) = "Code: 234. NO_REPLICA_HAS_PART"
	return nil
}

func (f *syncFake) Query(_ context.Context, q string, _ ...any) (driver.Rows, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.Contains(q, "FROM system.replication_queue") {
		panic("unexpected Query: " + q)
	}
	f.queueN++
	if f.queueGet < 0 || f.queueN <= f.queueGet {
		return &syncRows{names: []string{"queue-0000000007"}}, nil
	}
	return &syncRows{}, nil
}

// The pre-drop sync never sends SYSTEM SYNC REPLICA ... LIGHTWEIGHT (the server would wait for it up to receive_timeout and the client cannot end that wait): it pulls the log and
// waits for the lightweight entries from Go.
func TestSyncReplicasForDropNeverLetsTheServerWait(t *testing.T) {
	chmutFastForTest(t)
	f := &syncFake{queueGet: 2}
	peers, err := syncReplicasForTable(context.Background(), f, "t", "202609")
	if err != nil {
		t.Fatal(err)
	}
	if peers.Total != 2 || peers.Active != 2 {
		t.Fatalf("peers %+v", peers)
	}
	if len(f.execs) != 1 || f.execs[0] != "SYSTEM SYNC REPLICA `t` PULL" {
		t.Fatalf("statements sent: %q", f.execs)
	}
}

// A lightweight entry that never runs: the drop is refused within the sync timeout, with the pending text (both languages) and the server's reason.
func TestSyncReplicasForDropIsRefusedAtTheTimeoutWhenAnEntryNeverRuns(t *testing.T) {
	chmutFastForTest(t)
	old := coldReplicaSyncTimeout
	coldReplicaSyncTimeout = 600 * time.Millisecond
	t.Cleanup(func() { coldReplicaSyncTimeout = old })
	f := &syncFake{queueGet: -1}
	start := time.Now()
	_, err := syncReplicasForTable(context.Background(), f, "t", "202609")
	if err == nil || !errors.Is(err, chmut.ErrPending) || time.Since(start) > 5*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
	loc := locOfErr(err)
	if !strings.Contains(loc.EN, "the replica could not be synced") || !strings.Contains(loc.EN, "SYNC REPLICA statement on t did not finish") || !strings.Contains(loc.EN, "NO_REPLICA_HAS_PART") {
		t.Fatalf("EN: %q", loc.EN)
	}
	if !strings.Contains(loc.TR, "replika eşitlenemedi") || !strings.Contains(loc.TR, "SYNC REPLICA ifadesi") || !strings.Contains(loc.TR, "bitmedi") {
		t.Fatalf("TR: %q", loc.TR)
	}
}

// A server that does not know PULL (syntax error, code 62) falls back to the plain statement, as before.
func TestSyncReplicasForDropFallsBackOnAnOldServer(t *testing.T) {
	chmutFastForTest(t)
	f := &syncFake{pullErr: &clickhouse.Exception{Code: 62, Message: "Syntax error"}}
	if _, err := syncReplicasForTable(context.Background(), f, "t", "202609"); err != nil {
		t.Fatal(err)
	}
	if len(f.execs) != 2 || f.execs[1] != "SYSTEM SYNC REPLICA `t`" {
		t.Fatalf("statements sent: %q", f.execs)
	}
}

// chmutFastForTest shortens the poll interval of chmut for the test through the environment-independent exported knob.
func chmutFastForTest(t *testing.T) {
	t.Helper()
	chmut.SetPollForTest(5*time.Millisecond, 20*time.Millisecond)
	t.Cleanup(chmut.ResetPollForTest)
}
