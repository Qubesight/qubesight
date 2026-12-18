// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"os"
	"testing"
)

// The tests of this package exercise the legacy distributed mode on purpose (its code is still there for the operator who turns it on): they run with it enabled, and
// TestLegacyDistributedIsOffByDefault proves what an installation without the switch does.
func TestMain(m *testing.M) {
	_ = os.Setenv(legacyDistributedEnv, "1")
	os.Exit(m.Run())
}

func TestLegacyDistributedIsOffByDefault(t *testing.T) {
	t.Setenv(legacyDistributedEnv, "")
	if _, _, err := GenerateHostComposeSpec(&DetailedSetupPlan{}, HostSpec{ID: "h1", Roles: []string{"control-plane"}}, HostDeploymentSecrets{}); err == nil {
		t.Fatal("the generator of the legacy compose files must refuse unless the mode is enabled on purpose")
	}
	p := DefaultDetailedSetupPlan()
	p.AdminPassword = "Str0ng!Passw0rd"
	p.DeploymentMode = DeploymentDistributed
	p.Hosts = []HostSpec{{ID: "cp", IPAddress: "192.0.2.1", Roles: []string{"control-plane", "clickhouse"}}, {ID: "w", IPAddress: "192.0.2.2", Roles: []string{"worker"}}}
	if err := p.Normalize(); err == nil || err.Error() != errLegacyDistributed.Error() {
		t.Fatalf("a distributed plan must be refused at validation: %v", err)
	}
	t.Setenv(legacyDistributedEnv, "1")
	if !legacyDistributedEnabled() {
		t.Fatal("the switch must turn it on")
	}
}
