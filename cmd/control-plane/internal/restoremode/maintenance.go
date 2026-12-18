// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package restoremode

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"
)

// MaintenanceKey is the system_settings row of an infrastructure update ("Update infrastructure", internal/infraupg): while the lease is valid, the
// named nodes do not write to ClickHouse and the background jobs of those nodes wait, exactly as in restore mode. Events wait at the source
// (the worker's flush returns ErrStoragePaused, offsets are not committed: internal/worker/restore_gate.go), so nothing is lost.
const MaintenanceKey = "infra_maintenance"

// DefaultMaintenanceLease is how long a hold stays valid without being renewed. The running action renews it; a crashed action therefore cannot
// leave ingest held for longer than this.
const DefaultMaintenanceLease = 10 * time.Minute

// Maintenance is the value of the row.
type Maintenance struct {
	Active  bool      `json:"active"`
	Service string    `json:"service"`
	Nodes   []string  `json:"nodes,omitempty"` // empty = every node; "" in the list stands for a first-installation node whose containers have no QUBESIGHT_NODE_NAME
	Until   time.Time `json:"until"`
	By      string    `json:"by,omitempty"`
	Since   time.Time `json:"since"`
}

// Holds reports whether the hold applies to a node (the node's own name, "" when the container has none) at a moment.
func (m Maintenance) Holds(node string, now time.Time) bool {
	if !m.Active || !now.Before(m.Until) {
		return false
	}
	if len(m.Nodes) == 0 {
		return true
	}
	for _, n := range m.Nodes {
		if n == node {
			return true
		}
	}
	return false
}

// OwnNodeName is the node name of this process ("" on a single node or a first-installation node).
func OwnNodeName() string { return strings.TrimSpace(os.Getenv("QUBESIGHT_NODE_NAME")) }

// ReadMaintenance returns the hold record (the zero value when there is none).
func ReadMaintenance(ctx context.Context, db *sql.DB) (Maintenance, error) {
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, MaintenanceKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return Maintenance{}, nil
	}
	if err != nil {
		return Maintenance{}, err
	}
	var m Maintenance
	if err := json.Unmarshal(raw, &m); err != nil {
		return Maintenance{}, nil // an unreadable record holds nothing
	}
	return m, nil
}

// WriteMaintenance sets or renews the hold (lease until now+lease; the first write sets Since).
func WriteMaintenance(ctx context.Context, db *sql.DB, m Maintenance, now time.Time, lease time.Duration) error {
	if lease <= 0 {
		lease = DefaultMaintenanceLease
	}
	m.Active = true
	if m.Since.IsZero() {
		m.Since = now.UTC()
	}
	m.Until = now.UTC().Add(lease)
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, MaintenanceKey, string(b))
	Invalidate()
	return err
}

// ClearMaintenance removes the hold.
func ClearMaintenance(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `DELETE FROM system_settings WHERE key = $1`, MaintenanceKey)
	Invalidate()
	return err
}
