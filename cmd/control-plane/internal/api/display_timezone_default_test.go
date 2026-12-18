// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

// 2.0.108 (2.0.107 cloud test): when the display time zone setting had never been saved it was a fixed Europe/Istanbul; now it is the install's time zone
// (the container's TZ, install.sh/the wizard writes it to .env). A valid zone that is not in the list can also be the default; an invalid name becomes UTC.
func TestDisplayTimeZoneDefaultsToTheInstallationsZone(t *testing.T) {
	for tz, want := range map[string]string{
		"UTC":                 "UTC",
		"America/Denver":      "America/Denver",
		"Europe/Istanbul":     "Europe/Istanbul",
		":Asia/Tokyo":         "Asia/Tokyo",
		"":                    "UTC",
		"Yok/Boyle":           "UTC",
		"UTC'); DROP TABLE x": "UTC",
	} {
		t.Setenv("TZ", tz)
		if got := hostDisplayTimeZone(); got != want {
			t.Errorf("TZ=%q: varsayılan ekran dilimi %q, beklenen %q", tz, got, want)
		}
	}
	if !supportedDisplayTimeZones[defaultDisplayTimeZone] {
		t.Errorf("kurulumun dilimi (%s) seçilebilir olmalı", defaultDisplayTimeZone)
	}
}
