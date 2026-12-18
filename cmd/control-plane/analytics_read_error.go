// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/qubesight/control-plane/internal/db"
)

// writeAnalyticsReadError answers a failed read of the Dashboards heatmap / overview / dimension endpoints. A window longer than 1 year is read from the summary tables
// only (2.0.141, never a raw-table scan): when that read fails the answer is a bilingual JSON reason the widget can show; every other failure keeps the old plain-text 500.
func writeAnalyticsReadError(w http.ResponseWriter, err error) {
	if !errors.Is(err, db.ErrSummaryOnlyWindow) {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"status":   "failed",
		"code":     "summary_only_window",
		"error":    "Bir yıldan uzun aralık yalnızca özet tablolarından okunur ve bu okuma şu an tamamlanamadı; ham veri taranmadı. Biraz sonra yeniden deneyin veya aralığı daraltın.",
		"error_en": "A range longer than 1 year is read from the summary tables only, and that read could not be completed now; the raw data was not scanned. Try again shortly or narrow the range.",
		"detail":   err.Error(),
	})
}
