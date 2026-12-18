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

// Session-conditional recording (SESSION_GATE), the mask and the trigger pattern are stored in the API and read back. The trigger pattern is accepted only for SESSION_GATE,
// an invalid pattern gets 400 (it would stop the policy from loading on the worker); the mask is meaningless on an IGNORE rule and is not stored.
func TestIngestPolicyAPIStoresSessionGateMaskAndTrigger(t *testing.T) {
	pm := newIngestPolicyTestManager(t)
	for _, bad := range []string{
		`{"name":"x","rules":[{"description":"a","action":"SESSION_GATE","params":{"trigger":"(unclosed"},"criteria":[]}]}`,
		`{"name":"x","rules":[{"description":"a","action":"LOG","params":{"trigger":"^call"},"criteria":[]}]}`,
	} {
		rec := httptest.NewRecorder()
		pm.IngestPoliciesHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/ingest/policies", strings.NewReader(bad)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("geçersiz tetik 400 almalı: %d %s", rec.Code, rec.Body.String())
		}
	}
	body := `{"name":"Uygulama hesapları","enabled":false,"rules":[
		{"description":"rol değişirse kaydet","action":"session_gate","mask":true,"params":{"trigger":" ^\\s*call\\s+impersonate\\( "},
		 "criteria":[{"field":"db_user","operator":"in_group","group":"App Accounts"}]},
		{"description":"kişisel veriyi maskele","action":"LOG","mask":true,"criteria":[{"field":"db_name","operator":"eq","value":"crm"}]},
		{"description":"yoksay","action":"IGNORE","mask":true,"criteria":[{"field":"db_user","operator":"eq","value":"x"}]}]}`
	ingestPost(t, pm, pm.IngestPoliciesHandler, "/api/v1/ingest/policies", body)
	rec := httptest.NewRecorder()
	pm.IngestPoliciesHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/ingest/policies", nil))
	var out struct {
		Policies []struct {
			Rules []ingestRuleDTO `json:"rules"`
		} `json:"policies"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Policies) != 1 {
		t.Fatalf("liste: %v %s", err, rec.Body.String())
	}
	r := out.Policies[0].Rules
	if len(r) != 3 {
		t.Fatalf("kurallar: %+v", r)
	}
	if r[0].Action != "SESSION_GATE" || !r[0].Mask || r[0].Params.Trigger != `^\s*call\s+impersonate\(` {
		t.Fatalf("SESSION_GATE kuralı: %+v", r[0])
	}
	if r[1].Action != "LOG" || !r[1].Mask || r[1].Params.Trigger != "" {
		t.Fatalf("maskeli LOG kuralı: %+v", r[1])
	}
	if r[2].Action != "IGNORE" || r[2].Mask {
		t.Fatalf("IGNORE kuralında maske saklanmamalı: %+v", r[2])
	}
}
