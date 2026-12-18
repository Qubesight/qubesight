// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package capabilities

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
)

func TestCORE04AStableCapabilityIDs(t *testing.T) {
	EnterpriseForTest(t)
	reg := DefaultRegistry()
	modules := reg.GetAll()
	expectedIDs := []string{
		"active_sensitive_scan",
		"ai_tickets",
		"alert_delivery",
		"alerts",
		"analytics",
		"audit_export",
		"audit_logs",
		"auto_update",
		"backup",
		"change_reconciliation",
		"data_masking",
		"dead_mans_switch",
		"disaster_recovery",
		"enterprise_auth",
		"entitlements",
		"external_llm",
		"guardium_management",
		"ha_cluster",
		"identity",
		"immutable_vault",
		"ingest_eventhub",
		"ingest_filebeat",
		"ingest_guardium_live",
		"ingest_guardium_restore",
		"ingest_kinesis",
		"mcp_server",
		"offline_license",
		"orchestration",
		"policies",
		"report_alerts",
		"reports",
		"scheduled_reports",
		"sensitive_ai_review",
		"topology",
	}
	if len(modules) != len(expectedIDs) {
		t.Fatalf("expected %d canonical capabilities, got %d", len(expectedIDs), len(modules))
	}

	seen := make(map[CapabilityID]struct{}, len(modules))
	for i, module := range modules {
		if module.ID == "" {
			t.Fatal("capability ID must not be empty")
		}
		if _, ok := seen[module.ID]; ok {
			t.Fatalf("duplicate capability ID %q", module.ID)
		}
		seen[module.ID] = struct{}{}
		if string(module.ID) != expectedIDs[i] {
			t.Fatalf("unexpected capability at index %d: got %q, want %q", i, module.ID, expectedIDs[i])
		}
		if !module.Enabled {
			t.Fatalf("default development/enterprise registry must enable %q", module.ID)
		}
		if i > 0 && modules[i-1].ID >= module.ID {
			t.Fatalf("capability catalog is not sorted at %d: %q then %q", i, modules[i-1].ID, module.ID)
		}
	}
}

func TestCORE04AUnknownCapabilityRejected(t *testing.T) {
	reg := DefaultRegistry()
	const unknown CapabilityID = "does_not_exist"

	if _, ok := reg.Get(unknown); ok {
		t.Fatal("unknown capability unexpectedly resolved")
	}
	if err := reg.SetEnabled(unknown, true); err == nil {
		t.Fatal("expected unknown capability enablement to be rejected")
	}
}

func TestCORE04ADeterministicCatalog(t *testing.T) {
	reg := DefaultRegistry()
	first := reg.GetAll()
	second := reg.GetAll()
	if !reflect.DeepEqual(first, second) {
		t.Fatal("capability catalog is not deterministic")
	}
	for i := 1; i < len(first); i++ {
		if first[i-1].ID >= first[i].ID {
			t.Fatalf("capability catalog is not sorted at %d: %q then %q", i, first[i-1].ID, first[i].ID)
		}
	}
}

