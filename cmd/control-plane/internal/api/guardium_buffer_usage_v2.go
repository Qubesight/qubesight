// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
)

const bufferUsagePageSize = 5000

type guardiumBufferTarget struct {
	Host string
	IP   string
}

// Buff Usage Monitor is an appliance report, so query the CM and every
// managed Guardium unit at its own REST address, not only collectors.
func (gm *GuardiumManager) discoverBufferTargets(ctx context.Context, cmIP, token string) ([]guardiumBufferTarget, error) {
	targets := []guardiumBufferTarget{{Host: cmIP, IP: cmIP}}
	data, status, err := gm.callHealthREST(ctx, cmIP, token, "/restAPI/managed_units?verbose=1", http.MethodGet, nil)
	if err != nil {
		return nil, err
	}
	if status >= http.StatusBadRequest {
		return nil, fmt.Errorf("managed_units HTTP %d: %s", status, healthResponseError(status, data))
	}
	seen := map[string]bool{strings.ToLower(cmIP): true}
	for _, row := range parseManagedUnitRows(data) {
		host := managedUnitString(row, "Unit Host", "Host", "Name")
		ip := managedUnitString(row, "IP", "Unit IP")
		if host == "" {
			host = ip
		}
		if ip == "" {
			ip = host
		}
		if !safeHealthTarget(host) || !safeHealthTarget(ip) {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(ip))
		if seen[key] {
			continue
		}
		seen[key] = true
		targets = append(targets, guardiumBufferTarget{Host: host, IP: ip})
	}
	return targets, nil
}

// The control plane also schedules collection. A shared lease ensures that a
// separately deployed worker and the control plane never query appliances in
// parallel for the same interval.
func (gm *GuardiumManager) StartGuardiumBufferUsageScheduler() {
	if gm == nil || gm.Repo == nil || gm.Repo.Conn == nil {
		return
	}
	ctx := gm.BaseContext()
	go func() {
		ticker := time.NewTicker(bufferUsageSampleInterval)
		defer ticker.Stop()
		gm.collectBufferUsage()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				gm.collectBufferUsage()
			}
		}
	}()
}

type bufferCaptureResult struct {
	CMIP           string `json:"cm_ip"`
	CollectorHost  string `json:"collector_host"`
	Rows           int    `json:"rows"`
	ReconciledRows int    `json:"reconciled_rows"`
	BackfillRows   int    `json:"backfill_rows"`
	Error          string `json:"error,omitempty"`
}

