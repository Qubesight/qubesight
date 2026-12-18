// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql/driver"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

func TestClusterTryLock_OnlyOneInstanceRunsTheLoop(t *testing.T) {
	db := testutil.Postgres(t)
	ctx := context.Background()
	const key int64 = 0x5153544553540001

	releaseA, ok, err := clusterTryLock(ctx, db, key)
	if err != nil || !ok {
		t.Fatalf("first instance must get the lock: ok=%v err=%v", ok, err)
	}
	// a second instance (another connection of the same database) must be refused while A holds it
	if _, ok, err := clusterTryLock(ctx, db, key); err != nil || ok {
		t.Fatalf("second instance must be refused: ok=%v err=%v", ok, err)
	}
	releaseA()
	releaseB, ok, err := clusterTryLock(ctx, db, key)
	if err != nil || !ok {
		t.Fatalf("lock must be free after release: ok=%v err=%v", ok, err)
	}
	releaseB()
	// different keys do not interfere
	r1, ok1, _ := clusterTryLock(ctx, db, key)
	r2, ok2, _ := clusterTryLock(ctx, db, key+1)
	if !ok1 || !ok2 {
		t.Fatalf("independent keys must both lock: %v %v", ok1, ok2)
	}
	r1()
	r2()
}

func TestClusterTryLock_NilDatabaseIsSingleInstanceMode(t *testing.T) {
	release, ok, err := clusterTryLock(context.Background(), nil, lockAlertEngine)
	if err != nil || !ok {
		t.Fatalf("without PostgreSQL the work runs unconditionally: ok=%v err=%v", ok, err)
	}
	release()
}

// A control plane that dies while holding the lock must not strand it: PostgreSQL drops session locks with the
// connection, so the next instance takes over within one tick.
func TestClusterTryLock_ReleasedWhenTheHolderConnectionDies(t *testing.T) {
	db := testutil.Postgres(t)
	ctx := context.Background()
	const key int64 = 0x5153544553540002
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&got); err != nil || !got {
		t.Fatalf("setup: %v %v", got, err)
	}
	if _, ok, _ := clusterTryLock(ctx, db, key); ok {
		t.Fatal("the lock is held by the other connection")
	}
	_ = conn.Raw(func(any) error { return driver.ErrBadConn }) // kill the holder's session like a crashed process
	_ = conn.Close()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if release, ok, _ := clusterTryLock(ctx, db, key); ok {
			release()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the lock stayed stranded after its holder disappeared")
}
