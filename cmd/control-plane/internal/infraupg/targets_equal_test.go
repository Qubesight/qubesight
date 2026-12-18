// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg_test

import (
	"testing"

	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/vectorup"
)

// One image, one place: the constant of the service package must be the suite's target, and the target a row of deploy/images.lock.
func TestVectorTargetsAgree(t *testing.T) {
	if vectorup.TargetImage != infraupg.VectorTargetRef {
		t.Fatalf("vectorup.TargetImage %q != infraupg.VectorTargetRef %q", vectorup.TargetImage, infraupg.VectorTargetRef)
	}
	if _, ok := infraupg.LockedImageFor(infraupg.VectorTargetRef); !ok {
		t.Fatal("the Vector target is not a row of deploy/images.lock")
	}
}
