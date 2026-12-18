// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/db"
)

type ReportAggregation struct {
	Func  string `json:"func"` // "COUNT", "SUM", "MIN", "MAX"
	Alias string `json:"alias"`
}

type ReportSort struct {
	Column string `json:"column"`
	Order  string `json:"order"`
}

type ReportDefinition struct {
	ID           string                    `json:"id"`
	Name         string                    `json:"name"`
	Description  string                    `json:"description"`
	IsAggregated bool                      `json:"is_aggregated"`
	Columns      []string                  `json:"columns"`
	Aggregations []ReportAggregation       `json:"aggregations"`
	GroupBy      []string                  `json:"group_by"`
	Sort         ReportSort                `json:"sort"`
	TimeRange    string                    `json:"time_range,omitempty"`
	Limit        int                       `json:"limit"`
	SavedParams  []GuardiumReportParamItem `json:"saved_params,omitempty"`
	Category     string                    `json:"category,omitempty"`
	// Summary produces a grouped summary rather than row by row: user | session | rule | exception | guardium_user | sessions (a single row per session, report_sessions.go)
	Summary string `json:"summary,omitempty"`
	// Source: where the report came from. "ai" = Reports -> "Create with AI" (or the assistant chat) built it from a sentence; empty = manual (2.0.119).
	// SourcePrompt: that sentence (at most 500 characters). Both are inside the JSONB definition, no migration is needed.
	Source       string `json:"source,omitempty"`
	SourcePrompt string `json:"source_prompt,omitempty"`
}

// ReportSourceAI: the ReportDefinition.Source value, a report created with artificial intelligence.
const ReportSourceAI = "ai"

type ReportExecutor interface {
	ExecuteReport(ctx context.Context, req db.ReportQuery) (*db.ReportResult, error)
	SuggestColumnValues(ctx context.Context, column, q string, limit int, fromStr, toStr string) ([]string, error)
}

type ReportManager struct {
	Catalog *ReportCatalog
	Repo    ReportExecutor
}

// ReportDefinitionsPath is only the one-time import source for deployments
// that still have the old JSON file. Runtime report CRUD uses PostgreSQL.
func ReportDefinitionsPath() string {
	if configured := strings.TrimSpace(os.Getenv("REPORTS_LEGACY_FILE_PATH")); configured != "" {
		return configured
	}
	if configured := strings.TrimSpace(os.Getenv("REPORTS_FILE_PATH")); configured != "" {
		return configured
	}
	return "/etc/qubesight/vector/reports.json"
}

func NewReportManager(catalog *ReportCatalog, repo ReportExecutor) *ReportManager {
	return &ReportManager{Catalog: catalog, Repo: repo}
}

func getDefaultReports() []ReportDefinition {
	return []ReportDefinition{
		{
			ID:           "guardium_client_ip_metrics",
			Name:         "Guardium Client IP Metrics (İstemci IP Dağılımı)",
			Description:  "Aktivite kaynak istemci IP dağılımı ve bağlantı hacmi",
			IsAggregated: true,
			GroupBy:      []string{"client_ip"},
			Aggregations: []ReportAggregation{
				{Func: "COUNT", Alias: "total_count"},
			},
			Sort: ReportSort{
				Column: "total_count",
				Order:  "DESC",
			},
			TimeRange: "30d",
			Limit:     50,
		},
		{
			ID:           "guardium_sql_verb_metrics",
			Name:         "Guardium SQL Verb Breakdown (Komut Türü Dağılımı)",
			Description:  "SELECT, INSERT, UPDATE, DELETE, EXEC vb. komut dağılımı ve yoğunluğu",
			IsAggregated: true,
			GroupBy:      []string{"verb"},
			Aggregations: []ReportAggregation{
				{Func: "COUNT", Alias: "total_count"},
			},
			Sort: ReportSort{
				Column: "total_count",
				Order:  "DESC",
			},
			TimeRange: "30d",
			Limit:     50,
		},
	}
}

func (rm *ReportManager) GetReports(ctx context.Context) ([]ReportDefinition, error) {
	return rm.Catalog.List(ctx)
}

func (rm *ReportManager) SaveReports(ctx context.Context, reports []ReportDefinition) error {
	return rm.Catalog.Replace(ctx, reports)
}

