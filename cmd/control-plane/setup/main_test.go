// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRunInitSecretsAndPreflight(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. First run of init-secrets
	runInitSecrets([]string{"-dir", tmpDir})

	adminSecPath := filepath.Join(tmpDir, "metadata_db_password")
	appSecPath := filepath.Join(tmpDir, "metadata_db_app_password")

	dataAdmin, err := os.ReadFile(adminSecPath)
	if err != nil {
		t.Fatalf("Admin secret file not created: %v", err)
	}
	if len(dataAdmin) < 64 {
		t.Errorf("Admin secret too short: %d", len(dataAdmin))
	}

	dataApp, err := os.ReadFile(appSecPath)
	if err != nil {
		t.Fatalf("App secret file not created: %v", err)
	}
	if len(dataApp) < 64 {
		t.Errorf("App secret too short: %d", len(dataApp))
	}

	// 2. Second run of init-secrets (restart/resume simulation)
	runInitSecrets([]string{"-dir", tmpDir})

	dataAdmin2, _ := os.ReadFile(adminSecPath)
	if string(dataAdmin) != string(dataAdmin2) {
		t.Errorf("Admin secret changed across runs! %s != %s", string(dataAdmin), string(dataAdmin2))
	}

	dataApp2, _ := os.ReadFile(appSecPath)
	if string(dataApp) != string(dataApp2) {
		t.Errorf("App secret changed across runs! %s != %s", string(dataApp), string(dataApp2))
	}

	// 3. Preflight check
	runPreflight([]string{"-dir", tmpDir})

	// 4. Info check
	runInfo([]string{})
}
