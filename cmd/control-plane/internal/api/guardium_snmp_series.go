// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/db"
)

var snmpMetricKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

func (gm *GuardiumManager) guardiumSNMPSeries(w http.ResponseWriter, r *http.Request, ctx context.Context, connectedCMs map[string]bool, devices []GuardiumSNMPSample) {
	requested := r.URL.Query()["device"]
	if len(requested) == 0 || len(requested) > 24 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("Grafik için 1–24 Guardium cihazı seçin", "Select 1–24 Guardium devices for the chart"))
		return
	}
	allowed := make(map[string]GuardiumSNMPSample, len(devices))
	for _, device := range devices {
		if connectedCMs[device.CMIP] {
			allowed[device.CMIP+"|"+device.Host] = device
		}
	}
	selected := make([]GuardiumSNMPSample, 0, len(requested))
	seen := make(map[string]bool, len(requested))
	for _, key := range requested {
		device, ok := allowed[key]
		if !ok {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("Seçilen Guardium cihazı bağlı entegrasyonlarda bulunamadı", "The selected Guardium device was not found in the connected integrations"))
			return
		}
		if !seen[key] {
			seen[key] = true
			selected = append(selected, device)
		}
	}
	metrics := r.URL.Query()["metric"]
	if len(metrics) > 24 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("En fazla 24 SNMP metriği seçilebilir", "At most 24 SNMP metrics can be selected"))
		return
	}
	for _, metric := range metrics {
		if !snmpMetricKeyPattern.MatchString(metric) {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("Geçersiz SNMP metriği", "Invalid SNMP metric"))
			return
		}
	}
	filter := make([]string, 0, len(selected))
	args := make([]any, 0, len(selected)*2)
	for _, device := range selected {
		filter = append(filter, "(cm_ip = ? AND host = ?)")
		args = append(args, device.CMIP, device.Host)
	}
	deviceWhere := "(" + strings.Join(filter, " OR ") + ")"
	var first time.Time
	if err := gm.Repo.Conn.QueryRow(ctx, "SELECT min(collected_at) FROM guardium_snmp_health_history WHERE "+deviceWhere, args...).Scan(&first); err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("SNMP ilk örnek zamanı okunamadı", "SNMP first sample time could not be read"))
		return
	}
	end := time.Now().UTC()
	start, ok := snmpRangeStart(r.URL.Query().Get("range"), first, end)
	if !ok {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("Geçersiz zaman aralığı", "Invalid time range"))
		return
	}
	start, end, err := guardiumRequestedTimeWindow(r.URL.Query(), start, end)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	if r.URL.Query().Get("format") == "csv" {
		gm.exportGuardiumSNMPSeriesCSV(w, ctx, deviceWhere, args, start, end, metrics)
		return
	}
	if r.URL.Query().Get("format") != "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("Geçersiz dışa aktarma biçimi", "Invalid export format"))
		return
	}
	// A graph has a bounded number of points regardless of how long the
	// integration has existed. CSV uses the raw, unaggregated samples below.
	minutes := guardiumSeriesBucketMinutes(start, end)
	query := fmt.Sprintf(`SELECT cm_ip, host, max(collected_at) AS sample_at, argMax(ip, collected_at), argMax(unit_type, collected_at),
		argMax(status, collected_at), argMax(metrics_json, collected_at)
		FROM (SELECT cm_ip, host, ip, unit_type, status, metrics_json, collected_at,
			toStartOfInterval(collected_at, INTERVAL %d MINUTE) AS bucket
			FROM guardium_snmp_health_history WHERE %s AND collected_at >= ? AND collected_at <= ?)
		GROUP BY cm_ip, host, bucket ORDER BY sample_at, cm_ip, host`, minutes, deviceWhere)
	queryArgs := append(append([]any{}, args...), start, end)
	rows, err := gm.Repo.Conn.Query(ctx, query, queryArgs...)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("SNMP grafik geçmişi okunamadı", "SNMP chart history could not be read"))
		return
	}
	defer rows.Close()
	history := make([]GuardiumSNMPSample, 0, len(selected)*720)
	for rows.Next() {
		var item GuardiumSNMPSample
		var metricsJSON string
		if err := rows.Scan(&item.CMIP, &item.Host, &item.CollectedAt, &item.IP, &item.UnitType, &item.Status, &metricsJSON); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, L("SNMP grafik satırı okunamadı", "SNMP chart row could not be read"))
			return
		}
		_ = json.Unmarshal([]byte(metricsJSON), &item.Metrics)
		history = append(history, item)
	}
	if err := rows.Err(); err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("SNMP grafik geçmişi tamamlanamadı", "SNMP chart history could not be completed"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"history": history, "first_collected_at": first, "from": start, "to": end,
		"bucket_minutes": minutes, "sample_interval_minutes": int(guardiumSNMPSampleInterval / time.Minute),
	})
}

func (gm *GuardiumManager) exportGuardiumSNMPSeriesCSV(w http.ResponseWriter, ctx context.Context, deviceWhere string, args []any, start, end time.Time, metrics []string) {
	queryArgs := append(append([]any{}, args...), start, end)
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT collected_at, cm_ip, host, status, metrics_json
		FROM guardium_snmp_health_history WHERE `+deviceWhere+` AND collected_at >= ? AND collected_at <= ?
		ORDER BY collected_at, cm_ip, host`, queryArgs...)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("SNMP CSV geçmişi okunamadı", "SNMP CSV history could not be read"))
		return
	}
	defer rows.Close()
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="guardium-snmp-history.csv"`)
	writer := csv.NewWriter(w)
	_ = writer.Write(append([]string{"timestamp_utc", "central_manager", "device", "status"}, metrics...))
	for rows.Next() {
		var at time.Time
		var cmIP, host, status, metricsJSON string
		if rows.Scan(&at, &cmIP, &host, &status, &metricsJSON) != nil {
			continue
		}
		values := map[string]float64{}
		_ = json.Unmarshal([]byte(metricsJSON), &values)
		record := []string{at.UTC().Format(time.RFC3339Nano), safeSNMPCSVText(cmIP), safeSNMPCSVText(host), status}
		for _, metric := range metrics {
			if value, ok := values[metric]; ok {
				record = append(record, strconv.FormatFloat(value, 'f', -1, 64))
			} else {
				record = append(record, "")
			}
		}
		if writer.Write(record) != nil {
			return
		}
	}
	writer.Flush()
}

func safeSNMPCSVText(value string) string { return csvFormulaSafe(value) }

// snmpRangeStart: the start of a preset period. The largest period is the last 1 year; the old "all"/empty is also 1 year (or the first sample if it is newer). There is no
// all-time (2.0.98); anything older goes through from/to (guardiumRequestedTimeWindow).
func snmpRangeStart(rng string, first, end time.Time) (time.Time, bool) {
	switch rng {
	case "", "all", "1y":
		start := first
		if oneYear := end.Add(-time.Duration(db.MaxWindowHours) * time.Hour); start.IsZero() || start.Before(oneYear) {
			start = oneYear
		}
		return start, true
	case "24h":
		return end.Add(-24 * time.Hour), true
	case "7d":
		return end.Add(-7 * 24 * time.Hour), true
	case "30d":
		return end.Add(-30 * 24 * time.Hour), true
	case "90d":
		return end.Add(-90 * 24 * time.Hour), true
	}
	return time.Time{}, false
}
