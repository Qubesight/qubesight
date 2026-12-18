// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/db"
)

// defaultDisplayTimeZone is the display time zone used when the setting has never been saved: the time zone the install chose (the container's TZ; install.sh
// and the wizard write it to .env). Until 2.0.108 it was a fixed Europe/Istanbul: even on a server installed with UTC in us-east-1 the answer and report times
// were shown in Istanbul time (2.0.107 cloud test).
var defaultDisplayTimeZone = hostDisplayTimeZone()

var supportedDisplayTimeZones = map[string]bool{
	"Europe/Istanbul": true, "UTC": true, "Europe/London": true, "Europe/Berlin": true,
	"America/New_York": true, "America/Chicago": true, "America/Los_Angeles": true,
	"Asia/Dubai": true, "Asia/Singapore": true, "Asia/Tokyo": true,
}

// hostDisplayTimeZone is the IANA time zone of the server (the install); UTC if the name cannot be loaded or is in a form that cannot be embedded in SQL.
func hostDisplayTimeZone() string {
	name := systemTimeZoneName()
	if !displayZoneNameRe.MatchString(name) || name == "Local" {
		return "UTC"
	}
	if _, err := time.LoadLocation(name); err != nil {
		return "UTC"
	}
	return name
}

// displayZoneNameRe is the name form db.SetDisplayZone accepts (the name is embedded in the query text).
var displayZoneNameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+\-/]{0,63}$`)

func init() {
	// Even if the install's time zone is not in the list (e.g. America/Denver) it can be selected and is the default.
	supportedDisplayTimeZones[defaultDisplayTimeZone] = true
	db.SetDisplayZone(defaultDisplayTimeZone)
}

// errNoConfigDB: the PostgreSQL settings database is not connected.
var errNoConfigDB = errL("ayar veritabanı (PostgreSQL) bağlı değil", "the settings database (PostgreSQL) is not connected")

// settingDisplayTimeZone is the display time zone (a PostgreSQL global setting; the control-plane and the worker read the same value).
const settingDisplayTimeZone = "display_time_zone"

// displayTimeZone is the time zone on the Settings screen (the default if there is no record).
func (gm *GuardiumManager) displayTimeZone(ctx context.Context) (string, error) {
	pg := gm.getDB()
	if pg == nil {
		return "", errNoConfigDB
	}
	var raw []byte
	err := pg.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingDisplayTimeZone).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultDisplayTimeZone, nil
	}
	if err != nil {
		return "", err
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || value == "" {
		return defaultDisplayTimeZone, nil
	}
	return value, nil
}

// refreshDisplayZone applies the time zone in Settings to the report time display. If the setting
// cannot be read the current value is kept.
func (gm *GuardiumManager) refreshDisplayZone(ctx context.Context) {
	zone, err := gm.displayTimeZone(ctx)
	if err == nil && supportedDisplayTimeZones[zone] {
		db.SetDisplayZone(zone)
	}
}

func (gm *GuardiumManager) bufferUsageLocation(ctx context.Context) (*time.Location, error) {
	zone, err := gm.displayTimeZone(ctx)
	if err != nil {
		return nil, err
	}
	return time.LoadLocation(zone)
}

func (gm *GuardiumManager) DisplayTimeZoneHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		zone, err := gm.displayTimeZone(r.Context())
		if err != nil {
			writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("Saat dilimi okunamadı", "Time zone could not be read"))
			return
		}
		// default_time_zone: the install's time zone (what applies when the setting has not been saved); the UI shows it as an option even if it is not in the list.
		_ = json.NewEncoder(w).Encode(map[string]string{"time_zone": zone, "default_time_zone": defaultDisplayTimeZone})
	case http.MethodPost:
		_, role := getActorAndRole(r)
		if !strings.EqualFold(role, "admin") {
			writeJSONErrorLoc(w, http.StatusForbidden, L("Saat dilimini değiştirmek için yönetici yetkisi gerekli", "Administrator permission is required to change the time zone"))
			return
		}
		var body struct {
			TimeZone string `json:"time_zone"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil || !supportedDisplayTimeZones[body.TimeZone] {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("Geçersiz saat dilimi", "Invalid time zone"))
			return
		}
		pg := gm.getDB()
		if pg == nil {
			writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("Saat dilimi kaydedilemedi", "Time zone could not be saved"))
			return
		}
		b, _ := json.Marshal(body.TimeZone)
		if _, err := pg.ExecContext(r.Context(), `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingDisplayTimeZone, string(b)); err != nil {
			writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("Saat dilimi kaydedilemedi", "Time zone could not be saved"))
			return
		}
		db.SetDisplayZone(body.TimeZone)
		_ = json.NewEncoder(w).Encode(map[string]string{"time_zone": body.TimeZone})
	default:
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET veya POST gerekli", "GET or POST required"))
	}
}
