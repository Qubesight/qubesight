// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// The worker runs the jobs: while the heartbeat is fresh the control-plane steps back, if there has been no beat for 3 minutes (the worker stopped or is an old version) it takes over.
// While a Guardium restore job is running the daily merge waits.
func TestColdTierRunnerHandoverAndRestoreAwareness(t *testing.T) {
	pg := testutil.Postgres(t)
	gm := NewGuardiumManager(nil)
	gm.SetDB(pg)
	ctx := context.Background()
	now := time.Now().UTC()

	w := NewColdTierService(&Assurance{GM: gm})
	w.runner, w.now = runnerWorker, func() time.Time { return now }
	cp := NewColdTierService(&Assurance{GM: gm})
	cp.now = func() time.Time { return now }

	if cp.workerActive(ctx) {
		t.Fatal("kalp atışı yokken işler control-plane'de olmalı")
	}
	w.beat(ctx)
	if !cp.workerActive(ctx) {
		t.Fatal("taze kalp atışında control-plane geri çekilmeli")
	}
	if b, ok := cp.runnerBeat(ctx); !ok || b.Host == "" {
		t.Fatalf("kalp atışı kaydı: %+v %v", b, ok)
	}
	cp.now = func() time.Time { return now.Add(coldRunnerFresh + time.Minute) }
	if cp.workerActive(ctx) {
		t.Fatal("kalp atışı eskiyince control-plane devralmalı")
	}

	if cp.restoreRunning(ctx) {
		t.Fatal("restore yokken birleştirme beklememeli")
	}
	if _, err := pg.ExecContext(ctx, `INSERT INTO background_jobs (id, type, owner_id, status, stage, current_item, items_done, items_total, events_processed, checkpoint, lease_expires_at, error_message, metadata, created_at, updated_at)
		VALUES ('r1', 'restore', 'w1', 'running', '', '', 0, 0, 0, 0, NOW() + interval '5 minutes', '', '{}'::jsonb, NOW(), NOW())`); err != nil {
		t.Fatal(err)
	}
	if !cp.restoreRunning(ctx) {
		t.Fatal("süren restore varken birleştirme beklemeli")
	}
	if _, err := pg.ExecContext(ctx, `UPDATE background_jobs SET lease_expires_at = NOW() - interval '1 minute' WHERE id = 'r1'`); err != nil {
		t.Fatal(err)
	}
	if cp.restoreRunning(ctx) {
		t.Fatal("kirası dolmuş (çökmüş) restore birleştirmeyi tutmamalı")
	}
}

// The node name is shown on the screen: the container id that old workers wrote into the node field does not count as a node name, it is moved to the host name;
// if there is no node name (and no cluster definition either) it returns empty and the screen says "this server".
func TestColdTierRunnerNodeName(t *testing.T) {
	cases := []struct {
		in         coldRunnerBeat
		node, host string
	}{
		{coldRunnerBeat{Node: "lab10", Host: "2a58cde17f1e"}, "lab10", "2a58cde17f1e"},
		{coldRunnerBeat{Node: "2a58cde17f1e"}, "", "2a58cde17f1e"},                       // old version: the identity is in the node field
		{coldRunnerBeat{Node: "2a58cde17f1e", Host: "2a58cde17f1e"}, "", "2a58cde17f1e"}, // the same value in two fields
		{coldRunnerBeat{Host: "2a58cde17f1e"}, "", "2a58cde17f1e"},                       // new version, no node name given
		{coldRunnerBeat{Node: "node-2", Host: "abc"}, "node-2", "abc"},
	}
	for _, c := range cases {
		node, host, inferred := resolveRunnerNode(c.in, func() string { return "" })
		if node != c.node || host != c.host || inferred {
			t.Errorf("%+v → node=%q host=%q inferred=%v; beklenen node=%q host=%q", c.in, node, host, inferred, c.node, c.host)
		}
	}
	// A worker without a name in a cluster is the first node's container: the name is derived from the cluster definition.
	if node, host, inferred := resolveRunnerNode(coldRunnerBeat{Host: "2a58cde17f1e"}, func() string { return "lab10" }); node != "lab10" || host != "2a58cde17f1e" || !inferred {
		t.Errorf("kaynak düğüm çıkarımı: node=%q host=%q inferred=%v", node, host, inferred)
	}
}
