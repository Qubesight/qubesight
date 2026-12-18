// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/qubesight/control-plane/internal/db"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/chmem"
)

// guardiumReportTargetAllowed verifies that the address of the report data source is the configured Central Manager itself or a managed unit / S-TAP collector attached to it
// (health tables: guardium_mu_health.mu_host, guardium_stap_health.collector_host). Rejects on a read error.
func (gm *GuardiumManager) guardiumReportTargetAllowed(ctx context.Context, cmIP, host string) bool {
	host = strings.TrimSpace(host)
	if host == "" || host == strings.TrimSpace(cmIP) {
		return host != ""
	}
	if gm.Repo == nil || gm.Repo.Conn == nil {
		return false
	}
	for _, q := range []string{
		"SELECT count() FROM guardium_mu_health WHERE cm_ip = ? AND mu_host = ?",
		"SELECT count() FROM guardium_stap_health WHERE cm_ip = ? AND collector_host = ?",
	} {
		var n uint64
		if err := gm.Repo.Conn.QueryRow(ctx, q, cmIP, host).Scan(&n); err == nil && n > 0 {
			return true
		}
	}
	return false
}

// CallGuardiumRESTWithBody executes an authenticated HTTP request to the Guardium REST API
// with an optional request body (e.g. POST JSON payloads for online_report).
func CallGuardiumRESTWithBody(ctx context.Context, cmIP, token, endpoint, method string, body []byte) ([]byte, int, error) {
	if !strings.HasPrefix(endpoint, "/") {
		endpoint = "/" + endpoint
	}
	fullURL := fmt.Sprintf("https://%s:8443%s", cmIP, endpoint)

	release, err := GlobalGuardiumLimiter.Acquire(ctx, cmIP)
	if err != nil {
		return nil, 0, err
	}
	defer release()

	var bodyReader io.Reader
	if len(body) > 0 {
		bodyReader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{
		CheckRedirect: rejectGuardiumRedirect,
		Timeout:       120 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: guardiumTLSConfig(),
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	return data, resp.StatusCode, err
}

type GuardiumReportParamItem struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type GuardiumReportItem struct {
	ReportName  string                    `json:"report_name"`
	Description string                    `json:"description,omitempty"`
	Category    string                    `json:"category,omitempty"`
	IsQubesight bool                      `json:"is_qubesight"`
	SavedParams []GuardiumReportParamItem `json:"saved_params,omitempty"`
	Columns     []string                  `json:"columns,omitempty"`
	TimeRange   string                    `json:"time_range,omitempty"`
	SortColumn  string                    `json:"sort_column,omitempty"`
	SortOrder   string                    `json:"sort_order,omitempty"`
	// Builtin: a ready-made template shipped with the product (even if the user has modified it); the UI shows its own reports in a separate group.
	Builtin bool `json:"builtin,omitempty"`
	// Summary: summary report (user | session | rule | exception | guardium_user); it is already grouped, so the count mode is not offered.
	Summary string `json:"summary,omitempty"`
	// Source/SourcePrompt: "ai" + sentence, if the report was created with AI (ReportDefinition.Source).
	Source       string `json:"source,omitempty"`
	SourcePrompt string `json:"source_prompt,omitempty"`
}

type GuardiumGroup struct {
	ID          int64  `json:"id"`
	Description string `json:"description"`
	Type        string `json:"type"`
	TypeID      int    `json:"type_id,omitempty"`
	MemberCount int    `json:"member_count"`
	TupleCount  int    `json:"tuple_count,omitempty"`
	Application string `json:"application,omitempty"`
}

var (
	groupsCacheMu    sync.RWMutex
	groupsCacheList  []GuardiumGroup
	groupsCacheTypes []string
	groupsCacheTime  time.Time
)

const DefaultDateTimeParamValue = "2026-01-01 00:00:00"

// isDateTimeParam checks if a parameter represents a DATETIME or TIMESTAMP field in Guardium.
func isDateTimeParam(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.ReplaceAll(n, "_", "")
	n = strings.ReplaceAll(n, "-", "")

	// Exclude duration / millisecond numeric fields
	if strings.Contains(n, "mills") || strings.Contains(n, "ms") || strings.Contains(n, "duration") || strings.Contains(n, "responsetime") {
		return false
	}

	if n == "ss" || n == "se" || n == "ts" || n == "time" || n == "date" ||
		n == "sessionstart" || n == "sessionend" || n == "sqlstart" || n == "sqlend" ||
		n == "starttime" || n == "endtime" || n == "fromdate" || n == "todate" ||
		n == "eventdate" || n == "recordtime" || n == "timestamp" || n == "sqltimestamp" ||
		n == "datetime" || strings.Contains(n, "timestamp") || strings.Contains(n, "datetime") ||
		strings.HasSuffix(n, "date") || strings.HasSuffix(n, "time") {
		return true
	}
	return false
}

// defaultParamValue returns the appropriate default value ("2026-01-01 00:00:00" or "%").
func defaultParamValue(name string) string {
	if isDateTimeParam(name) {
		return DefaultDateTimeParamValue
	}
	return "%"
}

// parseMissingParameters parses one or multiple missing parameter names from Guardium error messages.
// Examples:
// "create_online_report: One or more report parameters missing - fullsql,dbusername,source One or more report parameter is missing" -> ["fullsql", "dbusername", "source"]
// "create_online_report: One or more report parameters missing - HostnameLike One or more report parameter is missing" -> ["HostnameLike"]
// "One or more report parameters missing - HostnameLike" -> ["HostnameLike"]
func parseMissingParameters(errMsg string) []string {
	if errMsg == "" {
		return nil
	}

	var candidateStr string
	patterns := []string{
		"One or more report parameters missing - ",
		"One or more report parameter is missing - ",
		"One or more report parameter missing - ",
		"report parameters missing - ",
		"report parameter is missing - ",
		"zorunlu parametre eksik: ",
		"missing - ",
	}

	lowerMsg := strings.ToLower(errMsg)
	for _, pat := range patterns {
		lowerPat := strings.ToLower(pat)
		if idx := strings.Index(lowerMsg, lowerPat); idx != -1 {
			candidateStr = errMsg[idx+len(pat):]
			break
		}
	}

	if candidateStr == "" {
		return nil
	}

	trailingPhrases := []string{
		"One or more report parameter",
		"one or more report parameter",
		"One or more report parameters",
		"one or more report parameters",
		"report parameter is missing",
		"parameter is missing",
		"is missing",
	}
	for _, phrase := range trailingPhrases {
		if tIdx := strings.Index(strings.ToLower(candidateStr), strings.ToLower(phrase)); tIdx != -1 {
			candidateStr = candidateStr[:tIdx]
			break
		}
	}

	candidateStr = strings.TrimSpace(candidateStr)
	if candidateStr == "" {
		return nil
	}

	tokens := strings.FieldsFunc(candidateStr, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r' || r == '\t' || r == ' '
	})

	var result []string
	seen := make(map[string]bool)
	noiseWords := map[string]bool{
		"one": true, "or": true, "more": true, "report": true,
		"parameter": true, "parameters": true, "missing": true, "is": true,
		"-": true, ":": true, "the": true, "a": true, "an": true,
	}

	for _, tok := range tokens {
		tok = strings.Trim(tok, " ,:;'-_\"\t\r\n")
		if tok == "" {
			continue
		}
		if noiseWords[strings.ToLower(tok)] {
			continue
		}
		keyLower := strings.ToLower(tok)
		if !seen[keyLower] {
			seen[keyLower] = true
			result = append(result, tok)
		}
	}
	return result
}

func (gm *GuardiumManager) saveReportParam(ctx context.Context, reportName, key, value string) error {
	reportName = strings.TrimSpace(reportName)
	key = strings.TrimSpace(key)
	if reportName == "" || key == "" {
		return nil
	}
	if value == "" {
		value = defaultParamValue(key)
	}
	defer invalidateReportsCache()
	pg := gm.getDB()
	if pg == nil {
		return errNoConfigDB
	}
	_, err := pg.ExecContext(ctx, `INSERT INTO guardium_report_saved_params (report_name, param_key, param_value, updated_at) VALUES ($1, $2, $3, NOW())
		ON CONFLICT (report_name, param_key) DO UPDATE SET param_value = EXCLUDED.param_value, updated_at = NOW()`, reportName, key, value)
	return err
}

// deleteReportParams deletes the saved parameters of a report (name is case-insensitive).
func deleteReportParams(ctx context.Context, pg *sql.DB, reportName string) error {
	if pg == nil {
		return errNoConfigDB
	}
	_, err := pg.ExecContext(ctx, `DELETE FROM guardium_report_saved_params WHERE lower(report_name) = lower($1)`, reportName)
	return err
}

func (gm *GuardiumManager) getReportParams(ctx context.Context, reportName string) ([]GuardiumReportParamItem, error) {
	pg := gm.getDB()
	if pg == nil {
		return nil, errNoConfigDB
	}
	rows, err := pg.QueryContext(ctx, `SELECT param_key, param_value FROM guardium_report_saved_params WHERE report_name = $1 ORDER BY param_key`, reportName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var params []GuardiumReportParamItem
	for rows.Next() {
		var k, v string
		if rows.Scan(&k, &v) == nil {
			params = append(params, GuardiumReportParamItem{
				Key:   k,
				Value: v,
			})
		}
	}
	return params, nil
}

func (gm *GuardiumManager) getAllReportsSavedParams(ctx context.Context) (map[string][]GuardiumReportParamItem, error) {
	result := make(map[string][]GuardiumReportParamItem)
	pg := gm.getDB()
	if pg == nil {
		return result, errNoConfigDB
	}
	rows, err := pg.QueryContext(ctx, `SELECT report_name, param_key, param_value FROM guardium_report_saved_params ORDER BY report_name, param_key`)
	if err != nil {
		return result, err
	}
	defer rows.Close()

	for rows.Next() {
		var rep, k, v string
		if rows.Scan(&rep, &k, &v) == nil {
			result[rep] = append(result[rep], GuardiumReportParamItem{
				Key:   k,
				Value: v,
			})
		}
	}
	return result, nil
}

// discoverReportParameters queries Guardium REST API /restAPI/list_parameter_names_by_report_name
// to discover the exact runtime parameter names required by the report, and saves them with default values.
func (gm *GuardiumManager) discoverReportParameters(ctx context.Context, reportName string) ([]GuardiumReportParamItem, error) {
	s, err := gm.getFullSettingsRow(ctx)
	if err != nil || s == nil || s.CmIP == "" || s.APITokenEnc == "" {
		return nil, fmt.Errorf("Guardium CM entegrasyonu bulunamadı")
	}
	token, err := decryptPassword(s.APITokenEnc)
	if err != nil || token == "" {
		return nil, fmt.Errorf("Guardium API token çözülemedi")
	}

	endpoint := fmt.Sprintf("/restAPI/list_parameter_names_by_report_name?reportName=%s", url.QueryEscape(reportName))
	data, statusCode, restErr := CallGuardiumRESTWithContext(ctx, s.CmIP, token, endpoint, http.MethodGet)
	if restErr != nil {
		return nil, restErr
	}
	if statusCode >= 400 {
		return nil, fmt.Errorf("Guardium REST API error %d: %s", statusCode, string(data))
	}

	var rawNames string
	var rawObj map[string]interface{}
	if err := json.Unmarshal(data, &rawObj); err == nil {
		if s, ok := rawObj["Parameter Names"].(string); ok {
			rawNames = s
		}
	} else {
		var rawList []map[string]interface{}
		if errList := json.Unmarshal(data, &rawList); errList == nil {
			if len(rawList) > 0 {
				if s, ok := rawList[0]["Parameter Names"].(string); ok {
					rawNames = s
				}
			}
		} else {
			return nil, fmt.Errorf("param discovery JSON parse hatası: %w", err)
		}
	}

	if strings.TrimSpace(rawNames) == "" {
		return []GuardiumReportParamItem{}, nil
	}

	// System parameters to ignore as they are top-level or managed by system
	systemParams := map[string]bool{
		"query_from_date": true,
		"query_to_date":   true,
		"show_aliases":    true,
		"parallel_query":  true,
		"remote_source":   true,
		"fetch_size":      true,
		"index_from":      true,
		"sort_column":     true,
		"sort_order":      true,
	}

	parts := strings.Split(rawNames, ",")
	var result []GuardiumReportParamItem
	for _, p := range parts {
		clean := strings.TrimSpace(p)
		if clean == "" {
			continue
		}
		if systemParams[strings.ToLower(clean)] {
			continue
		}
		defVal := defaultParamValue(clean)
		result = append(result, GuardiumReportParamItem{
			Key:   clean,
			Value: defVal,
		})
		_ = gm.saveReportParam(ctx, reportName, clean, defVal)
		log.Printf("[guardium-report] Discovered parameter '%s' = '%s' for report '%s'", clean, defVal, reportName)
	}

	return result, nil
}

// GuardiumReportsParamsHandler returns saved parameters for a given report.
// If none are saved in ClickHouse yet, it dynamically discovers them from the Guardium API.
func (gm *GuardiumManager) GuardiumReportsParamsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	if r.Method == http.MethodPost {
		var req struct {
			ReportName string                    `json:"report_name"`
			Params     []GuardiumReportParamItem `json:"params"`
			Columns    []string                  `json:"columns"`
			TimeRange  string                    `json:"time_range"`
			SortColumn string                    `json:"sort_column"`
			SortOrder  string                    `json:"sort_order"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("Geçersiz istek gövdesi: ", "Invalid request body: ", err))
			return
		}
		repName := strings.TrimSpace(req.ReportName)
		if repName == "" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("report_name parametresi zorunludur", "the report_name parameter is required"))
			return
		}
		if err := gm.ReportCatalog.UpdateParams(ctx, repName, req.Params, req.Columns, &ReportViewSettings{TimeRange: req.TimeRange, SortColumn: req.SortColumn, SortOrder: req.SortOrder}); err != nil {
			writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("PostgreSQL rapor tanımı güncellenemedi: ", "The PostgreSQL report definition could not be updated: ", err))
			return
		}
		if pg := gm.getDB(); pg != nil {
			_, _ = pg.ExecContext(ctx, `DELETE FROM guardium_report_saved_params WHERE report_name = $1`, repName)
		}
		for _, p := range req.Params {
			k := strings.TrimSpace(p.Key)
			if k != "" && k != "_columns_order" {
				_ = gm.saveReportParam(ctx, repName, k, p.Value)
			}
		}
		if len(req.Columns) > 0 {
			if cData, err := json.Marshal(req.Columns); err == nil {
				_ = gm.saveReportParam(ctx, repName, "_columns_order", string(cData))
			}
		}

		invalidateReportsCache()

		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":      "success",
			"report_name": repName,
			"params":      req.Params,
			"message":     fmt.Sprintf("'%s' raporunun filtreleri başarıyla kaydedildi.", repName),
			"message_en":  fmt.Sprintf("The filters of the '%s' report were saved successfully.", repName),
		})
		return
	}

	reportName := strings.TrimSpace(r.URL.Query().Get("report_name"))
	if reportName == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("report_name parametresi zorunludur", "the report_name parameter is required"))
		return
	}

	params, err := gm.getReportParams(ctx, reportName)
	if err == nil && len(params) > 0 {
		json.NewEncoder(w).Encode(map[string]interface{}{
			"report_name": reportName,
			"params":      params,
			"source":      "saved",
		})
		return
	}

	rLower := strings.ToLower(reportName)
	customReport, err := gm.ReportCatalog.Find(ctx, reportName)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("PostgreSQL rapor tanımı okunamadı: ", "The PostgreSQL report definition could not be read: ", err))
		return
	}
	if strings.Contains(rLower, "birleşik") || strings.Contains(rLower, "unified") || customReport != nil {
		json.NewEncoder(w).Encode(map[string]interface{}{
			"report_name": reportName,
			"params":      []GuardiumReportParamItem{},
			"source":      "qubesight_internal",
		})
		return
	}

	// Not saved in ClickHouse yet -> dynamically discover from Guardium API
	discovered, discErr := gm.discoverReportParameters(ctx, reportName)
	if discErr != nil {
		log.Printf("[guardium-report] Param discovery error for '%s': %v", reportName, discErr)
		if params == nil {
			params = []GuardiumReportParamItem{}
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"report_name": reportName,
			"params":      params,
			"source":      "empty",
		})
		return
	}
	if discovered == nil {
		discovered = []GuardiumReportParamItem{}
	}

	json.NewEncoder(w).Encode(map[string]interface{}{
		"report_name": reportName,
		"params":      discovered,
		"source":      "discovered",
	})
}

// fetchGuardiumGroups retrieves groups from Guardium REST API (/restAPI/group) with an in-memory cache.
func (gm *GuardiumManager) fetchGuardiumGroups(ctx context.Context, forceRefresh bool) ([]GuardiumGroup, []string, error) {
	groupsCacheMu.RLock()
	if !forceRefresh && len(groupsCacheList) > 0 && time.Since(groupsCacheTime) < 10*time.Minute {
		list := groupsCacheList
		types := groupsCacheTypes
		groupsCacheMu.RUnlock()
		return list, types, nil
	}
	groupsCacheMu.RUnlock()

	s, err := gm.getFullSettingsRow(ctx)
	if err != nil || s == nil || s.CmIP == "" || s.APITokenEnc == "" {
		return nil, nil, fmt.Errorf("Guardium CM entegrasyonu bulunamadı")
	}
	token, err := decryptPassword(s.APITokenEnc)
	if err != nil || token == "" {
		return nil, nil, fmt.Errorf("Guardium API token çözülemedi")
	}

	data, statusCode, restErr := CallGuardiumRESTWithContext(ctx, s.CmIP, token, "/restAPI/group", http.MethodGet)
	if restErr != nil {
		return nil, nil, restErr
	}
	if statusCode >= 400 {
		return nil, nil, fmt.Errorf("Guardium REST API error %d: %s", statusCode, string(data))
	}

	type rawGroup struct {
		ID           int64       `json:"id"`
		Description  string      `json:"description"`
		Type         string      `json:"type"`
		TypeID       interface{} `json:"typeId"`
		MemberCount  interface{} `json:"memberCount"`
		TupleCount   interface{} `json:"tupleCount"`
		Application  string      `json:"application"`
		Application3 string      `json:"appplication"`
	}

	var rawList []rawGroup
	if err := json.Unmarshal(data, &rawList); err != nil {
		return nil, nil, fmt.Errorf("group JSON parse hatası: %w", err)
	}

	toInt := func(v interface{}) int {
		switch val := v.(type) {
		case float64:
			return int(val)
		case int:
			return val
		case int64:
			return int(val)
		case string:
			var i int
			fmt.Sscanf(val, "%d", &i)
			return i
		default:
			return 0
		}
	}

	var groups []GuardiumGroup
	typeSet := make(map[string]bool)

	for _, rg := range rawList {
		desc := strings.TrimSpace(rg.Description)
		if desc == "" {
			continue
		}
		app := rg.Application
		if app == "" {
			app = rg.Application3
		}
		grpType := strings.TrimSpace(rg.Type)
		if grpType != "" {
			typeSet[grpType] = true
		}
		groups = append(groups, GuardiumGroup{
			ID:          rg.ID,
			Description: desc,
			Type:        grpType,
			TypeID:      toInt(rg.TypeID),
			MemberCount: toInt(rg.MemberCount),
			TupleCount:  toInt(rg.TupleCount),
			Application: strings.TrimSpace(app),
		})
	}

	sort.Slice(groups, func(i, j int) bool {
		return strings.ToLower(groups[i].Description) < strings.ToLower(groups[j].Description)
	})

	var types []string
	for t := range typeSet {
		types = append(types, t)
	}
	sort.Strings(types)

	groupsCacheMu.Lock()
	groupsCacheList = groups
	groupsCacheTypes = types
	groupsCacheTime = time.Now()
	groupsCacheMu.Unlock()

	return groups, types, nil
}

var reportTablesOnce sync.Once

// ensureGuardiumReportTables creates the necessary ClickHouse tables for reports if they do not exist.
func (gm *GuardiumManager) ensureGuardiumReportTables(ctx context.Context) error {
	var initErr error
	reportTablesOnce.Do(func() {
		sql1 := `CREATE TABLE IF NOT EXISTS guardium_reports (
			report_name String,
			description String DEFAULT '',
			category String DEFAULT '',
			is_qubesight UInt8 DEFAULT 0,
			sync_status LowCardinality(String) DEFAULT 'synced',
			last_sync_at DateTime DEFAULT now(),
			created_at DateTime DEFAULT now(),
			updated_at DateTime DEFAULT now()
		) ENGINE = ReplacingMergeTree(updated_at)
		PRIMARY KEY (report_name)
		ORDER BY (report_name);`

		if err := gm.Repo.Conn.Exec(ctx, sql1); err != nil {
			initErr = fmt.Errorf("guardium_reports tablosu oluşturulamadı: %w", err)
			return
		}

		// Kaydedilen rapor parametreleri PostgreSQL'dedir (guardium_report_saved_params).
	})
	return initErr
}

// syncReportsFromGuardium fetches all reports from Guardium CM and saves them to ClickHouse.
func (gm *GuardiumManager) syncReportsFromGuardium(ctx context.Context) (int, error) {
	_ = gm.ensureGuardiumReportTables(ctx)

	s, err := gm.getFullSettingsRow(ctx)
	if err != nil || s == nil || s.CmIP == "" || s.APITokenEnc == "" {
		return 0, fmt.Errorf("Guardium CM entegrasyonu bulunamadı")
	}

	token, err := decryptPassword(s.APITokenEnc)
	if err != nil || token == "" {
		return 0, fmt.Errorf("Guardium API token çözülemedi")
	}

	data, statusCode, restErr := CallGuardiumRESTWithContext(ctx, s.CmIP, token, "/restAPI/list_all_reports", http.MethodGet)
	if restErr != nil {
		return 0, fmt.Errorf("Guardium REST API bağlantı hatası: %w", restErr)
	}
	if statusCode >= 400 {
		return 0, fmt.Errorf("Guardium REST API HTTP %d döndürdü: %s", statusCode, string(data))
	}

	var reportsToInsert []GuardiumReportItem
	seen := make(map[string]bool)

	addReport := func(name, desc, cat string) {
		tName := strings.TrimSpace(name)
		if tName == "" {
			return
		}
		key := strings.ToLower(tName)
		if seen[key] {
			return
		}
		seen[key] = true
		reportsToInsert = append(reportsToInsert, GuardiumReportItem{
			ReportName:  tName,
			Description: strings.TrimSpace(desc),
			Category:    strings.TrimSpace(cat),
			IsQubesight: strings.HasPrefix(key, "qubesight"),
		})
	}

	// Always guarantee core Qubesight reports
	addReport("Qubesight Full Sql", "Qubesight tam SQL aktiviteleri, komutlar, nesneler, kullanıcı ve istemci denetim raporu.", "Security")
	addReport("Qubesight Sessions", "Tüm oturum bağlantıları, istemci/sunucu bilgileri ve oturum süresi denetim raporu.", "Audit")
	addReport("Qubesight Guardium Logins", "Veritabanı oturum açma, login/logout ve kimlik doğrulama aktiviteleri.", "Authentication")

	var rawArr []interface{}
	if err := json.Unmarshal(data, &rawArr); err == nil {
		for _, item := range rawArr {
			switch v := item.(type) {
			case string:
				addReport(v, "", "")
			case map[string]interface{}:
				name := extractReportName(v)
				if name != "" {
					desc := extractReportField(v, []string{"Description", "description", "Report Description", "report_description"})
					cat := extractReportField(v, []string{"Category", "category", "Report Category", "report_category"})
					addReport(name, desc, cat)
				}
			}
		}
	} else {
		var rawObj map[string]interface{}
		if err := json.Unmarshal(data, &rawObj); err == nil {
			for _, val := range rawObj {
				if arr, ok := val.([]interface{}); ok {
					for _, item := range arr {
						switch v := item.(type) {
						case string:
							addReport(v, "", "")
						case map[string]interface{}:
							name := extractReportName(v)
							if name != "" {
								desc := extractReportField(v, []string{"Description", "description", "Report Description"})
								cat := extractReportField(v, []string{"Category", "category", "Report Category"})
								addReport(name, desc, cat)
							}
						}
					}
				}
			}
		}
	}

	now := time.Now()
	batch, err := gm.Repo.Conn.PrepareBatch(ctx, "INSERT INTO guardium_reports (report_name, description, category, is_qubesight, sync_status, last_sync_at, updated_at)")
	if err == nil {
		for _, rep := range reportsToInsert {
			isQ := uint8(0)
			if rep.IsQubesight {
				isQ = 1
			}
			_ = batch.Append(rep.ReportName, rep.Description, rep.Category, isQ, "synced", now, now)
		}
		_ = batch.Send()
	}

	log.Printf("[guardium-reports] Sync succeeded: %d reports saved to ClickHouse", len(reportsToInsert))
	invalidateReportsCache()
	return len(reportsToInsert), nil
}

var (
	reportsListCacheMu   sync.RWMutex
	reportsListCacheJSON []byte
	reportsListETag      string
	reportsListCacheTime time.Time

	datasourcesCacheMu   sync.RWMutex
	datasourcesCacheList []map[string]interface{}
	datasourcesCacheTime time.Time
)

func invalidateReportsCache() {
	reportsListCacheMu.Lock()
	reportsListCacheJSON = nil
	reportsListETag = ""
	reportsListCacheTime = time.Time{}
	reportsListCacheMu.Unlock()

	datasourcesCacheMu.Lock()
	datasourcesCacheList = nil
	datasourcesCacheTime = time.Time{}
	datasourcesCacheMu.Unlock()

}

func (gm *GuardiumManager) getReportDatasources(ctx context.Context, s *GuardiumFullSettings, forceRefresh bool) []map[string]interface{} {
	datasourcesCacheMu.RLock()
	if !forceRefresh && len(datasourcesCacheList) > 0 && time.Since(datasourcesCacheTime) < 5*time.Minute {
		cached := datasourcesCacheList
		datasourcesCacheMu.RUnlock()
		return cached
	}
	datasourcesCacheMu.RUnlock()

	var datasources []map[string]interface{}

	// ALL sources in global_db_activity_logs (restore + live + filebeat
	// + kafka) - all are written to the same table in the same standard; the "qubesight:all"
	// pool and the per-source sub data sources are produced from this list.
	totalAllCount := uint64(0)
	var subSources []map[string]interface{}
	if aRows, aErr := gm.Repo.Conn.Query(ctx, `
		SELECT
			if(`+db.CWLHistorySourceSQL+`, substring(source, 10), source) AS lsrc,
			count() AS cnt,
			formatDateTime(min(sql_timestamp), '%Y-%m-%d') AS min_d,
			formatDateTime(max(sql_timestamp), '%Y-%m-%d') AS max_d
		FROM global_db_activity_logs
		WHERE source != ''
		GROUP BY lsrc
		ORDER BY cnt DESC`); aErr == nil {
		// The CloudWatch Logs history import (backfill:cloudwatch:<name>) is a single data source with the integration's live source (one logical source, two labels).
		defer aRows.Close()
		for aRows.Next() {
			var src, minD, maxD string
			var cnt uint64
			if aRows.Scan(&src, &cnt, &minD, &maxD) == nil {
				totalAllCount += cnt
				cleanName := src
				label, labelEN := "", ""
				status := "online"
				unitType := "Qubesight Log Source"
				switch {
				case strings.HasPrefix(src, "restore:"):
					cleanName = strings.TrimPrefix(src, "restore:")
					label = fmt.Sprintf("Qubesight: %s (%s kayıt, %s - %s)", cleanName, formatNumberWithDots(cnt), minD, maxD)
					labelEN = fmt.Sprintf("Qubesight: %s (%s records, %s - %s)", cleanName, formatNumberWithCommas(cnt), minD, maxD)
					status = "restored"
					unitType = "Restored Archive"
				case strings.HasPrefix(src, "filebeat:"):
					cleanName = strings.TrimPrefix(src, "filebeat:")
					label = fmt.Sprintf("Filebeat: %s (%s kayıt, %s - %s)", cleanName, formatNumberWithDots(cnt), minD, maxD)
					labelEN = fmt.Sprintf("Filebeat: %s (%s records, %s - %s)", cleanName, formatNumberWithCommas(cnt), minD, maxD)
					unitType = "Filebeat (MongoDB/Couchbase Audit)"
				case strings.HasPrefix(src, "live:"), strings.HasPrefix(src, "backfill:"):
					cleanName = strings.TrimPrefix(strings.TrimPrefix(src, "backfill:"), "live:")
					label = fmt.Sprintf("Canlı: %s (%s kayıt, %s - %s)", cleanName, formatNumberWithDots(cnt), minD, maxD)
					labelEN = fmt.Sprintf("Live: %s (%s records, %s - %s)", cleanName, formatNumberWithCommas(cnt), minD, maxD)
					unitType = "Live Collector"
				default:
					// kafka:raw-db-logs (syslog pipeline) and other possible prefixes
					label = fmt.Sprintf("Syslog/Kafka: %s (%s kayıt, %s - %s)", src, formatNumberWithDots(cnt), minD, maxD)
					labelEN = fmt.Sprintf("Syslog/Kafka: %s (%s records, %s - %s)", src, formatNumberWithCommas(cnt), minD, maxD)
					unitType = "Syslog Kafka Hat"
				}
				subSources = append(subSources, map[string]interface{}{
					"id":           "qubesight:" + src,
					"type":         "qubesight",
					"ip":           "qubesight:" + src,
					"host":         cleanName,
					"name":         label,
					"name_en":      labelEN,
					"status":       status,
					"unit_type":    unitType,
					"record_count": cnt,
					"min_date":     minD,
					"max_date":     maxD,
				})
			}
		}
	}

	if totalAllCount > 0 {
		allLabel := fmt.Sprintf("Qubesight: Tüm Loglar — restore + canlı + filebeat (%s kayıt)", formatNumberWithDots(totalAllCount))
		allLabelEN := fmt.Sprintf("Qubesight: All Logs — restore + live + filebeat (%s records)", formatNumberWithCommas(totalAllCount))
		datasources = append(datasources, map[string]interface{}{
			"id":           "qubesight:all",
			"type":         "qubesight",
			"ip":           "qubesight:all",
			"host":         "Qubesight ClickHouse",
			"name":         allLabel,
			"name_en":      allLabelEN,
			"status":       "online",
			"unit_type":    "Qubesight ClickHouse",
			"record_count": totalAllCount,
		})
		datasources = append(datasources, subSources...)
	}

	if s != nil && s.CmIP != "" {
		datasources = append(datasources, map[string]interface{}{
			"id":        "cm:" + s.CmIP,
			"type":      "cm",
			"ip":        s.CmIP,
			"host":      s.CmIP,
			"name":      fmt.Sprintf("Central Manager (%s)", s.CmIP),
			"status":    "connected",
			"unit_type": "Central Manager",
		})

		if rows, err := gm.Repo.Conn.Query(ctx, `
			SELECT mu_host, argMax(mu_ip, timestamp), argMax(status, timestamp), argMax(unit_type, timestamp)
			FROM guardium_mu_health
			WHERE cm_ip = ?
			GROUP BY mu_host`, s.CmIP); err == nil {
			defer rows.Close()
			for rows.Next() {
				var host, ip, status, unitType string
				if rows.Scan(&host, &ip, &status, &unitType) == nil {
					if ip == "" {
						ip = host
					}
					label := fmt.Sprintf("Kolektör: %s (%s)", host, ip)
					labelEN := fmt.Sprintf("Collector: %s (%s)", host, ip)
					datasources = append(datasources, map[string]interface{}{
						"id":        "col:" + ip,
						"type":      "collector",
						"ip":        ip,
						"host":      host,
						"name":      label,
						"name_en":   labelEN,
						"status":    status,
						"unit_type": unitType,
					})
				}
			}
		}
	}

	datasourcesCacheMu.Lock()
	datasourcesCacheList = datasources
	datasourcesCacheTime = time.Now()
	datasourcesCacheMu.Unlock()

	return datasources
}

// GuardiumReportsListHandler lists reports from ClickHouse (guardium_reports table).
// If empty and integration is present, it auto-syncs once.
// Results are cached in-memory and served with ETag/304 support for sub-millisecond responses.
func (gm *GuardiumManager) GuardiumReportsListHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")

	forceRefresh := r.URL.Query().Get("refresh") == "true" || r.URL.Query().Get("_t") != ""
	clientETag := r.Header.Get("If-None-Match")

	if !forceRefresh {
		reportsListCacheMu.RLock()
		if len(reportsListCacheJSON) > 0 && time.Since(reportsListCacheTime) < 10*time.Minute {
			cachedJSON := reportsListCacheJSON
			eTag := reportsListETag
			reportsListCacheMu.RUnlock()

			w.Header().Set("ETag", eTag)
			if clientETag != "" && clientETag == eTag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(cachedJSON)
			return
		}
		reportsListCacheMu.RUnlock()
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	_ = gm.ensureGuardiumReportTables(ctx)

	s, _ := gm.getFullSettingsRow(ctx)
	hasIntegration := s != nil && s.CmIP != "" && s.APITokenEnc != ""

	// Check if refresh parameter is requested
	if forceRefresh && hasIntegration {
		_, _ = gm.syncReportsFromGuardium(ctx)
	}

	var totalDBCount uint64
	_ = gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM guardium_reports FINAL").Scan(&totalDBCount)

	// If 0 reports in DB but integration exists, auto sync once
	if totalDBCount == 0 && hasIntegration {
		log.Printf("[guardium-reports] the report table is empty, starting the automatic first sync...")
		_, _ = gm.syncReportsFromGuardium(ctx)
		_ = gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM guardium_reports FINAL").Scan(&totalDBCount)
	}

	savedParamsMap, _ := gm.getAllReportsSavedParams(ctx)

	deletedReports, err := gm.ReportCatalog.Deleted(ctx)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("PostgreSQL rapor kataloğu okunamadı: ", "The PostgreSQL report catalog could not be read: ", err))
		return
	}

	var qubesightReports []GuardiumReportItem
	var otherReports []GuardiumReportItem

	rows, err := gm.Repo.Conn.Query(ctx, `
		SELECT report_name, description, category, is_qubesight
		FROM guardium_reports FINAL
		ORDER BY is_qubesight DESC, report_name ASC`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var rep GuardiumReportItem
			var isQ uint8
			if err := rows.Scan(&rep.ReportName, &rep.Description, &rep.Category, &isQ); err == nil {
				if deletedReports[strings.ToLower(strings.TrimSpace(rep.ReportName))] {
					continue
				}
				rep.IsQubesight = isQ == 1
				rep.SavedParams = savedParamsMap[rep.ReportName]
				if rep.IsQubesight {
					qubesightReports = append(qubesightReports, rep)
				} else {
					otherReports = append(otherReports, rep)
				}
			}
		}
	}

	// Default Qubesight reports
	ensureCoreReport := func(name, desc, cat string, cols []string) {
		if deletedReports[strings.ToLower(strings.TrimSpace(name))] {
			return
		}
		for i, q := range qubesightReports {
			if strings.EqualFold(q.ReportName, name) {
				if len(qubesightReports[i].Columns) == 0 {
					qubesightReports[i].Columns = cols
				}
				if len(qubesightReports[i].SavedParams) == 0 && len(savedParamsMap[name]) > 0 {
					qubesightReports[i].SavedParams = savedParamsMap[name]
				}
				return
			}
		}
		var cleanParams []GuardiumReportParamItem
		if pList, ok := savedParamsMap[name]; ok {
			for _, p := range pList {
				if p.Key == "_columns_order" && p.Value != "" {
					var savedCols []string
					if err := json.Unmarshal([]byte(p.Value), &savedCols); err == nil && len(savedCols) > 0 {
						cols = savedCols
					}
				} else {
					cleanParams = append(cleanParams, p)
				}
			}
		}
		item := GuardiumReportItem{
			ReportName:  name,
			Description: desc,
			Category:    cat,
			IsQubesight: true,
			SavedParams: cleanParams,
			Columns:     cols,
		}
		qubesightReports = append([]GuardiumReportItem{item}, qubesightReports...)
	}
	ensureCoreReport(
		"Qubesight Birleşik Rapor (Sessions + Full SQL)",
		"Full SQL sorguları ile oturum (Sessions) bağlantılarını Session ID üzerinde birleştiren kapsamlı denetim raporu.",
		"Security & Audit",
		[]string{"Session ID", "Timestamp", "Full Sql", "SQL Verb", "Object Name", "Succeeded", "Access Rule Description", "Client IP", "Client Host Name", "Client Port", "Server IP", "Server Host Name", "Server Port", "DB User Name", "OS User", "Database Name", "Service Name", "Source Program", "Session Start", "Session End", "Session Ignored", "Uid Chain", "Server Type", "[QS] Source (Archive)"},
	)
	ensureCoreReport(
		"Qubesight Guardium Logins",
		"Veritabanı oturum açma, login/logout ve kimlik doğrulama aktiviteleri.",
		"Authentication",
		[]string{"Timestamp", "Client IP", "Client Host Name", "DB User Name", "OS User", "Server IP", "Server Host Name", "Database Name", "Service Name", "Login Succeeded", "Source Program", "[QS] Source (Archive)"},
	)
	ensureCoreReport(
		"Qubesight Sessions",
		"Tüm oturum bağlantıları, istemci/sunucu bilgileri ve oturum süresi denetim raporu.",
		"Audit",
		[]string{"Session ID", "Timestamp", "Session Start", "Session End", "Client IP", "Client Host Name", "OS User", "Source Program", "Server IP", "Sender IP", "DB User Name", "Service Name", "Database Name", "Session Ignored", "Uid Chain", "Login Succeeded", "Client Port", "Server Port", "Server Type", "[QS] Source (Archive)"},
	)
	ensureCoreReport(
		"Qubesight Full Sql",
		"Qubesight tam SQL aktiviteleri, komutlar, nesneler, kullanıcı ve istemci denetim raporu.",
		"Security",
		[]string{"Session ID", "Timestamp", "Full Sql", "SQL Verb", "Object Name", "Succeeded", "Access Rule Description", "[QS] Source (Archive)"},
	)

	// Load any custom report definitions created by users (e.g. from /create-report)
	customDefs, err := gm.ReportCatalog.List(ctx)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("PostgreSQL rapor tanımları okunamadı: ", "The PostgreSQL report definitions could not be read: ", err))
		return
	}
	for _, cd := range customDefs {
		if strings.TrimSpace(cd.Name) == "" || deletedReports[strings.ToLower(strings.TrimSpace(cd.Name))] {
			continue
		}
		exists := false
		for _, q := range qubesightReports {
			if strings.EqualFold(q.ReportName, cd.Name) {
				exists = true
				break
			}
		}
		if !exists {
			desc := cd.Description
			if desc == "" {
				desc = fmt.Sprintf("Kullanıcı tanımlı özel rapor (%d seçili kolon).", len(cd.Columns))
			}
			colLabels := make([]string, 0, len(cd.Columns))
			for _, c := range cd.Columns {
				lbl := qubesightColumnLabels[c]
				if lbl == "" {
					lbl = c
				}
				colLabels = append(colLabels, lbl)
			}
			params := cd.SavedParams
			if len(params) == 0 {
				params = savedParamsMap[cd.Name]
			}
			item := GuardiumReportItem{
				ReportName:  cd.Name,
				Description: desc,
				Category:    reportCategoryOrDefault(cd.Category),
				IsQubesight: true,
				SavedParams: params,
				Columns:     cd.Columns,
			}
			item.Source, item.SourcePrompt = cd.Source, cd.SourcePrompt
			qubesightReports = append(qubesightReports, item)
		}
	}

	filteredReports := append(qubesightReports, otherReports...)
	datasources := gm.getReportDatasources(ctx, s, forceRefresh)

	cmIP := ""
	if s != nil {
		cmIP = s.CmIP
	}

	respMap := map[string]interface{}{
		"has_integration": hasIntegration,
		"cm_ip":           cmIP,
		"datasources":     datasources,
		"qubesight_count": len(qubesightReports),
		"other_count":     len(otherReports),
		"total_found":     len(filteredReports),
		"reports":         filteredReports,
	}

	jsonBytes, err := json.Marshal(respMap)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "JSON serialization error")
		return
	}

	eTag := fmt.Sprintf("\"rep-%x-%d\"", md5.Sum(jsonBytes), len(filteredReports))

	reportsListCacheMu.Lock()
	reportsListCacheJSON = jsonBytes
	reportsListETag = eTag
	reportsListCacheTime = time.Now()
	reportsListCacheMu.Unlock()

	w.Header().Set("ETag", eTag)
	if clientETag != "" && clientETag == eTag {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(jsonBytes)
}

func extractReportName(m map[string]interface{}) string {
	keys := []string{
		"Report Name", "reportName", "ReportName", "report_name",
		"Name", "name", "Report Title", "reportTitle",
	}
	for _, k := range keys {
		if val, ok := m[k]; ok && val != nil {
			if s, ok := val.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func extractReportField(m map[string]interface{}, keys []string) string {
	for _, k := range keys {
		if val, ok := m[k]; ok && val != nil {
			if s, ok := val.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

var clickhouseColumnAliases = map[string]string{
	"guardium_raw_time":       "sql_timestamp",
	"guardium raw time":       "sql_timestamp",
	"raw_time":                "sql_timestamp",
	"timestamp (zaman)":       "sql_timestamp",
	"timestamp":               "sql_timestamp",
	"zaman":                   "sql_timestamp",
	"command class":           "command_class",
	"commandclass":            "command_class",
	"time":                    "sql_timestamp",
	"time_mills":              "sql_timestamp",
	"time mills":              "sql_timestamp",
	"[qs] time mills":         "sql_timestamp",
	"response_time_ms_":       "response_time",
	"response_time_ms":        "response_time",
	"response time (ms)":      "response_time",
	"yanıt süresi (ms)":       "response_time",
	"bind_variables":          "bind_var_val",
	"bind_variable":           "bind_var_val",
	"bind variables":          "bind_var_val",
	"bind değişkenleri":       "bind_var_val",
	"full_sql":                "sql_query",
	"full_sql_query":          "sql_query",
	"full sql":                "sql_query",
	"sql_verb":                "verb",
	"sql verb":                "verb",
	"object_name":             "objects",
	"object name":             "objects",
	"login_succeeded":         "login_succeeded",
	"login succeeded":         "login_succeeded",
	"db_user_name":            "db_user",
	"db user name":            "db_user",
	"client_host_name":        "client_hostname",
	"client host name":        "client_hostname",
	"server_host_name":        "server_hostname",
	"server host name":        "server_hostname",
	"access_rule_description": "rule_description",
	"access rule description": "rule_description",
	"source_archive":          "source",
	"source (archive)":        "source",
	"[qs] source (archive)":   "source",
}

func sanitizeReportColumnKey(col string) string {
	clean := strings.TrimSpace(col)
	if clean == "" {
		return ""
	}
	lower := strings.ToLower(clean)
	if canonical, ok := clickhouseColumnAliases[lower]; ok {
		return canonical
	}
	if _, ok := qubesightColumnLabels[lower]; ok {
		return lower
	}
	formatted := strings.ReplaceAll(lower, " ", "_")
	formatted = strings.ReplaceAll(formatted, "-", "_")
	if canonical, ok := clickhouseColumnAliases[formatted]; ok {
		return canonical
	}
	if _, ok := qubesightColumnLabels[formatted]; ok {
		return formatted
	}
	return lower
}

var qubesightColumnLabels = map[string]string{
	"sql_timestamp":        "SQL Timestamp",
	"sql_query":            "Full Sql",
	"verb":                 "SQL Verb",
	"objects":              "Object Name",
	"object_type":          "Object Type",
	"succeeded":            "Succeeded",
	"login_succeeded":      "Login Succeeded",
	"error":                "Error",
	"rule_description":     "Access Rule Description",
	"rule_id":              "Rule ID",
	"severity":             "Severity",
	"violation_id":         "Violation ID",
	"classification":       "Classification",
	"category":             "Category",
	"client_ip":            "Client IP",
	"analyzed_client_ip":   "Analyzed Client IP",
	"client_port":          "Client Port",
	"client_hostname":      "Client Host Name",
	"client_mac":           "Client MAC",
	"server_ip":            "Server IP",
	"server_port":          "Server Port",
	"server_hostname":      "Server Host Name",
	"server_type":          "Server Type",
	"sender_ip":            "Sender IP",
	"service_name":         "Service Name",
	"network_protocol":     "Network Protocol",
	"db_protocol":          "DB Protocol",
	"db_protocol_version":  "DB Protocol Version",
	"db_user":              "DB User Name",
	"current_db_user":      "Current DB User",
	"os_user":              "OS User",
	"app_user_name":        "App User Name",
	"end_user":             "End User",
	"cics_user":            "CICS User",
	"db_name":              "Database Name",
	"source_program":       "Source Program",
	"process_id":           "Process ID",
	"session_id":           "Session ID",
	"session_start":        "Session Start",
	"session_end":          "Session End",
	"session_ignored":      "Session Ignored",
	"uid_chain":            "Uid Chain",
	"compressed_uid_chain": "Compressed UID Chain",
	"construct_id":         "Construct ID",
	"response_time":        "Response Time (ms)",
	"records_affected":     "Records Affected",
	"response_length":      "Response Length",
	"returned_data_count":  "Returned Data Count",
	"bind_var_val":         "Bind Variables Values",
	"source":               "[QS] Source (Archive)",
	"request_type":         "Request Type",
	"received_at":          "[QS] Received At",
	"affected_tables":      "[QS] Affected Tables",
	"affected_columns":     "[QS] Affected Columns",
	"ims_part_area":        "IMS Partition Area",
	"client_wrkstn":        "Client Workstation",
	"client_acctng":        "Client Accounting",
	"authorization_code":   "Authorization Code",
	"client_applname":      "Client Application Name",
	"unit_of_work":         "Unit of Work",
	"subject_tag":          "Subject Tag",
	"app_event_type":       "App Event Type",
	"event_date":           "Event Date",
	"event_value_num":      "Event Value Num",
	"event_value_str":      "Event Value Str",
	"event_count":          "Event Count",
	"policy_name":          "Policy Name",
	"verdict":              "Verdict",
	"access_id":            "Access ID",
	"collector_id":         "Collector ID",
	"original_timezone":    "Original Time Zone",
	"guardium_gid":         "Guardium GID (Source Unit)",
	"command_class":        "Command Class",
}

type GuardiumReportExecuteRequest struct {
	CmIP           string                 `json:"cm_ip"`
	TargetIP       string                 `json:"target_ip"`
	DatasourceType string                 `json:"datasource_type"`
	DatasourceName string                 `json:"datasource_name"`
	ReportName     string                 `json:"report_name"`
	FromDate       string                 `json:"from_date"`
	ToDate         string                 `json:"to_date"`
	FetchSize      int                    `json:"fetch_size"`
	IndexFrom      int                    `json:"index_from"`
	Parameters     map[string]interface{} `json:"parameters"`
	Search         string                 `json:"search"`
	SortColumn     string                 `json:"sort_column"`
	SortOrder      string                 `json:"sort_order"`
	FullSQLOnly    bool                   `json:"full_sql_only"`
	CountOnly      bool                   `json:"count_only"`
	// GroupBy: count mode (user | object | database | server | client | program | operation; report_aggregate.go). If empty, the row list.
	GroupBy string `json:"group_by,omitempty"`
	// Progressive: the first page in progressive mode (report_progressive.go). ScanResume: the boundary where the previous partial result stopped (UTC, with milliseconds;
	// the new end in descending order, the new start in ascending).
	Progressive bool   `json:"progressive,omitempty"`
	ScanResume  string `json:"scan_resume,omitempty"`
	// ToExclusive: the end of the range is not included ([from, to)). Used by the consecutive windows of a report alarm and the alarm's "Open report" link:
	// an event on the boundary is not counted in two windows, and the link gives the rows the alarm counted (2.0.139, docs/REPORT_BASED_ALERTS.md).
	ToExclusive bool `json:"to_exclusive,omitempty"`
}

func normalizeGuardiumDate(dateStr string, defaultTime time.Time) string {
	s := strings.TrimSpace(dateStr)
	if s == "" {
		return defaultTime.UTC().Format("2006-01-02 15:04:05")
	}
	// Try RFC3339Nano / ISO 8601 with milliseconds
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC().Format("2006-01-02 15:04:05")
	}
	// Try standard RFC3339 / ISO 8601
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC().Format("2006-01-02 15:04:05")
	}
	// Legacy clients sent timezone-less browser-local values. Interpret those in
	// the server's configured local zone, then convert to ClickHouse UTC.
	// Try datetime-local format "2006-01-02T15:04:05"
	if t, err := time.ParseInLocation("2006-01-02T15:04:05", s, time.Local); err == nil {
		return t.UTC().Format("2006-01-02 15:04:05")
	}
	// Try datetime-local format "2006-01-02T15:04"
	if t, err := time.ParseInLocation("2006-01-02T15:04", s, time.Local); err == nil {
		return t.UTC().Format("2006-01-02 15:04:05")
	}
	// Try "2006-01-02 15:04:05"
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.Local); err == nil {
		return t.UTC().Format("2006-01-02 15:04:05")
	}
	// Try "2006-01-02 15:04"
	if t, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local); err == nil {
		return t.UTC().Format("2006-01-02 15:04:05")
	}
	// Try date only "2006-01-02"
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t.UTC().Format("2006-01-02 15:04:05")
	}
	return s
}

// GuardiumReportsExecuteHandler runs an online report on Guardium CM/Collector via /restAPI/online_report.
// Report execute result cache: when the same report + date + parameters + page is
// run again it returns instantly (the "click" feel of clicking a report in the UI). When activity data is
// changed in bulk it is cleared with InvalidateReportExecCache.
var (
	reportExecCacheMu sync.RWMutex
	reportExecCache   = map[string]reportExecCacheEntry{}
)

type reportExecCacheEntry struct {
	body      []byte
	createdAt time.Time
}

const reportExecCacheTTL = 30 * time.Second

func getCachedReportExec(key string) ([]byte, bool) {
	reportExecCacheMu.RLock()
	defer reportExecCacheMu.RUnlock()
	e, ok := reportExecCache[key]
	if !ok || time.Since(e.createdAt) > reportExecCacheTTL {
		return nil, false
	}
	return e.body, true
}

func putCachedReportExec(key string, body []byte) {
	reportExecCacheMu.Lock()
	defer reportExecCacheMu.Unlock()
	if len(reportExecCache) > 200 {
		reportExecCache = map[string]reportExecCacheEntry{} // basit budama
	}
	reportExecCache[key] = reportExecCacheEntry{body: body, createdAt: time.Now()}
}

// InvalidateReportExecCache drops the report caches when global_db_activity_logs is changed in bulk: execute results, exact counts,
// the generation of running count jobs (a count that started with old data does not write its result) and the count snapshots persisted before this moment.
// Callers: retention/disk-guard partition drop (LifecycleService.drop), the ClickHouse restore on disaster recovery, reload from the locked
// store (rehydrate), Guardium archive file restore + live copy merge, and the retroactive delete of the ingest policy.
// The caches are in-process: on other nodes of the cluster they drop by themselves within 30 s at most (cache lifetime).
func InvalidateReportExecCache() {
	bumpTableGen() // table generation (coldtier_tableread.go): the watcher snapshot is not used after this moment, the watcher is woken
	clearReportCaches()
}

// clearReportCaches: drops only the report caches (does not touch the table generation).
func clearReportCaches() {
	reportExecCacheMu.Lock()
	reportExecCache = map[string]reportExecCacheEntry{}
	reportExecCacheMu.Unlock()
	exactReportCounts.clear()
	reportCountJobs.clear()
	hybridCounts.clear()
	reportCachesClearedAt.Store(time.Now().UnixNano())
}

// captureResponseWriter records the response written by the downstream to cache it.
type captureResponseWriter struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (c *captureResponseWriter) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *captureResponseWriter) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	c.buf.Write(b)
	return c.ResponseWriter.Write(b)
}

func (gm *GuardiumManager) GuardiumReportsExecuteHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST yöntemi gerekli", "POST method required"))
		return
	}
	r = r.WithContext(withReqMemo(r.Context())) // per-request metadata memo (report_request_memo.go)
	gm.refreshDisplayZone(r.Context())

	var req GuardiumReportExecuteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("Geçersiz istek gövdesi: ", "Invalid request body: ", err))
		return
	}
	if strings.TrimSpace(req.ReportName) == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("report_name alanı zorunludur", "the report_name field is required"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	// 2.0.140: the old name of a report merged into a surviving one (old link, API client, saved delivery) runs the surviving report.
	if gm.ReportCatalog != nil {
		if target, ok := gm.ReportCatalog.ResolveAlias(ctx, req.ReportName); ok {
			req.ReportName = target
		}
	}

	targetIP := strings.TrimSpace(req.TargetIP)
	if targetIP == "" {
		targetIP = strings.TrimSpace(req.CmIP)
	}

	datasourceName := req.DatasourceName
	if datasourceName == "" {
		datasourceName = targetIP
	}

	now := time.Now()
	fromStr := normalizeGuardiumDate(req.FromDate, now.Add(-24*time.Hour))
	toStr := normalizeGuardiumDate(req.ToDate, now)
	if req.ToExclusive {
		// sql_timestamp is DateTime64(3): "<= to - 1 ms" and "< to" are the same. A millisecond text passes through Go's "2006-01-02 15:04:05" parsing and
		// ClickHouse toDateTime64; the cache key is separated too.
		if t, err := time.Parse("2006-01-02 15:04:05", toStr); err == nil {
			toStr = t.Add(-time.Millisecond).Format("2006-01-02 15:04:05.000")
		}
	}

	fetchSize := req.FetchSize
	if fetchSize <= 0 {
		fetchSize = 50000
	} else if fetchSize > 100000 {
		fetchSize = 100000
	}

	indexFrom := req.IndexFrom
	if indexFrom < 1 {
		indexFrom = 1
	}

	reportParams := map[string]interface{}{
		"QUERY_FROM_DATE": fromStr,
		"QUERY_TO_DATE":   toStr,
		"REMOTE_SOURCE":   "%",
		"SHOW_ALIASES":    "TRUE",
		"PARALLEL_QUERY":  "TRUE",
	}

	// Auto-seed previously saved parameters from ClickHouse for this report.
	// For QubeSight reports the UI sends the active filters exactly; re-applying the saved
	// parameters here would let a filter the user removed
	// silently stay in effect.
	isQubesightSource := req.DatasourceType == "qubesight" || strings.HasPrefix(targetIP, "qubesight")
	if savedParams, sErr := gm.getReportParams(ctx, req.ReportName); sErr == nil && !isQubesightSource {
		for _, sp := range savedParams {
			if sp.Key != "" {
				val := sp.Value
				if val == "" {
					val = defaultParamValue(sp.Key)
				}
				reportParams[sp.Key] = val
			}
		}
	}

	for k, v := range req.Parameters {
		trimmedKey := strings.TrimSpace(k)
		if trimmedKey != "" {
			reportParams[trimmedKey] = v
		}
	}

	// Pre-emptively correct any known DATETIME parameter that is set to "%"
	for k, v := range reportParams {
		if vStr, ok := v.(string); ok && strings.TrimSpace(vStr) == "%" && isDateTimeParam(k) {
			reportParams[k] = DefaultDateTimeParamValue
			_ = gm.saveReportParam(ctx, req.ReportName, k, DefaultDateTimeParamValue)
			log.Printf("[guardium-report] Pre-emptively corrected DATETIME parameter '%s' to '%s' for report '%s'", k, DefaultDateTimeParamValue, req.ReportName)
		}
	}

	// 30 s result cache: if the same request comes again (clicking the report again,
	// returning after a page change etc.) it returns instantly.
	// The progressive mode and the resume boundary are in the key: otherwise a resume request would get back the first partial result and the UI would loop.
	execKey := fmt.Sprintf("exec|%s|%s|%s|%s|%s|%s|%d|%d|%s|%s|%t|%t|%v|%s|%t|%s",
		req.ReportName, targetIP, req.DatasourceType, fromStr, toStr,
		strings.TrimSpace(req.Search), fetchSize, indexFrom,
		strings.TrimSpace(req.SortColumn), strings.ToUpper(strings.TrimSpace(req.SortOrder)), req.FullSQLOnly, req.CountOnly, reportParams, strings.TrimSpace(req.GroupBy),
		req.Progressive, strings.TrimSpace(req.ScanResume))
	if !req.CountOnly {
		// The sensitive data group filter depends on the CURRENT membership of the group (scan/log discovery adds members); if the key carried only the filter text, when the membership
		// changed (or when a compliance run asked with a frozen membership) a page with the old membership would come back for 30 s.
		execKey += gm.sensitiveGroupFingerprint(ctx, reportParams)
		if cachedBody, hit := getCachedReportExec(execKey); hit {
			w.Header().Set("X-Report-Cache", "HIT")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(cachedBody)
			return
		}
		capw := &captureResponseWriter{ResponseWriter: w}
		defer func() {
			if capw.status == http.StatusOK && capw.buf.Len() > 0 {
				putCachedReportExec(execKey, capw.buf.Bytes())
			}
		}()
		w = capw
	}

	rLower := strings.ToLower(strings.TrimSpace(req.ReportName))
	customReport, err := gm.ReportCatalog.Find(ctx, req.ReportName)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("PostgreSQL rapor tanımı okunamadı: ", "The PostgreSQL report definition could not be read: ", err))
		return
	}
	isQube := strings.HasPrefix(rLower, "qubesight") || customReport != nil

	// If datasource is Qubesight (ClickHouse restore archives / pool), execute directly on ClickHouse!
	if req.DatasourceType == "qubesight" || strings.HasPrefix(targetIP, "qubesight") {
		if !isQube {
			writeJSONErrorLoc(w, http.StatusBadRequest, Lf("'%s' raporu Guardium'a özel gömülü filtre ve şemaya sahip olduğundan yalnızca canlı Guardium cihazlarında (Central Manager / Kolektör) çalıştırılabilir. Qubesight restore edilmiş arşiv havuzu için lütfen 'Qubesight Raporları' kategorisindeki raporları kullanınız.",
				"The '%s' report has a Guardium-specific embedded filter and schema, so it can only run on live Guardium appliances (Central Manager / Collector). For the QubeSight restored archive pool, please use the reports in the QubeSight Reports category.", req.ReportName))
			return
		}
		summaryReport := false
		if gm.ReportCatalog != nil {
			if def, _ := gm.ReportCatalog.Find(r.Context(), req.ReportName); def != nil && def.Summary != "" {
				summaryReport = true
			}
		}
		if progressiveEligible(req, reportParams, indexFrom, summaryReport) {
			asc := progressiveAsc(req, reportParams)
			anchor := toStr
			if asc {
				anchor = fromStr
			}
			if rs := strings.TrimSpace(req.ScanResume); rs != "" {
				if _, err := time.Parse("2006-01-02 15:04:05", rs); err == nil {
					if asc {
						fromStr = rs
					} else {
						toStr = rs
					}
				}
			}
			gm.executeQubesightProgressive(w, r, req, fromStr, toStr, anchor, reportParams, fetchSize)
			return
		}
		gm.executeQubesightReport(w, r, req, fromStr, toStr, reportParams, fetchSize, indexFrom)
		return
	}
	if req.CountOnly {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("count_only yalnız QubeSight raporları için kullanılabilir", "count_only can only be used for QubeSight reports"))
		return
	}

	// Qubesight reports can ONLY run on Qubesight! Collector or CM cannot be selected.
	if isQube {
		writeJSONErrorLoc(w, http.StatusBadRequest, Lf("'%s' raporu Qubesight'a özel bir rapordur ve yalnızca Qubesight veri kaynağında çalıştırılabilir. Veri kaynağı olarak Kolektör veya Central Manager seçilemez.",
			"The '%s' report is QubeSight-specific and can only run on the QubeSight data source. A Collector or Central Manager cannot be selected as the data source.", req.ReportName))
		return
	}

	s, err := gm.getFullSettingsRow(ctx)
	if err != nil || s == nil || s.CmIP == "" || s.APITokenEnc == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("Guardium entegrasyonu bulunamadı", "Guardium integration not found"))
		return
	}

	token, err := decryptPassword(s.APITokenEnc)
	if err != nil || token == "" {
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("API token çözülemedi", "The API token could not be decrypted"))
		return
	}

	if targetIP == "" {
		targetIP = s.CmIP
	}
	// The saved API token is sent to "https://<targetIP>:8443": since the target comes from the request, it can only be a device attached to this Central Manager (otherwise the token would go to a server the attacker
	// chose).
	if !gm.guardiumReportTargetAllowed(ctx, s.CmIP, targetIP) {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("Veri kaynağı, yapılandırılmış Central Manager'a bağlı bir cihaz değil", "The data source is not an appliance managed by the configured Central Manager"))
		return
	}

	// Resolve any group names to their numeric Group IDs for Guardium group conditions (e.g. "Select Command" -> "4")
	if groups, _, gErr := gm.fetchGuardiumGroups(ctx, false); gErr == nil && len(groups) > 0 {
		descToID := make(map[string]string, len(groups))
		for _, g := range groups {
			cleanDesc := strings.ToLower(strings.TrimSpace(g.Description))
			if cleanDesc != "" {
				descToID[cleanDesc] = fmt.Sprintf("%d", g.ID)
			}
		}
		for k, v := range reportParams {
			if k == "QUERY_FROM_DATE" || k == "QUERY_TO_DATE" || k == "REMOTE_SOURCE" || k == "SHOW_ALIASES" || k == "PARALLEL_QUERY" {
				continue
			}
			if isDateTimeParam(k) {
				continue
			}
			if vStr, ok := v.(string); ok {
				trimmedVal := strings.TrimSpace(vStr)
				if trimmedVal != "" && trimmedVal != "%" {
					if id, found := descToID[strings.ToLower(trimmedVal)]; found {
						reportParams[k] = id
						log.Printf("[guardium-report] Resolved group parameter '%s': '%s' -> ID '%s' for report '%s'", k, trimmedVal, id, req.ReportName)
					}
				}
			}
		}
	}

	guardiumReqBody := map[string]interface{}{
		"reportName":      req.ReportName,
		"indexFrom":       indexFrom,
		"fetchSize":       fetchSize,
		"reportParameter": reportParams,
	}

	bodyBytes, err := json.Marshal(guardiumReqBody)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("İstek serileştirilemedi: ", "The request could not be serialized: ", err))
		return
	}

	maxRetries := 5
	var data []byte
	var statusCode int
	var restErr error
	var durationMs int64
	var healedParams []string

	for attempt := 0; attempt < maxRetries; attempt++ {
		tStart := time.Now()
		data, statusCode, restErr = CallGuardiumRESTWithBody(ctx, targetIP, token, "/restAPI/online_report", http.MethodPost, bodyBytes)
		durationMs = time.Since(tStart).Milliseconds()

		if restErr != nil {
			log.Printf("[guardium-report] online_report call failed on %s: %v", targetIP, restErr)
			w.WriteHeader(http.StatusBadGateway)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"status":          "failed",
				"report_name":     req.ReportName,
				"datasource":      targetIP,
				"datasource_name": datasourceName,
				"error":           "Guardium REST API bağlantı hatası: " + restErr.Error(),
				"error_en":        "Guardium REST API connection error: " + errTextEN(restErr),
				"duration_ms":     durationMs,
				"data":            []interface{}{},
				"columns":         []string{},
			})
			return
		}

		if statusCode >= 400 {
			log.Printf("[guardium-report] online_report on %s returned HTTP %d: %s", targetIP, statusCode, string(data))
			w.WriteHeader(statusCode)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"status":          "failed",
				"report_name":     req.ReportName,
				"datasource":      targetIP,
				"datasource_name": datasourceName,
				"error":           fmt.Sprintf("Guardium HTTP %d: %s", statusCode, string(data)),
				"duration_ms":     durationMs,
				"data":            []interface{}{},
				"columns":         []string{},
			})
			return
		}

		// Check if Guardium returned an informational single object (e.g. no records or error message)
		var singleObj map[string]interface{}
		if err := json.Unmarshal(data, &singleObj); err == nil {
			if msg, ok := singleObj["Message"].(string); ok {
				lowerMsg := strings.ToLower(msg)
				if strings.Contains(lowerMsg, "no more records") ||
					strings.Contains(lowerMsg, "did not retrieve any records") ||
					strings.Contains(lowerMsg, "no records") ||
					strings.Contains(lowerMsg, "empty") {
					json.NewEncoder(w).Encode(map[string]interface{}{
						"status":          "success",
						"report_name":     req.ReportName,
						"datasource":      targetIP,
						"datasource_name": datasourceName,
						"from_date":       fromStr,
						"to_date":         toStr,
						"duration_ms":     durationMs,
						"total_count":     0,
						"columns":         []string{},
						"data":            []interface{}{},
						"message":         msg,
						"message_en":      msg, // Guardium's own message (English)
					})
					return
				}
			}
			if errCode, ok := singleObj["ErrorCode"].(string); ok && errCode != "" && errCode != "0" {
				errMsg, _ := singleObj["ErrorMessage"].(string)

				// 1. Auto-heal missing parameters by extracting each parameter, setting appropriate default ("%" or "2026-01-01 00:00:00"), saving to DB, and retrying
				missingParams := parseMissingParameters(errMsg)
				if len(missingParams) > 0 {
					var newlyAdded []string
					for _, paramKey := range missingParams {
						if _, alreadySet := reportParams[paramKey]; !alreadySet {
							val := defaultParamValue(paramKey)
							reportParams[paramKey] = val
							newlyAdded = append(newlyAdded, paramKey)
							healedParams = append(healedParams, paramKey)
							_ = gm.saveReportParam(ctx, req.ReportName, paramKey, val)
							log.Printf("[guardium-report] Auto-healing and saving missing parameter '%s' = '%s' for report '%s' on %s (attempt %d)", paramKey, val, req.ReportName, targetIP, attempt+1)
						}
					}
					if len(newlyAdded) > 0 {
						guardiumReqBody["reportParameter"] = reportParams
						if b, bErr := json.Marshal(guardiumReqBody); bErr == nil {
							bodyBytes = b
							continue // Retry online_report immediately!
						}
					}
				}

				// 2. Auto-heal Incorrect DATETIME value errors (e.g. error:1525; message:Incorrect DATETIME value: '%')
				lowerErr := strings.ToLower(errMsg)
				if strings.Contains(lowerErr, "incorrect datetime value") ||
					strings.Contains(lowerErr, "incorrect date value") ||
					strings.Contains(lowerErr, "incorrect timestamp value") ||
					strings.Contains(lowerErr, "error:1525") ||
					strings.Contains(errMsg, "1525") {
					var healedDateKeys []string
					// Check any parameter currently having "%" that is a date parameter
					for k, v := range reportParams {
						if vStr, ok := v.(string); ok && strings.TrimSpace(vStr) == "%" {
							if isDateTimeParam(k) {
								reportParams[k] = DefaultDateTimeParamValue
								healedDateKeys = append(healedDateKeys, k)
								_ = gm.saveReportParam(ctx, req.ReportName, k, DefaultDateTimeParamValue)
								log.Printf("[guardium-report] Auto-healing DATETIME parameter '%s' = '%s' for report '%s' on %s (attempt %d)", k, DefaultDateTimeParamValue, req.ReportName, targetIP, attempt+1)
							}
						}
					}
					// If no known date parameter matched, fallback: convert any param with "%"
					if len(healedDateKeys) == 0 {
						for k, v := range reportParams {
							if vStr, ok := v.(string); ok && strings.TrimSpace(vStr) == "%" {
								reportParams[k] = DefaultDateTimeParamValue
								healedDateKeys = append(healedDateKeys, k)
								_ = gm.saveReportParam(ctx, req.ReportName, k, DefaultDateTimeParamValue)
								log.Printf("[guardium-report] Fallback healing parameter '%s' to DATETIME '%s' for report '%s' on %s (attempt %d)", k, DefaultDateTimeParamValue, req.ReportName, targetIP, attempt+1)
								break
							}
						}
					}
					if len(healedDateKeys) > 0 {
						healedParams = append(healedParams, healedDateKeys...)
						guardiumReqBody["reportParameter"] = reportParams
						if b, bErr := json.Marshal(guardiumReqBody); bErr == nil {
							bodyBytes = b
							continue // Retry online_report immediately!
						}
					}
				}

				// Error could not be resolved after retries
				w.WriteHeader(http.StatusBadRequest)
				respMap := map[string]interface{}{
					"status":             "failed",
					"report_name":        req.ReportName,
					"datasource":         targetIP,
					"datasource_name":    datasourceName,
					"error":              fmt.Sprintf("Guardium API Hatası (%s): %s", errCode, errMsg),
					"error_en":           fmt.Sprintf("Guardium API error (%s): %s", errCode, errMsg),
					"duration_ms":        durationMs,
					"data":               []interface{}{},
					"columns":            []string{},
					"missing_parameters": missingParams,
				}
				if len(missingParams) > 0 {
					respMap["missing_parameter"] = strings.Join(missingParams, ", ")
				}
				json.NewEncoder(w).Encode(respMap)
				return
			}
		}

		// Non-error response reached
		break
	}

	var rows []map[string]interface{}
	if err := json.Unmarshal(data, &rows); err != nil {
		// Not a JSON array of objects
		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":          "success",
			"report_name":     req.ReportName,
			"datasource":      targetIP,
			"datasource_name": datasourceName,
			"from_date":       fromStr,
			"to_date":         toStr,
			"duration_ms":     durationMs,
			"total_count":     0,
			"columns":         []string{},
			"data":            []interface{}{},
			"raw_message":     string(data),
		})
		return
	}

	// Extract unique columns preserving first appearance order
	colSet := make(map[string]bool)
	var columns []string
	for _, r := range rows {
		for k := range r {
			if !colSet[k] {
				colSet[k] = true
				columns = append(columns, k)
			}
		}
	}

	var effectiveParamsList []GuardiumReportParamItem
	for k, v := range reportParams {
		if k != "QUERY_FROM_DATE" && k != "QUERY_TO_DATE" && k != "REMOTE_SOURCE" && k != "SHOW_ALIASES" && k != "PARALLEL_QUERY" {
			valStr := fmt.Sprintf("%v", v)
			displayVal := valStr
			if origVal, hasOrig := req.Parameters[k]; hasOrig {
				if origStr := fmt.Sprintf("%v", origVal); strings.TrimSpace(origStr) != "" {
					displayVal = origStr
				}
			}
			effectiveParamsList = append(effectiveParamsList, GuardiumReportParamItem{
				Key:   k,
				Value: displayVal,
			})
			_ = gm.saveReportParam(ctx, req.ReportName, k, displayVal)
		}
	}

	respData := map[string]interface{}{
		"status":               "success",
		"report_name":          req.ReportName,
		"datasource":           targetIP,
		"datasource_name":      datasourceName,
		"from_date":            fromStr,
		"to_date":              toStr,
		"duration_ms":          durationMs,
		"total_count":          len(rows),
		"columns":              columns,
		"data":                 rows,
		"healed_parameters":    healedParams,
		"effective_parameters": effectiveParamsList,
	}
	if len(healedParams) > 0 {
		respData["healed_notice"] = fmt.Sprintf("Otomatik tespit edilen zorunlu parametreler (%s) '%%' (wildcard) ile eklendi ve veritabanına kaydedildi.", strings.Join(healedParams, ", "))
		respData["healed_notice_en"] = fmt.Sprintf("Automatically detected required parameters (%s) were added with '%%' (wildcard) and saved to the database.", strings.Join(healedParams, ", "))
	}

	json.NewEncoder(w).Encode(respData)
}

// formatNumberWithCommas: for English texts the thousands separator is a comma (17907902 -> "17,907,902").
func formatNumberWithCommas(n uint64) string {
	return strings.ReplaceAll(formatNumberWithDots(n), ".", ",")
}

// formatNumberWithDots formats an unsigned integer with thousands separators (e.g. 17907902 -> "17.907.902").
func formatNumberWithDots(n uint64) string {
	in := fmt.Sprintf("%d", n)
	if len(in) <= 3 {
		return in
	}
	var out []byte
	rem := len(in) % 3
	if rem > 0 {
		out = append(out, in[:rem]...)
		if len(in) > rem {
			out = append(out, '.')
		}
	}
	for i := rem; i < len(in); i += 3 {
		out = append(out, in[i:i+3]...)
		if i+3 < len(in) {
			out = append(out, '.')
		}
	}
	return string(out)
}

func resolveReportSortColumn(colName string) string {
	clean := strings.ToLower(strings.TrimSpace(colName))
	clean = strings.ReplaceAll(clean, " ", "")
	clean = strings.ReplaceAll(clean, "_", "")
	clean = strings.ReplaceAll(clean, "-", "")
	clean = strings.ReplaceAll(clean, "(", "")
	clean = strings.ReplaceAll(clean, ")", "")

	switch clean {
	case "time", "sqltimestamp", "timestamp", "datetime":
		return "sql_timestamp"
	case "sessionid":
		return "session_id"
	case "fullsql", "sql", "sqlquery":
		return "sql_query"
	case "sqlverb", "verb", "command", "commands":
		return "verb"
	case "objectname", "object", "objects":
		return "objects"
	case "objecttype":
		return "object_type"
	case "error", "errormessage":
		return "error"
	case "currentdbuser":
		return "current_db_user"
	case "appusername":
		return "app_user_name"
	case "networkprotocol":
		return "network_protocol"
	case "dbprotocol":
		return "db_protocol"
	case "dbprotocolversion":
		return "db_protocol_version"
	case "bindvarval":
		return "bind_var_val"
	case "succeeded", "success", "loginsucceeded":
		return "succeeded"
	case "accessruledescription", "ruledescription", "ruleid":
		return "rule_description"
	case "clientip":
		return "client_ip"
	case "clienthostname", "clienthost":
		return "client_hostname"
	case "clientport":
		return "client_port"
	case "serverip":
		return "server_ip"
	case "serverhostname", "serverhost":
		return "server_hostname"
	case "serverport":
		return "server_port"
	case "servertype":
		return "server_type"
	case "senderip":
		return "sender_ip"
	case "dbusername", "dbuser", "user":
		return "db_user"
	case "osuser":
		return "os_user"
	case "databasename", "dbname":
		return "db_name"
	case "servicename":
		return "service_name"
	case "sourceprogram", "program":
		return "source_program"
	case "sessionstart":
		return "session_start"
	case "sessionend":
		return "session_end"
	case "sessionignored":
		return "session_ignored"
	case "uidchain":
		return "uid_chain"
	case "source", "sourcearchive":
		return "source"
	case "logsource":
		return "log_source" // source system (Dashboards -> Source System Distribution -> "View in report")
	case "rawpayload":
		return "raw_payload"
	case "responsetime", "responsetimems":
		return "response_time"
	case "recordsaffected":
		return "records_affected"
	case "responselength":
		return "response_length"
	case "returneddatacount":
		return "returned_data_count"
	case "riskscore":
		return "risk_score"
	case "severity":
		return "severity"
	case "violationid":
		return "violation_id"
	case "category":
		return "category"
	case "classification":
		return "classification"
	case "querycategory":
		return "query_category"
	case "sqlhash":
		return "sql_hash"
	case "clientmac":
		return "client_mac"
	case "processid":
		return "process_id"
	case "eventdate":
		return "event_date"
	case "requesttype":
		return "request_type"
	}

	sanitized := sanitizeReportColumnKey(colName)
	if _, ok := qubesightColumnLabels[sanitized]; ok {
		return sanitized
	}

	return "sql_timestamp"
}

// parseFilterValue parses the operator prefix carried in the filter value.
// "group:<name>" -> in group; "!group:<name>" -> not in group; "=x" -> equals;
// "!=x" -> not equal; "range:a..b" -> numeric range (a included, b excluded; either end may be empty); the rest -> contains (ILIKE).
// Old plain values keep working as they are.
func parseFilterValue(v string) (op, operand string) {
	if s, ok := strings.CutPrefix(v, "range:"); ok {
		return "range", strings.TrimSpace(s)
	}
	if s, ok := strings.CutPrefix(v, "!group:"); ok {
		return "notin", strings.TrimSpace(s)
	}
	if s, ok := strings.CutPrefix(v, "group:"); ok {
		return "ingroup", strings.TrimSpace(s)
	}
	if s, ok := strings.CutPrefix(v, "!="); ok {
		return "neq", strings.TrimSpace(s)
	}
	if s, ok := strings.CutPrefix(v, "~"); ok {
		return "regex", strings.TrimSpace(s) // RE2 regular expression; (?i) makes it case-insensitive
	}
	if s, ok := strings.CutPrefix(v, "="); ok {
		return "eq", strings.TrimSpace(s)
	}
	return "contains", v
}

// sensitiveGroupKeys: if the name is a sensitive data group (by its Turkish or English name) it returns its members as "database\x1fobject" keys.
// If the second value is false the name is not a sensitive data group (it is resolved as a Guardium-type group).
func (gm *GuardiumManager) sensitiveGroupKeys(ctx context.Context, name string) ([]string, bool, error) {
	if key, byKey := strings.CutPrefix(strings.TrimSpace(name), "@"); byKey {
		if pinned, ok := pinnedGroupKeys(ctx, key); ok {
			return pinned, true, nil // the compliance run froze the membership at the start (compliance_groups.go): the count is done with that membership
		}
	}
	db := gm.getDB()
	if db == nil {
		return nil, false, nil
	}
	var id int64
	var err error
	if key, byKey := strings.CutPrefix(strings.TrimSpace(name), "@"); byKey {
		// "@<key>": bound by the group's fixed key (the display name may change between versions); the compliance report evidence is bound this way.
		err = db.QueryRowContext(ctx, `SELECT group_id FROM qubesight_groups WHERE category='sensitive' AND group_key = $1 LIMIT 1`, key).Scan(&id)
	} else {
		err = db.QueryRowContext(ctx, `SELECT group_id FROM qubesight_groups WHERE category='sensitive' AND (description = $1 OR (name_en <> '' AND name_en = $1)) ORDER BY builtin DESC LIMIT 1`, strings.TrimSpace(name)).Scan(&id)
	}
	if err != nil {
		return nil, false, nil // no table/column or no such sensitive group: Guardium-type group path
	}
	// Resolved membership (rule + pinned - false positives): the same source as the alarm scope and the group screen.
	refs, err := sensitiveGroupMemberRefs(ctx, db, id, 20000)
	if err != nil {
		return nil, true, errLf("grup üyeleri okunamadı: %w", "group members could not be read: %w", err)
	}
	keys := make([]string, 0, len(refs))
	for _, r := range refs {
		keys = append(keys, r.DB+"\x1f"+r.Obj)
	}
	return keys, true, nil
}

// sensitiveGroupFingerprint is a digest of the resolved membership of the sensitive data group operands in the filters (empty if there is no group filter). It is added to the report result
// cache key; the frozen (compliance run) and the live membership fall under separate keys.
func (gm *GuardiumManager) sensitiveGroupFingerprint(ctx context.Context, params map[string]interface{}) string {
	ks := make([]string, 0, len(params))
	for k := range params {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	h := sha256.New()
	used := false
	for _, k := range ks {
		v, ok := params[k].(string)
		if !ok {
			continue
		}
		op, operand := parseFilterValue(strings.TrimSpace(v))
		if (op != "ingroup" && op != "notin") || operand == "" {
			continue
		}
		keys, isSens, err := gm.sensitiveGroupKeys(ctx, operand)
		if !isSens && err == nil {
			continue
		}
		used = true
		h.Write([]byte(k + "\x00" + operand + "\x00"))
		if err != nil {
			h.Write([]byte("err"))
			continue
		}
		for _, m := range keys {
			h.Write([]byte(m))
			h.Write([]byte{'\n'})
		}
	}
	if !used {
		return ""
	}
	return "|grp:" + hex.EncodeToString(h.Sum(nil)[:12])
}

// resolveGroupMembers reads the QubeSight PostgreSQL group catalog.
func (gm *GuardiumManager) resolveGroupMembers(ctx context.Context, name string) ([]string, error) {
	if err := gm.ensurePostgresGroups(ctx); err != nil {
		return nil, err
	}
	db := gm.getDB()
	var groupID int64
	if err := db.QueryRowContext(ctx,
		"SELECT group_id FROM qubesight_groups WHERE description = $1 LIMIT 1", name).Scan(&groupID); err != nil {
		if err2 := db.QueryRowContext(ctx,
			"SELECT group_id FROM qubesight_groups WHERE description ILIKE $1 LIMIT 1", "%"+name+"%").Scan(&groupID); err2 != nil {
			return nil, errLf("QubeSight grubu bulunamadı: %s", "QubeSight group not found: %s", name)
		}
	}
	rows, err := db.QueryContext(ctx,
		"SELECT member FROM qubesight_group_members WHERE group_id = $1 ORDER BY member", groupID)
	if err != nil {
		return nil, errLf("grup üyeleri okunamadı: %w", "group members could not be read: %w", err)
	}
	defer rows.Close()
	members := make([]string, 0, 16)
	for rows.Next() {
		var m string
		if rows.Scan(&m) == nil && m != "" {
			members = append(members, m)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return members, nil
}

// appendColumnPredicate produces the column predicate according to the operator. For group
// operations it builds an IN list (+ ILIKE for wildcard members) from the members.
func appendColumnPredicate(clauses *[]string, args *[]interface{}, colExpr, op, val string, members []string) {
	switch op {
	case "range":
		// Numeric range (e.g. response-time bucket; same definition as the dashboard: toFloat64OrZero, lower end included, upper end excluded). An invalid range matches no
		// row (so the filter does not silently drop and widen the report).
		lo, hi, ok := parseNumRange(val)
		if !ok {
			*clauses = append(*clauses, "0")
			return
		}
		num := fmt.Sprintf("toFloat64OrZero(toString(%s))", colExpr)
		if lo != nil {
			*clauses = append(*clauses, num+" >= ?")
			*args = append(*args, *lo)
		}
		if hi != nil {
			*clauses = append(*clauses, num+" < ?")
			*args = append(*args, *hi)
		}
		return
	case "eq":
		// Exact equality stays the same in the value, but is insensitive to case and Turkish i (report_fold.go). A value containing % is the wildcard form:
		// the common one-sided patterns use plain functions instead of LIKE (on the folded column).
		fn := func(name string) {
			*clauses = append(*clauses, fmt.Sprintf("%s(%s, %s)", name, foldSQL(colExpr), foldSQL("?")))
		}
		switch {
		case !strings.Contains(val, "%"):
			c, a := eqCond(colExpr, val)
			*clauses, *args = append(*clauses, c), append(*args, a...)
		case strings.Trim(val, "%") == "":
			// A pattern made only of wildcards imposes no filter.
		case strings.Count(val, "%") == 1 && strings.HasSuffix(val, "%"):
			fn("startsWith")
			*args = append(*args, strings.TrimSuffix(val, "%"))
		case strings.Count(val, "%") == 1 && strings.HasPrefix(val, "%"):
			fn("endsWith")
			*args = append(*args, strings.TrimPrefix(val, "%"))
		case strings.Count(val, "%") == 2 && strings.HasPrefix(val, "%") && strings.HasSuffix(val, "%"):
			*clauses = append(*clauses, fmt.Sprintf("position(%s, %s) > 0", foldSQL(colExpr), foldSQL("?")))
			*args = append(*args, strings.Trim(val, "%"))
		default:
			c, a := likeCond(colExpr, val)
			*clauses, *args = append(*clauses, c), append(*args, a...)
		}
	case "regex":
		// The "~" filter is ALWAYS insensitive to case and Turkish i (ciRegex). Plain word lists / non-empty patterns use plain functions
		// (report_predicates.go); the result is exactly the same as match().
		if cond, cargs, ok := compileCheapRegex(colExpr, val); ok {
			*clauses, *args = append(*clauses, cond), append(*args, cargs...)
			return
		}
		// Cheap pre-filter. The effective verb/object expression is expensive (restore mapping): the pre-filter does not compute it, it takes a superset from the cheap columns.
		// Words are expanded to their i-letter spellings (Istanbul/istanbul); if too many spellings result, the pre-filter is skipped (the real filter is match()).
		if words := regexLiteralWords(val); len(words) > 0 {
			if toks, tok := containsPrefilterTokens(words); tok {
				if pf, pa, ok := effectiveMayContain(colExpr, toks); ok {
					*clauses, *args = append(*clauses, pf), append(*args, pa...)
				} else {
					for _, w := range words {
						c, a := containsCond(colExpr, w)
						*clauses, *args = append(*clauses, c), append(*args, a...)
					}
				}
			}
		}
		if alts := regexPrefixAlternatives(val); len(alts) > 0 {
			if toks, tok := containsPrefilterTokens(alts); tok {
				if pf, pa, ok := effectiveMayContain(colExpr, toks); ok {
					*clauses, *args = append(*clauses, pf), append(*args, pa...)
				} else {
					*clauses = append(*clauses, fmt.Sprintf("multiSearchAnyCaseInsensitiveUTF8(toString(%s), ?)", colExpr))
					*args = append(*args, toks)
				}
			}
		}
		*clauses = append(*clauses, fmt.Sprintf("match(%s, ?)", colExpr))
		*args = append(*args, ciRegex(val))
	case "neq":
		c, a := neqCond(colExpr, val)
		*clauses, *args = append(*clauses, c), append(*args, a...)
	case "ingroup", "notin":
		exact := make([]string, 0, len(members))
		patterns := make([]string, 0)
		for _, m := range members {
			if strings.ContainsAny(m, "%*") {
				patterns = append(patterns, strings.ReplaceAll(m, "*", "%"))
			} else {
				exact = append(exact, m)
			}
		}
		orParts := make([]string, 0, 2)
		if len(exact) > 0 {
			c, a := anyOfEqCond(colExpr, exact)
			orParts = append(orParts, c)
			*args = append(*args, a...)
		}
		for _, p := range patterns {
			c, a := likeCond(colExpr, p)
			orParts = append(orParts, c)
			*args = append(*args, a...)
		}
		if len(orParts) == 0 {
			// Empty group: in group -> no rows; not in group -> no restriction.
			if op == "ingroup" {
				*clauses = append(*clauses, "1=0")
			}
			return
		}
		joined := "(" + strings.Join(orParts, " OR ") + ")"
		if op == "notin" {
			*clauses = append(*clauses, fmt.Sprintf("(%s != '' AND NOT %s)", colExpr, joined))
		} else {
			*clauses = append(*clauses, joined)
		}
	default: // contains
		// If the user wrote % it is treated as a wildcard (folded LIKE). Otherwise, so that characters like _ are not counted as wildcards and because it is faster,
		// a SIMD-backed substring search insensitive to case and Turkish i is used (containsCond).
		if strings.Contains(val, "%") {
			c, a := likeCond(colExpr, "%"+strings.Trim(val, "%")+"%")
			*clauses, *args = append(*clauses, c), append(*args, a...)
		} else {
			c, a := containsCond(colExpr, val)
			*clauses, *args = append(*clauses, c), append(*args, a...)
		}
	}
}

// computedSortWindow is the widest range scanned when sorting by a computed column.
const computedSortWindow = 7 * 24 * time.Hour

// executeQubesightReport queries ClickHouse global_db_activity_logs directly for Guardium reports
// executed against Qubesight restored archive data.
func (gm *GuardiumManager) executeQubesightReportOnce(
	w http.ResponseWriter,
	r *http.Request,
	req GuardiumReportExecuteRequest,
	fromStr string,
	toStr string,
	reportParams map[string]interface{},
	fetchSize int,
	indexFrom int,
) {
	tStart := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if err := gm.ensureGuardiumObjectLookup(ctx); err != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("Guardium nesne eşlemesi hazırlanamadı: ", "The Guardium object mapping could not be prepared: ", err))
		return
	}
	if err := gm.ensureGuardiumSentenceLookup(ctx); err != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("Guardium fiil eşlemesi hazırlanamadı: ", "The Guardium verb mapping could not be prepared: ", err))
		return
	}

	datasourceName := req.DatasourceName
	if datasourceName == "" {
		datasourceName = req.TargetIP
	}

	// In restore rows verb/object/object_type are computed per row
	// with joinGet; sorting by this expression processes the whole range (>60 s on 27M rows).
	// When sorting by a computed column the range is limited to the newest sortWindowDays days
	// and the user is told (the permanent fix: write the resolved values
	// to the column at restore time).
	var sortWindowNotice, sortWindowNoticeEN string
	{
		sortReq := strings.TrimSpace(req.SortColumn)
		if sortReq == "" {
			if sv, ok := reportParams["sort_column"].(string); ok {
				sortReq = strings.TrimSpace(sv)
			}
		}
		switch resolveReportSortColumn(sortReq) {
		case "verb", "objects", "object_type", "affected_tables", "sql_query":
			fromT, fErr := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(fromStr))
			toT, tErr := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(toStr))
			if fErr == nil && tErr == nil && toT.Sub(fromT) > computedSortWindow {
				fromStr = toT.Add(-computedSortWindow).Format("2006-01-02 15:04:05")
				sortWindowNotice = fmt.Sprintf("Bu sütuna göre sıralama yalnız son %d gün için uygulandı (%s sonrası). Tüm aralık için zaman sütununa göre sıralayın veya tarih aralığını daraltın.", int(computedSortWindow.Hours()/24), fromStr)
				sortWindowNoticeEN = fmt.Sprintf("Sorting by this column was applied to the last %d days only (after %s). To cover the whole range, sort by the time column or narrow the date range.", int(computedSortWindow.Hours()/24), fromStr)
			}
		}
	}

	var whereClauses []string
	var queryArgs []interface{}
	sessionsMode := false
	if d, _ := gm.ReportCatalog.Find(ctx, req.ReportName); d != nil && d.Summary == sessionsSummaryKind {
		sessionsMode = true
	}
	// Availability of the stored flag columns in this request (report_flag_columns.go); computed once on first need.
	var flagSc *flagScope
	flags := func() flagScope {
		if flagSc == nil {
			fs := gm.flagScope(ctx)
			if r.Context().Value(flagOffKey{}) != nil || !coldCtxHasFlags(ctx) {
				fs = flagScope{} // race retry or the source subquery does not select the columns: computed expressions
			}
			flagSc = &fs
			if u, _ := r.Context().Value(flagUsageKey{}).(*flagUsage); u != nil {
				u.object, u.class = fs.Object, fs.Class
			}
		}
		return *flagSc
	}

	// 1. Time range filter
	whereClauses = append(whereClauses, "sql_timestamp >= toDateTime64(?, 3) AND sql_timestamp <= toDateTime64(?, 3)")
	queryArgs = append(queryArgs, fromStr, toStr)
	// Filters that have a counterpart in the dashboard summary: for archive-day pruning (coldtier_prune.go). The cold source is built after the filters.
	var factsConds []string
	var factsArgs []any
	// So that a summary report can be computed from the dashboard summary: the conditions if all filters have an EXACT counterpart in the summary (user, client IP,
	// database, source); factsExact=false if there is any other filter or a search (guardium_report_summary_facts.go).
	var exactConds []string
	var exactArgs []any
	factsExact := !req.FullSQLOnly
	// Class / verb filters (exact count from the facts, see factsExactNeedsSQLOnly): their conditions, the verb guards and whether the SQL-only request type is present.
	var opConds []string
	var opArgs []any
	var verbGuards []verbFactsGuard
	opSeen, sqlOnlyFilter := false, false

	// 2. Datasource / kaynak filtresi
	target := strings.TrimSpace(req.TargetIP)
	if strings.HasPrefix(target, "qubesight:restore:") {
		archiveSource := strings.TrimPrefix(target, "qubesight:")
		whereClauses = append(whereClauses, "source = ?")
		queryArgs = append(queryArgs, archiveSource)
		factsConds, factsArgs = append(factsConds, "toString(source) = ?"), append(factsArgs, archiveSource)
		exactConds, exactArgs = append(exactConds, "toString(source) = ?"), append(exactArgs, archiveSource)
	} else if strings.HasPrefix(target, "qubesight:") && target != "qubesight:all" {
		// qubesight:filebeat:<host> / qubesight:live:<ip> / qubesight:restore:<device> ...
		archiveSource := strings.TrimPrefix(target, "qubesight:")
		if tags := cwlSourceTags(archiveSource); len(tags) > 1 {
			// CloudWatch Logs integration: live and history import labels together.
			whereClauses = append(whereClauses, "source IN (?, ?)")
			queryArgs = append(queryArgs, tags[0], tags[1])
			factsConds, factsArgs = append(factsConds, "toString(source) IN (?, ?)"), append(factsArgs, tags[0], tags[1])
			exactConds, exactArgs = append(exactConds, "toString(source) IN (?, ?)"), append(exactArgs, tags[0], tags[1])
		} else {
			whereClauses = append(whereClauses, "source = ?")
			queryArgs = append(queryArgs, archiveSource)
			factsConds, factsArgs = append(factsConds, "toString(source) = ?"), append(factsArgs, archiveSource)
			exactConds, exactArgs = append(exactConds, "toString(source) = ?"), append(exactArgs, archiveSource)
		}
	} else {
		// "qubesight:all": all sources in the table (restore + live + filebeat + kafka)
		// - since source may be empty in old rows no extra source condition is applied.
	}

	if req.FullSQLOnly {
		whereClauses = append(whereClauses, "notEmpty(trimBoth(sql_query))")
	}

	// 3. Map parameters to ClickHouse column filters
	systemKeys := map[string]bool{
		"query_from_date": true, "query_to_date": true, "remote_source": true,
		"show_aliases": true, "parallel_query": true, "fetch_size": true,
		"index_from": true, "sort_column": true, "sort_order": true, "group_by": true, "groupby": true,
	}

	var groupWarnings groupWarn
	filterKeys := make([]string, 0, len(reportParams))
	for k := range reportParams {
		filterKeys = append(filterKeys, k)
	}
	sort.Strings(filterKeys)
	for _, k := range filterKeys {
		v := reportParams[k]
		lowerK := strings.ToLower(strings.TrimSpace(k))
		cleanK := strings.ReplaceAll(strings.ReplaceAll(lowerK, " ", ""), "_", "")
		if systemKeys[cleanK] || systemKeys[lowerK] {
			continue
		}
		vStr := strings.TrimSpace(fmt.Sprintf("%v", v))
		if vStr == "" || vStr == "%" {
			continue
		}
		op, operand := parseFilterValue(vStr)
		if operand == "" {
			continue
		}

		// Question-answering concept filters (qs_*: off-hours, sensitive, row count, service account, dormant, login sequence; assistant_concepts_load.go).
		// No counterpart in the summary: the exact count is done from the raw table.
		if cond, cargs, handled, cErr := gm.askConceptReportCond(ctx, cleanK, op, operand, fromStr, toStr); handled {
			if cErr != nil {
				writeJSONErrorFrom(w, http.StatusBadRequest, cErr)
				return
			}
			whereClauses, queryArgs = append(whereClauses, cond), append(queryArgs, cargs...)
			factsExact = false
			continue
		}

		// Sensitive data group (Assurance Center -> Groups): membership is a database + object pair (dynamic group; qs_group_objects). It matches in the object and
		// affected-tables columns if one of the row's objects is a member (in the same database). It cannot be resolved in another column: 400 instead of silently
		// giving an empty result. No counterpart in the summary (facts): the exact count is done from the raw table.
		isObjCol, isTblCol := reportKeyIsObjects(cleanK), reportKeyIsTables(k, cleanK)
		if op == "ingroup" || op == "notin" {
			keys, isSensitive, sErr := gm.sensitiveGroupKeys(ctx, operand)
			if sErr != nil {
				writeJSONErrorFrom(w, http.StatusBadRequest, sErr)
				return
			}
			if isSensitive && !isObjCol && !isTblCol {
				writeJSONErrorLoc(w, http.StatusBadRequest, L(
					"“"+operand+"” bir hassas veri grubudur; yalnızca nesne ve etkilenen tablo sütunlarında kullanılabilir.",
					"“"+operand+"” is a sensitive-data group; it can only be used on the object and affected-tables columns."))
				return
			}
			if isSensitive {
				if len(keys) == 0 {
					groupWarnings.addEmpty(operand)
					if op == "ingroup" {
						whereClauses = append(whereClauses, "1=0")
					}
					factsExact = false
					continue
				}
				var cond string
				if isTblCol {
					cond = sensitiveGroupTablesCond(guardiumEffectiveTablesExpr, engineExpr)
				} else {
					cond = sensitiveGroupObjectsCond(guardiumEffectiveObjectsExpr, engineExpr)
				}
				if op == "notin" {
					cond = "NOT " + cond
				}
				whereClauses, queryArgs = append(whereClauses, cond), append(queryArgs, keys)
				factsExact = false
				continue
			}
		}

		// Group operators: members are resolved once (in group / not in group).
		var members []string
		if op == "ingroup" || op == "notin" {
			var gErr error
			members, gErr = gm.resolveGroupMembers(ctx, operand)
			if gErr != nil {
				writeJSONErrorFrom(w, http.StatusBadRequest, gErr)
				return
			}
			if len(members) == 0 {
				groupWarnings.addEmpty(operand)
			}
		}

		if isTblCol && (op == "ingroup" || op == "notin") {
			// Affected tables are Array(String): group membership is per element (a scalar IN over an array was meaningless).
			appendArrayGroupPredicate(&whereClauses, &queryArgs, guardiumEffectiveTablesExpr, op, members)
			factsExact = false
			continue
		}

		factsCol := resolveReportSortColumn(k)
		if factsCol == "" {
			factsCol = resolveReportSortColumn(cleanK)
		}
		if fc, fa, ok := factsPred(cleanK, factsCol, op, operand, members); ok {
			factsConds, factsArgs = append(factsConds, fc), append(factsArgs, fa...)
		}
		if ec, ea, ok := factsExactPred(cleanK, op, operand, members); ok {
			if factsExactNeedsSQLOnly(cleanK) {
				// Class / verb filters are exact in the facts only for the exact COUNT (not for the user summary): kept apart, checked after the loop.
				opSeen = true
				opConds, opArgs = append(opConds, ec), append(opArgs, ea...)
				if factsExactVerbKey(cleanK) {
					g := verbFactsGuard{}
					g.effCond, g.effArgs, _ = factsExactMatch("toString("+guardiumEffectiveVerbExpr+")", op, operand, members)
					g.storedCond, g.storedArgs, _ = factsExactMatch("toString(verb)", op, operand, members)
					verbGuards = append(verbGuards, g)
				}
			} else {
				exactConds, exactArgs = append(exactConds, ec), append(exactArgs, ea...)
				if cleanK == "requesttype" {
					sqlOnlyFilter = true
				}
			}
		} else {
			factsExact = false
		}

		switch {
		case cleanK == "commands" || cleanK == "sqlverb" || cleanK == "verb":
			appendColumnPredicate(&whereClauses, &queryArgs, guardiumEffectiveVerbExpr, op, operand, members)

		case (cleanK == "fullsql" || cleanK == "fullsqllike" || cleanK == "sql" || cleanK == "sqlquery") && op == "regex" && operand == `\S` && flags().SQL:
			whereClauses = append(whereClauses, "has_sql = 1") // stored flag: the same as match(sql_query, '\S')

		case cleanK == "fullsql" || cleanK == "fullsqllike" || cleanK == "sql" || cleanK == "sqlquery":
			appendColumnPredicate(&whereClauses, &queryArgs, "sql_query", op, operand, members)

		case cleanK == "dbusername" || cleanK == "dbuser" || cleanK == "dbuserlike" || cleanK == "user":
			appendColumnPredicate(&whereClauses, &queryArgs, "db_user", op, operand, members)

		case cleanK == "clientip" || cleanK == "clientiplike":
			appendColumnPredicate(&whereClauses, &queryArgs, "client_ip", op, operand, members)

		case cleanK == "serverip" || cleanK == "serveriplike":
			appendColumnPredicate(&whereClauses, &queryArgs, "server_ip", op, operand, members)

		case cleanK == "sourceprogram" || cleanK == "sourceprogramlike":
			appendColumnPredicate(&whereClauses, &queryArgs, "source_program", op, operand, members)

		case cleanK == "hostnamelike" || cleanK == "clienthostname" || cleanK == "hostname":
			appendColumnPredicate(&whereClauses, &queryArgs, "client_hostname", op, operand, members)

		case cleanK == "databasename" || cleanK == "dbname":
			appendColumnPredicate(&whereClauses, &queryArgs, "db_name", op, operand, members)

		case cleanK == "service" || cleanK == "servicename":
			appendColumnPredicate(&whereClauses, &queryArgs, "service_name", op, operand, members)

		case (cleanK == "test" || cleanK == "objects" || cleanK == "object" || cleanK == "objectname") && op == "regex" && operand == "." && flags().Object:
			whereClauses = append(whereClauses, "has_object = 1") // the effective object is a raw column (no row that needs the mapping)

		case cleanK == "test" || cleanK == "objects" || cleanK == "object" || cleanK == "objectname":
			appendColumnPredicate(&whereClauses, &queryArgs, guardiumEffectiveObjectsExpr, op, operand, members)

		case cleanK == "osuser":
			appendColumnPredicate(&whereClauses, &queryArgs, "os_user", op, operand, members)

		case cleanK == "sessionid":
			appendColumnPredicate(&whereClauses, &queryArgs, "session_id", op, operand, members)

		case cleanK == "commandclass" && flags().Class:
			// The effective verb is the raw verb and there is no admin assignment: the stored class is the value of the computed expression; sql_query is not read.
			appendColumnPredicate(&whereClauses, &queryArgs, "command_class", op, operand, members)

		case cleanK == "commandclass":
			if pf, pa := commandClassPrefilter(guardiumEffectiveVerbExpr, commandClassFilterClasses(op, operand)); pf != "" {
				whereClauses, queryArgs = append(whereClauses, pf), append(queryArgs, pa...)
			}
			appendColumnPredicate(&whereClauses, &queryArgs, commandClassExpr(), op, operand, members)

		case cleanK == "localdowhour":
			// Dashboard day x hour cell (Performance -> density grid): day of the week (1 = Monday) and hour in the screen time zone, "day:hour".
			dow, hour, ok := parseDowHour(operand)
			if !ok {
				writeJSONErrorLoc(w, http.StatusBadRequest, L("local_dow_hour süzgeci gün:saat biçiminde olmalı (1-7:0-23)", "the local_dow_hour filter must be day:hour (1-7:0-23)"))
				return
			}
			// The day of the week uses the three-argument form (mode 0 = 1 Monday .. 7 Sunday, time zone as an argument): ClickHouse 26.8's index analysis of
			// toDayOfWeek(toTimeZone(col, tz)) wrongly drops every row of a part whose range is short and crosses local Sunday midnight (24.3 was right); see chDowLocal.
			lt := "toTimeZone(sql_timestamp, '" + reportDisplayZone() + "')"
			whereClauses = append(whereClauses, chDowLocal("sql_timestamp", "'"+reportDisplayZone()+"'")+" = ? AND toHour("+lt+") = ?")
			queryArgs = append(queryArgs, dow, hour)

		case cleanK == "loginattempt":
			// Login attempt filter (ready-made session reports): failed | success | all. Since column filters are joined with AND, the definition "login
			// row or Guardium login error" cannot be built with a filter; the product's single definition (login_failed.go) is used here.
			// The session report (row = session) determines the scope itself (open/close/failed login; report_sessions.go): the login_attempt filter carried by old delivery and alarm
			// records must not narrow it (a session whose close fell inside the period would be lost).
			if sessionsMode {
				continue
			}
			if w := reportLoginAttemptCond(operand, fromStr, toStr); w != "" {
				whereClauses = append(whereClauses, w)
			}

		case cleanK == "outcome":
			// Result filter (ready-made "Errors and Failed Operations"): failed = a failed/partially failed row (failedSucceededRE: the same definition as "Failed SQL Commands" and the
			// question-answering "failed" filter) OR a row with a non-empty error text. Since column filters are joined with AND, this OR condition cannot be built with a filter. No counterpart in the summary: the count is from the raw table.
			if w, wa := reportOutcomeCond(operand); w != "" {
				if flags().Failed && strings.EqualFold(strings.TrimSpace(operand), "failed") {
					w, wa = "is_failed = 1", nil
				}
				whereClauses, queryArgs = append(whereClauses, w), append(queryArgs, wa...)
			} else {
				whereClauses = append(whereClauses, "0") // an unknown value matches no row (so the filter does not silently drop and widen the report)
			}

		case cleanK == "ss" || cleanK == "sessionstart":
			// SS is Guardium's internal Session Start parameter used to satisfy Guardium's mandatory parameter check.
			// In Qubesight, the user's selected From/To time range is already enforced on sql_timestamp.

		case cleanK == "timestamp" || cleanK == "sqltimestamp" || cleanK == "time":
			if op == "contains" {
				whereClauses = append(whereClauses, "toString(sql_timestamp) ILIKE ?")
				queryArgs = append(queryArgs, "%"+operand+"%")
			} else {
				appendColumnPredicate(&whereClauses, &queryArgs, "toString(sql_timestamp)", op, operand, members)
			}

		default:
			// General column resolution for ANY other column (rule_description, error, etc.)
			resolvedCol := resolveReportSortColumn(k)
			if resolvedCol == "" || (resolvedCol == "sql_timestamp" && cleanK != "sqltimestamp" && cleanK != "timestamp") {
				resolvedCol = resolveReportSortColumn(cleanK)
			}
			if resolvedCol != "" && resolvedCol != "sql_timestamp" {
				if resolvedCol == "objects" {
					resolvedCol = guardiumEffectiveObjectsExpr
				}
				if resolvedCol == "affected_tables" {
					resolvedCol = guardiumEffectiveTablesExpr
				}
				if resolvedCol == "object_type" {
					resolvedCol = guardiumEffectiveObjectTypesExpr
				}
				colExpr := fmt.Sprintf("toString(%s)", resolvedCol)
				if op == "ingroup" || op == "notin" {
					colExpr = resolvedCol
				}
				appendColumnPredicate(&whereClauses, &queryArgs, colExpr, op, operand, members)
			}
		}
	}

	// If the range extends beyond the hot tier the queries also read the files in the locked store (coldSQL); the filters' counterpart in the summary
	// leaves out the archive days in which no match can exist.
	ctx = gm.withColdPrune(ctx, fromStr, toStr, factsConds, factsArgs)
	ctx = gm.withColdRange(ctx, fromStr, toStr)
	if fs := flagSc; fs != nil && (fs.SQL || fs.Failed || fs.Object || fs.Class) && !coldCtxHasFlags(ctx) {
		// The conditions were built with the flag columns but the source subquery does not select them: this request is rerun with computed expressions.
		if u, _ := r.Context().Value(flagUsageKey{}).(*flagUsage); u != nil {
			u.scopeMismatch = true
			return
		}
	}

	// Full-text search filter across SQL, user, objects, client IP, DB name
	searchQuery := strings.TrimSpace(req.Search)
	if searchQuery == "" {
		if s, ok := reportParams["search"].(string); ok {
			searchQuery = strings.TrimSpace(s)
		}
	}
	if searchQuery != "" {
		// An identity-like term (session id, log_id, IP, user:) is matched exactly in the relevant column; a plain word in the text
		// (case-insensitive substring, _ / % are not wildcards). The rules are in report_search.go.
		if pred, args := parseReportSearch(searchQuery).predicate(objectLookupTableReady.Load()); pred != "" {
			whereClauses = append(whereClauses, pred)
			queryArgs = append(queryArgs, args...)
		}
	}

	whereSQL := strings.Join(whereClauses, " AND ")
	sumDef, _ := gm.ReportCatalog.Find(ctx, req.ReportName)
	// Count mode: every report except summary reports (already grouped) can be counted by the chosen dimension. The saved view and scheduled delivery
	// carry the mode with the "group_by" parameter (it is not counted as a filter).
	dim := strings.TrimSpace(req.GroupBy)
	if dim == "" {
		if v, ok := reportParams["group_by"].(string); ok {
			dim = strings.TrimSpace(v)
		}
	}
	if dim != "" && (sumDef == nil || sumDef.Summary == "") {
		users, fast := aggFastUsers(req, reportParams, searchQuery, fromStr, toStr)
		gm.respondAggregateReport(w, ctx, req, dim, whereSQL, queryArgs, users, fast, fromStr, toStr, fetchSize, indexFrom, tStart)
		return
	}
	if sumDef != nil && sumDef.Summary == sessionsSummaryKind {
		gm.respondSessionsReport(w, ctx, req, whereSQL, queryArgs, len(whereClauses) == 1, fromStr, toStr, fetchSize, indexFrom, tStart)
		return
	}
	if sumDef != nil && sumDef.Summary != "" {
		if factsExact && !opSeen && searchQuery == "" {
			if !req.ToExclusive && gm.respondSummaryFromFacts(w, ctx, req, sumDef, exactConds, exactArgs, fromStr, toStr, fetchSize, indexFrom, tStart) {
				return
			}
		}
		gm.respondSummaryReport(w, ctx, req, sumDef, whereSQL, queryArgs, fromStr, toStr, fetchSize, indexFrom, tStart)
		return
	}
	countArgsJSON, _ := json.Marshal(queryArgs)
	countKey := whereSQL + string(countArgsJSON)
	if req.CountOnly {
		// If all filters are exact in the summary, the total is the days the summary holds + the raw count of the remaining days (instant; no background count needed).
		// Class / verb filters count from the facts too: next to the SQL-only request type, and (verb) only while no restore row has an effective verb that
		// differs from the stored one (the same guard as the assistant's operation questions).
		countConds, countArgs := exactConds, exactArgs
		countFacts := factsExact && searchQuery == ""
		if countFacts && opSeen {
			countFacts = reportOpFactsCount && sqlOnlyFilter && gm.verbGuardsPass(ctx, verbGuards)
			countConds, countArgs = append(append([]string{}, exactConds...), opConds...), append(append([]any{}, exactArgs...), opArgs...)
		}
		if countFacts {
			// ONE job per identical request (report_count_hybrid_job.go): a poll waits a few seconds for it and otherwise answers "pending"; the next poll
			// attaches to the same job instead of cancelling and restarting the statement.
			hybridKey := "hybrid|" + countKey + "|" + fromStr + "|" + toStr
			out, finished := hybridCounts.get(ctx, hybridKey, hybridCountWait, func(jobCtx context.Context) hybridCountOutcome {
				c, ok, arch, herr := gm.factsHybridCountErr(jobCtx, whereSQL, queryArgs, countConds, countArgs, fromStr, toStr)
				return hybridCountOutcome{count: c, ok: ok, archive: arch, err: herr}
			})
			switch {
			case !finished:
				json.NewEncoder(w).Encode(withCountSource(ctx, map[string]interface{}{
					"status": "pending", "total_count": nil, "total_count_exact": false,
					"count_pending": true, "count_elapsed_ms": hybridCounts.elapsed(hybridKey).Milliseconds(),
					"duration_ms": time.Since(tStart).Milliseconds(),
				}, false))
				return
			case out.err != nil:
				writeJSONErrorFrom(w, http.StatusServiceUnavailable, out.err)
				return
			case out.ok:
				// From the summary + the raw count of the remaining days: "source" is ALWAYS written (live/archive days from the same decision as the page; archive_read via the summary or file contribution).
				json.NewEncoder(w).Encode(withCountSource(ctx, map[string]interface{}{
					"status": "success", "total_count": out.count, "total_count_exact": true,
					"duration_ms": time.Since(tStart).Milliseconds(),
				}, out.archive))
				return
			}
		}
		if count, ok := exactReportCounts.peek(countKey); ok {
			json.NewEncoder(w).Encode(withCountSource(ctx, map[string]interface{}{
				"status": "success", "total_count": count, "total_count_exact": true,
				"duration_ms": time.Since(tStart).Milliseconds(),
			}, false))
			return
		}
		exactKey := reportCountHash(countKey)
		scopeKey := reportCountScopeKey(whereSQL, queryArgs)
		snapshotCtx, snapshotCancel := context.WithTimeout(ctx, 2*time.Second)
		snapshot, snapshotErr := gm.loadReportCountSnapshot(snapshotCtx, scopeKey, fromStr, toStr)
		snapshotCancel()
		if snapshotErr != nil {
			log.Printf("[report-count] could not read the snapshot; a full count will be started: %v", snapshotErr)
		}
		if snapshot != nil && snapshot.ExactKey == exactKey && time.Since(snapshot.Counted) < 30*time.Second && reportCountSnapshotUsable(snapshot.Counted) {
			json.NewEncoder(w).Encode(withCountSource(ctx, map[string]interface{}{
				"status": "success", "total_count": snapshot.Count, "total_count_exact": true,
				"duration_ms": time.Since(tStart).Milliseconds(),
			}, false))
			return
		}
		running, previousErr := reportCountJobs.status(countKey)
		if previousErr != nil {
			writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("Toplam kayıt sayısı hesaplanamadı: ", "The total record count could not be computed: ", previousErr))
			return
		}
		if !running {
			args := append([]interface{}(nil), queryArgs...)
			generation := reportCountJobs.currentGeneration()
			err := reportCountJobs.start(countKey, func() error {
				// The exact count can take long; the UI waits for the result as long as it stays on the page.
				jobCtx, jobCancel := context.WithTimeout(context.Background(), 10*time.Minute)
				defer jobCancel()
				count, countErr := exactReportCounts.get(jobCtx, countKey, func() (uint64, error) {
					// Day memo (report_count_memo.go): the filtered count of full days read from the table is not read again as long as the signature does not change; the result is
					// identical to the direct count, and if it cannot be applied (used=false) the direct count below runs.
					if v, used, merr := gm.memoizedExactCount(jobCtx, ctx, whereSQL, args, scopeKey, fromStr, toStr); used {
						if merr == nil {
							return v, nil
						}
						log.Printf("[report-count] the day memory count failed, counting directly: %v", merr)
					}
					var value uint64
					query := "SELECT count() FROM global_db_activity_logs FINAL WHERE " + whereSQL +
						" SETTINGS do_not_merge_across_partitions_select_final = 1, max_execution_time = 600"
					err := gm.Repo.Conn.QueryRow(chmem.Threads(jobCtx, 4), coldSQL(ctx, query), args...).Scan(&value)
					return value, err
				})
				if countErr != nil {
					if errors.Is(countErr, context.DeadlineExceeded) {
						return errL("Sayım 10 dakikalık üst sınıra ulaştı; süzgeci ya da zaman aralığını daraltın",
							"The count reached the 10-minute limit; narrow the filter or the time range")
					}
					return countErr
				}
				if reportCountJobs.currentGeneration() != generation {
					return nil
				}
				saveCtx, saveCancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer saveCancel()
				if err := gm.saveReportCountSnapshot(saveCtx, reportCountSnapshot{
					ScopeKey: scopeKey, ExactKey: exactKey, Count: count, FromUTC: fromStr, ToUTC: toStr,
				}); err != nil {
					log.Printf("[report-count] could not save the snapshot: %v", err)
				}
				return nil
			})
			if err != nil {
				writeJSONErrorFrom(w, http.StatusServiceUnavailable, err)
				return
			}
		}
		var previousCount interface{}
		var countedAt interface{}
		if snapshot != nil {
			previousCount = snapshot.Count
			countedAt = snapshot.Counted.UTC().Format(time.RFC3339)
		}
		json.NewEncoder(w).Encode(withCountSource(ctx, map[string]interface{}{
			"status": "pending", "total_count": previousCount, "total_count_exact": false,
			"count_pending": true, "counted_at": countedAt,
			"duration_ms": time.Since(tStart).Milliseconds(),
		}, false))
		return
	}
	offset := indexFrom - 1
	if offset < 0 {
		offset = 0
	}

	// Dynamic sorting: resolve any column name/label to valid ClickHouse column
	orderCol := strings.TrimSpace(req.SortColumn)
	if orderCol == "" {
		if s, ok := reportParams["sort_column"].(string); ok {
			orderCol = strings.TrimSpace(s)
		}
	}
	sortCol := resolveReportSortColumn(orderCol)
	if sortCol == "objects" {
		sortCol = guardiumEffectiveObjectsExpr
	}
	if sortCol == "verb" {
		sortCol = guardiumEffectiveVerbExpr
	}
	if sortCol == "object_type" {
		sortCol = guardiumEffectiveObjectTypesExpr
	}
	if sortCol == "affected_tables" {
		sortCol = "toString(" + guardiumEffectiveTablesExpr + ")"
	}

	sortOrder := "DESC"
	orderDir := strings.ToUpper(strings.TrimSpace(req.SortOrder))
	if orderDir == "" {
		if s, ok := reportParams["sort_order"].(string); ok {
			orderDir = strings.ToUpper(strings.TrimSpace(s))
		}
	}
	if orderDir == "ASC" {
		sortOrder = "ASC"
	}

	var orderClause string
	if sortCol == "sql_timestamp" {
		orderClause = fmt.Sprintf("sql_timestamp %s, log_id %s", sortOrder, sortOrder)
	} else {
		orderClause = fmt.Sprintf("%s %s, sql_timestamp DESC, log_id DESC", sortCol, sortOrder)
	}

	// Two-phase ordering (in a single query): if the sort column is not a PK prefix (sql_timestamp),
	// the top-K page is selected over log_id only, before the wide columns are read
	// (inline subquery). On 26M+ rows, sorting by a wide column such as Full Sql
	// goes 14-18s -> ~2-3s (measurement: page of 250 ids, CH total 2.2s).
	// Note: the literal `IN (250 ?)` form turns into a full scan on this CH installation
	// (15s); the subquery form is required. One extra row determines the next page.
	sortIsKey := sortCol == "sql_timestamp" || sortCol == "time" || sortCol == ""
	pageLimit := fetchSize + 1
	mainWhere := whereSQL
	selectArgs := queryArgs
	outerOffset := offset
	candidatePaging := sortIsKey && offset <= 5000
	candidateLimit := 2 * (offset + pageLimit)
	candidateWhere := func(limit int) string {
		return fmt.Sprintf("%s AND (sql_timestamp, log_id) IN (SELECT DISTINCT sql_timestamp, log_id FROM "+coldCandidateTable+" WHERE %s ORDER BY %s LIMIT %d)",
			whereSQL, whereSQL, orderClause, limit)
	}
	if candidatePaging {
		// Read keys in primary-key order before FINAL; the tuple predicate lets
		// FINAL prune to those exact key granules. Reapply all filters to latest
		// versions. Refill below if obsolete versions used up candidate slots.
		mainWhere = candidateWhere(candidateLimit)
		selectArgs = append(append([]interface{}{}, queryArgs...), queryArgs...)
	}
	// Deep pages (offset > 5000) use the same two-phase path too: otherwise
	// FINAL + OFFSET holds millions of wide rows in memory. The inner query reads the DISTINCT key (sql_timestamp, log_id): since the candidate source has no FINAL,
	// versions not yet merged carry the same key several times; OFFSET without DISTINCT counts these copies, and when the outer FINAL drops the copies the page stays short and
	// would be taken for the "last page" (2.0.135: a report with 81,511 rows ended at 19,679 deep down; the compliance report's event export caught this).
	if !sortIsKey || offset > 5000 {
		// Pagination was done in the inner subquery; the outer query reads only the selected page
		// with the wide columns and reorders it -> outer offset 0.
		outerOffset = 0
		mainWhere = fmt.Sprintf(
			"%s AND (sql_timestamp, log_id) IN (SELECT DISTINCT sql_timestamp, log_id FROM "+coldCandidateTable+" WHERE %s ORDER BY %s LIMIT %d OFFSET %d)",
			whereSQL, whereSQL, orderClause, pageLimit, offset)
		selectArgs = append(append([]interface{}{}, queryArgs...), queryArgs...)
	}

	rLower := strings.ToLower(req.ReportName)
	isUnifiedReport := strings.Contains(rLower, "birleşik") || strings.Contains(rLower, "unified") || strings.Contains(rLower, "sessions + full sql")
	isSessionReport := strings.Contains(rLower, "session") && !isUnifiedReport
	isFullSqlReport := (strings.Contains(rLower, "full sql") || strings.Contains(rLower, "fullsql")) && !isUnifiedReport
	customDef, err := gm.ReportCatalog.Find(ctx, req.ReportName)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("PostgreSQL rapor tanımı okunamadı: ", "The PostgreSQL report definition could not be read: ", err))
		return
	}

	var selectSQL string
	var columns []string

	if isUnifiedReport {
		columns = []string{
			"Session ID", "Timestamp", "Full Sql", "SQL Verb", "Object Name", "Succeeded", "Access Rule Description",
			"Client IP", "Client Host Name", "Client Port", "Server IP", "Server Host Name", "Server Port",
			"DB User Name", "OS User", "Database Name", "Service Name", "Source Program",
			"Session Start", "Session End", "Session Ignored", "Uid Chain", "Login Succeeded", "Server Type",
			"[QS] Source (Archive)",
		}
		selectSQL = fmt.Sprintf(`
			SELECT
				session_id, %s, sql_query, %s, %s, succeeded, rule_description,
				client_ip, client_hostname, client_port, server_ip, server_hostname, server_port,
				db_user, os_user, db_name, service_name, source_program,
				session_start, session_end, session_ignored, uid_chain, %s, server_type,
				source, %s
			FROM global_db_activity_logs FINAL
			WHERE %s
			ORDER BY %s
			LIMIT %d OFFSET %d
			SETTINGS optimize_read_in_order = 1, do_not_merge_across_partitions_select_final = 1, max_execution_time = 50`, guardiumDisplayTimestampExpr(), guardiumEffectiveVerbExpr, guardiumEffectiveObjectsExpr, loginSucceededExpr(), fieldOriginExpr(), mainWhere, orderClause, pageLimit, outerOffset)
	} else if isSessionReport {
		columns = []string{
			"Session ID", "Timestamp", "Session Start", "Session End",
			"Client IP", "Client Host Name", "OS User", "Source Program",
			"Server IP", "Sender IP", "DB User Name", "Service Name",
			"Database Name", "Session Ignored", "Uid Chain", "Login Succeeded",
			"Client Port", "Server Port", "Server Type", "[QS] Source (Archive)",
		}
		selectSQL = fmt.Sprintf(`
			SELECT
				session_id, %s, session_start, session_end,
				client_ip, client_hostname, os_user, source_program,
				server_ip, sender_ip, db_user, service_name,
				db_name, session_ignored, uid_chain, %s,
				client_port, server_port, server_type, source, %s
			FROM global_db_activity_logs FINAL
			WHERE %s
			ORDER BY %s
			LIMIT %d OFFSET %d
			SETTINGS optimize_read_in_order = 1, do_not_merge_across_partitions_select_final = 1, max_execution_time = 50`, guardiumDisplayTimestampExpr(), loginSucceededExpr(), fieldOriginExpr(), mainWhere, orderClause, pageLimit, outerOffset)
	} else if isFullSqlReport {
		columns = []string{
			"Session ID", "Timestamp", "Full Sql", "SQL Verb", "Object Name", "Succeeded", "Access Rule Description", "[QS] Source (Archive)",
		}
		selectSQL = fmt.Sprintf(`
			SELECT
				session_id, %s, sql_query, %s, %s, succeeded, rule_description, source
			FROM global_db_activity_logs FINAL
			WHERE %s
			ORDER BY %s
			LIMIT %d OFFSET %d
			SETTINGS optimize_read_in_order = 1, do_not_merge_across_partitions_select_final = 1, max_execution_time = 50`, guardiumDisplayTimestampExpr(), guardiumEffectiveVerbExpr, guardiumEffectiveObjectsExpr, mainWhere, orderClause, pageLimit, outerOffset)
	} else if customDef != nil && len(customDef.Columns) > 0 {
		var selectExprs []string
		seenCols := make(map[string]bool)
		for _, col := range customDef.Columns {
			cleanCol := sanitizeReportColumnKey(col)
			if cleanCol == "" {
				continue
			}
			lbl, isValid := qubesightColumnLabels[cleanCol]
			if !isValid || seenCols[lbl] {
				continue
			}
			seenCols[lbl] = true
			columns = append(columns, lbl)
			if cleanCol == "sql_timestamp" || cleanCol == "time" {
				selectExprs = append(selectExprs, guardiumDisplayTimestampExpr())
			} else if cleanCol == "verb" {
				selectExprs = append(selectExprs, guardiumEffectiveVerbExpr)
			} else if cleanCol == "objects" {
				selectExprs = append(selectExprs, guardiumEffectiveObjectsExpr)
			} else if cleanCol == "affected_tables" {
				selectExprs = append(selectExprs, "toString("+guardiumEffectiveTablesExpr+")")
			} else if cleanCol == "object_type" {
				selectExprs = append(selectExprs, guardiumEffectiveObjectTypesExpr)
			} else if cleanCol == "source" {
				selectExprs = append(selectExprs, sourceDisplayExpr())
			} else if cleanCol == "command_class" {
				if flags().Class {
					selectExprs = append(selectExprs, "toString(command_class)")
				} else {
					selectExprs = append(selectExprs, commandClassExpr())
				}
			} else if cleanCol == "login_succeeded" {
				selectExprs = append(selectExprs, loginSucceededExpr())
			} else {
				selectExprs = append(selectExprs, fmt.Sprintf("toString(%s)", cleanCol))
			}
		}
		selectSQL = fmt.Sprintf(`
			SELECT
				%s
			FROM global_db_activity_logs FINAL
			WHERE %s
			ORDER BY %s
			LIMIT %d OFFSET %d
			SETTINGS optimize_read_in_order = 1, do_not_merge_across_partitions_select_final = 1, max_execution_time = 50`, strings.Join(selectExprs, ", "), mainWhere, orderClause, pageLimit, outerOffset)
	} else {
		columns = []string{
			"Timestamp", "Client IP", "Client Host Name", "DB User Name", "OS User",
			"Server IP", "Server Host Name", "Database Name", "Service Name", "Login Succeeded",
			"Source Program", "[QS] Source (Archive)",
		}
		selectSQL = fmt.Sprintf(`
			SELECT
				%s, client_ip, client_hostname,
				db_user, os_user, server_ip, server_hostname,
				db_name, service_name, %s, source_program, source
			FROM global_db_activity_logs FINAL
			WHERE %s
			ORDER BY %s
			LIMIT %d OFFSET %d
			SETTINGS optimize_read_in_order = 1, do_not_merge_across_partitions_select_final = 1, max_execution_time = 50`, guardiumDisplayTimestampExpr(), loginSucceededExpr(), mainWhere, orderClause, pageLimit, outerOffset)
	}

	log.Printf("[guardium-report-qubesight] Running report '%s' on %s (where: %s, sort: %s, fetchSize: %d, offset: %d)", req.ReportName, datasourceName, whereSQL, orderClause, fetchSize, offset)

	type pageQuery struct {
		sql  string
		args []interface{}
	}
	// If the range extends into the cold archive and the order is descending by time, the page is first requested from the hot tier only: if it fills, the cold files are never
	// read (all cold rows are older than the hot cut). If it does not fill, the same page is read again with the combined source.
	// In ascending order it is the reverse: first only the cold files (all hot rows are newer than the cut).
	// On the first page (offset 0) the second attempt is not the combination but only the other tier, and its rows are appended behind the first's: since the tiers are
	// separated by the cut the order is not broken, and the first tier is not read a second time (2.0.54 lab: the "first DROP DATABASE" report read the hot tier twice and
	// exceeded 60 s).
	attempts := []context.Context{ctx}
	merge := false
	first, ok1 := ctx, false
	var second context.Context
	switch {
	case sortIsKey && sortOrder == "DESC":
		first, ok1 = hotOnlyContext(ctx)
		second, _ = coldOnlyContext(ctx)
	case sortIsKey && sortOrder == "ASC":
		first, ok1 = coldOnlyContext(ctx)
		second, _ = hotOnlyContext(ctx)
	}
	if ok1 {
		attempts = []context.Context{first, ctx}
		if offset == 0 && second != nil && second != ctx {
			attempts, merge = []context.Context{first, second}, true
		}
	}
	initialWhere, initialLimit, initialPaging := mainWhere, candidateLimit, candidatePaging

	var rows, firstRows []map[string]interface{}
	for attempt, qctx := range attempts {
		mainWhere, candidateLimit, candidatePaging = initialWhere, initialLimit, initialPaging
		pageQueries := []pageQuery{{selectSQL, selectArgs}}
		rows = nil
		for queryIndex := 0; queryIndex < len(pageQueries); queryIndex++ {
			query := pageQueries[queryIndex]
			// The page-boundary probe (below) starts at the same time as the page query: if the page does not fill the result is awaited, if it fills it is cancelled. With a selective
			// filter both queries read the whole range; running them in sequence doubled the time (2.0.54 lab: "first DROP DATABASE" 60 s).
			type probeResult struct {
				n   uint64
				err error
			}
			var probeCh chan probeResult
			probeCancel := func() {}
			runSQL, runArgs := query.sql, query.args
			// The candidate keys are read ONCE (2.0.139): previously the same scan ran both in the inner query of the page query and in the page-boundary probe,
			// so cold archive files were read twice per page (lab: a single large cold day, 2 x 6.46 M rows). The keys are read
			// once; the page query takes them as an immutable list (the same key set, the same filter reapplied) and the probe count is
			// the length of the list. If there is no candidate the page query does not run at all.
			if candidatePaging && candidateLimit <= candidateKeyListMax {
				keys, kerr := gm.candidateKeyList(qctx, whereSQL, orderClause, candidateLimit, queryArgs)
				if kerr != nil {
					writeReportQueryError(w, qctx, kerr, "Rapor sayfa sınırı doğrulanamadı: ", "The report page limit could not be verified: ")
					return
				}
				probeCh = make(chan probeResult, 1)
				probeCh <- probeResult{n: uint64(len(keys))}
				if len(keys) == 0 {
					rows = nil
					break // no candidate: the page is empty, the page-boundary condition (n < limit) is satisfied
				}
				runSQL = strings.Replace(query.sql, mainWhere, whereSQL+" AND (sql_timestamp, log_id) IN ("+keys.sqlList()+")", 1)
				runArgs = queryArgs
			} else if candidatePaging {
				pctx, cancel := context.WithCancel(qctx)
				probeCh, probeCancel = make(chan probeResult, 1), cancel
				probe := fmt.Sprintf("SELECT count() FROM (SELECT DISTINCT sql_timestamp, log_id FROM "+coldCandidateTable+" WHERE %s ORDER BY %s LIMIT %d) SETTINGS optimize_read_in_order = 1", whereSQL, orderClause, candidateLimit)
				go func() {
					var n uint64
					err := gm.Repo.Conn.QueryRow(chmem.Threads(pctx, 4), coldSQL(pctx, probe), queryArgs...).Scan(&n)
					probeCh <- probeResult{n, err}
				}()
			}
			chRows, err := gm.Repo.Conn.Query(chmem.WithSettings(qctx, clickhouse.Settings{"max_query_size": 8 << 20}), coldSQL(qctx, runSQL), runArgs...)
			if err != nil {
				log.Printf("[guardium-report-qubesight] Query error: %v", err)
				if reportBudgetExceeded(qctx, err) {
					writeReportQueryError(w, qctx, err, "", "")
					return
				}
				w.WriteHeader(http.StatusInternalServerError)
				json.NewEncoder(w).Encode(map[string]interface{}{
					"status":          "failed",
					"report_name":     req.ReportName,
					"datasource":      req.TargetIP,
					"datasource_name": datasourceName,
					"error":           "ClickHouse sorgu hatası: " + err.Error(),
					"error_en":        "ClickHouse query error: " + errTextEN(err),
					"duration_ms":     time.Since(tStart).Milliseconds(),
					"data":            []interface{}{},
					"columns":         []string{},
				})
				return
			}
			if isUnifiedReport {
				for chRows.Next() {
					var sid, ts, sqlQ, verb, obj, succ, ruleDesc, cIP, cHost, cPort, sIP, sHost, sPort, dbUser, osUser, dbName, svcName, srcProg, sStart, sEnd, sIgn, uidChain, loginSucc, sType, src, origin string
					if err := chRows.Scan(&sid, &ts, &sqlQ, &verb, &obj, &succ, &ruleDesc, &cIP, &cHost, &cPort, &sIP, &sHost, &sPort, &dbUser, &osUser, &dbName, &svcName, &srcProg, &sStart, &sEnd, &sIgn, &uidChain, &loginSucc, &sType, &src, &origin); err == nil {
						rows = append(rows, map[string]interface{}{
							"Session ID":              sid,
							"Timestamp":               ts,
							"Full Sql":                sqlQ,
							"SQL Verb":                verb,
							"Object Name":             obj,
							"Succeeded":               succ,
							"Access Rule Description": ruleDesc,
							"Client IP":               cIP,
							"Client Host Name":        cHost,
							"Client Port":             cPort,
							"Server IP":               sIP,
							"Server Host Name":        sHost,
							"Server Port":             sPort,
							"DB User Name":            dbUser,
							"OS User":                 osUser,
							"Database Name":           dbName,
							"Service Name":            svcName,
							"Source Program":          srcProg,
							"Session Start":           sStart,
							"Session End":             sEnd,
							"Session Ignored":         sIgn,
							"Uid Chain":               uidChain,
							"Login Succeeded":         loginSucc,
							"Server Type":             sType,
							"[QS] Source (Archive)":   src,
							fieldOriginRowKey:         origin,
						})
					}
				}
			} else if isSessionReport {
				for chRows.Next() {
					var sid, ts, sStart, sEnd, cIP, cHost, osUser, srcProg, sIP, sndIP, dbUser, svcName, dbName, sIgn, uidChain, loginSucc, cPort, sPort, sType, src, origin string
					if err := chRows.Scan(&sid, &ts, &sStart, &sEnd, &cIP, &cHost, &osUser, &srcProg, &sIP, &sndIP, &dbUser, &svcName, &dbName, &sIgn, &uidChain, &loginSucc, &cPort, &sPort, &sType, &src, &origin); err == nil {
						rows = append(rows, map[string]interface{}{
							"Session ID":            sid,
							"Timestamp":             ts,
							"Session Start":         sStart,
							"Session End":           sEnd,
							"Client IP":             cIP,
							"Client Host Name":      cHost,
							"OS User":               osUser,
							"Source Program":        srcProg,
							"Server IP":             sIP,
							"Sender IP":             sndIP,
							"DB User Name":          dbUser,
							"Service Name":          svcName,
							"Database Name":         dbName,
							"Session Ignored":       sIgn,
							"Uid Chain":             uidChain,
							"Login Succeeded":       loginSucc,
							"Client Port":           cPort,
							"Server Port":           sPort,
							"Server Type":           sType,
							"[QS] Source (Archive)": src,
							fieldOriginRowKey:       origin,
						})
					}
				}
			} else if isFullSqlReport {
				for chRows.Next() {
					var sid, ts, sqlQ, verb, obj, succ, ruleDesc, src string
					if err := chRows.Scan(&sid, &ts, &sqlQ, &verb, &obj, &succ, &ruleDesc, &src); err == nil {
						rows = append(rows, map[string]interface{}{
							"Session ID":              sid,
							"Timestamp":               ts,
							"Full Sql":                sqlQ,
							"SQL Verb":                verb,
							"Object Name":             obj,
							"Succeeded":               succ,
							"Access Rule Description": ruleDesc,
							"[QS] Source (Archive)":   src,
						})
					}
				}
			} else if customDef != nil && len(customDef.Columns) > 0 {
				rowVals := make([]string, len(columns))
				rowPtrs := make([]interface{}, len(columns))
				for i := range rowVals {
					rowPtrs[i] = &rowVals[i]
				}
				for chRows.Next() {
					if err := chRows.Scan(rowPtrs...); err == nil {
						row := make(map[string]interface{}, len(columns))
						for i, lbl := range columns {
							row[lbl] = rowVals[i]
						}
						rows = append(rows, row)
					}
				}
			} else {
				for chRows.Next() {
					var tsStr, cIP, cHost, dbUser, osUser, sIP, sHost, dbName, svcName, succ, srcProg, src string
					if err := chRows.Scan(&tsStr, &cIP, &cHost, &dbUser, &osUser, &sIP, &sHost, &dbName, &svcName, &succ, &srcProg, &src); err == nil {
						rows = append(rows, map[string]interface{}{
							"Timestamp":             tsStr,
							"Client IP":             cIP,
							"Client Host Name":      cHost,
							"DB User Name":          dbUser,
							"OS User":               osUser,
							"Server IP":             sIP,
							"Server Host Name":      sHost,
							"Database Name":         dbName,
							"Service Name":          svcName,
							"Login Succeeded":       succ,
							"Source Program":        srcProg,
							"[QS] Source (Archive)": src,
						})
					}
				}
			}

			rowErr := chRows.Err()
			chRows.Close()
			if rowErr != nil {
				log.Printf("[guardium-report-qubesight] Row read error: %v", rowErr)
				writeReportQueryError(w, qctx, rowErr, "ClickHouse satırları okunamadı: ", "ClickHouse rows could not be read: ")
				return
			}
			if candidatePaging && len(rows) < pageLimit {
				pr := <-probeCh
				if pr.err != nil {
					writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("Rapor sayfa sınırı doğrulanamadı: ", "The report page limit could not be verified: ", pr.err))
					return
				}
				candidates := pr.n
				if candidates >= uint64(candidateLimit) {
					// Old versions may match an obsolete filter value. Increase the
					// candidate set until enough latest rows survive, or fall back to
					// the complete FINAL query instead of declaring a false last page.
					if candidateLimit < 100000 {
						candidateLimit *= 2
						nextWhere := candidateWhere(candidateLimit)
						pageQueries = append(pageQueries, pageQuery{strings.Replace(query.sql, mainWhere, nextWhere, 1), selectArgs})
						mainWhere = nextWhere
					} else {
						pageQueries = append(pageQueries, pageQuery{strings.Replace(query.sql, mainWhere, whereSQL, 1), queryArgs})
						candidatePaging = false
					}
					rows = nil
					continue
				}
			}
			probeCancel()
			break
		}
		if attempt == 0 && len(attempts) > 1 && len(rows) < pageLimit {
			if merge {
				firstRows = rows // the rows of the other tier will be appended behind
			}
			continue // a single tier did not fill the page: complete it with the other tier (or the combined source)
		}
		break
	}
	if merge && firstRows != nil {
		rows = append(firstRows, rows...)
		if len(rows) > pageLimit {
			rows = rows[:pageLimit]
		}
	}
	hasMore := len(rows) > fetchSize
	if hasMore {
		rows = rows[:fetchSize]
	}
	// Do not present a lookahead row as the total number of matching records.
	// An exact count would scan the entire filtered range and delay the page.
	exactCount := !hasMore && (offset == 0 || len(rows) > 0)
	var totalCount interface{}
	if exactCount {
		totalCount = offset + len(rows)
	}
	if count, ok := exactReportCounts.peek(countKey); ok {
		totalCount, exactCount = count, true
	}

	durationMs := time.Since(tStart).Milliseconds()

	var effectiveParamsList []GuardiumReportParamItem
	for k, v := range reportParams {
		lowerK := strings.ToLower(k)
		if !systemKeys[lowerK] {
			effectiveParamsList = append(effectiveParamsList, GuardiumReportParamItem{
				Key:   k,
				Value: fmt.Sprintf("%v", v),
			})
		}
	}

	respMap := map[string]interface{}{
		"status":               "success",
		"report_name":          req.ReportName,
		"datasource":           req.TargetIP,
		"datasource_name":      datasourceName,
		"from_date":            fromStr,
		"to_date":              toStr,
		"duration_ms":          durationMs,
		"total_count":          totalCount,
		"total_count_exact":    exactCount,
		"has_more":             hasMore,
		"index_from":           indexFrom,
		"fetch_size":           fetchSize,
		"columns":              columns,
		"data":                 rows,
		"effective_parameters": effectiveParamsList,
	}
	if len(rows) == 0 {
		respMap["message"], respMap["message_en"] = emptyReportMessage(sourceInfo(ctx, false))
	}
	if coldUsed(ctx) {
		respMap["cold_source"] = true
	}
	withSourceInfo(ctx, respMap, false)
	if sortWindowNotice != "" {
		respMap["notice"] = sortWindowNotice
		respMap["notice_en"] = sortWindowNoticeEN
	}
	// A group with no members must never look like "no activity": the warning replaces the generic empty message / notice.
	if len(groupWarnings.tr) > 0 {
		tr, en := groupWarnings.text()
		respMap["group_warning"], respMap["group_warning_en"] = tr, en
		if len(rows) == 0 {
			respMap["message"], respMap["message_en"] = tr, en
		} else {
			respMap["notice"], respMap["notice_en"] = tr, en
		}
	}

	json.NewEncoder(w).Encode(respMap)
}

func reportCategoryOrDefault(c string) string {
	if strings.TrimSpace(c) == "" {
		return "Özel Raporlar"
	}
	return c
}

// regexLiteralWords: if the regular expression consists only of words, \b and whitespace patterns ("(?i)\bDROP\s+DATABASE"), the words that must appear in every
// matching text; nil otherwise. A cheap substring search eliminates rows before the regular expression (lab: 24 M rows
// 23 s -> 8 s; the report filter runs twice in the candidate and the page query).
func regexLiteralWords(re string) []string {
	body := strings.TrimPrefix(re, "(?i)")
	if !regexLiteralRe.MatchString(body) {
		return nil
	}
	var out []string
	for _, w := range regexLiteralSepRe.Split(body, -1) {
		if w = strings.TrimSpace(w); len(w) >= 3 {
			out = append(out, w)
		}
	}
	return out
}

// regexPrefixAlternatives: if the regular expression requires one of the following alternatives to appear in every matching text, the alternatives; nil otherwise.
// Forms: leading word "(?i)^(DROP|GRANT)\b" (verb), alternative "(?i)(salary|maaş)" (a name appearing in the SQL) and comma-list item
// "(?i)(^|,)\s*(salary)\s*(,|$)" (object). 2.0.53 lab: the "users who do the most DELETEs" and "UPDATEs made on the salary table"
// reports exceeded 50 s because the filter ran the regular expression on every row.
func regexPrefixAlternatives(re string) []string {
	for _, f := range regexAltForms {
		if m := f.FindStringSubmatch(re); m != nil {
			var out []string
			for _, a := range strings.Split(m[1], "|") {
				if a == "" || strings.ContainsAny(regexUnquoteRe.ReplaceAllString(a, ""), `\.*+?()[]{}^$|`) {
					return nil
				}
				out = append(out, regexUnquoteRe.ReplaceAllString(a, "$1"))
			}
			return out
		}
	}
	return nil
}

var (
	// The alternatives may be regexp.QuoteMeta'd ("dbo\.maas"): quoted punctuation is resolved, any remaining metacharacter form invalidates.
	regexAltForms = []*regexp.Regexp{
		regexp.MustCompile(`^(?:\(\?i\))?\^\(((?:[^()|\\]|\\[^A-Za-z0-9])+(?:\|(?:[^()|\\]|\\[^A-Za-z0-9])+)*)\)(?:\\b)?$`),
		regexp.MustCompile(`^(?:\(\?i\))?\(((?:[^()|\\^]|\\[^A-Za-z0-9])+(?:\|(?:[^()|\\^]|\\[^A-Za-z0-9])+)*)\)$`),
		regexp.MustCompile(`^(?:\(\?i\))?\(\^\|,\)\\s\*\(((?:[^()|\\]|\\[^A-Za-z0-9])+(?:\|(?:[^()|\\]|\\[^A-Za-z0-9])+)*)\)\\s\*\(,\|\$\)$`),
	}
	regexUnquoteRe = regexp.MustCompile(`\\([^A-Za-z0-9])`)
)

var (
	regexLiteralRe    = regexp.MustCompile(`^(?:\\b|\\s[+*]?|[A-Za-z0-9_ ])+$`)
	regexLiteralSepRe = regexp.MustCompile(`\\b|\\s[+*]?| +`)
)
