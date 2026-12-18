// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"

	"encoding/json"
	"errors"
	"sort"
)

// 2.0.140 nodefix (item 6): the install record (install_profile) also carries the server's manually/measurement-tuned resource limits and data settings
// ("tuning"). A server rejoining the cluster comes from a fresh installation, so its .env had been written with defaults derived from the server (ClickHouse
// cores/memory, cold storage mode); joining now writes back the values in the cluster's record and says in the detail what changed.

// tuningKeys are the .env keys that may enter the record and the value forms (contains no secrets; the values can be safely written to .env).
var tuningKeys = map[string]*regexp.Regexp{
	"CLICKHOUSE_CPUS":            regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,2})?$`),
	"CLICKHOUSE_MEMORY":          regexp.MustCompile(`^[0-9]{1,5}[MGmg]$`),
	"WORKER_CPUS":                regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,2})?$`),
	"WORKER_MEMORY":              regexp.MustCompile(`^[0-9]{1,5}[MGmg]$`),
	"VECTOR_CPUS":                regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,2})?$`),
	"VECTOR_MEMORY":              regexp.MustCompile(`^[0-9]{1,5}[MGmg]$`),
	"CONTROL_PLANE_CPUS":         regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,2})?$`),
	"CONTROL_PLANE_MEMORY":       regexp.MustCompile(`^[0-9]{1,5}[MGmg]$`),
	"REDPANDA_SMP":               regexp.MustCompile(`^[0-9]{1,2}$`),
	"REDPANDA_MEMORY":            regexp.MustCompile(`^[0-9]{1,5}[MGmg]$`),
	"QUBESIGHT_COLD_MODE":        regexp.MustCompile(`^(local|vault|external|off)$`),
	"QUBESIGHT_HOT_MODE":         regexp.MustCompile(`^(days|disk)$`),
	"QUBESIGHT_HOT_DAYS":         regexp.MustCompile(`^[0-9]{1,4}$`),
	"QUBESIGHT_HOT_DISK_PERCENT": regexp.MustCompile(`^[0-9]{2}$`),
	"QUBESIGHT_COLD_YEARS":       regexp.MustCompile(`^[0-9]{1,2}$`),
}

// validateTuning checks the "tuning" field in the record (an unknown key or a malformed value is rejected).
func (p *InstallProfile) validateTuning() error {
	for k, v := range p.Tuning {
		re, ok := tuningKeys[k]
		if !ok {
			return fmt.Errorf("tuning anahtarı desteklenmiyor: %q", k)
		}
		if !re.MatchString(v) {
			return fmt.Errorf("tuning.%s geçersiz: %q", k, v)
		}
	}
	return nil
}

// nodefixSettingRaw reads the JSON value of a record from system_settings (sql.ErrNoRows if there is no record).
func nodefixSettingRaw(ctx context.Context, db *sql.DB, key string) ([]byte, error) {
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, key).Scan(&raw)
	return raw, err
}

// TuningKeyNames: the .env keys a profile's "tuning" may carry (the updater reads exactly these from .env: internal/updater/install_tuning.go).
func TuningKeyNames() []string {
	out := make([]string, 0, len(tuningKeys))
	for k := range tuningKeys {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// fillMissingTuning: 2.0.140 (lead decision): a profile written before 2.0.140 has no "tuning" until the next install.sh run, so the updater
// records the node's current tuned limits when it starts. Only a profile WITHOUT tuning is filled (install.sh stays the owner of the value).
// The entry is the one whose address or public host is host; with no match, a single-entry record (single server) is this server's.
func fillMissingTuning(list []InstallProfile, host string, tuning map[string]string) bool {
	if len(tuning) == 0 {
		return false
	}
	idx := -1
	for i := range list {
		if host != "" && (list[i].Address == host || list[i].PublicHost == host) {
			idx = i
			break
		}
	}
	if idx < 0 && len(list) == 1 {
		idx = 0
	}
	if idx < 0 || len(list[idx].Tuning) > 0 {
		return false
	}
	list[idx].Tuning = make(map[string]string, len(tuning))
	for k, v := range tuning {
		list[idx].Tuning[k] = v
	}
	return true
}

// RecordInstallTuning writes tuning into this server's install profile entry when that entry has none (control-plane -record-install-tuning,
// called by the updater at start). The other entries are kept as stored (also ones that would not pass validation). recorded=false: nothing to do (no record yet,
// no matching entry, or the entry already has tuning).
func RecordInstallTuning(ctx context.Context, db *sql.DB, host string, tuning map[string]string) (bool, error) {
	if db == nil {
		return false, errNoDB
	}
	if err := (&InstallProfile{Tuning: tuning}).validateTuning(); err != nil {
		return false, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck // Commit'ten sonra etkisizdir
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1 FOR UPDATE`, settingInstallProfile).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	var set installProfileSet
	if err := json.Unmarshal(raw, &set); err != nil {
		return false, fmt.Errorf("install profile record unreadable: %w", err)
	}
	if !fillMissingTuning(set.Servers, host, tuning) {
		return false, nil
	}
	b, err := json.Marshal(set)
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE system_settings SET value = $2::jsonb, updated_at = NOW() WHERE key = $1`, settingInstallProfile, string(b)); err != nil {
		return false, err
	}
	return true, tx.Commit()
}
