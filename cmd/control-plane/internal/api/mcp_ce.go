// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"net/http"
	"strconv"

	"github.com/qubesight/control-plane/internal/auth"
)

// Community build: the MCP server endpoint and MCP key creation are Enterprise features and are not compiled in (their routes are the generated
// 501 stubs in ee_routes_ce.go). The key list, revocation and data-policy routes stay answerable in every build; with no key creation in this build
// there is no key to list or change, so they answer what the Enterprise handlers answer for a database without keys.

func ceMCPKeyUser(w http.ResponseWriter, r *http.Request) (*auth.User, bool) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok || u == nil {
		writeJSONErrorLoc(w, http.StatusUnauthorized, L("kimlik doğrulama gerekli", "authentication required"))
		return nil, false
	}
	if auth.NormalizeRole(u.Role) == auth.RoleAccessManager {
		writeJSONErrorLoc(w, http.StatusForbidden, L("hesap yöneticisi rolü veri okuyamaz; MCP anahtarı oluşturamaz", "the access manager role cannot read data and cannot create MCP keys"))
		return nil, false
	}
	return u, true
}

// ceMCPKeysList: GET /api/v1/mcp/keys.
func ceMCPKeysList(w http.ResponseWriter, r *http.Request) {
	u, ok := ceMCPKeyUser(w, r)
	if !ok {
		return
	}
	all := r.URL.Query().Get("all") == "1" && auth.NormalizeRole(u.Role) == auth.RoleAdmin
	writeJSON(w, http.StatusOK, map[string]any{"keys": []any{}, "enterprise": enterpriseOn(), "endpoint": auth.MCPPath, "all": all})
}

// ceMCPKeyNotFound: PATCH and DELETE /api/v1/mcp/keys/{id}: no key exists.
func ceMCPKeyNotFound(w http.ResponseWriter, r *http.Request) {
	if _, ok := ceMCPKeyUser(w, r); !ok {
		return
	}
	if id, err := strconv.ParseInt(r.PathValue("id"), 10, 64); err != nil || id <= 0 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz anahtar kimliği", "invalid key id"))
		return
	}
	writeJSONErrorLoc(w, http.StatusNotFound, L("anahtar bulunamadı", "key not found"))
}