func (gm *GuardiumManager) ensureBufferUsageV2Tables(ctx context.Context) error {
	if err := gm.Repo.Conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS guardium_buffer_usage_samples (
		report_time DateTime64(3, 'UTC'), ingested_at DateTime64(3, 'UTC'), report_at String,
		cm_ip String, collector_host String, fields_json String
	) ENGINE = ReplacingMergeTree(ingested_at)
	PARTITION BY toYYYYMM(report_time)
	ORDER BY (cm_ip, collector_host, report_time)`); err != nil {
		return fmt.Errorf("Buff Usage örnek tablosu oluşturulamadı: %w", err)
	}
	if err := gm.Repo.Conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS guardium_buffer_usage_import_cursor (
		cm_ip String, collector_host String, next_from DateTime64(3, 'UTC'),
		completed UInt8, updated_at DateTime64(3, 'UTC')
	) ENGINE = ReplacingMergeTree(updated_at)
	ORDER BY (cm_ip, collector_host)`); err != nil {
		return fmt.Errorf("Buff Usage geçmiş cursor tablosu oluşturulamadı: %w", err)
	}
	if err := gm.Repo.Conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS guardium_buffer_usage_import_events (
		event_at DateTime64(3, 'UTC'), cm_ip String, device_host String,
		window_from DateTime64(3, 'UTC'), window_to DateTime64(3, 'UTC'),
		rows UInt32, status LowCardinality(String), detail String
	) ENGINE = MergeTree() PARTITION BY toYYYYMM(event_at)
	ORDER BY (cm_ip, device_host, event_at)`); err != nil {
		return fmt.Errorf("Buff Usage ilerleme tablosu oluşturulamadı: %w", err)
	}
	if err := gm.Repo.Conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS guardium_buffer_usage_live_cursor (
		cm_ip String, device_host String, next_from DateTime64(3, 'UTC'), updated_at DateTime64(3, 'UTC')
	) ENGINE = ReplacingMergeTree(updated_at) ORDER BY (cm_ip, device_host)`); err != nil {
		return fmt.Errorf("Buff Usage canlı okuma imleci oluşturulamadı: %w", err)
	}
	if err := gm.Repo.Conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS guardium_buffer_usage_reconcile_runs (
		cm_ip String, device_host String, reconciled_at DateTime64(3, 'UTC'),
		window_from DateTime64(3, 'UTC'), window_to DateTime64(3, 'UTC'), rows UInt32
	) ENGINE = ReplacingMergeTree(reconciled_at) ORDER BY (cm_ip, device_host)`); err != nil {
		return fmt.Errorf("Buff Usage uzlaştırma tablosu oluşturulamadı: %w", err)
	}
	if err := gm.Repo.Conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS guardium_buffer_usage_runs (
		run_at DateTime64(3, 'UTC'), source LowCardinality(String)
	) ENGINE = MergeTree() ORDER BY run_at`); err != nil {
		return fmt.Errorf("Buff Usage çalışma kaydı oluşturulamadı: %w", err)
	}
	// Older rows stored Guardium's local Timestamp as if it were UTC. Preserve
	// that table and copy its original report strings into a corrected table.
	if err := gm.Repo.Conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS guardium_buffer_usage_samples_tz (
		report_time DateTime64(3, 'UTC'), ingested_at DateTime64(3, 'UTC'), report_at String,
		cm_ip String, collector_host String, fields_json String
	) ENGINE = ReplacingMergeTree(ingested_at)
	PARTITION BY toYYYYMM(report_time)
	ORDER BY (cm_ip, collector_host, report_time)`); err != nil {
		return fmt.Errorf("Buff Usage zaman dilimli tablo oluşturulamadı: %w", err)
	}
	var correctedRows uint64
	if err := gm.Repo.Conn.QueryRow(ctx, `SELECT count() FROM guardium_buffer_usage_samples_tz`).Scan(&correctedRows); err != nil {
		return err
	}
	migratedLegacy := false
	if correctedRows == 0 {
		var legacyRows uint64
		if err := gm.Repo.Conn.QueryRow(ctx, `SELECT count() FROM guardium_buffer_usage_samples`).Scan(&legacyRows); err != nil {
			return err
		}
		if legacyRows == 0 {
			return nil
		}
		if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_buffer_usage_samples_tz
			(report_time, ingested_at, report_at, cm_ip, collector_host, fields_json)
			SELECT toDateTime64(parseDateTimeBestEffort(report_at, 'Europe/Istanbul'), 3, 'UTC'),
			ingested_at, report_at, cm_ip, collector_host, fields_json
			FROM guardium_buffer_usage_samples
			WHERE report_at != '' AND parseDateTimeBestEffortOrNull(report_at, 'Europe/Istanbul') IS NOT NULL`); err != nil {
			return fmt.Errorf("Buff Usage eski zamanlar dönüştürülemedi: %w", err)
		}
		migratedLegacy = true
	}
	if err := gm.Repo.Conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS guardium_buffer_usage_tz_repair (
		marker String, applied_at DateTime64(3, 'UTC')
	) ENGINE = ReplacingMergeTree(applied_at) ORDER BY marker`); err != nil {
		return err
	}
	var repaired uint64
	if err := gm.Repo.Conn.QueryRow(ctx, `SELECT count() FROM guardium_buffer_usage_tz_repair WHERE marker = 'local_timestamp_v1'`).Scan(&repaired); err != nil {
		return err
	}
	if repaired == 0 && (correctedRows > 0 || migratedLegacy) {
		// The legacy UTC query missed the most recent three local hours. Reopen
		// completed cursors for a bounded four-hour repair from each appliance.
		now := time.Now().UTC()
		if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_buffer_usage_import_cursor
			(cm_ip, collector_host, next_from, completed, updated_at)
			SELECT cm_ip, collector_host, ?, 0, ?
			FROM guardium_buffer_usage_import_cursor FINAL WHERE completed = 1`, now.Add(-4*time.Hour), now); err != nil {
			return fmt.Errorf("Buff Usage geçmiş boşluğu yeniden açılamadı: %w", err)
		}
		if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_buffer_usage_tz_repair (marker, applied_at) VALUES ('local_timestamp_v1', ?)`, now); err != nil {
			return err
		}
	}
	return nil
}

func (gm *GuardiumManager) beginScheduledBufferUsage(ctx context.Context, force bool, source string) (bool, error) {
	if !force {
		var count uint64
		var latest time.Time
		// Historical GET requests wrote "manual" rows before this was fixed.
		// Only actual collection runs may postpone the ten-minute scheduler.
		if err := gm.Repo.Conn.QueryRow(ctx, `SELECT count(), max(run_at) FROM guardium_buffer_usage_runs WHERE source = 'scheduler_local_time_v1'`).Scan(&count, &latest); err != nil {
			return false, err
		}
		if count > 0 && time.Since(latest) < bufferUsageSampleInterval {
			return false, nil
		}
	}
	if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_buffer_usage_runs (run_at, source) VALUES (?, ?)`, time.Now().UTC(), source); err != nil {
		return false, err
	}
	return true, nil
}