func TestCORE04AConcurrentReads(t *testing.T) {
	reg := DefaultRegistry()
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = reg.GetAll()
				_ = reg.ToMap()
				_ = reg.IsEnabled(CapAnalytics)
				if i == 0 && j == 0 {
					if err := reg.SetEnabled(CapIngestKinesis, false); err != nil {
						t.Errorf("concurrent optional capability update failed: %v", err)
					}
					if err := reg.SetEnabled(CapIngestKinesis, true); err != nil {
						t.Errorf("concurrent optional capability restore failed: %v", err)
					}
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestCORE04ARBACIndependent(t *testing.T) {
	reg := DefaultRegistry()

	// Capability availability is an edition/module concern. User roles are
	// intentionally absent from the registry and cannot turn a capability on.
	if !reg.IsEnabled(CapPolicies) {
		t.Fatal("capability must be available before user authorization is evaluated")
	}
	if _, ok := reg.Get(CapPolicies); !ok {
		t.Fatal("canonical capability disappeared from registry")
	}
}

func TestDefaultRegistry(t *testing.T) {
	EnterpriseForTest(t)
	reg := DefaultRegistry()
	if reg.Edition() != "enterprise" {
		t.Errorf("expected edition enterprise, got %s", reg.Edition())
	}

	// Verify all defaults are enabled
	for _, capID := range []CapabilityID{
		CapAnalytics, CapPolicies, CapAuditLogs, CapReports,
		CapIngestKinesis, CapIngestEventHub, CapIngestFilebeat,
		CapIngestGuardiumLive, CapIngestGuardiumRestore,
		CapGuardiumManagement, CapEnterpriseAuth,
	} {
		if !reg.IsEnabled(capID) {
			t.Errorf("expected capability %s to be enabled by default", capID)
		}
	}

	// Required capability cannot be disabled
	err := reg.SetEnabled(CapAnalytics, false)
	if err == nil {
		t.Errorf("expected error when disabling required capability CapAnalytics")
	}

	// Optional capability can be disabled
	err = reg.SetEnabled(CapIngestKinesis, false)
	if err != nil {
		t.Fatalf("failed to disable optional capability: %v", err)
	}
	if reg.IsEnabled(CapIngestKinesis) {
		t.Errorf("expected CapIngestKinesis to be disabled")
	}
}

func TestRequireCapabilityMiddleware(t *testing.T) {
	reg := DefaultRegistry()

	sampleHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	// 1. Positive: Enabled capability
	guarded := RequireCapability(reg, CapAnalytics)(sampleHandler)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	guarded.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", rec.Code)
	}
	if rec.Body.String() != "ok" {
		t.Errorf("expected body 'ok', got %q", rec.Body.String())
	}

	// 2. Negative: Disable capability and verify clean 501 rejection
	_ = reg.SetEnabled(CapGuardiumManagement, false)
	guardDisabled := RequireCapability(reg, CapGuardiumManagement)(sampleHandler)
	recDisabled := httptest.NewRecorder()
	guardDisabled.ServeHTTP(recDisabled, req)

	if recDisabled.Code != http.StatusNotImplemented {
		t.Errorf("expected status 501 Not Implemented, got %d", recDisabled.Code)
	}

	var resp CapabilityErrorResponse
	if err := json.NewDecoder(recDisabled.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if resp.Error != "capability_disabled" || resp.Capability != CapGuardiumManagement {
		t.Errorf("unexpected error payload: %+v", resp)
	}
}

// Edition gate: without a license the Enterprise category is closed, the Community capabilities (users, alarms, backup, license page,
// Guardium manual restore) stay open; when a license arrives Enterprise opens and the edition name changes.
func TestEditionGateFollowsLicense(t *testing.T) {
	licensed := false
	SetLicenseCheck(func() bool { return licensed })
	t.Cleanup(func() { SetLicenseCheck(nil) })
	reg := DefaultRegistry()

	community := []CapabilityID{CapAnalytics, CapReports, CapIdentity, CapAlerts, CapBackup, CapOfflineLicense, CapIngestFilebeat, CapAutoUpdate,
		CapIngestGuardiumLive, CapIngestGuardiumRestore, CapPolicies, CapAuditLogs, CapTopology}
	enterprise := []CapabilityID{CapGuardiumManagement, CapEnterpriseAuth, CapAlertDelivery, CapDeadMansSwitch, CapDisasterRecovery,
		CapHACluster, CapImmutableVault, CapScheduledReports, CapActiveSensitiveScan, CapAuditExport, CapIngestKinesis, CapIngestEventHub, CapChangeReconciliation, CapSensitiveAIReview, CapDataMasking, CapAITickets,
		CapExternalLLM, CapMCPServer, CapOrchestration, CapEntitlements, CapReportAlerts}

	if reg.Edition() != "community" {
		t.Fatalf("edition without license = %q", reg.Edition())
	}
	for _, id := range community {
		if !reg.IsEnabled(id) {
			t.Fatalf("community capability %s must stay enabled without a license", id)
		}
	}
	m := reg.ToMap()
	for _, id := range enterprise {
		if reg.IsEnabled(id) || m[id] {
			t.Fatalf("enterprise capability %s must be off without a license", id)
		}
		if c, _ := reg.Get(id); c.Enabled {
			t.Fatalf("Get(%s) reports enabled without a license", id)
		}
	}
	// Every capability in the registry must be in one of the two lists (so that the edition is chosen consciously when a new capability is added).
	if got, want := len(reg.GetAll()), len(community)+len(enterprise); got != want {
		t.Fatalf("capabilities %d, classified %d: classify every new capability as community or enterprise", got, want)
	}

	licensed = true
	if reg.Edition() != "enterprise" {
		t.Fatalf("edition with license = %q", reg.Edition())
	}
	for _, id := range enterprise {
		if !reg.IsEnabled(id) {
			t.Fatalf("enterprise capability %s must be on with a license", id)
		}
	}
}

// A gate that closes only writing: while the capability is closed the list (GET/HEAD) passes read-only and names the closed capability in a header; add/delete
// get 501. While the capability is open there is no header and every method passes.
func TestRequireCapabilityForWritesLetsReadsThrough(t *testing.T) {
	licensed := false
	SetLicenseCheck(func() bool { return licensed })
	t.Cleanup(func() { SetLicenseCheck(nil) })
	reg := DefaultRegistry()
	calls := 0
	h := RequireCapabilityForWritesFunc(reg, CapIngestEventHub, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusOK)
	})
	do := func(method string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(method, "/api/v1/eventhub/integrations", nil))
		return rec
	}
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		if rec := do(m); rec.Code != http.StatusOK || rec.Header().Get(HeaderCapabilityDisabled) != string(CapIngestEventHub) {
			t.Fatalf("%s while disabled: %d %q", m, rec.Code, rec.Header().Get(HeaderCapabilityDisabled))
		}
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		if rec := do(m); rec.Code != http.StatusNotImplemented {
			t.Fatalf("%s while disabled must be 501, got %d", m, rec.Code)
		}
	}
	if calls != 2 {
		t.Fatalf("handler must run only for the reads, ran %d times", calls)
	}
	licensed = true
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		if rec := do(m); rec.Code != http.StatusOK || rec.Header().Get(HeaderCapabilityDisabled) != "" {
			t.Fatalf("%s while enabled: %d %q", m, rec.Code, rec.Header().Get(HeaderCapabilityDisabled))
		}
	}
}

