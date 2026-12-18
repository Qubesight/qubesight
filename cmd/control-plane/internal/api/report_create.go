// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Report creation (add only): POST /api/v1/system/reports/create. Unlike POST /api/v1/system/reports (Save As), which replaces the catalog's full list, it never deletes or
// changes any definition; it rejects if the name exists. Ask AI / the MCP "save report" tool uses this. Administrator (report catalog, auth configAdminPaths).

// Create ADDS a single report definition (error if the name or id exists).
func (c *ReportCatalog) Create(ctx context.Context, def ReportDefinition) (ReportDefinition, error) {
	def, err := normalizeReportDefinition(def)
	if err != nil {
		return def, err
	}
	db, err := c.db()
	if err != nil {
		return def, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return def, err
	}
	defer tx.Rollback()
	if err := lockReportCatalog(ctx, tx); err != nil {
		return def, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM report_definitions WHERE name_key = $1 OR report_id = $2`, reportNameKey(def.Name), def.ID).Scan(&n); err != nil {
		return def, err
	}
	if n > 0 {
		return def, errLf("%q adlı bir rapor zaten var", "a report named %q already exists", def.Name)
	}
	var order int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(display_order), -1) + 1 FROM report_definitions`).Scan(&order); err != nil {
		return def, err
	}
	if err := insertReportDefinition(ctx, tx, def, order); err != nil {
		return def, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM report_deleted_names WHERE name_key = $1`, reportNameKey(def.Name)); err != nil {
		return def, err
	}
	return def, tx.Commit()
}

// reportCreateInput: a new report = a copy of a template (base_report) + saved filters + default range.
type reportCreateInput struct {
	Name        string                    `json:"name"`
	Description string                    `json:"description"`
	BaseReport  string                    `json:"base_report"`
	Params      []GuardiumReportParamItem `json:"params"`
	TimeRange   string                    `json:"time_range"`
	// Source/Prompt (optional, 2.0.119): "ai" and the sentence that gave rise to the report; recorded in the report definition (an "AI" label in the catalog).
	Source string `json:"source,omitempty"`
	Prompt string `json:"prompt,omitempty"`
}

// CreateHandler: POST /api/v1/system/reports/create.
func (rm *ReportManager) CreateHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yalnız POST", "POST only"))
		return
	}
	var in reportCreateInput
	if !decodeJSON(w, r, &in) {
		return
	}
	def, err := rm.buildCreate(r.Context(), in)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	saved, err := rm.Catalog.Create(ctx, def)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusConflict, err)
		return
	}
	invalidateReportsCache()
	writeJSON(w, http.StatusCreated, map[string]any{"status": "created", "report": saved})
}

func (rm *ReportManager) buildCreate(ctx context.Context, in reportCreateInput) (ReportDefinition, error) {
	in.Name, in.BaseReport = strings.TrimSpace(in.Name), strings.TrimSpace(in.BaseReport)
	if in.Name == "" || len(in.Name) > 120 {
		return ReportDefinition{}, errL("rapor adı gerekli (en çok 120 karakter)", "a report name is required (at most 120 characters)")
	}
	if in.BaseReport == "" {
		return ReportDefinition{}, errL("temel rapor (base_report) gerekli", "a base report (base_report) is required")
	}
	if in.TimeRange != "" && !validReportTimeRanges[in.TimeRange] {
		return ReportDefinition{}, errLf("zaman aralığı geçersiz: %q (1h, 24h, 7d, 30d, 1y; tüm zamanlar yok, daha eskisi için raporda özel aralık seçin)",
			"invalid time range: %q (1h, 24h, 7d, 30d, 1y; there is no all-time range, pick a custom range in the report for older data)", in.TimeRange)
	}
	if in.Source != "" && in.Source != ReportSourceAI {
		return ReportDefinition{}, errLf("kaynak geçersiz: %q (yalnız \"ai\")", "invalid source: %q (only \"ai\")", in.Source)
	}
	if len(in.Params) > 40 {
		return ReportDefinition{}, errL("en çok 40 süzgeç", "at most 40 filters")
	}
	var base *ReportDefinition
	if rm.Catalog != nil {
		b, err := rm.Catalog.Find(ctx, in.BaseReport)
		if err != nil {
			return ReportDefinition{}, err
		}
		base = b
	}
	if base == nil {
		for _, d := range builtinReportDefinitions() {
			if reportNameKey(d.Name) == reportNameKey(in.BaseReport) {
				cp := d
				base = &cp
				break
			}
		}
	}
	if base == nil {
		return ReportDefinition{}, errLf("temel rapor bulunamadı: %q", "base report not found: %q", in.BaseReport)
	}
	def := *base
	def.ID = ""
	def.Name = in.Name
	def.Description = strings.TrimSpace(in.Description)
	if def.Description == "" {
		def.Description = fmt.Sprintf("%s raporunun süzgeçli kopyası.", base.Name)
	}
	def.Category = "Özel Raporlar"
	def.Source, def.SourcePrompt = "", ""
	if in.Source == ReportSourceAI {
		def.Source = ReportSourceAI
		def.SourcePrompt = clipRunes(strings.TrimSpace(in.Prompt), 500)
	}
	def.SavedParams = []GuardiumReportParamItem{}
	for _, p := range in.Params {
		k, v := strings.TrimSpace(p.Key), strings.TrimSpace(p.Value)
		if k == "" || v == "" {
			continue
		}
		def.SavedParams = append(def.SavedParams, GuardiumReportParamItem{Key: k, Value: v})
	}
	if in.TimeRange != "" {
		def.TimeRange = in.TimeRange
	}
	def.Columns = append([]string(nil), base.Columns...)
	return def, nil
}