func parseBufferReportTime(raw string, location *time.Location) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{"2006-01-02 15:04:05.999999", "2006-01-02 15:04:05", time.RFC3339Nano} {
		if parsed, err := time.ParseInLocation(layout, raw, location); err == nil {
			return parsed.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("Buff Usage Timestamp çözülemedi: %q", raw)
}

func bufferReportParameters(from, to time.Time, location *time.Location) map[string]string {
	return map[string]string{
		"QUERY_FROM_DATE": from.In(location).Format("2006-01-02 15:04:05"),
		"QUERY_TO_DATE":   to.In(location).Format("2006-01-02 15:04:05"),
		"REMOTE_SOURCE":   "%",
		"SHOW_ALIASES":    "TRUE",
		"PARALLEL_QUERY":  "TRUE",
	}
}

func (gm *GuardiumManager) bufferImportCursor(ctx context.Context, cmIP, host string, now time.Time) (time.Time, bool, error) {
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT next_from, completed FROM guardium_buffer_usage_import_cursor
		WHERE cm_ip = ? AND collector_host = ? ORDER BY updated_at DESC LIMIT 1`, cmIP, host)
	if err != nil {
		return time.Time{}, false, err
	}
	defer rows.Close()
	if rows.Next() {
		var from time.Time
		var completed uint8
		if err := rows.Scan(&from, &completed); err != nil {
			return time.Time{}, false, err
		}
		return from, completed != 0, nil
	}
	return now.AddDate(0, -2, 0), false, rows.Err()
}

func (gm *GuardiumManager) saveBufferImportCursor(ctx context.Context, cmIP, host string, next time.Time, completed bool) error {
	flag := uint8(0)
	if completed {
		flag = 1
	}
	return gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_buffer_usage_import_cursor
		(cm_ip, collector_host, next_from, completed, updated_at) VALUES (?, ?, ?, ?, ?)`, cmIP, host, next.UTC(), flag, time.Now().UTC())
}

