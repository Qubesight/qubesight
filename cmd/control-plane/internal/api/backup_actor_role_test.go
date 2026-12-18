// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

// 2.0.107: the role of the backup audit record is "system" or the account's real role; if there is no database "user" as before.
func TestBackupActorRole(t *testing.T) {
	s := &BackupService{}
	if got := s.actorRole("system"); got != "system" {
		t.Fatalf("system: %q", got)
	}
	if got := s.actorRole(""); got != "system" {
		t.Fatalf("boş: %q", got)
	}
	if got := s.actorRole("admin"); got != "user" {
		t.Fatalf("veritabanısız: %q", got)
	}
}
