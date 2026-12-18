// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chmem

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// wireFake records what the wrapper sends and what it reads from the replication log (no server).
type wireFake struct {
	driver.Conn
	mu       sync.Mutex
	execs    []string
	settings []clickhouse.Settings // the settings Exec put on the context of each statement
	reads    []string
}

func (f *wireFake) Exec(ctx context.Context, q string, _ ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, q)
	extra, _ := ctx.Value(keyExtra).(clickhouse.Settings)
	f.settings = append(f.settings, extra)
	return nil
}

func (f *wireFake) QueryRow(_ context.Context, q string, _ ...any) driver.Row {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.Contains(q, "max_server_memory_usage") {
		return fakeRow{vals: []uint64{0, 0, 1}}
	}
	f.reads = append(f.reads, q)
	return fakeRow{vals: []uint64{0, 0}} // system.replicas: no row = a table without a replication log
}

func (f *wireFake) readsOf(sub string) int {
	n := 0
	for _, r := range f.reads {
		if strings.Contains(r, sub) {
			n++
		}
	}
	return n
}

// DROP/DETACH PARTITION, TRUNCATE, OPTIMIZE, ATTACH PARTITION ... FROM and the metadata ALTERs are never waited for on the server: Exec sends them once with alter_sync = 0 and
// looks at the replication log itself.
func TestExecRoutesQueuedStatementsThroughTheBoundedWait(t *testing.T) {
	for _, q := range []string{
		"ALTER TABLE t DROP PARTITION ID '202501'",
		"ALTER TABLE t DETACH PARTITION ID '202501'",
		"TRUNCATE TABLE t",
		"OPTIMIZE TABLE t FINAL",
		"ALTER TABLE t ATTACH PARTITION ID '202501' FROM t_tmp",
		"ALTER TABLE t ADD COLUMN IF NOT EXISTS x UInt8",
		"ALTER TABLE t MODIFY TTL d + INTERVAL 1 DAY",
	} {
		f := &wireFake{}
		c := &Conn{Conn: f}
		if err := c.Exec(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if len(f.execs) != 1 || f.execs[0] != q {
			t.Fatalf("%s: sent %q", q, f.execs)
		}
		if f.readsOf("system.replicas") != 1 {
			t.Fatalf("%s: the replication log was not read (reads %q)", q, f.reads)
		}
		if f.settings[0]["alter_sync"] != 0 {
			t.Fatalf("%s: alter_sync was not sent as 0: %v", q, f.settings[0])
		}
	}
}

// An ON CLUSTER statement is sent with a bound for the wait on the other hosts that never exceeds the caller's deadline (the server's default is 180 s, a profile can make it infinite).
func TestExecBoundsTheClusterWaitOfOnClusterStatements(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, q := range []string{
		"CREATE TABLE IF NOT EXISTS t ON CLUSTER qubesight (a UInt8) ENGINE = MergeTree ORDER BY a",
		"ALTER TABLE t ON CLUSTER qubesight DROP PARTITION ID '1'",
		"DROP TABLE IF EXISTS t ON CLUSTER qubesight SYNC",
	} {
		f := &wireFake{}
		if err := (&Conn{Conn: f}).Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		n, _ := f.settings[0]["distributed_ddl_task_timeout"].(int)
		if n < 29 || n > 30 {
			t.Fatalf("%s: distributed_ddl_task_timeout = %v for a 30 s deadline", q, f.settings[0])
		}
	}
	// a caller's own value is kept; a statement without ON CLUSTER gets none
	f := &wireFake{}
	own := WithSettings(context.Background(), clickhouse.Settings{"distributed_ddl_task_timeout": 5})
	if err := (&Conn{Conn: f}).Exec(own, "CREATE TABLE IF NOT EXISTS t ON CLUSTER c (a UInt8) ENGINE = MergeTree ORDER BY a"); err != nil || f.settings[0]["distributed_ddl_task_timeout"] != 5 {
		t.Fatalf("own value: %v %v", err, f.settings)
	}
	g := &wireFake{}
	if err := (&Conn{Conn: g}).Exec(ctx, "CREATE TABLE IF NOT EXISTS t (a UInt8) ENGINE = MergeTree ORDER BY a"); err != nil || g.settings[0]["distributed_ddl_task_timeout"] != nil {
		t.Fatalf("plain create: %v %v", err, g.settings)
	}
	h := &wireFake{}
	if err := (&Conn{Conn: h}).Exec(ctx, "INSERT INTO t SELECT 'ON CLUSTER'"); err != nil || h.settings[0]["distributed_ddl_task_timeout"] != nil {
		t.Fatalf("insert: %v %v", err, h.settings)
	}
}

// Everything else is sent as before and nothing is read from the replication log.
func TestExecLeavesOtherStatementsAlone(t *testing.T) {
	f := &wireFake{}
	c := &Conn{Conn: f}
	for _, q := range []string{"INSERT INTO t SELECT 1", "ALTER TABLE t ATTACH PARTITION ID 'p'", "ALTER TABLE t DROP DETACHED PARTITION ID 'p'"} {
		if err := c.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.execs) != 3 || len(f.reads) != 0 {
		t.Fatalf("execs %q reads %q", f.execs, f.reads)
	}
}
