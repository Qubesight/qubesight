// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/humantime"
	"github.com/qubesight/control-plane/internal/lifecycle"
	"github.com/qubesight/control-plane/internal/notify"
)

// The "health_history_import" alert kind reads the state of CloudWatch Logs history imports. It is evaluated in every build (an unlicensed official
// build runs it over what an earlier Enterprise period stored; so does the source build, OSS phase B round 4, row 10).

// cwlHistoryDiskDefault: pause threshold (system_settings 'cloudwatch_history' -> disk_percent, 50-85). It stays below the product's disk protection (90%) and the cold
// tier's hot disk limit (85%).
const cwlHistoryDiskDefault = 70

// cwlHistorySettings: the pause threshold and the product retention period.
func cwlHistorySettings(ctx context.Context, dbx *sql.DB) (int, int) {
	disk, retention := cwlHistoryDiskDefault, 0
	var raw []byte
	if dbx.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = 'cloudwatch_history'`).Scan(&raw) == nil {
		var v struct {
			DiskPercent int `json:"disk_percent"`
		}
		if json.Unmarshal(raw, &v) == nil && v.DiskPercent >= 50 && v.DiskPercent <= 85 {
			disk = v.DiskPercent
		}
	}
	raw = nil
	if dbx.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, lifecycle.SettingKey).Scan(&raw) == nil {
		var c lifecycle.Config
		if json.Unmarshal(raw, &c) == nil && c.RetentionDays > 0 {
			retention = c.RetentionDays
		}
	}
	return disk, retention
}

func msRFC(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

// ---- alert type health_history_import (D6) ----

var (
	cwlHistoryPauseAlarmAfter = 2 * time.Minute
	cwlHistoryErrorAlarmAfter = 10 * time.Minute
)

func evalHealthHistoryImport(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	dbx := e.pg()
	if dbx == nil {
		return stateful(nil), nil
	}
	now := ec.Now
	if now.IsZero() {
		now = time.Now()
	}
	disk, _ := cwlHistorySettings(ctx, dbx)
	ms, err := cwlHistoryMatches(ctx, dbx, now, disk)
	if err != nil {
		return evalResult{}, err
	}
	return stateful(ms), nil
}

// cwlHistoryMatches: imports that have paused for more than 2 minutes because of disk and that have been in an error state for more than 10 minutes (per integration).
func cwlHistoryMatches(ctx context.Context, dbx *sql.DB, now time.Time, threshold int) ([]Match, error) {
	title, titleEN := "CloudWatch geçmiş içe aktarma durdu: disk %70'in üzerinde", "CloudWatch history import stopped: disk above 70%"
	if threshold != cwlHistoryDiskDefault {
		title, titleEN = fmt.Sprintf("CloudWatch geçmiş içe aktarma durdu: disk eşiğin (%%%d) üzerinde", threshold), fmt.Sprintf("CloudWatch history import stopped: disk above %d%%", threshold)
	}
	resume := threshold - 5
	rows, err := dbx.QueryContext(ctx, `SELECT h.integration_id, i.name, h.log_group, h.state, h.cursor_ms, h.pause_percent, h.pause_reason, h.pause_since, h.last_error, h.updated_at
		FROM cloudwatch_logs_history h JOIN cloudwatch_logs_integrations i ON i.id = h.integration_id
		WHERE h.state IN ('paused_disk', 'error') ORDER BY h.integration_id, h.log_group`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type agg struct {
		name    string
		groups  []string
		pct     float64
		reason  string
		cursor  int64
		errText string
	}
	paused, failed := map[string]*agg{}, map[string]*agg{}
	var order []string
	seen := map[string]bool{}
	for rows.Next() {
		var id, name, group, state, reason, lastErr string
		var cursor int64
		var pct float64
		var since sql.NullTime
		var updated time.Time
		if err := rows.Scan(&id, &name, &group, &state, &cursor, &pct, &reason, &since, &lastErr, &updated); err != nil {
			return nil, err
		}
		var m map[string]*agg
		switch {
		case state == "paused_disk" && since.Valid && now.Sub(since.Time) >= cwlHistoryPauseAlarmAfter:
			m = paused
		case state == "error" && now.Sub(updated) >= cwlHistoryErrorAlarmAfter:
			m = failed
		default:
			continue
		}
		a := m[id]
		if a == nil {
			a = &agg{name: name}
			m[id] = a
		}
		a.groups = append(a.groups, group)
		if pct > a.pct {
			a.pct, a.reason = pct, reason
		}
		if cursor > a.cursor {
			a.cursor = cursor
		}
		if a.errText == "" {
			a.errText = lastErr
		}
		if !seen[id] {
			seen[id] = true
			order = append(order, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []Match
	for _, id := range order {
		if a := paused[id]; a != nil {
			back, backEN := "henüz başlamadı", "not started yet"
			if a.cursor > 0 {
				back, backEN = humantime.Both(humantime.Date, time.UnixMilli(a.cursor).UTC())
			}
			why, whyEN := fmt.Sprintf("disk %%%.0f dolu", a.pct), fmt.Sprintf("disk at %.0f%%", a.pct)
			switch a.reason {
			case "guard":
				why, whyEN = "ürünün disk koruması devrede", "the product's disk guard is active"
			case "restore":
				why, whyEN = "felaket geri yüklemesi sürüyor", "a disaster restore is running"
			}
			groups := strings.Join(a.groups, ", ")
			out = append(out, Match{
				Fingerprint: "cwl_history|paused|" + id,
				Title:       title,
				TitleEN:     titleEN,
				Summary: fmt.Sprintf("'%s' entegrasyonunun geçmiş içe aktarması duraklatıldı (%s). Gruplar: %s. Bu güne kadar geriye içe aktarıldı: %s. Diski boşaltın ya da büyütün; disk %%%d altına inince kaldığı yerden kendiliğinden sürer (yeniden okuma ya da tekrar yok). Canlı okuma bundan etkilenmez.",
					a.name, why, groups, back, resume),
				SummaryEN: fmt.Sprintf("The history import of integration '%s' is paused (%s). Groups: %s. Imported back to %s. Free or extend the disk; below %d%% it continues by itself where it stopped (no re-read from the start, no duplicates). Live reading is not affected.",
					a.name, whyEN, groups, backEN, resume),
				Count:    int64(len(a.groups)),
				Evidence: map[string]any{"integration_id": id, "integration": a.name, "log_groups": a.groups, "disk_percent": a.pct, "reason": a.reason, "imported_back_to": msRFC(a.cursor)},
				Fields: []notify.Field{{Name: "Entegrasyon", NameEN: "Integration", Value: a.name}, {Name: "Doluluk", NameEN: "Disk use", Value: fmt.Sprintf("%%%.1f", a.pct), ValueEN: fmt.Sprintf("%.1f%%", a.pct)},
					{Name: "İçe aktarılan", NameEN: "Imported back to", Value: back, ValueEN: backEN}},
			})
		}
		if a := failed[id]; a != nil {
			groups := strings.Join(a.groups, ", ")
			out = append(out, Match{
				Fingerprint: "cwl_history|error|" + id,
				Title:       "CloudWatch geçmiş içe aktarma hata verdi: " + a.name,
				TitleEN:     "CloudWatch history import failed: " + a.name,
				Summary:     fmt.Sprintf("'%s' entegrasyonunun geçmiş içe aktarması okunamayan gruplar yüzünden durdu: %s. Hata: %s. İzinleri (logs:FilterLogEvents) ve grubun hâlâ var olduğunu denetleyin, sonra Sürdür'e basın; kaldığı yerden devam eder.", a.name, groups, a.errText),
				SummaryEN:   fmt.Sprintf("The history import of integration '%s' stopped because these groups cannot be read: %s. Error: %s. Check the permissions (logs:FilterLogEvents) and that the group still exists, then press Resume; it continues where it stopped.", a.name, groups, a.errText),
				Count:       int64(len(a.groups)),
				Evidence:    map[string]any{"integration_id": id, "integration": a.name, "log_groups": a.groups, "error": a.errText},
				Fields:      []notify.Field{{Name: "Entegrasyon", NameEN: "Integration", Value: a.name}, {Name: "Gruplar", NameEN: "Groups", Value: groups}},
			})
		}
	}
	return out, nil
}
