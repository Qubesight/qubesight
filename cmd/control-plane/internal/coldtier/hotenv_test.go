// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package coldtier

import "testing"

// The hot data limit chosen at installation is saved at first startup (2.0.107: disk mode was not passed to the control-plane, "days" was being saved).
func TestHotModeFromInstallEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	c, ok := FromEnv(env(map[string]string{"QUBESIGHT_COLD_MODE": "local", "QUBESIGHT_HOT_DAYS": "365", "QUBESIGHT_COLD_YEARS": "5",
		"QUBESIGHT_HOT_MODE": "disk", "QUBESIGHT_HOT_DISK_PERCENT": "70", "QUBESIGHT_COLD_S3_ENDPOINT": "minio:9000", "QUBESIGHT_COLD_S3_BUCKET": "qubesight-worm"}))
	if !ok || c.HotMode != HotModeDisk || c.HotDiskPercent != 70 {
		t.Fatalf("FromEnv: %+v", c)
	}
	// If the key is absent (old installation script) the default does not change.
	c, _ = FromEnv(env(map[string]string{"QUBESIGHT_COLD_MODE": "off"}))
	if c.HotMode != Defaults().HotMode {
		t.Fatalf("varsayılan: %+v", c)
	}
	// Vault: the setting is set up outside the installation; it overwrites the installation's hot data choice, invalid values are ignored.
	w := WithHotFromEnv(Defaults(), env(map[string]string{"QUBESIGHT_HOT_MODE": "disk", "QUBESIGHT_HOT_DISK_PERCENT": "80", "QUBESIGHT_HOT_DAYS": "90"}))
	if w.HotMode != HotModeDisk || w.HotDiskPercent != 80 || w.HotDays != 90 {
		t.Fatalf("WithHotFromEnv: %+v", w)
	}
	d := Defaults()
	if x := WithHotFromEnv(d, env(map[string]string{"QUBESIGHT_HOT_MODE": "yil", "QUBESIGHT_HOT_DISK_PERCENT": "abc"})); x.HotMode != d.HotMode || x.HotDiskPercent != d.HotDiskPercent {
		t.Fatalf("geçersiz değerler: %+v", x)
	}
}
