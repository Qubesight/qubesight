// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"log"
	"sync/atomic"
	"time"

	"github.com/qubesight/control-plane/internal/restoremode"
)

// Disaster restore (restore mode): while the control plane brings the ClickHouse data back, events are not written. Like the disk
// guard's pause, flushBatch returns ErrStoragePaused: the batch stays in memory, Kafka/Event Hub/Kinesis offsets are not advanced
// and reading stops once the buffer is full. The events wait at the source and are written when the restore is done - nothing is
// lost, and the restore never empties a table that already holds live rows.

var restoreHoldFlag atomic.Bool
var maintHoldFlag atomic.Bool

// RestoreHold reports whether a disaster restore holds ingest.
func RestoreHold() bool { return restoreHoldFlag.Load() }

// StartRestoreGateWatcher reads the restore mode from PostgreSQL now and every 5 seconds.
func StartRestoreGateWatcher(ctx context.Context) {
	refreshRestoreGate(ctx)
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				refreshRestoreGate(ctx)
			}
		}
	}()
}

func refreshRestoreGate(ctx context.Context) {
	db := ConfigDB()
	if db == nil {
		return
	}
	qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	st, err := restoremode.ReadStatus(qctx, db)
	if err != nil {
		return // keep the last known state
	}
	on := restoremode.HoldsWrites(st)
	// An infrastructure update holds ingest on the nodes it names (lease; restoremode.Maintenance): same effect, same guarantee.
	maint := false
	if !on {
		if m, merr := restoremode.ReadMaintenance(qctx, db); merr == nil {
			maint = m.Holds(restoremode.OwnNodeName(), time.Now())
		} else {
			return // keep the last known state
		}
	}
	if maintHoldFlag.Swap(maint) != maint {
		if maint {
			log.Printf("[infra-update] infrastructure update on this node: events wait at the source (Kafka offsets not committed), nothing is lost")
		} else {
			log.Printf("[infra-update] infrastructure update finished on this node: writing events again")
		}
	}
	on = on || maint
	if restoreHoldFlag.Swap(on) != on && !maint {
		if on {
			log.Printf("[restore-mode] disaster restore running: events wait at the source (Kafka offsets not committed), nothing is lost")
		} else {
			log.Printf("[restore-mode] disaster restore finished: writing events again")
		}
	}
}

var restorePausedLogAt atomic.Int64

func restorePauseFlush(ctx context.Context) error {
	if last := restorePausedLogAt.Load(); time.Since(time.Unix(0, last)) > time.Minute {
		restorePausedLogAt.Store(time.Now().UnixNano())
		log.Printf("[restore-mode] events are held until the disaster restore is done")
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
	}
	return ErrStoragePaused
}
