// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"net/http"
	"strings"

	"github.com/qubesight/control-plane/internal/auditexport"
	"github.com/qubesight/control-plane/internal/auth"
)

// The database audit export jobs (SQL Server, Oracle, ClickHouse) ship with the product (2.0.115): the scripts are embedded in the control-plane binary
// (internal/auditexport), so the UI always serves the version the binary was built from. The "Download export job"
// links on the data source add screens use this.
var auditExportRoles = []auth.Role{auth.RoleAdmin, auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor}

type auditExportList struct {
	Version string             `json:"version"`
	Files   []auditexport.File `json:"files"`
}

// GET /api/v1/audit-export: the embedded jobs, with size and sha256.
func HandleAuditExportList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}
	if _, ok := requireRole(w, r, auditExportRoles...); !ok {
		return
	}
	writeJSON(w, http.StatusOK, auditExportList{Version: BuildVersion, Files: auditexport.List()})
}

// GET /api/v1/audit-export/{engine}/{file}: the file content (plain text, download); the X-Content-SHA256 header.
func HandleAuditExportFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}
	if _, ok := requireRole(w, r, auditExportRoles...); !ok {
		return
	}
	body, f, ok := auditexport.Get(r.PathValue("engine"), r.PathValue("file"))
	if !ok {
		writeJSONErrorLoc(w, http.StatusNotFound, L("dışa aktarım işi bulunamadı", "export job not found"))
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+strings.ReplaceAll(f.Name, `"`, "")+`"`)
	w.Header().Set("X-Content-SHA256", f.SHA256)
	w.Header().Set("X-QubeSight-Version", BuildVersion)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(body)
}