func mapParamToColumn(param string) string {
	res := resolveReportSortColumn(param)
	if res != "" && res != "sql_timestamp" {
		return res
	}
	p := strings.ToLower(strings.TrimSpace(param))
	if p == "timestamp" || p == "time" || p == "sql_timestamp" {
		return "sql_timestamp"
	}
	clean := strings.ReplaceAll(strings.ReplaceAll(p, "_", ""), " ", "")
	switch clean {
	case "dbusername", "dbuser", "user":
		return "db_user"
	case "currentdbuser":
		return "current_db_user"
	case "sqlverb", "verb", "commands":
		return "verb"
	case "objectname", "objects", "object", "table", "tablename", "test":
		return "objects"
	case "objecttype":
		return "object_type"
	case "clientip", "clientiplike":
		return "client_ip"
	case "serverip", "serveriplike":
		return "server_ip"
	case "database", "databasename", "dbname":
		return "db_name"
	case "service", "servicename":
		return "service_name"
	case "sourceprogram", "sourceprogramlike":
		return "source_program"
	case "clienthostname", "hostnamelike", "hostname":
		return "client_hostname"
	case "osuser":
		return "os_user"
	case "sessionid":
		return "session_id"
	case "accessruledescription", "ruledescription", "rule":
		return "rule_description"
	case "error", "errormessage":
		return "error"
	default:
		return strings.ReplaceAll(p, " ", "_")
	}
}

func (rm *ReportManager) SuggestHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}
	column := r.URL.Query().Get("column")
	if column == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("column parametresi zorunlu", "column parameter is required"))
		return
	}
	column = mapParamToColumn(column)
	q := r.URL.Query().Get("q")
	fromStr := r.URL.Query().Get("from")
	toStr := r.URL.Query().Get("to")
	limit := 10
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}

	suggestions, err := rm.Repo.SuggestColumnValues(r.Context(), column, q, limit, fromStr, toStr)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"suggestions": suggestions})
}

func (rm *ReportManager) Handler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		reports, err := rm.GetReports(r.Context())
		if err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(reports)
		return
	}

	if r.Method == http.MethodPost && r.URL.Path == "/api/v1/system/reports/execute" {
		var query db.ReportQuery
		if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("geçersiz istek gövdesi: ", "invalid request body: ", err))
			return
		}

		// Execute query via Repo
		results, err := rm.Repo.ExecuteReport(r.Context(), query)
		if err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(results)
		return
	}

	if r.Method == http.MethodPost && (r.URL.Path == "/api/v1/system/reports" || r.URL.Path == "/api/v1/system/reports/") {
		var reports []ReportDefinition
		if err := json.NewDecoder(r.Body).Decode(&reports); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("geçersiz istek gövdesi: ", "invalid request body: ", err))
			return
		}
		// Saving replaces the whole list: an empty list would delete all report definitions. Deleting a single report is done with DELETE ?name=.
		if len(reports) == 0 {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("rapor listesi boş olamaz; rapor silmek için tek tek silme kullanın", "the report list cannot be empty; delete reports one by one instead"))
			return
		}
		if err := rm.SaveReports(r.Context(), reports); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("raporlar kaydedilemedi: ", "failed to save reports: ", err))
			return
		}
		invalidateReportsCache()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		return
	}

	// Restoring ready templates: deleted (report_deleted_names) or missing ready templates come back; existing (changed) templates
	// and the user's own templates are not touched.
	if r.Method == http.MethodPost && r.URL.Path == "/api/v1/system/reports/restore-builtins" {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		restored, err := rm.Catalog.RestoreBuiltins(ctx)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("hazır şablonlar geri yüklenemedi: ", "could not restore the built-in templates: ", err))
			return
		}
		invalidateReportsCache()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"status": "ok", "restored": restored})
		return
	}

	if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/system/reports") {
		name := strings.TrimSpace(r.URL.Query().Get("name"))
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if name == "" && id == "" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("name ya da id parametresi zorunlu", "name or id parameter is required"))
			return
		}
		targetName, err := rm.Catalog.Delete(r.Context(), name, id)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("rapor silinemedi: ", "failed to delete report: ", err))
			return
		}

		// The delete record is in PostgreSQL (report_deleted_names); the cache of report names synchronised from Guardium (ClickHouse guardium_reports,
		// only /api/v1/guardium/reports/list) is already filtered by this record. It is also deleted from the cache so that no trace stays in the Guardium list; if this
		// cleanup fails the delete is not rolled back (the main record was written), the error is written to the log.
		if chRepo, ok := rm.Repo.(*db.ClickHouseRepo); ok && chRepo != nil && chRepo.Conn != nil && targetName != "" {
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			var exists uint8
			err := chRepo.Conn.QueryRow(ctx, "EXISTS TABLE guardium_reports").Scan(&exists)
			if err == nil && exists == 1 {
				err = chRepo.Conn.Exec(ctx, "ALTER TABLE guardium_reports DELETE WHERE lower(report_name) = lower(?)", targetName)
			}
			cancel()
			if err != nil {
				log.Printf("[reports] could not delete %q from the Guardium report cache (ClickHouse guardium_reports): %v", targetName, err)
			}
		}
		if targetName != "" {
			if pg, err := rm.Catalog.db(); err == nil {
				ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
				if err := deleteReportParams(ctx, pg, targetName); err != nil {
					log.Printf("[reports] could not delete the saved filters of %q: %v", targetName, err)
				}
				cancel()
			}
		}

		invalidateReportsCache()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok", "deleted": targetName})
		return
	}

	writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
}
