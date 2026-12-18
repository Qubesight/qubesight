// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// SEC-05 #7: the login endpoint is unauthenticated; a large body is rejected without being read.
func TestLoginBodyIsCapped(t *testing.T) {
	store := setupTestStore(t)
	handler := NewAuthHandler(store)
	big := `{"username":"admin","password":"` + strings.Repeat("a", 4<<20) + `"}`
	rr := httptest.NewRecorder()
	handler.LoginHandler(rr, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(big)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("büyük gövde reddedilmeli: %d", rr.Code)
	}
}
