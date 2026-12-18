// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 2.0.132: the role denial body carries "message" (old clients) + "message_tr" + "message_en".
func TestWriteJSONDeniedIsBilingual(t *testing.T) {
	rec := httptest.NewRecorder()
	writeJSONDenied(rec, http.StatusForbidden, deny("Auditor/Viewer role cannot perform mutations", "Denetçi/izleyici rolü değişiklik yapamaz", "Auditor/Viewer role cannot perform mutations"))
	var m map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m["message"] == "" || m["message_tr"] != "Denetçi/izleyici rolü değişiklik yapamaz" || m["message_en"] == "" || m["error"] != "forbidden" {
		t.Fatalf("%v", m)
	}
}
