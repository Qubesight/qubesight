// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/api"
	"github.com/qubesight/control-plane/internal/updater"
)

// The updater reads exactly the keys the control plane accepts in a profile's "tuning" (and install.sh writes).
func TestUpdaterTuningKeysMatchControlPlane(t *testing.T) {
	if a, u := strings.Join(api.TuningKeyNames(), ","), strings.Join(updater.TuningKeys, ","); a != u {
		t.Fatalf("api %s\nupdater %s", a, u)
	}
}
