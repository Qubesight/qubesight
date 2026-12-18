// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"strconv"
	"strings"

	"testing"
	"time"
)

type invRow struct {
	user, ip, db, verb, objects, sql, prog, session, succ string
	at                                                    time.Time
}

func toStrings(v any) []string {
	arr, _ := v.([]any)
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		out = append(out, x.(string))
	}
	return out
}

func TestEvidencePromptFitsBudget(t *testing.T) {
	at := time.Date(2026, 11, 12, 12, 29, 49, 0, time.UTC)
	ev := invEvidence{Subject: investigateSubject{User: "U", Time: at.Format(time.RFC3339)}}
	for i := 0; i < 60; i++ {
		sqlText := "select * from ata.musteri where id = " + strings.Repeat("9", 5) + " and note = '" + strings.Repeat("x", 300) + "'"
		if i%2 == 0 {
			sqlText = "select usename from pg_user"
		}
		ev.Timeline = append(ev.Timeline, invEvent{ID: "T" + strconv.Itoa(i+1), Time: at.Add(time.Duration(i-30) * time.Second), User: "U", SQL: sqlText, OK: true})
	}
	f := ev.Timeline[30]
	f.ID = "E1"
	ev.Focal = &f
	full := evidencePrompt(ev, false, 0)
	small := evidencePrompt(ev, true, invLocalPromptChars)
	if len(full) <= invLocalPromptChars || len(small) > invLocalPromptChars {
		t.Fatalf("full=%d small=%d", len(full), len(small))
	}
	if !strings.Contains(small, `"focal"`) || !strings.Contains(small, `"repeats"`) || strings.Contains(small, "99999") {
		t.Fatalf("compaction lost the focal event, did not merge repeats or did not mask: %s", small[:min(len(small), 400)])
	}
}

func TestEvidencePromptTrimsLists(t *testing.T) {
	at := time.Date(2026, 11, 12, 12, 29, 49, 0, time.UTC)
	ev := invEvidence{Subject: investigateSubject{User: "U", Time: at.Format(time.RFC3339)}}
	for i := 0; i < 10; i++ {
		ev.Signals = append(ev.Signals, invSignal{ID: "G" + strconv.Itoa(i+1), Template: strings.Repeat("select x from y where z = ? ", 10), Severity: "high"})
		ev.Sensitive = append(ev.Sensitive, invSensitive{ID: "S" + strconv.Itoa(i+1), Object: "tablo_" + strconv.Itoa(i), Level: "high", Labels: []string{"PII", "SALARY"}})
		ev.Timeline = append(ev.Timeline, invEvent{ID: "T" + strconv.Itoa(i+1), Time: at, User: "U", SQL: "grant " + strconv.Itoa(i), OK: true})
	}
	if p := evidencePrompt(ev, false, invLocalPromptChars); len(p) > invLocalPromptChars {
		t.Fatalf("prompt %d chars over budget %d", len(p), invLocalPromptChars)
	}
}

// Lab build 22: the Dashboards page crashed ("Cannot read properties of null (reading 'map')") when an Investigate summary finished. A finding whose evidence ids were all dropped as unknown
// (or an answer without next steps) left a nil list, which the JSON carried as null. The assessment that is sent never has a null list.
func TestInvAssessmentNormalizedHasNoNullLists(t *testing.T) {
	var as invAssessment
	as.Verdict = "needs_more_info"
	as.Findings = append(as.Findings, struct {
		Text     string   `json:"text"`
		Evidence []string `json:"evidence"`
	}{Text: "cited an id that is not in the evidence"}) // Evidence nil
	for name, a := range map[string]invAssessment{"nil findings and steps": {Verdict: "benign"}, "finding with nil evidence": as, "rule based, no ids": invRuleAssessment(invEvidence{}, "en")} {
		b, err := json.Marshal(a.normalized())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "null") {
			t.Errorf("%s: %s", name, b)
		}
	}
}
