// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qubesight/control-plane/internal/db"
)

func TestWriteAnalyticsReadError(t *testing.T) {
	rec := httptest.NewRecorder()
	writeAnalyticsReadError(rec, fmt.Errorf("heatmap: %w", db.ErrSummaryOnlyWindow))
	var body map[string]string
	if rec.Code != http.StatusServiceUnavailable || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body["code"] != "summary_only_window" || body["error"] == "" || body["error_en"] == "" {
		t.Fatalf("özet-yalnız hatası iki dilli JSON olmalı: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	writeAnalyticsReadError(rec, errors.New("boom"))
	if rec.Code != http.StatusInternalServerError || rec.Body.String() != "boom\n" {
		t.Fatalf("diğer hatalar eski düz metin 500 kalmalı: %d %q", rec.Code, rec.Body.String())
	}
}
