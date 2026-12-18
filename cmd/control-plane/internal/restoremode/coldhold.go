// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package restoremode

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// ColdHoldKey is the system_settings row of the durable hold of the cold-store writers. While its lease is valid the cold-tier round, the scheduled
// backup, "back up now" and the SFTP log copy do not start: they are the processes that write to the locked store (docs/plans/INFRA_UPGRADE_MECHANISM.md
// 5.8.1, step 2). It exists because the session lock the job also takes (lockColdTier) dies with its PostgreSQL connection: if the control plane dies in the
// middle of a MinIO swap, the lock is gone while the update service goes on and a round could write into a half-swapped store. The row survives; only its
// lease ends it, so a crashed job cannot hold the writers longer than the lease.
const ColdHoldKey = "cold_tier_hold"

// DefaultColdHoldLease is how long the hold stays valid without being renewed (the job renews it every minute).
const DefaultColdHoldLease = 15 * time.Minute

// ColdHold is the value of the row.
type ColdHold struct {
	Active bool      `json:"active"`
	By     string    `json:"by,omitempty"`
	Reason string    `json:"reason,omitempty"`
	Since  time.Time `json:"since"`
	Until  time.Time `json:"until"`
}

// Holds reports whether the hold applies at a moment.
func (h ColdHold) Holds(now time.Time) bool { return h.Active && now.Before(h.Until) }

// ReadColdHold returns the hold record (the zero value when there is none or it is unreadable: an unreadable record holds nothing).
func ReadColdHold(ctx context.Context, db *sql.DB) (ColdHold, error) {
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, ColdHoldKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ColdHold{}, nil
	}
	if err != nil {
		return ColdHold{}, err
	}
	var h ColdHold
	if json.Unmarshal(raw, &h) != nil {
		return ColdHold{}, nil
	}
	return h, nil
}

// WriteColdHold sets or renews the hold: lease until now+lease; Since is kept when the record already carries one.
func WriteColdHold(ctx context.Context, db *sql.DB, h ColdHold, now time.Time, lease time.Duration) error {
	if lease <= 0 {
		lease = DefaultColdHoldLease
	}
	h.Active = true
	if h.Since.IsZero() {
		h.Since = now.UTC()
	}
	h.Until = now.UTC().Add(lease)
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, ColdHoldKey, string(b))
	return err
}

// ClearColdHold removes the hold.
func ClearColdHold(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `DELETE FROM system_settings WHERE key = $1`, ColdHoldKey)
	return err
}

// ColdHoldActive reports whether a hold is valid now. A database that cannot be read answers false: the hold is an addition to the session lock, and a
// writer that cannot read PostgreSQL cannot take the lock either.
func ColdHoldActive(ctx context.Context, db *sql.DB) bool {
	if db == nil {
		return false
	}
	h, err := ReadColdHold(ctx, db)
	return err == nil && h.Holds(time.Now())
}
