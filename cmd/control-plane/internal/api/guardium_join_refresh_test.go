// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"
	"time"
)

// A mapping learned by another node arrives only in the *_lookup table through replication (not in this node's Join cache). In cluster mode the
// cache is refreshed incrementally on the next use; on a single server the behavior does not change.
func TestJoinCachesPickUpMappingsReplicatedFromAnotherNode(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	if err := gm.ensureGuardiumObjectLookup(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.ensureGuardiumSentenceLookup(ctx); err != nil {
		t.Fatal(err)
	}
	// Rows coming "from the other node".
	if err := conn.Exec(ctx, `INSERT INTO guardium_object_lookup (device, construct_id, object_names, object_types, table_names, updated_at)
		VALUES ('g1', 'c42', ['HR.SALARY'], ['TABLE'], ['SALARY'], now64(3))`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `INSERT INTO guardium_sentence_lookup (device, construct_id, verb, depth, updated_at) VALUES ('g1', 'c42', 'SELECT', 0, now64(3))`); err != nil {
		t.Fatal(err)
	}
	lookup := func() (obj []string, verb, global string) {
		if err := conn.QueryRow(ctx, `SELECT joinGet('guardium_object_join', 'object_names', 'g1', 'c42'), joinGet('guardium_sentence_join', 'verb', 'g1', 'c42'),
			joinGet('guardium_sentence_global_join', 'verb', 'c42')`).Scan(&obj, &verb, &global); err != nil {
			t.Fatal(err)
		}
		return
	}
	age := func() {
		gm.objectJoinRefreshedAt = time.Now().Add(-3 * time.Minute)
		gm.sentenceJoinRefreshedAt = time.Now().Add(-3 * time.Minute)
	}

	// Single server: no refresh (the cache is updated with its own node's fold).
	t.Setenv("QUBESIGHT_CLUSTER", "")
	t.Setenv("QUBESIGHT_CH_REPLICATED", "")
	age()
	_ = gm.ensureGuardiumObjectLookup(ctx)
	_ = gm.ensureGuardiumSentenceLookup(ctx)
	if obj, verb, _ := lookup(); len(obj) != 0 || verb != "" {
		t.Fatalf("tek sunucuda yenileme olmamalı: %v %q", obj, verb)
	}

	// Cluster: does not refresh before the time is up; refreshes when it is.
	t.Setenv("QUBESIGHT_CLUSTER", "1")
	gm.objectJoinRefreshedAt, gm.sentenceJoinRefreshedAt = time.Now(), time.Now()
	_ = gm.ensureGuardiumObjectLookup(ctx)
	if obj, _, _ := lookup(); len(obj) != 0 {
		t.Fatalf("aralık dolmadan yenilenmemeli: %v", obj)
	}
	age()
	_ = gm.ensureGuardiumObjectLookup(ctx)
	_ = gm.ensureGuardiumSentenceLookup(ctx)
	obj, verb, global := lookup()
	if len(obj) != 1 || obj[0] != "HR.SALARY" || verb != "SELECT" || global != "SELECT" {
		t.Fatalf("yenileme sonrası: %v %q %q", obj, verb, global)
	}
	if time.Since(gm.objectJoinRefreshedAt) > time.Minute {
		t.Fatal("yenileme zamanı ilerlemeli")
	}

	// A newer value replaces the older one.
	if err := conn.Exec(ctx, `INSERT INTO guardium_object_lookup (device, construct_id, object_names, object_types, table_names, updated_at)
		VALUES ('g1', 'c42', ['HR.SALARY2'], ['TABLE'], ['SALARY2'], now64(3) + 1)`); err != nil {
		t.Fatal(err)
	}
	age()
	_ = gm.ensureGuardiumObjectLookup(ctx)
	if obj, _, _ := lookup(); len(obj) != 1 || obj[0] != "HR.SALARY2" {
		t.Fatalf("yeni değer: %v", obj)
	}
}

// During a refresh: if there is no restore row the request does not wait (the mapping is not read); if there is a restore row it waits for the refresh to finish, like the earlier behavior.
func TestJoinRefreshInFlightWaitsOnlyWhenRestoreRowsExist(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	t.Setenv("QUBESIGHT_CLUSTER", "1")
	if err := gm.ensureGuardiumObjectLookup(ctx); err != nil {
		t.Fatal(err)
	}
	inFlight := func() chan struct{} {
		done := make(chan struct{})
		gm.objectLookupMu.Lock()
		gm.objectJoinRefreshing, gm.objectJoinDone = true, done
		gm.objectLookupMu.Unlock()
		return done
	}
	took := func() time.Duration {
		s := time.Now()
		_ = gm.ensureGuardiumObjectLookup(ctx)
		return time.Since(s)
	}
	done := inFlight()
	if d := took(); d > 500*time.Millisecond {
		t.Fatalf("restore satırı yokken bekledi: %v", d)
	}
	close(done)
	if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, source, construct_id) VALUES (generateUUIDv4(), now64(3), now64(3), 'DB_SQL', 'restore:g1', 'c1')`); err != nil {
		t.Fatal(err)
	}
	done = inFlight()
	go func() {
		time.Sleep(700 * time.Millisecond)
		gm.objectLookupMu.Lock()
		gm.objectJoinRefreshing = false
		gm.objectLookupMu.Unlock()
		close(done)
	}()
	if d := took(); d < 600*time.Millisecond {
		t.Fatalf("restore satırı varken yenilemeyi beklemedi: %v", d)
	}
}
