// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

// When the time zone in the backup setting is empty it is shown by the name of the time zone the schedule uses (previously the field was empty and the summary said "(Local)").
func TestBackupEffectiveTimezone(t *testing.T) {
	t.Setenv("TZ", "Europe/Istanbul")
	if got := (BackupConfig{}).effectiveTimezone(); got != "Europe/Istanbul" {
		t.Fatalf("boş ayar → sunucu saat dilimi: %q", got)
	}
	if got := (BackupConfig{Timezone: "Asia/Tokyo"}).effectiveTimezone(); got != "Asia/Tokyo" {
		t.Fatalf("ayar kazanır: %q", got)
	}
	if got := (BackupConfig{Timezone: "Yok/Boyle"}).effectiveTimezone(); got != "Europe/Istanbul" {
		t.Fatalf("geçersiz ayar → sunucu saat dilimi (location() ile aynı): %q", got)
	}
	t.Setenv("TZ", "")
	if got := systemTimeZoneName(); got != "UTC" {
		t.Fatalf("TZ boş → UTC (Go kuralı): %q", got)
	}
	t.Setenv("TZ", ":Europe/Berlin")
	if got := systemTimeZoneName(); got != "Europe/Berlin" {
		t.Fatalf("TZ ':' önekli: %q", got)
	}
	t.Setenv("TZ", "Europe/Istanbul")
	if s := scheduleText(BackupConfig{ScheduleMode: "daily", DailyAt: "02:30"}).TR; !strings.Contains(s, "(Europe/Istanbul)") || strings.Contains(s, "Local") {
		t.Fatalf("zamanlama özeti: %q", s)
	}
}
