// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"
)

func TestPlanCreateSavedReportMarksAISource(t *testing.T) {
	a := &Assurance{}
	ch, err := a.planCreateSavedReport(context.Background(), nil, map[string]any{"name": "Failed logins", "base_report": "SQL Aktivitesi (Tümü)", "description": "failed logins last week"})
	if err != nil {
		t.Fatal(err)
	}
	b, ok := ch.Body.(map[string]any)
	if !ok {
		t.Fatalf("body type %T", ch.Body)
	}
	if b["source"] != "ai" || b["prompt"] != "failed logins last week" {
		t.Fatalf("source/prompt missing: %v", b)
	}
}
