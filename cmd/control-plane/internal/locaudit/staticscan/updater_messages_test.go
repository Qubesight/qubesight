// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package staticscan

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestUpdaterMessagesFixtureIsCurrent: ui/scripts/fixtures/updater-messages.json is the current list of the update service's and the patch package's messages.
// If it is stale the test fails; to refresh: QS_UPDATE_FIXTURES=1 go test ./internal/locaudit/staticscan -run UpdaterMessages
func TestUpdaterMessagesFixtureIsCurrent(t *testing.T) {
	cur := UpdaterMessages("../../..")
	if len(cur) < 50 {
		t.Fatalf("only %d updater messages were extracted; the extraction is stale", len(cur))
	}
	path := filepath.Join("..", "..", "..", "..", "..", "ui", "scripts", "fixtures", "updater-messages.json")
	if os.Getenv("QS_UPDATE_FIXTURES") == "1" {
		b, _ := json.MarshalIndent(cur, "", "  ")
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %d messages to %s", len(cur), path)
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("fixture missing: %v (run with QS_UPDATE_FIXTURES=1)", err)
	}
	var old []string
	if err := json.Unmarshal(b, &old); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(old, cur) {
		t.Fatalf("ui/scripts/fixtures/updater-messages.json is stale (%d messages in the file, %d in the sources); regenerate with QS_UPDATE_FIXTURES=1", len(old), len(cur))
	}
}