func (gm *GuardiumManager) bufferLiveCursor(ctx context.Context, cmIP, host string, now time.Time) (time.Time, error) {
	var next time.Time
	var count uint64
	err := gm.Repo.Conn.QueryRow(ctx, `SELECT count(), max(next_from) FROM guardium_buffer_usage_live_cursor
		WHERE cm_ip = ? AND device_host = ?`, cmIP, host).Scan(&count, &next)
	if err != nil {
		return time.Time{}, err
	}
	if count == 0 {
		next = time.Time{}
	}
	return bufferLiveWindowStart(now, next), nil
}

func bufferLiveWindowStart(now, previous time.Time) time.Time {
	start := now.Add(-2 * bufferUsageSampleInterval)
	// Older builds could persist ClickHouse's empty max(DateTime64) value
	// (Unix epoch) as a real cursor. A report queried in 1970 is empty.
	if previous.Year() < 2020 {
		return start
	}
	if !previous.IsZero() && previous.Before(start) {
		start = previous.Add(-2 * time.Minute)
	}
	return start
}

func (gm *GuardiumManager) saveBufferLiveCursor(ctx context.Context, cmIP, host string, next time.Time) error {
	return gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_buffer_usage_live_cursor
		(cm_ip, device_host, next_from, updated_at) VALUES (?, ?, ?, ?)`, cmIP, host, next.UTC(), time.Now().UTC())
}

func (gm *GuardiumManager) bufferReconcileDue(ctx context.Context, cmIP, host string, now time.Time) (bool, error) {
	var count uint64
	var latest time.Time
	err := gm.Repo.Conn.QueryRow(ctx, `SELECT count(), max(reconciled_at)
		FROM guardium_buffer_usage_reconcile_runs WHERE cm_ip = ? AND device_host = ?`, cmIP, host).Scan(&count, &latest)
	if err != nil {
		return false, err
	}
	return count == 0 || now.Sub(latest) >= time.Hour, nil
}

func (gm *GuardiumManager) reconcileRecentBufferUsage(ctx context.Context, cmIP, host, address, token string, location *time.Location, force bool) (int, error) {
	now := time.Now().UTC()
	if !force {
		due, err := gm.bufferReconcileDue(ctx, cmIP, host, now)
		if err != nil || !due {
			return 0, err
		}
	}
	// Guardium online reports can return a temporarily incomplete recent
	// window while a device is online. Re-reading the window since the
	// previous reconcile (with bufferReconcileOverlap) repairs holes that a
	// timestamp cursor cannot detect. Reading the whole last 24 hours every
	// hour (until 2.0.73) re-fetched ~1 400 rows per device each run; only the
	// first run, or a run after a gap longer than bufferReconcileMaxWindow,
	// reads the full window.
	to := now.Add(-2 * time.Minute)
	prev, ok, perr := gm.lastBufferReconcileTo(ctx, cmIP, host)
	from := bufferReconcileStart(to, prev, ok && perr == nil)
	rows, err := gm.fetchBufferReportWindow(ctx, cmIP, host, address, token, from, to, location)
	if err != nil {
		gm.recordBufferImportEvent(ctx, cmIP, host, from, to, rows, "error", "Uzlaştırma ("+bufferWindowText(from, to)+"): "+err.Error())
		return rows, err
	}
	if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_buffer_usage_reconcile_runs
		(cm_ip, device_host, reconciled_at, window_from, window_to, rows)
		VALUES (?, ?, ?, ?, ?, ?)`, cmIP, host, time.Now().UTC(), from, to, uint32(rows)); err != nil {
		return rows, err
	}
	gm.recordBufferImportEvent(ctx, cmIP, host, from, to, rows, "reconciled", bufferWindowText(from, to)+" kaynak raporla yeniden okundu")
	return rows, nil
}

// bufferReconcileOverlap: the reconcile read starts this much before the end of the previous reconcile (rows the source wrote late).
const bufferReconcileOverlap = 20 * time.Minute

// bufferReconcileMaxWindow: the first reconcile (or one after a long outage) reads back at most this far.
const bufferReconcileMaxWindow = 24 * time.Hour

