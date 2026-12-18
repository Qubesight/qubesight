// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"

	"strings"
)

// The behaviour of the "Test connection" buttons (UI -> /api/v1/eventhub/test and /api/v1/kinesis/test) against the real emulators.
// Run: make test-cloud-emulators (skipped if the environment variables are absent; see internal/worker/cloud_emulator_test.go).

const emulatorEHConn = "Endpoint=sb://localhost;SharedAccessKeyName=RootManageSharedAccessKey;SharedAccessKey=SAS_KEY_VALUE;UseDevelopmentEmulator=true;"

func postJSON(h http.HandlerFunc, body map[string]any) (int, map[string]any) {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(b)))
	rec := httptest.NewRecorder()
	h(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}
