// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
)

func auditExportMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/audit-export", HandleAuditExportList)
	mux.HandleFunc("GET /api/v1/audit-export/{engine}/{file}", HandleAuditExportFile)
	return mux
}

func auditExportReq(path string, role auth.Role) *http.Request {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if role != "" {
		r = r.WithContext(auth.ContextWithUser(context.Background(), &auth.User{Username: "u", Role: role}))
	}
	return r
}

func TestAuditExportEndpoints(t *testing.T) {
	mux := auditExportMux()
	// anonymous and a role outside the list are refused
	for _, role := range []auth.Role{"", auth.Role("nobody")} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, auditExportReq("/api/v1/audit-export", role))
		if w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
			t.Fatalf("role %q: %d", role, w.Code)
		}
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, auditExportReq("/api/v1/audit-export", auth.RoleDBA))
	var l auditExportList
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &l) != nil || len(l.Files) < 5 {
		t.Fatalf("list %d %s", w.Code, w.Body.String())
	}
	f := l.Files[0]
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, auditExportReq("/api/v1/audit-export/"+f.Engine+"/"+f.Name, auth.RoleAdmin))
	if w.Code != 200 || w.Header().Get("X-Content-SHA256") != f.SHA256 || w.Body.Len() != f.Size || w.Header().Get("Content-Disposition") == "" {
		t.Fatalf("file %d hdr %v", w.Code, w.Header())
	}
	for _, p := range []string{"/api/v1/audit-export/mssql/nope.sh", "/api/v1/audit-export/mssql/..%2Fx", "/api/v1/audit-export/other/qs-mssql-audit-export.sh"} {
		w = httptest.NewRecorder()
		mux.ServeHTTP(w, auditExportReq(p, auth.RoleAdmin))
		if w.Code != http.StatusNotFound && w.Code != http.StatusMovedPermanently {
			t.Fatalf("%s: %d", p, w.Code)
		}
	}
}
