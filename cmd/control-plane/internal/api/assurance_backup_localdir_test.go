// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

// If the saved local directory is empty or the old relative default, BACKUP_DIR is used; a deliberately chosen directory is not touched.
func TestResolveLocalDir(t *testing.T) {
	t.Setenv("BACKUP_DIR", "/var/lib/qubesight/backups")
	cases := map[string]string{
		"":                  "/var/lib/qubesight/backups",
		"data/backups":      "/var/lib/qubesight/backups",
		"./data/backups":    "/var/lib/qubesight/backups",
		"data/backups/":     "/var/lib/qubesight/backups",
		"/srv/yedek":        "/srv/yedek",
		"/app/data/backups": "/app/data/backups",
		"data/other":        "data/other",
	}
	for in, want := range cases {
		if got := resolveLocalDir(in); got != want {
			t.Errorf("resolveLocalDir(%q) = %q, beklenen %q", in, got, want)
		}
	}
	t.Setenv("BACKUP_DIR", "")
	if got := resolveLocalDir("data/backups"); got != "data/backups" {
		t.Errorf("BACKUP_DIR yokken kayıtlı değer korunmalı: %q", got)
	}
}
