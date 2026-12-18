// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/metadata"
	"github.com/qubesight/control-plane/internal/testutil"
)

// GetCapabilities returns the cached capabilities and drops the error (test helper over getCapabilities).
func (cm *CapabilitiesManager) GetCapabilities(ctx context.Context) capabilities.SystemCapabilities {
	caps, _ := cm.getCapabilities(ctx)
	return caps
}

func TestCapabilitiesManager_GetCapabilities(t *testing.T) {
	// With nil DB connection, should return defaults gracefully without crashing
	cm := NewCapabilitiesManager(nil)
	caps := cm.GetCapabilities(context.Background())

	if !caps.FilebeatEnabled {
		t.Errorf("expected FilebeatEnabled=true by default, got %v", caps.FilebeatEnabled)
	}
	if caps.HasGuardiumLive {
		t.Errorf("expected HasGuardiumLive=false with nil db, got %v", caps.HasGuardiumLive)
	}
	if caps.Timestamp == 0 {
		t.Errorf("expected non-zero Timestamp")
	}

	// Cache test: consecutive call returns cached object
	caps2 := cm.GetCapabilities(context.Background())
	if caps2.Timestamp != caps.Timestamp {
		t.Errorf("expected cached timestamp %d, got %d", caps.Timestamp, caps2.Timestamp)
	}

	// Invalidate test
	cm.InvalidateCache()
	time.Sleep(10 * time.Millisecond)
	caps3 := cm.GetCapabilities(context.Background())
	if caps3.Timestamp < caps.Timestamp {
		t.Errorf("expected new timestamp >= old timestamp after cache invalidate")
	}
}

func TestCapabilitiesHandler(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	cm := NewCapabilitiesManager(nil)
	expectedIDs := []string{
		"active_sensitive_scan",
		"alert_delivery",
		"alerts",
		"analytics",
		"audit_export",
		"audit_logs",
		"auto_update",
		"backup",
		"change_reconciliation",
		"dead_mans_switch",
		"disaster_recovery",
		"enterprise_auth",
		"guardium_management",
		"ha_cluster",
		"identity",
		"immutable_vault",
		"ingest_eventhub",
		"ingest_filebeat",
		"ingest_guardium_live",
		"ingest_guardium_restore",
		"ingest_kinesis",
		"offline_license",
		"policies",
		"reports",
		"scheduled_reports",
		"topology",
	}
	get := func() (capabilities.SystemCapabilities, http.Header, int, []byte) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/system/capabilities", nil)
		rec := httptest.NewRecorder()
		cm.CapabilitiesHandler(rec, req)

		var caps capabilities.SystemCapabilities
		if err := json.Unmarshal(rec.Body.Bytes(), &caps); err != nil {
			t.Fatalf("failed to decode response json: %v", err)
		}
		return caps, rec.Header(), rec.Code, rec.Body.Bytes()
	}

	// Test the real handler response and its JSON contract.
	caps, headers, status, body := get()
	if status != http.StatusOK {
		t.Fatalf("expected status 200, got %d", status)
	}
	if got := headers.Get("Content-Type"); got != "application/json" {
		t.Fatalf("expected Content-Type application/json, got %q", got)
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("failed to decode raw response json: %v", err)
	}
	var schemaVersion int
	if err := json.Unmarshal(raw["schema_version"], &schemaVersion); err != nil {
		t.Fatalf("schema_version must be an integer: %v", err)
	}
	if schemaVersion != 1 || caps.SchemaVersion != 1 {
		t.Fatalf("expected JSON schema_version=1, got raw=%d decoded=%d", schemaVersion, caps.SchemaVersion)
	}
	if caps.Edition != "enterprise" {
		t.Fatalf("expected enterprise edition, got %q", caps.Edition)
	}
	if !caps.FilebeatEnabled {
		t.Errorf("expected FilebeatEnabled=true, got %v", caps.FilebeatEnabled)
	}
	if len(caps.Modules) != len(expectedIDs) || len(caps.Capabilities) != len(expectedIDs) {
		t.Fatalf("expected %d modules and capabilities, got %d and %d", len(expectedIDs), len(caps.Modules), len(caps.Capabilities))
	}
	expectedSet := make(map[string]struct{}, len(expectedIDs))
	for _, id := range expectedIDs {
		expectedSet[id] = struct{}{}
	}
	moduleSet := make(map[string]struct{}, len(caps.Modules))
	for i, module := range caps.Modules {
		id := string(module.ID)
		if _, ok := expectedSet[id]; !ok {
			t.Fatalf("unexpected module ID %q", id)
		}
		if _, ok := moduleSet[id]; ok {
			t.Fatalf("duplicate module ID %q", id)
		}
		moduleSet[id] = struct{}{}
		if id != expectedIDs[i] {
			t.Fatalf("modules are not in deterministic ID order at %d: got %q, want %q", i, id, expectedIDs[i])
		}
		if !module.Enabled {
			t.Fatalf("expected module %q to be enabled", id)
		}
	}
	if !reflect.DeepEqual(moduleSet, expectedSet) {
		t.Fatalf("modules do not match expected ID set: got %v, want %v", moduleSet, expectedSet)
	}
	for id, enabled := range caps.Capabilities {
		if _, ok := expectedSet[string(id)]; !ok {
			t.Fatalf("unexpected capability ID %q", id)
		}
		if !enabled {
			t.Fatalf("expected capability %q to be enabled", id)
		}
	}
	for id := range expectedSet {
		if _, ok := caps.Capabilities[capabilities.CapabilityID(id)]; !ok {
			t.Fatalf("capabilities map is missing %q", id)
		}
	}

	// A second identical call must preserve every contract field.
	caps2, headers2, status2, _ := get()
	if status2 != http.StatusOK || headers2.Get("Content-Type") != "application/json" {
		t.Fatalf("second GET did not preserve HTTP contract: status=%d content-type=%q", status2, headers2.Get("Content-Type"))
	}
	if !reflect.DeepEqual(caps, caps2) {
		t.Fatalf("second GET changed the capabilities contract: first=%+v second=%+v", caps, caps2)
	}

	// Test Method Not Allowed on POST
	reqPost := httptest.NewRequest(http.MethodPost, "/api/v1/system/capabilities", nil)
	recPost := httptest.NewRecorder()
	cm.CapabilitiesHandler(recPost, reqPost)

	if recPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected status 405, got %d", recPost.Code)
	}
}

