// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package restoremode is the "restore mode" switch of a disaster restore, shared by the control plane and the worker.
//
// After the PostgreSQL backup is restored, the ClickHouse data comes back in the background (a control-plane job). While that job
// runs, nothing may write to ClickHouse or act on half-restored data: ingest is held (events wait in Kafka, offsets are not
// committed), dashboards are not rolled up, alerts are not evaluated, notifications are not sent, the cold tier is not verified and
// scheduled backups/lifecycle actions wait. The switch is the status of one PostgreSQL row (system_settings 'disaster_restore'),
// because ClickHouse itself is what is being rebuilt.
package restoremode

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"
)

// SettingKey is the system_settings row holding the disaster restore job state.
const SettingKey = "disaster_restore"

// Job statuses.
const (
	StatusPending = "pending" // PostgreSQL is restored; the ClickHouse job has not started (or waits for its next attempt)
	StatusRunning = "running"
	StatusDone    = "done"
	StatusFailed  = "failed" // attempts exhausted: the system runs normally, an administrator can retry the failed tables
)

// HoldsWrites reports whether a job in this status keeps the system in restore mode.
func HoldsWrites(status string) bool {
	return status == StatusPending || status == StatusRunning
}

// ReadStatus returns the job status ("" when there is no disaster restore record).
func ReadStatus(ctx context.Context, db *sql.DB) (string, error) {
	var st sql.NullString
	err := db.QueryRowContext(ctx, `SELECT value->>'status' FROM system_settings WHERE key = $1`, SettingKey).Scan(&st)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return st.String, err
}

// Gate caches the restore-mode decision for a short time so that hot paths can ask it on every tick.
type Gate struct {
	TTL time.Duration

	mu     sync.Mutex
	db     *sql.DB
	at     time.Time
	active bool
}

// Active reports whether restore mode is on. When PostgreSQL cannot be read the last known answer is kept.
func (g *Gate) Active(ctx context.Context, db *sql.DB) bool {
	if db == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.db == db && !g.at.IsZero() && time.Since(g.at) < g.TTL {
		return g.active
	}
	if g.db != db {
		g.db, g.active = db, false
	}
	qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	st, err := ReadStatus(qctx, db)
	if err == nil {
		g.active = HoldsWrites(st)
		// An infrastructure update (internal/infraupg) holds the same way for the nodes it names, for as long as its lease is valid.
		if !g.active {
			if m, merr := ReadMaintenance(qctx, db); merr == nil {
				g.active = m.Holds(OwnNodeName(), time.Now())
			}
		}
	}
	g.at = time.Now()
	return g.active
}

// Invalidate forces the next Active call to read PostgreSQL (after this process changed the status).
func (g *Gate) Invalidate() {
	g.mu.Lock()
	g.at = time.Time{}
	g.mu.Unlock()
}

// Default is the process-wide gate.
var Default = &Gate{TTL: 5 * time.Second}

// Active asks the process-wide gate.
func Active(ctx context.Context, db *sql.DB) bool { return Default.Active(ctx, db) }

// Invalidate resets the process-wide gate.
func Invalidate() { Default.Invalidate() }