// bufferReconcileStart: the start of the reconcile window: bufferReconcileOverlap before the end of the previous reconcile; if there is no previous one or it is older than
// bufferReconcileMaxWindow, to - bufferReconcileMaxWindow.
func bufferReconcileStart(to, prev time.Time, havePrev bool) time.Time {
	from := to.Add(-bufferReconcileMaxWindow)
	if havePrev {
		if start := prev.Add(-bufferReconcileOverlap); start.After(from) {
			from = start
		}
	}
	return from
}

// lastBufferReconcileTo: the window end of the device's last reconcile; ok=false: none yet.
func (gm *GuardiumManager) lastBufferReconcileTo(ctx context.Context, cmIP, host string) (time.Time, bool, error) {
	var count uint64
	var to time.Time
	if err := gm.Repo.Conn.QueryRow(ctx, `SELECT count(), max(window_to) FROM guardium_buffer_usage_reconcile_runs WHERE cm_ip = ? AND device_host = ?`,
		cmIP, host).Scan(&count, &to); err != nil {
		return time.Time{}, false, err
	}
	return to, count > 0 && to.Year() >= 2020, nil
}

// bufferWindowText: the window's duration for the event detail ("Son 24 saat", "Son 1 sa 22 dk").
func bufferWindowText(from, to time.Time) string {
	d := to.Sub(from).Round(time.Minute)
	if d >= 23*time.Hour {
		return "Son 24 saat"
	}
	h, m := int(d/time.Hour), int(d%time.Hour/time.Minute)
	if h == 0 {
		return fmt.Sprintf("Son %d dk", m)
	}
	return fmt.Sprintf("Son %d sa %d dk", h, m)
}

func (gm *GuardiumManager) recordBufferImportEvent(ctx context.Context, cmIP, host string, from, to time.Time, rows int, status, detail string) {
	if len(detail) > 1000 {
		detail = detail[:1000]
	}
	if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_buffer_usage_import_events
		(event_at, cm_ip, device_host, window_from, window_to, rows, status, detail)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, time.Now().UTC(), cmIP, host, from.UTC(), to.UTC(), uint32(max(rows, 0)), status, detail); err != nil {
		log.Printf("[guardium-health] %s/%s could not save the import progress: %v", cmIP, host, err)
	}
}

// A newly configured integration starts its own durable two-month import,
// including when the same CM had been connected previously and was removed.
func (gm *GuardiumManager) resetBufferImportForCM(cmIP string) bool {
	ctx, cancel := context.WithTimeout(gm.BaseContext(), 12*time.Minute)
	defer cancel()
	release, err := gm.waitForBufferUsageLease(ctx)
	if err != nil {
		log.Printf("[guardium-health] %s import lease wait error: %v", cmIP, err)
		return false
	}
	defer release()
	if err := gm.ensureBufferUsageTables(ctx); err != nil {
		log.Printf("[guardium-health] %s import start: %v", cmIP, err)
		return false
	}
	settings, err := gm.getAllSettingsRows(ctx)
	if err != nil {
		return false
	}
	for _, setting := range settings {
		if setting.CmIP != cmIP || setting.APITokenEnc == "" {
			continue
		}
		token, err := decryptPassword(setting.APITokenEnc)
		if err != nil {
			return false
		}
		targets, err := gm.discoverBufferTargets(ctx, cmIP, token)
		if err != nil {
			log.Printf("[guardium-health] %s device discovery: %v", cmIP, err)
			return false
		}
		from := time.Now().UTC().AddDate(0, -2, 0)
		for _, target := range targets {
			if err := gm.saveBufferImportCursor(ctx, cmIP, target.Host, from, false); err != nil {
				log.Printf("[guardium-health] %s/%s import start: %v", cmIP, target.Host, err)
				continue
			}
			gm.recordBufferImportEvent(ctx, cmIP, target.Host, from, from, 0, "queued", "İki aylık geçmiş aktarımı sıraya alındı")
		}
		return true
	}
	return false
}

