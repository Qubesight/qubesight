// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package capabilities

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 2.0.131: the 501 body of a closed capability is bilingual and in the "Enterprise özelliği / Enterprise feature" pattern; the internal ID is only in the `capability` field.
func TestRequireCapabilityBodyIsBilingualEnterpriseWording(t *testing.T) {
	reg := DefaultRegistry()
	_ = reg.SetEnabled(CapDataMasking, false)
	h := RequireCapability(reg, CapDataMasking)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Fatal("handler must not run") }))
	for _, lang := range []string{"en", "tr"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("Accept-Language", lang)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotImplemented {
			t.Fatalf("status %d", rec.Code)
		}
		var b struct{ Error, Message, MessageEN, Capability string }
		var raw map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &raw)
		b.Error, b.Message, b.MessageEN, b.Capability = raw["error"], raw["message"], raw["message_en"], raw["capability"]
		if b.Error != "capability_disabled" || b.Capability != string(CapDataMasking) {
			t.Fatalf("body %v", raw)
		}
		if !strings.Contains(b.MessageEN, "Enterprise feature") || !strings.Contains(b.Message, "Enterprise özelliği") {
			t.Fatalf("wording: %v", raw)
		}
		if strings.Contains(b.Message+b.MessageEN, "data_masking") {
			t.Fatalf("internal id must not leak into the message: %v", raw)
		}
	}
}
