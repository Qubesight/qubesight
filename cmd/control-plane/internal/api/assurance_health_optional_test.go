// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

// The deliberately not installed (TOPOLOGY_OPTIONAL_NODES) restore-mysql component is marked "optional"; the UI does not count it "Down".
func TestBaseComponentsMarksOptionalRestoreMySQL(t *testing.T) {
	t.Setenv("TOPOLOGY_OPTIONAL_NODES", "restore-mysql,minio-s3")
	a := &Assurance{}
	var found bool
	for _, c := range a.baseComponents() {
		if c.ID == "restore_mysql" {
			found = true
			if !c.Optional {
				t.Fatalf("restore_mysql optional olmalı")
			}
		} else if c.Optional {
			t.Fatalf("%s optional olmamalı", c.ID)
		}
	}
	if !found {
		t.Fatal("restore_mysql listede yok")
	}
	t.Setenv("TOPOLOGY_OPTIONAL_NODES", "")
	for _, c := range a.baseComponents() {
		if c.Optional {
			t.Fatalf("env boşken %s optional", c.ID)
		}
	}
}
