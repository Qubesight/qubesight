// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"
)

// ensureBufferUsageTables is an additive migration for existing installations: it creates the Buffer Usage Monitor
// tables (ensureBufferUsageV2Tables) once per process. fields_json retains every Buffer Usage Monitor column, even
// when IBM adds fields after QubeSight is shipped.
func (gm *GuardiumManager) ensureBufferUsageTables(ctx context.Context) error {
	if gm == nil || gm.Repo == nil || gm.Repo.Conn == nil {
		return fmt.Errorf("ClickHouse bağlantısı yok")
	}
	gm.healthSchemaMu.Lock()
	defer gm.healthSchemaMu.Unlock()
	if gm.healthSchemaReady {
		return nil
	}
	if err := gm.ensureBufferUsageV2Tables(ctx); err != nil {
		return err
	}
	gm.healthSchemaReady = true
	return nil
}

func (gm *GuardiumManager) beginBufferUsageRun() bool {
	gm.bufferUsageRunMu.Lock()
	defer gm.bufferUsageRunMu.Unlock()
	if gm.bufferUsageRunning {
		return false
	}
	gm.bufferUsageRunning = true
	return true
}

func (gm *GuardiumManager) endBufferUsageRun() {
	gm.bufferUsageRunMu.Lock()
	gm.bufferUsageRunning = false
	gm.bufferUsageRunMu.Unlock()
}

// collectBufferUsage is called only by the worker scheduler. It never runs in
// the request path, which prevents an operator opening the UI from generating
// extra online_report calls.
func (gm *GuardiumManager) collectBufferUsage() {
	gm.collectBufferUsageWithCooldown(false)
}

func (gm *GuardiumManager) collectBufferUsageForce() {
	gm.collectBufferUsageWithCooldown(true)
}

func (gm *GuardiumManager) collectBufferUsageWithCooldown(force bool) {
	// A restore of the sample tables fills them with the backup's state: samples written in between would be deleted.
	if restoreHold(context.Background(), gm.getDB(), "Guardium buffer usage") {
		return
	}
	if !gm.beginBufferUsageRun() {
		return
	}
	defer gm.endBufferUsageRun()

	ctx, cancel := context.WithTimeout(gm.BaseContext(), 8*time.Minute)
	defer cancel()
	releaseLease, err := gm.acquireBufferUsageLease(ctx)
	if err != nil {
		log.Printf("[guardium-health] could not acquire the Buff Usage Monitor lease: %v", err)
		return
	}
	defer releaseLease()
	if err := gm.ensureBufferUsageTables(ctx); err != nil {
		log.Printf("[guardium-health] Buff Usage table error: %v", err)
		return
	}
	started, err := gm.beginScheduledBufferUsage(ctx, force, "scheduler_local_time_v1")
	if err != nil {
		log.Printf("[guardium-health] Buff Usage run record error: %v", err)
		return
	}
	if !started {
		return
	}
	settings, err := gm.getAllSettingsRows(ctx)
	if err != nil {
		return
	}

	sem := make(chan struct{}, guardiumHealthCMConcurrency)
	var wg sync.WaitGroup
	for _, setting := range settings {
		if setting.Status != GuardiumStatusConnected || strings.TrimSpace(setting.CmIP) == "" || setting.APITokenEnc == "" {
			continue
		}
		setting := setting
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			cmCtx, cmCancel := context.WithTimeout(ctx, guardiumBufferCMDeadline)
			defer cmCancel()
			gm.collectBufferUsageForCM(cmCtx, setting)
		}()
	}
	wg.Wait()
}

func (gm *GuardiumManager) collectBufferUsageForCM(ctx context.Context, setting GuardiumFullSettings) {
	gm.captureBufferUsageForCM(ctx, setting, true)
}

