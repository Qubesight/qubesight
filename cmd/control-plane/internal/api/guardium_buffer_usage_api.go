// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/db"
)

const bufferPIDChangeColumn = "Sniffer PID durumu (0/1)"

// TID is the sniffer process ID. Its magnitude has no useful chart scale;
// only a transition between consecutive known IDs is an event.
func bufferPID(fields map[string]string) string {
	if pid := strings.TrimSpace(fields["TID"]); pid != "" {
		return pid
	}
	return strings.TrimSpace(fields["Sniffer Process ID"])
}

// The first known PID is level 0; each subsequent change toggles the level.
// Missing PID values leave the last known state unchanged.
func advanceBufferPIDState(previous *string, state *uint8, current string) bool {
	if current == "" {
		return false
	}
	changed := *previous != "" && *previous != current
	if changed {
		*state ^= 1
	}
	*previous = current
	return changed
}

func bufferSampleIndex(samples []GuardiumBufferUsageHistory, at time.Time, interval time.Duration) int {
	index := sort.Search(len(samples), func(i int) bool { return samples[i].CollectedAt.After(at) }) - 1
	if index >= 0 && at.Before(samples[index].CollectedAt.Add(interval)) {
		return index
	}
	return -1
}

// GuardiumBufferUsageHandler serves persisted report history. POST is an
// explicit operator refresh; ordinary page loads never call an appliance.
func (gm *GuardiumManager) GuardiumBufferUsageHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		gm.readBufferUsageHistory(w, r)
	case http.MethodPost:
		gm.refreshBufferUsageNow(w, r)
	default:
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET veya POST gerekli", "GET or POST required"))
	}
}