func (gm *GuardiumManager) waitForBufferUsageLease(ctx context.Context) (func(), error) {
	for {
		release, err := gm.acquireBufferUsageLease(ctx)
		if err == nil {
			return release, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

func (gm *GuardiumManager) fetchBufferReportWindow(ctx context.Context, cmIP, host, address, token string, from, to time.Time, location *time.Location) (int, error) {
	if !from.Before(to) {
		return 0, nil
	}
	total := 0
	for index := 1; index <= 500001; index += bufferUsagePageSize {
		body, _ := json.Marshal(map[string]interface{}{
			"reportName":      bufferUsageReportName,
			"indexFrom":       index,
			"fetchSize":       bufferUsagePageSize,
			"reportParameter": bufferReportParameters(from, to, location),
		})
		data, status, callErr := gm.callHealthREST(ctx, address, token, "/restAPI/online_report", http.MethodPost, body)
		if callErr != nil {
			return total, callErr
		}
		if status >= http.StatusBadRequest {
			return total, fmt.Errorf("Guardium HTTP %d: %s", status, healthResponseError(status, data))
		}
		rows, err := parseBufferUsageRows(data)
		if err != nil {
			return total, err
		}
		if len(rows) == 0 {
			return total, nil
		}
		batch, err := gm.Repo.Conn.PrepareBatch(ctx, `INSERT INTO guardium_buffer_usage_samples_tz
			(report_time, ingested_at, report_at, cm_ip, collector_host, fields_json)`)
		if err != nil {
			return total, err
		}
		valid := 0
		for _, row := range rows {
			sample := normalizeBufferUsageRow(cmIP, host, row)
			reportTime, parseErr := parseBufferReportTime(sample.ReportAt, location)
			if parseErr != nil {
				_ = batch.Abort()
				return total, parseErr
			}
			fields, _ := json.Marshal(sample.Fields)
			if err := batch.Append(reportTime, time.Now().UTC(), sample.ReportAt, cmIP, host, string(fields)); err != nil {
				_ = batch.Abort()
				return total, err
			}
			valid++
		}
		if valid == 0 {
			_ = batch.Abort()
			return total, fmt.Errorf("Buff Usage raporundaki Timestamp alanı çözülemedi")
		}
		if err := batch.Send(); err != nil {
			return total, err
		}
		total += valid
		if len(rows) < bufferUsagePageSize {
			return total, nil
		}
	}
	return total, fmt.Errorf("Buff Usage sayfalama güvenlik sınırına ulaştı")
}

// Current samples are read first. A two-month historical import then proceeds
// in daily windows, recording its cursor after each complete window. An
// interrupted import resumes at the next worker tick without skipping dates.
func (gm *GuardiumManager) captureBufferUsageForCM(ctx context.Context, setting GuardiumFullSettings, backfill bool) []bufferCaptureResult {
	location, err := gm.bufferUsageLocation(ctx)
	if err != nil {
		return []bufferCaptureResult{{CMIP: setting.CmIP, Error: "Görüntüleme saat dilimi okunamadı: " + err.Error()}}
	}
	token, err := decryptPassword(setting.APITokenEnc)
	if err != nil || token == "" {
		return []bufferCaptureResult{{CMIP: setting.CmIP, Error: "Guardium API token çözülemedi"}}
	}
	targets, err := gm.discoverBufferTargets(ctx, setting.CmIP, token)
	if err != nil {
		return []bufferCaptureResult{{CMIP: setting.CmIP, Error: healthError(err)}}
	}
	results := make([]bufferCaptureResult, 0, len(targets))
	for _, target := range targets {
		result := bufferCaptureResult{CMIP: setting.CmIP, CollectorHost: target.Host}
		address := target.IP
		if address == "" {
			address = target.Host
		}
		now := time.Now().UTC()
		// Read from the last successful query (with overlap). If a run was
		// missed, the next run catches up instead of silently skipping minutes.
		from, cursorErr := gm.bufferLiveCursor(ctx, setting.CmIP, target.Host, now)
		if cursorErr != nil {
			result.Error = cursorErr.Error()
			results = append(results, result)
			continue
		}
		to := from.Add(24 * time.Hour)
		if to.After(now) {
			to = now
		}
		result.Rows, err = gm.fetchBufferReportWindow(ctx, setting.CmIP, target.Host, address, token, from, to, location)
		if err != nil {
			result.Error = err.Error()
			log.Printf("[guardium-health] %s/%s Buff Usage current read: %s", setting.CmIP, target.Host, result.Error)
			results = append(results, result)
			continue
		}
		// A temporarily empty online_report response is not proof that its
		// entire time window has no rows. Retry it on the next collection.
		if result.Rows > 0 {
			if err := gm.saveBufferLiveCursor(ctx, setting.CmIP, target.Host, to); err != nil {
				result.Error = err.Error()
			}
		}
		results = append(results, result)
	}
	for i, target := range targets {
		if ctx.Err() != nil {
			break
		}
		address := target.IP
		if address == "" {
			address = target.Host
		}
		count, reconcileErr := gm.reconcileRecentBufferUsage(ctx, setting.CmIP, target.Host, address, token, location, !backfill)
		results[i].ReconciledRows = count
		if reconcileErr != nil {
			if results[i].Error == "" {
				results[i].Error = "Uzlaştırma: " + reconcileErr.Error()
			}
			log.Printf("[guardium-health] %s/%s Buff Usage reconciliation: %v", setting.CmIP, target.Host, reconcileErr)
		}
	}
	if !backfill {
		return results
	}
	// Round-robin daily windows prevent a single slow appliance from starving
	// every other device during the bounded scheduler run.
	failed := make(map[string]bool)
	for ctx.Err() == nil {
		progressed := false
		for i, target := range targets {
			if ctx.Err() != nil {
				break
			}
			address := target.IP
			if address == "" {
				address = target.Host
			}
			now := time.Now().UTC()
			from, completed, cursorErr := gm.bufferImportCursor(ctx, setting.CmIP, target.Host, now)
			if cursorErr != nil {
				results[i].Error = cursorErr.Error()
				continue
			}
			if completed || failed[target.Host] {
				continue
			}
			cutoff := now.Add(-15 * time.Minute)
			if !from.Before(cutoff) {
				continue
			}
			to := from.Add(24 * time.Hour)
			if to.After(cutoff) {
				to = cutoff
			}
			gm.recordBufferImportEvent(ctx, setting.CmIP, target.Host, from, to, 0, "running", "24 saatlik pencere okunuyor")
			count, fetchErr := gm.fetchBufferReportWindow(ctx, setting.CmIP, target.Host, address, token, from, to, location)
			if fetchErr != nil {
				results[i].Error = fetchErr.Error()
				failed[target.Host] = true
				gm.recordBufferImportEvent(ctx, setting.CmIP, target.Host, from, to, count, "error", fetchErr.Error())
				log.Printf("[guardium-health] %s/%s Buff Usage %s-%s error: %v", setting.CmIP, target.Host, from, to, fetchErr)
				continue
			}
			if err := gm.saveBufferImportCursor(ctx, setting.CmIP, target.Host, to, !to.Before(cutoff)); err != nil {
				results[i].Error = err.Error()
				failed[target.Host] = true
				gm.recordBufferImportEvent(ctx, setting.CmIP, target.Host, from, to, count, "error", err.Error())
				continue
			}
			results[i].BackfillRows += count
			gm.recordBufferImportEvent(ctx, setting.CmIP, target.Host, from, to, count, "completed", "")
			log.Printf("[guardium-health] %s/%s Buff Usage %s-%s: %d rows", setting.CmIP, target.Host, from.Format(time.RFC3339), to.Format(time.RFC3339), count)
			progressed = true
		}
		if !progressed {
			break
		}
	}
	return results
}
