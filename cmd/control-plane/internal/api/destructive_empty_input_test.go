// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Saving reports replaces the whole list: an empty list (or null) would delete all the report definitions; it is rejected without touching the DB.
func TestSaveReportsRejectsEmptyList(t *testing.T) {
	rm := &ReportManager{}
	for _, body := range []string{`[]`, `null`} {
		rec := httptest.NewRecorder()
		rm.Handler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/system/reports", bytes.NewBufferString(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: 400 bekleniyordu, %d %s", body, rec.Code, rec.Body.String())
		}
	}
}

// Reprocessing: an empty pattern or one that matches everything would select the whole quarantine queue; it is rejected without touching the DB.
func TestReprocessRejectsEmptyOrMatchAllPattern(t *testing.T) {
	pm := &PolicyManager{}
	for _, body := range []string{``, `{}`, `{"pattern":""}`, `{"pattern":".*","policy_type":"IGNORE"}`, `{"pattern":"x","policy_type":"DB_ALERT"}`} {
		rec := httptest.NewRecorder()
		pm.ReprocessHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/system/policies/reprocess", bytes.NewBufferString(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%q: 400 bekleniyordu, %d %s", body, rec.Code, rec.Body.String())
		}
	}
}
