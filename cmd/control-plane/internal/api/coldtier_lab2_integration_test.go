// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/chmem"
)

// Lab round 1 finding F8, integration form (real ClickHouse + WORM MinIO, 2.0.140 lab round 2): while the configured store's gate is closed (the move window
// answers "moving") the node probe of the CANDIDATE store must still run its ClickHouse insert/select. A control statement through the same connection is refused.
func TestClickHouseProbePassesWhileTheConfiguredStoreGateIsClosed(t *testing.T) {
	e := newColdEnv(t, time.Now())
	wrapped := chmem.Wrap(e.gm.Repo.Conn)
	e.gm.Repo.Conn = wrapped
	conn := wrapped.(*chmem.Conn)
	conn.SetArchiveGate(func(context.Context) error { return chmem.ErrArchiveUnreachable })
	var n uint64
	err := conn.QueryRow(e.ctx, "SELECT count() FROM "+s3FuncFor(e.st, "probes/v1/none.parquet", "x UInt8")).Scan(&n)
	if !errors.Is(err, chmem.ErrArchiveUnreachable) {
		t.Fatalf("control: a normal archive statement must be refused by the closed gate, got %v", err)
	}
	if err := e.s.clickHouseProbe(e.ctx, e.st); err != nil {
		t.Fatalf("the candidate probe must not be stopped by the configured store's gate: %v", err)
	}
}

// -cold-drop-plan (lab round 2): the plan form of the last pre-drop check allows a verified month while the store is up and refuses it, with the
// bilingual reason, while the store is unreachable; it never drops anything.
func TestColdDropPlanAllowedWhenUpRefusedWhenDown(t *testing.T) {
	e, _, part := coldArchivedMonth(t) // the helper drops the month (verified, archived): the plan reads the same state
	if ok, why := e.s.DropPlan(e.ctx, part); !ok {
		t.Fatalf("store up: the plan must allow the month: %s", why)
	}
	down := e.cfg
	down.Endpoint, down.Secure = closedPortEndpoint(t), false
	if err := e.s.save(e.ctx, down, false); err != nil {
		t.Fatal(err)
	}
	e.s.reach = reachGate{}
	ok, why := e.s.DropPlan(e.ctx, part)
	if ok || !strings.Contains(why, "arşive şu an ulaşılamıyor") {
		t.Fatalf("store down: the plan must refuse with the reason, got ok=%v %q", ok, why)
	}
}
