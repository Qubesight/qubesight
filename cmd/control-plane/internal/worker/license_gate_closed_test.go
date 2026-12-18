// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
)

// When no licence check was ever installed (a source build, code with the line that installs the check deleted) the Enterprise ingest
// sources are NOT read: the gate starts closed, the source pauses without loss and shows up in the list of paused sources.
func TestEnterpriseIngestGateIsClosedWithoutALicenseCheck(t *testing.T) {
	capabilities.SetLicenseCheck(nil)
	t.Cleanup(func() { capabilities.SetLicenseCheck(nil) })
	prevL, prevP := enterpriseLicensed, licenseGatePoll
	enterpriseLicensed = capabilities.Licensed // the production default
	licenseGatePoll = 10 * time.Millisecond
	t.Cleanup(func() {
		enterpriseLicensed, licenseGatePoll = prevL, prevP
		licPauseMu.Lock()
		licPaused = map[string]time.Time{}
		licPauseMu.Unlock()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	flushed := false
	got := waitForEnterprise(ctx, "eventhub:test", func(context.Context) error { flushed = true; return nil }, nil)
	if got {
		t.Fatal("waitForEnterprise returned true without a licence check: the gate must fail closed")
	}
	if !flushed {
		t.Fatal("what was already read must be flushed before pausing (lossless)")
	}
	paused := LicensePausedSources()
	if len(paused) != 1 || paused[0].Source != "eventhub:test" {
		t.Fatalf("paused sources = %+v, want eventhub:test", paused)
	}

	// A check that says "licensed" lets the source read again.
	capabilities.SetLicenseCheck(func() bool { return true })
	if !waitForEnterprise(context.Background(), "eventhub:test", nil, nil) {
		t.Fatal("licensed: the source must read")
	}
}
