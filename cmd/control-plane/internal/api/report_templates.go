// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/md5"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// ReportTemplatesHandler serves the editable report catalog directly from
// PostgreSQL. The reports page does not need to scan ClickHouse activity logs
// or synchronize a Guardium appliance just to render its template sidebar.
func (rm *ReportManager) ReportTemplatesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	deleted, err := rm.Catalog.Deleted(ctx)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("PostgreSQL rapor silme kayıtları okunamadı: ", "could not read report deletion records from PostgreSQL: ", err))
		return
	}
	definitions, err := rm.Catalog.List(ctx)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("PostgreSQL rapor tanımları okunamadı: ", "could not read report definitions from PostgreSQL: ", err))
		return
	}

	core := coreReportItems()
	// Saved filters and column order of the built-in reports (PostgreSQL).
	activeCore := false
	for _, item := range core {
		if !deleted[reportNameKey(item.ReportName)] {
			activeCore = true
			break
		}
	}
	if pg, pgErr := rm.Catalog.db(); activeCore && pgErr == nil {
		paramsCtx, paramsCancel := context.WithTimeout(ctx, 2*time.Second)
		rows, queryErr := pg.QueryContext(paramsCtx, `
			SELECT report_name, param_key, param_value FROM guardium_report_saved_params
			WHERE report_name IN ($1, $2, $3, $4) ORDER BY report_name, param_key`,
			core[0].ReportName, core[1].ReportName, core[2].ReportName, core[3].ReportName)
		if queryErr == nil {
			for rows.Next() {
				var name, key, value string
				if rows.Scan(&name, &key, &value) != nil {
					continue
				}
				for i := range core {
					if !strings.EqualFold(core[i].ReportName, name) {
						continue
					}
					if key == "_columns_order" {
						var cols []string
						if json.Unmarshal([]byte(value), &cols) == nil && len(cols) > 0 {
							core[i].Columns = cols
						}
					} else {
						core[i].SavedParams = append(core[i].SavedParams, GuardiumReportParamItem{Key: key, Value: value})
					}
					break
				}
			}
			rows.Close()
		}
		paramsCancel()
	}

	reports := make([]GuardiumReportItem, 0, len(core)+len(definitions))
	seen := make(map[string]bool, len(core)+len(definitions))
	for _, item := range core {
		key := reportNameKey(item.ReportName)
		if !deleted[key] {
			reports = append(reports, item)
			seen[key] = true
		}
	}
	builtin := map[string]bool{}
	for _, def := range builtinReportDefinitions() {
		builtin[reportNameKey(def.Name)] = true
	}
	for _, def := range definitions {
		key := reportNameKey(def.Name)
		if key == "" || deleted[key] {
			continue
		}
		desc := def.Description
		if desc == "" {
			desc = fmt.Sprintf("Kullanıcı tanımlı özel rapor (%d seçili kolon).", len(def.Columns))
		}
		// A ready template's own category (e.g. "Denetim - SQL Aktivitesi") is kept; ready templates without a category are in the general group,
		// reports created by the user are in "Özel Raporlar".
		category := strings.TrimSpace(def.Category)
		if category == "" && !builtin[key] {
			category = "Özel Raporlar"
		}
		item := GuardiumReportItem{
			ReportName: def.Name, Description: desc, Category: category, Builtin: builtin[key],
			IsQubesight: true, SavedParams: def.SavedParams, Columns: def.Columns,
			TimeRange: normalizeReportTimeRange(def.TimeRange), SortColumn: def.Sort.Column, SortOrder: def.Sort.Order, Summary: def.Summary,
		}
		if seen[key] {
			for i := range reports {
				if reportNameKey(reports[i].ReportName) == key {
					reports[i].SavedParams = item.SavedParams
					reports[i].TimeRange, reports[i].SortColumn, reports[i].SortOrder = item.TimeRange, item.SortColumn, item.SortOrder
					if len(item.Columns) > 0 {
						reports[i].Columns = item.Columns
					}
					break
				}
			}
			continue
		}
		reports = append(reports, item)
		seen[key] = true
	}

	// For the English UI the display texts of the ready reports are additional fields; report_name stays as is as the identity.
	builtinDesc := builtinReportDescriptions()
	items := make([]reportCatalogItem, 0, len(reports))
	for _, item := range reports {
		items = append(items, localizeReportCatalogItem(item, builtinDesc))
	}
	data, err := json.Marshal(map[string]interface{}{"reports": items, "total_found": len(reports), "qubesight_count": len(reports), "other_count": 0,
		"aliases": rm.Catalog.Aliases(ctx)})
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("rapor listesi oluşturulamadı", "could not build the report list"))
		return
	}
	etag := fmt.Sprintf("\"templates-%x\"", md5.Sum(data))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("ETag", etag)
	if strings.TrimSpace(r.Header.Get("If-None-Match")) == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(data)
}

// coreReportItems: the product's built-in (Qubesight) reports. They have no definition row; when deleted they are hidden with report_deleted_names,
// "Restore ready templates" removes the mark (builtinReportNames).
func coreReportItems() []GuardiumReportItem {
	return []GuardiumReportItem{
		{ReportName: "Qubesight Birleşik Rapor (Sessions + Full SQL)", Description: "Full SQL sorguları ile oturum (Sessions) bağlantılarını Session ID üzerinde birleştiren kapsamlı denetim raporu.", Category: "Security & Audit", IsQubesight: true, Columns: []string{"Session ID", "SQL Timestamp", "Full Sql", "SQL Verb", "Object Name", "Succeeded", "Access Rule Description", "Client IP", "Client Host Name", "Client Port", "Server IP", "Server Host Name", "Server Port", "DB User Name", "OS User", "Database Name", "Service Name", "Source Program", "Session Start", "Session End", "Session Ignored", "Uid Chain", "Server Type", "[QS] Source (Archive)"}},
		{ReportName: "Qubesight Guardium Logins", Description: "Veritabanı oturum açma, login/logout ve kimlik doğrulama aktiviteleri.", Category: "Authentication", IsQubesight: true, Columns: []string{"SQL Timestamp", "Client IP", "Client Host Name", "DB User Name", "OS User", "Server IP", "Server Host Name", "Database Name", "Service Name", "Login Succeeded", "Source Program", "[QS] Source (Archive)"}},
		{ReportName: "Qubesight Sessions", Description: "Tüm oturum bağlantıları, istemci/sunucu bilgileri ve oturum süresi denetim raporu.", Category: "Audit", IsQubesight: true, Columns: []string{"Session ID", "SQL Timestamp", "Session Start", "Session End", "Client IP", "Client Host Name", "OS User", "Source Program", "Server IP", "Sender IP", "DB User Name", "Service Name", "Database Name", "Session Ignored", "Uid Chain", "Login Succeeded", "Client Port", "Server Port", "Server Type", "[QS] Source (Archive)"}},
		{ReportName: "Qubesight Full Sql", Description: "Qubesight tam SQL aktiviteleri, komutlar, nesneler, kullanıcı ve istemci denetim raporu.", Category: "Security", IsQubesight: true, Columns: []string{"Session ID", "SQL Timestamp", "Full Sql", "SQL Verb", "Object Name", "Succeeded", "Access Rule Description", "[QS] Source (Archive)"}},
	}
}
