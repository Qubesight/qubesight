// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func setup02BBasePlan() DetailedSetupPlan {
	plan := *DefaultDetailedSetupPlan()
	plan.AdminPassword = "SecurePassword!2026"
	return plan
}

func TestSETUP02B_PlanNormalizationAndValidation(t *testing.T) {
	tests := []struct {
		name      string
		mutate    func(*DetailedSetupPlan)
		wantError string
		check     func(*testing.T, DetailedSetupPlan)
	}{
		{
			name: "single host defaults",
			mutate: func(p *DetailedSetupPlan) {
				p.DeploymentMode = ""
				p.ClickHouse.Mode = ""
			},
			check: func(t *testing.T, p DetailedSetupPlan) {
				if p.DeploymentMode != DeploymentSingleHost || p.ClickHouse.Mode != ClickHouseBundled {
					t.Fatalf("defaults not normalized: mode=%q clickhouse=%q", p.DeploymentMode, p.ClickHouse.Mode)
				}
				if p.Resources.WorkerMemory != "4Gi" || p.Resources.MetadataDBStorageSize != "20Gi" {
					t.Fatalf("resource defaults not normalized: %+v", p.Resources)
				}
			},
		},
		{
			name: "separate clickhouse database",
			mutate: func(p *DetailedSetupPlan) {
				p.ClickHouse.Database = "audit_events"
			},
			check: func(t *testing.T, p DetailedSetupPlan) {
				if p.ClickHouse.Database != "audit_events" {
					t.Fatalf("database override was not retained: %q", p.ClickHouse.Database)
				}
			},
		},
		{
			name: "distributed service placement",
			mutate: func(p *DetailedSetupPlan) {
				p.DeploymentMode = DeploymentDistributed
				p.Hosts = []HostSpec{
					{ID: "control-1", IPAddress: "10.0.0.1", Roles: []string{"metadata", "control-plane"}},
					{ID: "worker-2", IPAddress: "10.0.0.2", Roles: []string{"worker", "ui"}},
				}
			},
			check: func(t *testing.T, p DetailedSetupPlan) {
				if p.Hosts[0].ID != "control-1" || p.Hosts[0].SSHPort != 22 || p.Hosts[0].SSHUser != "ubuntu" {
					t.Fatalf("hosts were not normalized deterministically: %+v", p.Hosts)
				}
				if !reflect.DeepEqual(p.Hosts[1].Roles, []string{"ui", "worker"}) {
					t.Fatalf("roles were not sorted: %v", p.Hosts[1].Roles)
				}
			},
		},
		{
			name: "cpu ram disk overrides",
			mutate: func(p *DetailedSetupPlan) {
				p.Resources.ControlPlaneCPU = "500m"
				p.Resources.ControlPlaneMemory = "1Gi"
				p.Resources.WorkerCPU = "4"
				p.Resources.WorkerMemory = "8Gi"
				p.Resources.WorkerScratchSize = "100Gi"
				p.Resources.ClickHouseStorageSize = "2Ti"
				p.Resources.MetadataDBStorageSize = "50Gi"
				p.Resources.ClickHouseRetentionDays = 730
			},
			check: func(t *testing.T, p DetailedSetupPlan) {
				if p.Resources.ControlPlaneCPU != "500m" || p.Resources.ClickHouseStorageSize != "2Ti" || p.Resources.ClickHouseRetentionDays != 730 {
					t.Fatalf("resource overrides not retained: %+v", p.Resources)
				}
			},
		},
		{
			name: "malformed host",
			mutate: func(p *DetailedSetupPlan) {
				p.DeploymentMode = DeploymentDistributed
				p.Hosts = []HostSpec{
					{ID: "control-1", IPAddress: "10.0.0.1", Roles: []string{"control-plane"}},
					{ID: "worker 2", IPAddress: "10.0.0.2", Roles: []string{"worker"}},
				}
			},
			wantError: "invalid host id",
		},
		{
			name: "unsafe administrator username",
			mutate: func(p *DetailedSetupPlan) {
				p.AdminUser = "admin'; DROP TABLE users;--"
			},
			wantError: "administrator username must contain only",
		},
		{
			name: "administrator username newline",
			mutate: func(p *DetailedSetupPlan) {
				p.AdminUser = "admin\nrole"
			},
			wantError: "administrator username must contain only",
		},
		{
			name: "missing existing clickhouse credential",
			mutate: func(p *DetailedSetupPlan) {
				p.ClickHouse.Mode = ClickHouseExisting
				p.ClickHouse.Endpoint = "clickhouse.example.internal"
				p.ClickHouse.Username = "readonly"
			},
			wantError: "clickhouse password is required",
		},
		{
			name: "invalid resource limit",
			mutate: func(p *DetailedSetupPlan) {
				p.Resources.WorkerMemory = "0Gi"
			},
			wantError: "invalid worker memory",
		},
		{
			name: "invalid distributed placement",
			mutate: func(p *DetailedSetupPlan) {
				p.DeploymentMode = DeploymentDistributed
				p.Hosts = []HostSpec{
					{ID: "host-1", IPAddress: "10.0.0.1", Roles: []string{"worker"}},
					{ID: "host-2", IPAddress: "10.0.0.2", Roles: []string{"ui"}},
				}
			},
			wantError: "control-plane",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			plan := setup02BBasePlan()
			test.mutate(&plan)
			err := plan.Normalize()
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("Normalize() error=%v, want substring %q", err, test.wantError)
				}
				return
			}
			if err != nil {
				t.Fatalf("Normalize() failed: %v", err)
			}
			if plan.PlanHash == "" || plan.AdminPassword != "" || plan.AdminPasswordHash == "" {
				t.Fatalf("normalized plan missing digest or password hash: %+v", plan)
			}
			if test.check != nil {
				test.check(t, plan)
			}
		})
	}
}