func (gm *GuardiumManager) readBufferUsageHistory(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	if err := gm.ensureBufferUsageTables(ctx); err != nil {
		writeJSONErrorFrom(w, 503, err)
		return
	}
	cmIP := strings.TrimSpace(r.URL.Query().Get("cm_ip"))
	host := strings.TrimSpace(r.URL.Query().Get("device_host"))
	if host == "" {
		// Keep older clients and bookmarked CSV links working.
		host = strings.TrimSpace(r.URL.Query().Get("collector_host"))
	}
	if cmIP == "" || host == "" || len(host) > 255 {
		writeJSONErrorLoc(w, 400, L("cm_ip ve device_host zorunludur", "cm_ip and device_host are required"))
		return
	}
	settings, err := gm.getAllSettingsRows(ctx)
	if err != nil {
		writeJSONErrorLoc(w, 503, L("Guardium entegrasyonları okunamadı", "Guardium integrations could not be read"))
		return
	}
	connected := false
	for _, setting := range settings {
		if setting.CmIP == cmIP && setting.Status == GuardiumStatusConnected {
			connected = true
			break
		}
	}
	if !connected {
		writeJSONErrorLoc(w, 404, L("Bağlı Central Manager bulunamadı", "No connected Central Manager found"))
		return
	}
	first, err := gm.firstBufferReportTime(ctx, cmIP, host)
	if err != nil {
		writeJSONErrorLoc(w, 500, L("Buff Usage başlangıcı okunamadı", "Buff Usage start time could not be read"))
		return
	}
	importedUntil, importCompleted, cursorErr := gm.bufferImportCursor(ctx, cmIP, host, time.Now().UTC())
	if cursorErr != nil {
		writeJSONErrorLoc(w, 500, L("Buff Usage içe aktarma durumu okunamadı", "Buff Usage import status could not be read"))
		return
	}
	to := time.Now().UTC()
	from := first
	if first.IsZero() {
		from = to.AddDate(0, -2, 0)
	}
	var ok bool
	if from, ok = buffRangeFrom(r.URL.Query().Get("range"), from, to); !ok {
		writeJSONErrorLoc(w, 400, L("Geçersiz zaman aralığı", "Invalid time range"))
		return
	}
	from, to, err = guardiumRequestedTimeWindow(r.URL.Query(), from, to)
	if err != nil {
		writeJSONErrorFrom(w, 400, err)
		return
	}
	if r.URL.Query().Get("format") == "csv" {
		gm.exportBufferUsageCSV(w, ctx, cmIP, host, from, to)
		return
	}
	if r.URL.Query().Get("format") != "" {
		writeJSONErrorLoc(w, 400, L("Geçersiz çıktı biçimi", "Invalid output format"))
		return
	}
	minutes := guardiumSeriesBucketMinutes(from, to)
	query := fmt.Sprintf(`SELECT bucket, max(report_time), argMax(fields_json, report_time)
		FROM (SELECT report_time, fields_json, toStartOfInterval(report_time, INTERVAL %d MINUTE) AS bucket
		FROM guardium_buffer_usage_samples_tz FINAL WHERE cm_ip = ? AND collector_host = ? AND report_time >= ? AND report_time <= ?)
		GROUP BY bucket ORDER BY bucket`, minutes)
	rows, err := gm.Repo.Conn.Query(ctx, query, cmIP, host, from, to)
	if err != nil {
		writeJSONErrorLoc(w, 500, L("Buff Usage grafik geçmişi okunamadı", "Buff Usage chart history could not be read"))
		return
	}
	defer rows.Close()
	samples := make([]GuardiumBufferUsageHistory, 0, 720)
	for rows.Next() {
		var item GuardiumBufferUsageHistory
		var reportTime time.Time
		var fieldsJSON string
		if rows.Scan(&item.CollectedAt, &reportTime, &fieldsJSON) != nil {
			continue
		}
		item.ReportTime = &reportTime
		item.CMIP, item.CollectorHost, item.Status = cmIP, host, "success"
		item.Fields = map[string]string{}
		_ = json.Unmarshal([]byte(fieldsJSON), &item.Fields)
		item.ReportAt = item.Fields["Timestamp"]
		samples = append(samples, item)
	}
	if err := rows.Err(); err != nil {
		writeJSONErrorLoc(w, 500, L("Buff Usage grafik geçmişi tamamlanamadı", "Buff Usage chart history could not be completed"))
		return
	}
	pidChanges, initialPIDState, initialPIDKnown, err := gm.applyBufferPIDChanges(ctx, cmIP, host, from, to, minutes, samples)
	if err != nil {
		writeJSONErrorLoc(w, 500, L("Sniffer PID değişimleri okunamadı", "Sniffer PID changes could not be read"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	var firstValue interface{}
	if !first.IsZero() {
		firstValue = first
	}
	columns := append(append([]string(nil), bufferUsageColumns...), bufferPIDChangeColumn)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"history": samples, "pid_change_times": pidChanges, "pid_initial_state": initialPIDState, "pid_initial_known": initialPIDKnown, "from": from, "to": to, "first_collected_at": firstValue, "bucket_minutes": minutes, "columns": columns, "backfill_next_from": importedUntil, "backfill_completed": importCompleted})
}

// bufferPIDSQL: a row's sniffer process ID (TID, else "Sniffer Process ID"), same rule as bufferPID.
const bufferPIDSQL = `trimBoth(coalesce(nullIf(trimBoth(JSONExtractString(fields_json, 'TID')), ''), JSONExtractString(fields_json, 'Sniffer Process ID')))`

// applyBufferPIDChanges sets each chart bucket's PID level (the level after the bucket's last row) and returns the change times inside
// [from, to] and the level just before from. The transitions are computed in ClickHouse (window functions over the PID column only);
// the chart request no longer streams every raw report row and its JSON into the service (30 days = ~47k rows of ~1.2 KB on the lab).
// Rules are advanceBufferPIDState's: the first known PID is level 0, each change between consecutive known PIDs toggles it, rows without
// a PID leave the level unchanged.
func (gm *GuardiumManager) applyBufferPIDChanges(ctx context.Context, cmIP, host string, from, to time.Time, minutes int, samples []GuardiumBufferUsageHistory) ([]time.Time, uint8, bool, error) {
	if len(samples) == 0 {
		return []time.Time{}, 0, false, nil
	}
	query := fmt.Sprintf(`SELECT pre, if(pre, toDateTime64(0, 3, 'UTC'), toDateTime64(toStartOfInterval(report_time, INTERVAL %d MINUTE), 3, 'UTC')) AS bucket,
		argMax(cum, report_time), groupArrayIf(report_time, changed = 1 AND pre = 0)
		FROM (SELECT report_time, toUInt8(report_time < ?) AS pre, changed,
			sum(changed) OVER (ORDER BY report_time ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW) AS cum
			FROM (SELECT report_time, pid, toUInt8(prev != '' AND prev != pid) AS changed
				FROM (SELECT report_time, pid, lagInFrame(pid) OVER (ORDER BY report_time ROWS BETWEEN 1 PRECEDING AND CURRENT ROW) AS prev
					FROM (SELECT report_time, %s AS pid FROM guardium_buffer_usage_samples_tz FINAL
						WHERE cm_ip = ? AND collector_host = ? AND report_time <= ?)
					WHERE pid != '')))
		GROUP BY pre, bucket ORDER BY pre DESC, bucket`, minutes, bufferPIDSQL)
	rows, err := gm.Repo.Conn.Query(ctx, query, from, cmIP, host, to)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()
	interval := time.Duration(minutes) * time.Minute
	levels := make([]int, len(samples))
	for i := range levels {
		levels[i] = -1
	}
	events := make([]time.Time, 0)
	var initialState uint8
	initialKnown := false
	for rows.Next() {
		var pre uint8
		var bucket time.Time
		var cum uint64
		var changes []time.Time
		if err := rows.Scan(&pre, &bucket, &cum, &changes); err != nil {
			return nil, 0, false, err
		}
		if pre == 1 {
			initialState, initialKnown = uint8(cum%2), true
			continue
		}
		for _, at := range changes {
			events = append(events, at.UTC())
		}
		if index := bufferSampleIndex(samples, bucket, interval); index >= 0 {
			levels[index] = int(cum % 2)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, err
	}
	sort.Slice(events, func(i, j int) bool { return events[i].Before(events[j]) })
	// A bucket whose rows carry no PID keeps the level of the bucket before it.
	level := int(initialState)
	for index := range samples {
		if levels[index] >= 0 {
			level = levels[index]
		}
		samples[index].Fields[bufferPIDChangeColumn] = strconv.Itoa(level)
	}
	return events, initialState, initialKnown, nil
}

// bufferPIDStateBefore: the last known PID before from and the level after it (computed in ClickHouse, see applyBufferPIDChanges).
func (gm *GuardiumManager) bufferPIDStateBefore(ctx context.Context, cmIP, host string, from time.Time) (string, uint8, error) {
	var last string
	var changes uint64
	err := gm.Repo.Conn.QueryRow(ctx, `SELECT argMax(pid, report_time), sum(toUInt64(prev != '' AND prev != pid))
		FROM (SELECT report_time, pid, lagInFrame(pid) OVER (ORDER BY report_time ROWS BETWEEN 1 PRECEDING AND CURRENT ROW) AS prev
			FROM (SELECT report_time, `+bufferPIDSQL+` AS pid FROM guardium_buffer_usage_samples_tz FINAL
				WHERE cm_ip = ? AND collector_host = ? AND report_time < ?)
			WHERE pid != '')`, cmIP, host, from).Scan(&last, &changes)
	return last, uint8(changes % 2), err
}

func (gm *GuardiumManager) firstBufferReportTime(ctx context.Context, cmIP, host string) (time.Time, error) {
	var count uint64
	var first time.Time
	err := gm.Repo.Conn.QueryRow(ctx, `SELECT count(), min(report_time) FROM guardium_buffer_usage_samples_tz WHERE cm_ip = ? AND collector_host = ?`, cmIP, host).Scan(&count, &first)
	if count == 0 {
		return time.Time{}, err
	}
	return first, err
}

func (gm *GuardiumManager) exportBufferUsageCSV(w http.ResponseWriter, ctx context.Context, cmIP, host string, from, to time.Time) {
	previous, state, err := gm.bufferPIDStateBefore(ctx, cmIP, host, from)
	if err != nil {
		writeJSONErrorLoc(w, 500, L("Sniffer PID geçmişi okunamadı", "Sniffer PID history could not be read"))
		return
	}
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT report_time, fields_json FROM guardium_buffer_usage_samples_tz FINAL
		WHERE cm_ip = ? AND collector_host = ? AND report_time >= ? AND report_time <= ? ORDER BY report_time`, cmIP, host, from, to)
	if err != nil {
		writeJSONErrorLoc(w, 500, L("Buff Usage CSV geçmişi okunamadı", "Buff Usage CSV history could not be read"))
		return
	}
	defer rows.Close()
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="guardium-buffer-usage.csv"`)
	writer := csv.NewWriter(w)
	header := append([]string{"report_time_utc", "central_manager", "device"}, bufferUsageColumns...)
	_ = writer.Write(append(header, "raw_fields_json", bufferPIDChangeColumn))
	for rows.Next() {
		var at time.Time
		var fieldsJSON string
		if rows.Scan(&at, &fieldsJSON) != nil {
			continue
		}
		fields := map[string]string{}
		_ = json.Unmarshal([]byte(fieldsJSON), &fields)
		record := []string{at.UTC().Format(time.RFC3339Nano), safeSNMPCSVText(cmIP), safeSNMPCSVText(host)}
		for _, column := range bufferUsageColumns {
			record = append(record, safeSNMPCSVText(fields[column]))
		}
		advanceBufferPIDState(&previous, &state, bufferPID(fields))
		record = append(record, safeSNMPCSVText(fieldsJSON), strconv.Itoa(int(state)))
		if writer.Write(record) != nil {
			return
		}
	}
	writer.Flush()
}

func (gm *GuardiumManager) refreshBufferUsageNow(w http.ResponseWriter, r *http.Request) {
	_, role := getActorAndRole(r)
	if !strings.EqualFold(role, "admin") {
		writeJSONErrorLoc(w, 403, L("Buff Usage toplama için yönetici yetkisi gerekli", "Administrator permission is required for Buff Usage collection"))
		return
	}
	if !gm.beginBufferUsageRun() {
		writeJSONErrorLoc(w, 409, L("Buff Usage toplama işlemi zaten çalışıyor", "Buff Usage collection is already running"))
		return
	}
	startBackfill := false
	defer func() {
		gm.endBufferUsageRun()
		if startBackfill {
			go gm.collectBufferUsageForce()
		}
	}()
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	release, err := gm.acquireBufferUsageLease(ctx)
	if err != nil {
		writeJSONErrorLoc(w, 409, locPrefix("Buff Usage toplama işlemi zaten çalışıyor: ", "Buff Usage collection is already running: ", err))
		return
	}
	defer release()
	if err := gm.ensureBufferUsageTables(ctx); err != nil {
		writeJSONErrorFrom(w, 503, err)
		return
	}
	settings, err := gm.getAllSettingsRows(ctx)
	if err != nil {
		writeJSONErrorLoc(w, 503, L("Guardium entegrasyonları okunamadı", "Guardium integrations could not be read"))
		return
	}
	results := []bufferCaptureResult{}
	for _, setting := range settings {
		if setting.Status != GuardiumStatusConnected || setting.APITokenEnc == "" {
			continue
		}
		results = append(results, gm.captureBufferUsageForCM(ctx, setting, false)...)
	}
	startBackfill = true
	auditDevices := make([]map[string]any, 0, len(results))
	failed := 0
	for _, result := range results {
		if result.Error != "" {
			failed++
		}
		auditDevices = append(auditDevices, map[string]any{"cm_ip": result.CMIP, "collector_host": result.CollectorHost, "rows": result.Rows, "error": result.Error})
	}
	auditOutcome := "success"
	if failed > 0 {
		auditOutcome = "failure"
	}
	auditGuardiumHealthChange(r, "guardium_buffer_usage_collect", auditOutcome, "", http.StatusOK, "guardium_cm", "all",
		map[string]any{"devices": auditDevices, "failed": failed, "backfill_started": true})
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"results": results, "collected_at": time.Now().UTC()})
}

// buffRangeFrom: the start of the Buff Usage ready-made period (oldest: the first sample or 2 months ago). The largest period is the last 1 year; the old "all" is also 1 year.
// There is no all-time (2.0.98); anything older with from/to.
func buffRangeFrom(rng string, oldest, to time.Time) (time.Time, bool) {
	switch rng {
	case "", "24h":
		return to.Add(-24 * time.Hour), true
	case "7d":
		return to.Add(-7 * 24 * time.Hour), true
	case "30d":
		return to.Add(-30 * 24 * time.Hour), true
	case "90d":
		return to.Add(-90 * 24 * time.Hour), true
	case "all", "1y":
		if oneYear := to.Add(-time.Duration(db.MaxWindowHours) * time.Hour); oldest.Before(oneYear) {
			return oneYear, true
		}
		return oldest, true
	}
	return time.Time{}, false
}
