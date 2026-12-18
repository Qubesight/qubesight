// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"log"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/restoremode"
)

var restoreHoldLogged sync.Map // job name -> last log time

// restoreHold reports whether a background job must skip its turn because a disaster restore is bringing the ClickHouse data back
// (restore mode). Each job says so in the log at most once a minute.
func restoreHold(ctx context.Context, db *sql.DB, job string) bool {
	if !restoremode.Active(ctx, db) {
		return false
	}
	now := time.Now()
	if last, ok := restoreHoldLogged.Load(job); !ok || now.Sub(last.(time.Time)) > time.Minute {
		restoreHoldLogged.Store(job, now)
		log.Printf("[restore-mode] %s waits: disaster restore is bringing the data back", job)
	}
	return true
}

var coldWriterHoldLogged sync.Map // job name -> last log time

// coldWriterHold reports whether a process that writes to the locked store must skip its turn because an infrastructure update holds the store's writers
// (restoremode.ColdHold: the durable hold of the local MinIO step, with a lease). Each job says so in the log at most once a minute.
func coldWriterHold(ctx context.Context, db *sql.DB, job string) bool {
	if !restoremode.ColdHoldActive(ctx, db) {
		return false
	}
	now := time.Now()
	if last, ok := coldWriterHoldLogged.Load(job); !ok || now.Sub(last.(time.Time)) > time.Minute {
		coldWriterHoldLogged.Store(job, now)
		log.Printf("[infra-update] %s waits: the locked store is being updated (its writers are held)", job)
	}
	return true
}