func TestSETUP02B_SecretRedaction(t *testing.T) {
	plan := setup02BBasePlan()
	plan.ClickHouse.Mode = ClickHouseExisting
	plan.ClickHouse.Endpoint = "clickhouse.example.internal"
	plan.ClickHouse.Password = "ExistingClickHouseSecret!2026"
	plan.Hosts = []HostSpec{{
		ID: "control-1", IPAddress: "10.0.0.1", Roles: []string{"control-plane"},
		SSHKey: "PRIVATE-KEY-SECRET", SSHPassword: "SSH-SECRET", SudoPassword: "SUDO-SECRET",
	}}
	plan.LicenseKey = "LICENSE-SECRET"
	if err := plan.Normalize(); err != nil {
		t.Fatal(err)
	}
	previewBytes, err := json.Marshal(plan.SanitizedPreview())
	if err != nil {
		t.Fatal(err)
	}
	preview := string(previewBytes)
	for _, secret := range []string{
		"SecurePassword!2026", "ExistingClickHouseSecret!2026", "PRIVATE-KEY-SECRET",
		"SSH-SECRET", "SUDO-SECRET", "LICENSE-SECRET", plan.AdminPasswordHash,
	} {
		if strings.Contains(preview, secret) {
			t.Fatalf("preview leaked secret %q: %s", secret, preview)
		}
	}
	if !strings.Contains(preview, `"password":"********"`) {
		t.Fatalf("preview did not retain an explicit ClickHouse mask: %s", preview)
	}
}

func TestSETUP02B_DeterministicPreviewAndApplyPlan(t *testing.T) {
	createdAt := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	input := setup02BBasePlan()
	input.CreatedAt = createdAt
	input.ClickHouse.Database = "audit_events"
	input.ClickHouse.Password = "ExistingClickHouseSecret!2026"

	previewPlan, err := NormalizeDetailedSetupPlan(input)
	if err != nil {
		t.Fatal(err)
	}
	applyPlan, err := NormalizeDetailedSetupPlan(input)
	if err != nil {
		t.Fatal(err)
	}
	previewJSON, err := json.Marshal(previewPlan.SanitizedPreview())
	if err != nil {
		t.Fatal(err)
	}
	applyJSON, err := json.Marshal(applyPlan.SanitizedPreview())
	if err != nil {
		t.Fatal(err)
	}
	if string(previewJSON) != string(applyJSON) || previewPlan.PlanHash != applyPlan.PlanHash {
		t.Fatalf("preview/apply normalization diverged:\npreview=%s\napply=%s", previewJSON, applyJSON)
	}
}
