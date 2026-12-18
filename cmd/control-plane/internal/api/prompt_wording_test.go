// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

// Model prompts that name the product category use "data activity monitoring" (the product is Data Activity Monitoring, not database activity monitoring).
func TestModelPromptsNameTheProductCategoryAsDataActivityMonitoring(t *testing.T) {
	for name, p := range map[string]string{"briefing": briefingSystemPrompt, "unparsed-ai": aiParseSystem, "ask-chat": chatSystemPrompt} {
		if strings.Contains(strings.ToLower(p), "database activity monitoring") {
			t.Fatalf("%s prompt still uses the old product wording", name)
		}
		if !strings.Contains(strings.ToLower(p), "data activity monitoring") {
			t.Fatalf("%s prompt does not name the product category", name)
		}
	}
}
