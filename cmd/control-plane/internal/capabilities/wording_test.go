// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package capabilities

import (
	"strings"
	"testing"
)

// The product category is "Data Activity Monitoring"; the display name of the core analytics capability must not use the old "Database Activity" wording
// (the capability ID stays as it is).
func TestCoreAnalyticsCapabilityUsesTheDataActivityWording(t *testing.T) {
	c, ok := DefaultRegistry().Get(CapAnalytics)
	if !ok {
		t.Fatal("CapAnalytics not registered")
	}
	if c.Name != "Data Activity Analytics" {
		t.Fatalf("capability display name = %q", c.Name)
	}
	for _, x := range DefaultRegistry().GetAll() {
		if strings.Contains(x.Name, "Database Activity") {
			t.Fatalf("old wording in %q", x.Name)
		}
	}
}
