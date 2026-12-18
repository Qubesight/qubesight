// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"os"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
)

// TestMain runs the package's tests in a fixed display time zone (Europe/Istanbul). Since 2.0.108, when no setting is saved the default
// zone is the installation's TZ (hostDisplayTimeZone); most test expectations (report scheduling, MCP window boundaries, Guardium local times)
// were written with the fixed default up to 2.0.107. Without the pin the results would depend on the machine's time zone: four tests that passed on the Mac (Istanbul)
// failed in CI in UTC (the 2.0.109 gate). The installation's zone itself is tested in TestDisplayTimeZoneDefaultsToTheInstallationsZone.
func TestMain(m *testing.M) {
	defaultDisplayTimeZone = "Europe/Istanbul"
	supportedDisplayTimeZones[defaultDisplayTimeZone] = true
	db.SetDisplayZone(defaultDisplayTimeZone)
	sweepStaleTestContainers(time.Hour)
	code := locAuditExit(m.Run())
	removeRegisteredTestContainers()
	os.Exit(code)
}
