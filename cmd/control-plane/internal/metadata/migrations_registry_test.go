// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"io/fs"
	"strings"
	"testing"

	postgresmigrations "github.com/qubesight/control-plane/migrations/postgres"
)

// Every forward migration file in the folder must be registered in the explicit list (migrations) and the versions must be consecutive. If the list is left incomplete
// the tests' template database (which applies all files) sees the new tables but the product never creates them (this happened in the 2.0.60 patch:
// the patch was rolled back with "schema stuck at 33").
func TestEveryMigrationFileIsRegistered(t *testing.T) {
	registered := map[string]bool{}
	for i, m := range migrations {
		registered[m.Filename] = true
		if m.Version != i+1 {
			t.Fatalf("sürümler ardışık olmalı: %d. sırada %d (%s)", i+1, m.Version, m.Filename)
		}
	}
	files, err := fs.Glob(postgresmigrations.MigrationFS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, ".down.sql") {
			continue
		}
		if !registered[f] {
			t.Errorf("%s listede yok: internal/metadata/postgres.go migrations'a ekleyin", f)
		}
	}
}
