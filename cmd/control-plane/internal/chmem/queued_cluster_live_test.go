// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chmem

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/qubesight/control-plane/internal/chmut"
)

// Live (lab) test: an ON CLUSTER statement that the other hosts do not answer in time (the initiator's distributed_ddl_task_timeout) ends as a *chmut.PendingError, not as the raw
// server error 159 (TIMEOUT_EXCEEDED); the entry stays in the distributed DDL queue and runs on. Needs a cluster whose hosts run the DDL worker (QUBESIGHT_TEST_CH_ON_CLUSTER = its
// name, QUBESIGHT_TEST_CLICKHOUSE_ADDR = a host of it, Keeper). The "other host" is made slow by an OPTIMIZE ... FINAL ON CLUSTER with alter_sync = 2 that waits for a replica whose queue is stopped:
// the DDL worker of the host handles one entry at a time, so the next ALTER ... ON CLUSTER waits behind it (SYSTEM SYNC REPLICA has no ON CLUSTER form). NOT RUN ON THE MAC.
func TestLiveOnClusterDDLTimeoutIsPending(t *testing.T) {
	cluster := os.Getenv("QUBESIGHT_TEST_CH_ON_CLUSTER")
	if cluster == "" {
		t.Skip("QUBESIGHT_TEST_CH_ON_CLUSTER yok")
	}
	raw := liveConn(t)
	w := Wrap(raw)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	must := func(q string) {
		t.Helper()
		if err := raw.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	suffix := time.Now().UnixNano() % 1_000_000_000_000
	a, b := fmt.Sprintf("qs_chmem_oc_a_%d", suffix), fmt.Sprintf("qs_chmem_oc_b_%d", suffix)
	path := "/clickhouse/tables/qs_chmem_oc/" + a
	must(fmt.Sprintf("CREATE TABLE %s (d Date, k UInt64) ENGINE = ReplicatedMergeTree('%s', 'ra') PARTITION BY toYYYYMM(d) ORDER BY k", a, path))
	must(fmt.Sprintf("CREATE TABLE %s (d Date, k UInt64) ENGINE = ReplicatedMergeTree('%s', 'rb') PARTITION BY toYYYYMM(d) ORDER BY k", b, path))
	t.Cleanup(func() {
		c2, cancel2 := context.WithTimeout(context.Background(), time.Minute)
		defer cancel2()
		_ = raw.Exec(c2, "SYSTEM START REPLICATION QUEUES "+b)
		_ = raw.Exec(c2, "DROP TABLE IF EXISTS "+b+" SYNC")
		_ = raw.Exec(c2, "DROP TABLE IF EXISTS "+a+" SYNC")
	})
	// the second replica cannot run its queue: a SYNC REPLICA of it waits (up to receive_timeout) for entries that are not executed
	must("SYSTEM STOP REPLICATION QUEUES " + b)
	must(fmt.Sprintf("INSERT INTO %s SELECT toDate('2026-01-15'), number FROM numbers(5)", a))
	must(fmt.Sprintf("INSERT INTO %s SELECT toDate('2026-01-16'), number + 10 FROM numbers(5)", a))
	// the blocker: an ON CLUSTER entry that occupies the DDL worker of the host. It is sent from a goroutine with a long timeout of its own and ends when the table is dropped.
	go func() {
		bctx := clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"distributed_ddl_task_timeout": 1, "alter_sync": 2}))
		_ = raw.Exec(bctx, fmt.Sprintf("OPTIMIZE TABLE %s ON CLUSTER %s FINAL", a, cluster))
	}()
	time.Sleep(2 * time.Second)

	// without the wrapper: the raw server answer is code 159
	rctx := clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"distributed_ddl_task_timeout": 2, "alter_sync": 0}))
	rawErr := raw.Exec(rctx, fmt.Sprintf("ALTER TABLE %s ON CLUSTER %s ADD COLUMN IF NOT EXISTS x1 String DEFAULT ''", a, cluster))
	var ex *clickhouse.Exception
	if !errors.As(rawErr, &ex) || ex.Code != 159 {
		t.Fatalf("the raw statement should time out with code 159 (the worker is busy): %v", rawErr)
	}

	// through the wrapper with a short caller deadline: pending, not 159
	cctx, ccancel := context.WithTimeout(ctx, 3*time.Second)
	defer ccancel()
	err := w.Exec(cctx, fmt.Sprintf("ALTER TABLE %s ON CLUSTER %s ADD COLUMN IF NOT EXISTS x2 String DEFAULT ''", a, cluster))
	var pe *chmut.PendingError
	if !errors.As(err, &pe) {
		t.Fatalf("an ON CLUSTER statement that timed out must be a pending error: %v", err)
	}
	t.Logf("pending as expected: %v", err)
}