// The gate starts CLOSED: when no licence check was installed (a build from source, code with the line that installs the check deleted, a test)
// every Enterprise-category capability is off, endpoints answer 501 and Edition is "community". NewRegistry("enterprise") does not open it either.
func TestNoLicenseCheckFailsClosed(t *testing.T) {
	SetLicenseCheck(nil)
	if Licensed() {
		t.Fatal("Licensed() must be false when no check is installed")
	}
	for _, reg := range []*Registry{DefaultRegistry(), NewRegistry(""), NewRegistry("enterprise")} {
		if reg.Edition() != "community" {
			t.Fatalf("edition without a check = %q, want community", reg.Edition())
		}
	}
	reg := DefaultRegistry()
	reg.Register(CapabilityInfo{ID: "zz_future_enterprise", Category: CategoryEnterprise, Enabled: true})
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	n := 0
	for _, c := range reg.GetAll() {
		rec := httptest.NewRecorder()
		RequireCapability(reg, c.ID)(next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
		if c.Category == CategoryEnterprise {
			n++
			if c.Enabled || reg.IsEnabled(c.ID) || reg.ToMap()[c.ID] {
				t.Errorf("enterprise capability %s is on without a licence check", c.ID)
			}
			if rec.Code != http.StatusNotImplemented {
				t.Errorf("enterprise capability %s answers %d without a licence check, want 501", c.ID, rec.Code)
			}
		} else if rec.Code != http.StatusOK {
			t.Errorf("community capability %s answers %d, want 200", c.ID, rec.Code)
		}
	}
	if n < 17 {
		t.Fatalf("only %d enterprise capabilities seen", n)
	}
	// A check that says "licensed" opens the gate; it closes again when the test ends.
	EnterpriseForTest(t)
	if !Licensed() || !reg.IsEnabled(CapHACluster) {
		t.Fatal("EnterpriseForTest must open the gate")
	}
}
