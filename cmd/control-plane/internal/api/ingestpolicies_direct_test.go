// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

func newIngestPolicyTestManager(t *testing.T) *IngestPolicyManager {
	t.Helper()
	gm := NewGuardiumManager(nil)
	gm.SetDB(testutil.Postgres(t))
	return NewIngestPolicyManager(nil, gm)
}

func ingestPost(t *testing.T, pm *IngestPolicyManager, h http.HandlerFunc, url, body string) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodPost, url, strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", url, rec.Code, rec.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

// The "Write directly" (DIRECT) action is stored in the API and read back; an unknown action falls back to LOG as before.
func TestIngestPolicyAPIStoresTheDirectAction(t *testing.T) {
	pm := newIngestPolicyTestManager(t)
	body := `{"name":"Guardium direkt","description":"test","enabled":false,"rules":[
		{"description":"Guardium'dan gelenleri direkt yaz","action":"direct","criteria":[{"field":"product","operator":"eq","value":"Guardium"}]},
		{"description":"bilinmeyen eylem","action":"weird","criteria":[]},
		{"description":"yoksay","action":"IGNORE","criteria":[{"field":"db_user","operator":"eq","value":"x"}]}]}`
	rec := httptest.NewRecorder()
	pm.IngestPoliciesHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/ingest/policies", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("kayıt: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	pm.IngestPoliciesHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/ingest/policies", nil))
	var out struct {
		Policies []struct {
			Name  string `json:"name"`
			Rules []struct {
				Order    int    `json:"order"`
				Action   string `json:"action"`
				Criteria []struct {
					Field string `json:"field"`
					Value string `json:"value"`
				} `json:"criteria"`
			} `json:"rules"`
		} `json:"policies"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Policies) != 1 {
		t.Fatalf("liste: %v %s", err, rec.Body.String())
	}
	r := out.Policies[0].Rules
	if len(r) != 3 || r[0].Action != "DIRECT" || r[1].Action != "LOG" || r[2].Action != "IGNORE" {
		t.Fatalf("eylemler: %+v", r)
	}
	if r[0].Order != 1 || len(r[0].Criteria) != 1 || r[0].Criteria[0].Field != "product" || r[0].Criteria[0].Value != "Guardium" {
		t.Fatalf("DIRECT kuralı en üstte ve kriteriyle saklanmalı: %+v", r[0])
	}
}

// Policies are in PostgreSQL: a single active policy at a time (protected by the database index, activation is a single transaction), saving under the same name
// updates, deletion deletes together with the rules; name and ID pass as parameters (a malicious name cannot touch another record).
func TestIngestPolicySingleActiveAndHostileNames(t *testing.T) {
	pm := newIngestPolicyTestManager(t)
	dbx, _ := pm.pg()
	a := ingestPost(t, pm, pm.IngestPoliciesHandler, "/api/v1/ingest/policies", `{"name":"A","enabled":true,"rules":[{"description":"r1","action":"IGNORE","criteria":[]}]}`)["id"].(string)
	b := ingestPost(t, pm, pm.IngestPoliciesHandler, "/api/v1/ingest/policies", `{"name":"B","enabled":true,"rules":[]}`)["id"].(string)
	hostile := ingestPost(t, pm, pm.IngestPoliciesHandler, "/api/v1/ingest/policies", `{"name":"X' OR 1=1 --","enabled":false,"rules":[]}`)["id"].(string)
	active := func() []string {
		var ids []string
		rows, err := dbx.Query(`SELECT id FROM ingest_policies WHERE enabled ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			_ = rows.Scan(&id)
			ids = append(ids, id)
		}
		return ids
	}
	if got := active(); len(got) != 1 || got[0] != b {
		t.Fatalf("yalnız son etkinleştirilen aktif olmalı: %v (a=%s b=%s)", got, a, b)
	}
	ingestPost(t, pm, pm.IngestPolicyActivateHandler, "/api/v1/ingest/policies/activate", `{"id":"`+a+`"}`)
	if got := active(); len(got) != 1 || got[0] != a {
		t.Fatalf("etkinleştirme diğerini kapatmalı: %v", got)
	}
	// Saving again under the same name updates (does not create a new ID); the rules are refreshed.
	again := ingestPost(t, pm, pm.IngestPoliciesHandler, "/api/v1/ingest/policies", `{"name":"A","enabled":true,"rules":[{"description":"r1","action":"LOG","criteria":[]},{"description":"r2","action":"DIRECT","criteria":[]}]}`)["id"].(string)
	var n, rules int
	_ = dbx.QueryRow(`SELECT count(*) FROM ingest_policies`).Scan(&n)
	_ = dbx.QueryRow(`SELECT count(*) FROM ingest_policy_rules WHERE policy_id = $1`, a).Scan(&rules)
	if again != a || n != 3 || rules != 2 {
		t.Fatalf("aynı ad güncellemeli: id %s/%s, politika %d, kural %d", again, a, n, rules)
	}
	rec := httptest.NewRecorder()
	pm.IngestPoliciesHandler(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/ingest/policies?id="+hostile, nil))
	_ = dbx.QueryRow(`SELECT count(*) FROM ingest_policies`).Scan(&n)
	if rec.Code != http.StatusOK || n != 2 {
		t.Fatalf("kötü niyetli adlı kayıt silinirken diğerleri kalmalı: %d %d", rec.Code, n)
	}
	rec = httptest.NewRecorder()
	pm.IngestPoliciesHandler(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/ingest/policies?id="+a, nil))
	_ = dbx.QueryRow(`SELECT count(*) FROM ingest_policy_rules WHERE policy_id = $1`, a).Scan(&rules)
	if rules != 0 {
		t.Fatalf("politika silinince kuralları da silinmeli: %d", rules)
	}
}

// Every ingest-policy notice (save, activate, deactivate, delete) carries an English text next to the Turkish one.
func TestIngestPolicyNoticesAreBilingual(t *testing.T) {
	pm := newIngestPolicyTestManager(t)
	check := func(step string, out map[string]any) {
		t.Helper()
		tr, _ := out["message"].(string)
		en, _ := out["message_en"].(string)
		if tr == "" || en == "" || tr == en || strings.ContainsAny(en, "ğışçöüİ") {
			t.Fatalf("%s: message=%q message_en=%q", step, tr, en)
		}
	}
	saved := ingestPost(t, pm, pm.IngestPoliciesHandler, "/api/v1/ingest/policies", `{"name":"EN","enabled":false,"rules":[]}`)
	check("save", saved)
	id := saved["id"].(string)
	check("activate", ingestPost(t, pm, pm.IngestPolicyActivateHandler, "/api/v1/ingest/policies/activate", `{"id":"`+id+`"}`))
	check("deactivate", ingestPost(t, pm, pm.IngestPolicyActivateHandler, "/api/v1/ingest/policies/activate", `{"id":"`+id+`","enable":false}`))
	rec := httptest.NewRecorder()
	pm.IngestPoliciesHandler(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/ingest/policies?id="+id, nil))
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	check("delete", out)
	// An unknown policy: the error is bilingual too.
	rec = httptest.NewRecorder()
	pm.IngestPolicyActivateHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/ingest/policies/activate", strings.NewReader(`{"id":"00000000-0000-0000-0000-000000000000"}`)))
	if !strings.Contains(rec.Body.String(), `"error_en":"policy not found"`) {
		t.Fatalf("unknown policy: %d %s", rec.Code, rec.Body.String())
	}
}
