// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// Small general settings (system_settings): read by both the control-plane and the worker. All settings are in PostgreSQL.

// SettingFilebeatEnabled is the Filebeat collection switch (JSON bool; on if there is no record).
const SettingFilebeatEnabled = "filebeat_enabled"

// FilebeatEnabled reads the Filebeat switch; returns true if there is no record.
func FilebeatEnabled(ctx context.Context, db *sql.DB) (bool, error) {
	if db == nil {
		return true, errors.New("ayar veritabanı yok")
	}
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, SettingFilebeatEnabled).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return true, err
	}
	var on bool
	if err := json.Unmarshal(raw, &on); err != nil {
		return true, err
	}
	return on, nil
}

// SetFilebeatEnabled writes the Filebeat switch.
func SetFilebeatEnabled(ctx context.Context, db *sql.DB, on bool) error {
	if db == nil {
		return errors.New("ayar veritabanı yok")
	}
	b, _ := json.Marshal(on)
	_, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, SettingFilebeatEnabled, string(b))
	return err
}
