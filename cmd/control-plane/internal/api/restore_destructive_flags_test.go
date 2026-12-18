// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The clear_activity flag of an old client used to empty the whole activity table; the feature was removed and the flag is now rejected
// (without touching the DB) instead of silently doing something else.
func TestRestoreStartRejectsLegacyClearActivity(t *testing.T) {
	gm := &GuardiumManager{}
	rec := httptest.NewRecorder()
	gm.RestoreStartHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/start",
		bytes.NewBufferString(`{"env_id":"env-1","reset":true,"clear_activity":true}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("clear_activity:true 400 bekleniyordu, %d %s", rec.Code, rec.Body.String())
	}
}

// Removing files with a wrong shared secret does not run without selecting an environment (an empty env_id used to apply to all environments).
func TestDeleteSecretErrorsRequiresEnv(t *testing.T) {
	gm := &GuardiumManager{}
	for _, body := range []string{`{}`, `{"env_id":""}`, `{"env_id":"   "}`} {
		rec := httptest.NewRecorder()
		gm.RestoreFilesDeleteSecretErrorsHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/files/delete-secret-errors",
			bytes.NewBufferString(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: 400 bekleniyordu, %d %s", body, rec.Code, rec.Body.String())
		}
	}
}