func parseBufferUsageRows(data []byte) ([]map[string]interface{}, error) {
	var array []map[string]interface{}
	if err := json.Unmarshal(data, &array); err == nil {
		return array, nil
	}
	var object map[string]interface{}
	if err := json.Unmarshal(data, &object); err != nil {
		return nil, fmt.Errorf("Buff Usage Monitor JSON yanıtı çözülemedi")
	}
	if message := firstString(object, "ErrorMessage", "error", "Message"); message != "" {
		lower := strings.ToLower(message)
		if strings.Contains(lower, "no more records") || strings.Contains(lower, "no records") || strings.Contains(lower, "did not retrieve any records") {
			return []map[string]interface{}{}, nil
		}
		return nil, fmt.Errorf("Buff Usage Monitor: %s", message)
	}
	for _, key := range []string{"data", "rows", "result", "results"} {
		if value, ok := object[key]; ok {
			if list, ok := value.([]interface{}); ok {
				rows := make([]map[string]interface{}, 0, len(list))
				for _, item := range list {
					if row, ok := item.(map[string]interface{}); ok {
						rows = append(rows, row)
					}
				}
				return rows, nil
			}
		}
	}
	return nil, nil
}

func normalizeBufferUsageRow(cmIP, collectorHost string, row map[string]interface{}) GuardiumBufferUsageHistory {
	fields := make(map[string]string, len(bufferUsageColumns)+len(row))
	aliases := make(map[string]string, len(bufferUsageColumns))
	for _, column := range bufferUsageColumns {
		fields[column] = ""
		aliases[normalizedHealthKey(column)] = column
	}
	for key, value := range row {
		label := key
		if canonical, ok := aliases[normalizedHealthKey(key)]; ok {
			label = canonical
		}
		fields[label] = stringifyBufferValue(value)
	}
	return GuardiumBufferUsageHistory{
		CollectedAt:   time.Now().UTC(),
		ReportAt:      fields["Timestamp"],
		CMIP:          cmIP,
		CollectorHost: collectorHost,
		Status:        "success",
		Fields:        fields,
	}
}

func stringifyBufferValue(value interface{}) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case json.Number:
		return typed.String()
	default:
		return fmt.Sprint(typed)
	}
}

func (gm *GuardiumManager) listBufferUsageHistory(ctx context.Context, limit int) []GuardiumBufferUsageHistory {
	if limit <= 0 || gm == nil || gm.Repo == nil || gm.Repo.Conn == nil {
		return []GuardiumBufferUsageHistory{}
	}
	if err := gm.ensureBufferUsageTables(ctx); err != nil {
		return []GuardiumBufferUsageHistory{}
	}
	// The limit is per device (2.0.100): previously all the devices shared a single LIMIT; when devices that report often filled the window
	// the latest samples of a device added later or one that reports rarely (an App node) never entered the list, and the "Health check" showed that device's
	// Buffer Usage Monitor check as "Unknown". The total limit is kept: the per-device share = limit / device count (at least 36,
	// the trend chart draws 36 samples).
	perDevice := limit
	var devices uint64
	if err := gm.Repo.Conn.QueryRow(ctx, `SELECT uniqExact(cm_ip, collector_host) FROM guardium_buffer_usage_samples_tz
		WHERE report_time > now() - INTERVAL 7 DAY`).Scan(&devices); err == nil && devices > 1 {
		perDevice = limit / int(devices)
		if perDevice < 36 {
			perDevice = 36
		}
	}
	rows, err := gm.Repo.Conn.Query(ctx, `
		SELECT report_time, report_at, cm_ip, collector_host, fields_json
		FROM guardium_buffer_usage_samples_tz FINAL
		ORDER BY report_time DESC
		LIMIT ? BY cm_ip, collector_host`, perDevice)
	if err != nil {
		return []GuardiumBufferUsageHistory{}
	}
	defer rows.Close()
	samples := make([]GuardiumBufferUsageHistory, 0)
	for rows.Next() {
		var sample GuardiumBufferUsageHistory
		var fieldsJSON string
		if err := rows.Scan(&sample.CollectedAt, &sample.ReportAt, &sample.CMIP, &sample.CollectorHost, &fieldsJSON); err != nil {
			continue
		}
		sample.Status = "success"
		sample.Fields = make(map[string]string, len(bufferUsageColumns))
		for _, column := range bufferUsageColumns {
			sample.Fields[column] = ""
		}
		_ = json.Unmarshal([]byte(fieldsJSON), &sample.Fields)
		samples = append(samples, sample)
	}
	// ClickHouse returns latest first; chart components expect chronological
	// samples within each collector series.
	sort.SliceStable(samples, func(i, j int) bool { return samples[i].CollectedAt.Before(samples[j].CollectedAt) })
	return samples
}
