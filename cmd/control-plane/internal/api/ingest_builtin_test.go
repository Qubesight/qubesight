// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The built-in aws_rdsadmin rule exists on every installation (migration 061), is OFF by default, can be turned on and off, the choice is preserved, and if deleted
// it is added again (as off); an unknown rule is not accepted. The one exception is login_heartbeat (migration 094, AM5): it matches only QubeSight's own
// heartbeat login and is ON by default.
func TestIngestBuiltinRulesSeededOffToggleAndReseed(t *testing.T) {
	pm := newIngestPolicyTestManager(t)
	list := func() []builtinIngestRule {
		rec := httptest.NewRecorder()
		pm.IngestBuiltinRulesHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/ingest/policies/builtin", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Rules []builtinIngestRule `json:"rules"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Rules
	}
	byID := func(rs []builtinIngestRule, id string) builtinIngestRule {
		for _, r := range rs {
			if r.ID == id {
				return r
			}
		}
		t.Fatalf("rule %s missing: %+v", id, rs)
		return builtinIngestRule{}
	}
	rules := list()
	if len(rules) != 6 {
		t.Fatalf("seeded rules: %+v", rules)
	}
	for _, id := range []string{"aws_rdsadmin", "aws_oracle_rdssec", "aws_sqlserver_system", "azure_postgres_azuresu", "azure_sqlmi_connectivity_probe"} {
		r := byID(rules, id)
		if r.Enabled || r.DefaultEnabled || r.WarningEN == "" || r.Warning == "" || r.NameEN == "" || r.Name == "" || r.DescriptionEN == "" {
			t.Fatalf("seeded rule must be off and fully described: %+v", r)
		}
	}
	if r := byID(rules, "login_heartbeat"); !r.Enabled || !r.DefaultEnabled || r.NameEN == "" || r.Name == "" || r.DescriptionEN == "" || r.WarningEN == "" {
		t.Fatalf("login_heartbeat must be seeded ON (the one exception) and fully described: %+v", r)
	}
	ingestPost(t, pm, pm.IngestBuiltinRulesHandler, "/api/v1/ingest/policies/builtin", `{"id":"aws_rdsadmin","enabled":true}`)
	if r := byID(list(), "aws_rdsadmin"); !r.Enabled || r.ChangedAt == nil {
		t.Fatalf("after on: %+v", r)
	}
	if r := byID(list(), "aws_oracle_rdssec"); r.Enabled {
		t.Fatal("turning one rule on must not turn on another")
	}
	// The choice is preserved even if the migration runs again (the seed is ON CONFLICT DO NOTHING).
	db := pm.GM.getDB()
	if _, err := db.ExecContext(context.Background(), `INSERT INTO ingest_builtin_rules (id, enabled) VALUES ('aws_rdsadmin', FALSE) ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if r := byID(list(), "aws_rdsadmin"); !r.Enabled {
		t.Fatal("reseed must keep the customer's choice")
	}
	// Even if the row is deleted, the rule appears again (with its default state: login_heartbeat on, the others off).
	if _, err := db.ExecContext(context.Background(), `DELETE FROM ingest_builtin_rules`); err != nil {
		t.Fatal(err)
	}
	readded := list()
	if len(readded) != 6 {
		t.Fatalf("re-added rules: %+v", readded)
	}
	for _, r := range readded {
		if r.Enabled != (r.ID == "login_heartbeat") {
			t.Fatalf("re-added rules must be off except login_heartbeat: %+v", readded)
		}
	}
	for _, body := range []string{`{"id":"nope","enabled":true}`, `{"id":"aws_rdsadmin"}`, `{}`} {
		rec := httptest.NewRecorder()
		pm.IngestBuiltinRulesHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/ingest/policies/builtin", strings.NewReader(body)))
		if rec.Code == http.StatusOK {
			t.Fatalf("%s accepted", body)
		}
	}
}

// An rdsadmin burst is not summarized automatically even in automatic mode: it carries a review reason.
func TestRDSAdminTupleNeedsReview(t *testing.T) {
	v := checkTuple(IgnoreTuple{DBUser: "rdsadmin", ClientIP: "10.0.0.1", SourceProgram: "x"}, nil, ",")
	found := false
	for _, r := range qsReviewReasons(v) {
		if r == "aws_managed_user" {
			found = true
		}
	}
	if !found {
		t.Fatalf("rdsadmin must need review: %+v", v)
	}
	if v2 := checkTuple(IgnoreTuple{DBUser: "rdsadmin_app", ClientIP: "10.0.0.1", SourceProgram: "x"}, nil, ","); len(qsReviewReasons(v2)) != 0 {
		t.Fatalf("other users unaffected: %+v", v2)
	}
}