// Version skew protection: an (old, strict) UI that does not declare itself forward compatible gets only the frozen set; a UI that sends forward_compatible=1
// also sees the new capabilities (2026-11-13 lab incident: a new capability locked up the old UI).
func TestCapabilitiesHandlerLegacyVsForwardCompatible(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	cm := NewCapabilitiesManager(nil)
	const future capabilities.CapabilityID = "future_capability"
	cm.Registry().Register(capabilities.CapabilityInfo{ID: future, Name: "Future", Description: "test", Category: capabilities.CategoryEnterprise, Enabled: true})

	get := func(url string) capabilities.SystemCapabilities {
		t.Helper()
		rec := httptest.NewRecorder()
		cm.CapabilitiesHandler(rec, httptest.NewRequest(http.MethodGet, url, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", url, rec.Code)
		}
		var caps capabilities.SystemCapabilities
		if err := json.Unmarshal(rec.Body.Bytes(), &caps); err != nil {
			t.Fatal(err)
		}
		return caps
	}

	legacy := get("/api/v1/system/capabilities")
	if _, ok := legacy.Capabilities[future]; ok {
		t.Fatal("eski istemciye yeni yetenek gönderildi")
	}
	if len(legacy.Capabilities) != len(capabilities.LegacyClientIDs) || len(legacy.Modules) != len(capabilities.LegacyClientIDs) {
		t.Fatalf("eski istemci tam olarak donmuş kümeyi almalı: %d yetenek, %d modül, küme %d",
			len(legacy.Capabilities), len(legacy.Modules), len(capabilities.LegacyClientIDs))
	}
	for _, id := range capabilities.LegacyClientIDs {
		if _, ok := legacy.Capabilities[id]; !ok {
			t.Fatalf("eski istemcinin beklediği %q yok", id)
		}
	}
	for _, url := range []string{"/api/v1/system/capabilities?forward_compatible=0", "/api/v1/system/capabilities?forward_compatible=true"} {
		if _, ok := get(url).Capabilities[future]; ok {
			t.Fatalf("%s: yalnız forward_compatible=1 tam kümeyi açmalı", url)
		}
	}

	full := get("/api/v1/system/capabilities?forward_compatible=1")
	if !full.Capabilities[future] {
		t.Fatal("ileri uyumlu istemci yeni yeteneği görmeli")
	}
	found := false
	for _, m := range full.Modules {
		found = found || m.ID == future
	}
	// The full set = all the capabilities in the registry (the frozen set + those added later, e.g. sensitive_ai_review) + the test's capability.
	if !found || len(full.Capabilities) != len(capabilities.DefaultRegistry().GetAll())+1 {
		t.Fatalf("ileri uyumlu istemci tam kümeyi almalı: %d yetenek", len(full.Capabilities))
	}

	// The cached response must not change while being filtered for an old client: the forward compatible request that follows still gets the full set.
	_ = get("/api/v1/system/capabilities")
	if !get("/api/v1/system/capabilities?forward_compatible=1").Capabilities[future] {
		t.Fatal("eski istemci süzmesi önbellekteki yanıtı bozdu")
	}
}

// filebeat_enabled is read from the PostgreSQL general setting (on if there is no record).
func TestCapabilitiesFilebeatEnabledFollowsTheLatestSetting(t *testing.T) {
	_, conn := testGM(t)
	pg := testutil.Postgres(t)
	ctx := context.Background()
	caps := func() bool {
		cm := NewCapabilitiesManager(conn)
		cm.SetMetadataDB(func() *sql.DB { return pg })
		return cm.GetCapabilities(ctx).FilebeatEnabled
	}
	if _, err := pg.Exec(`DELETE FROM system_settings WHERE key = $1`, metadata.SettingFilebeatEnabled); err != nil {
		t.Fatal(err)
	}
	if !caps() {
		t.Fatal("kayıt yokken Filebeat açık görünmeli")
	}
	if err := metadata.SetFilebeatEnabled(ctx, pg, false); err != nil {
		t.Fatal(err)
	}
	if caps() {
		t.Fatal("ayar kapalıyken Filebeat açık görünmemeli")
	}
	if err := metadata.SetFilebeatEnabled(ctx, pg, true); err != nil {
		t.Fatal(err)
	}
	if !caps() {
		t.Fatal("ayar açıkken Filebeat açık görünmeli")
	}
}

// The Guardium live/archive state is read from the Central Manager and archive environment records in PostgreSQL.
func TestCapabilitiesGuardiumFromPostgres(t *testing.T) {
	pg := testutil.Postgres(t)
	ctx := context.Background()
	caps := func() capabilities.SystemCapabilities {
		cm := NewCapabilitiesManager(nil)
		cm.SetMetadataDB(func() *sql.DB { return pg })
		return cm.GetCapabilities(ctx)
	}
	if c := caps(); c.HasGuardium || c.HasGuardiumLive || c.HasGuardiumArchive {
		t.Fatalf("kayıt yokken Guardium görünmemeli: %+v", c)
	}
	if _, err := pg.Exec(`INSERT INTO guardium_restore_envs (env_id, name) VALUES ('e1', 'arsiv')`); err != nil {
		t.Fatal(err)
	}
	if c := caps(); !c.HasGuardium || c.HasGuardiumLive || !c.HasGuardiumArchive {
		t.Fatalf("yalnız arşiv: %+v", c)
	}
	if _, err := pg.Exec(`INSERT INTO guardium_cm_settings (cm_ip, name) VALUES ('10.0.0.1', 'CM')`); err != nil {
		t.Fatal(err)
	}
	if c := caps(); !c.HasGuardiumLive {
		t.Fatalf("Central Manager kaydı canlı akışı açmalı: %+v", c)
	}
}
