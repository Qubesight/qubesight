// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 2.0.139 rc1 #22: CSV/PDF headers use the UI's translated column labels; unusable labels fall back to the column name and a
// label cannot smuggle a spreadsheet formula or a line break into the header row.
func TestExportColumnLabels(t *testing.T) {
	gm := &GuardiumManager{}
	body := `{"request":{"report_name":"x"},"format":"csv","columns":["SQL Timestamp","DB User Name","Object Name"],"filename":"r","lang":"tr",
		"column_labels":{"SQL Timestamp":"SQL zamanı","DB User Name":"DB kullanıcısı\nx","Object Name":"   ","Other":"=HYPERLINK(1)"}}`
	rec := httptest.NewRecorder()
	gm.ReportExportPrepareHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/guardium/reports/export/prepare", strings.NewReader(body)))
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Token == "" {
		t.Fatalf("prepare: %d %s", rec.Code, rec.Body.String())
	}
	exportJobsMu.Lock()
	job := exportJobs[out.Token]
	delete(exportJobs, out.Token)
	exportJobsMu.Unlock()
	if job == nil {
		t.Fatal("no job")
	}
	if got := job.headerOf("SQL Timestamp"); got != "SQL zamanı" {
		t.Errorf("label: %q", got)
	}
	if got := job.headerOf("DB User Name"); got != "DB kullanıcısı x" {
		t.Errorf("one-line label: %q", got)
	}
	if got := job.headerOf("Object Name"); got != "Object Name" {
		t.Errorf("blank label falls back: %q", got)
	}
	if got := csvCell(csvFormulaSafe(job.headerOf("Other"))); got != `"'=HYPERLINK(1)"` {
		t.Errorf("formula label is neutralised in the CSV header: %s", got)
	}
	if (&exportJob{}).headerOf("SQL Timestamp") != "SQL Timestamp" {
		t.Error("without labels the column name stays")
	}
}
