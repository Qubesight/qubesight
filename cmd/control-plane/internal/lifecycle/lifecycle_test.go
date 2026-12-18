// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package lifecycle

import (
	"testing"
	"time"
)

func part(table, id string, hot, cold uint64) Partition {
	m, _ := MonthOf(id, time.UTC)
	return Partition{Table: table, ID: id, Month: m, Bytes: hot + cold, Rows: (hot + cold) / 100, DiskBytes: map[string]uint64{"default": hot, "cold": cold}}
}

func hotOnly(p Partition) uint64 { return p.DiskBytes["default"] }

func TestValidateAndDefault(t *testing.T) {
	if err := Default().Validate(); err != nil {
		t.Fatalf("varsayılan geçerli olmalı: %v", err)
	}
	if d := Default(); d.RetentionDays != 0 || !d.DiskGuard.Enabled || d.DiskGuard.Action != ActionPauseNew {
		t.Fatalf("varsayılan: süresiz saklama, koruma açık, gelenleri (kayıpsız) beklet olmalı: %+v", d)
	}
	for _, bad := range []Config{
		{RetentionDays: -1, DiskGuard: DiskGuard{ThresholdPercent: 90, Action: ActionPauseNew}},
		{DiskGuard: DiskGuard{ThresholdPercent: 99, Action: ActionPauseNew}},
		{DiskGuard: DiskGuard{ThresholdPercent: 40, Action: ActionDropNew}},
		{DiskGuard: DiskGuard{ThresholdPercent: 90, Action: "delete_everything"}},
	} {
		if bad.Validate() == nil {
			t.Errorf("reddedilmeli: %+v", bad)
		}
	}
}

func TestMonthOfIsStrictAndUsesTheServerTimeZone(t *testing.T) {
	if m, ok := MonthOf("202602", nil); !ok || !m.Equal(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatal(m, ok)
	}
	ist, _ := time.LoadLocation("Europe/Istanbul")
	if m, _ := MonthOf("202602", ist); !m.Equal(time.Date(2026, 1, 31, 21, 0, 0, 0, time.UTC)) {
		t.Fatalf("ay başı sunucunun saat diliminde olmalı: %v", m.UTC())
	}
	for _, bad := range []string{"", "all", "2026", "202613", "202600", "20260101", "abcdef", "2026+1", "-20261"} {
		if _, ok := MonthOf(bad, nil); ok {
			t.Errorf("%q geçersiz sayılmalı", bad)
		}
	}
}

// Retention: a partition is deleted if even the last moment of its month is older than the cut-off; data is never deleted early.
func TestExpiredPartitionsNeverDeleteEarly(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	parts := []Partition{part("t", "202606", 1, 0), part("t", "202607", 1, 0), part("t", "202608", 1, 0), part("t", "202609", 1, 0), part("t", "202610", 1, 0)}
	if got := ExpiredPartitions(parts, 0, now); got != nil {
		t.Fatal("süresizde hiçbir şey silinmez")
	}
	got := ExpiredPartitions(parts, 90, now) // kesim 2026-07-22
	if len(got) != 1 || got[0].ID != "202606" {
		t.Fatalf("90 gün: %+v", got)
	}
	// If the server time zone is behind UTC the end of the month is later: the month right behind the cut-off must not be deleted early.
	ny, _ := time.LoadLocation("America/New_York")
	m, _ := MonthOf("202606", ny)
	edge := m.AddDate(0, 1, 0).Add(90*24*time.Hour - time.Hour) // 90 days minus 1 hour after the end of the month
	if len(ExpiredPartitions([]Partition{{Table: "t", ID: "202606", Month: m}}, 90, edge)) != 0 {
		t.Fatal("yerel ay sonu kesimden yeniyse silinmemeli")
	}
}

// Disk protection: starts from the oldest month, deletes all tables of the same month together, stops when enough is freed, does not touch the current month or a month whose end
// has not been passed by a day; months with no bytes on the full disk are skipped (deleting would not free space, it would destroy history).
func TestOldestToFreeOnlyCountsBytesOnThePressuredDisk(t *testing.T) {
	now := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	parts := []Partition{
		part("global_db_activity_logs", "202610", 900, 0),
		part("global_db_activity_logs", "202606", 0, 5000), // entirely on the cold disk
		part("global_db_activity_logs", "202607", 200, 0), part("unparsed_logs_queue", "202607", 50, 0),
		part("global_db_activity_logs", "202608", 300, 0), part("unparsed_logs_queue", "202609", 10, 0),
	}
	sel, freed := OldestToFree(parts, 240, now, hotOnly)
	if len(sel) != 2 || sel[0].ID != "202607" || sel[1].ID != "202607" || freed != 250 {
		t.Fatalf("Haziran (sıcak diskte 0 bayt) atlanmalı, Temmuz'un iki bölümü seçilmeli: %+v %d", sel, freed)
	}
	sel, freed = OldestToFree(parts, 400, now, hotOnly)
	if len(sel) != 3 || sel[2].ID != "202608" || freed != 550 {
		t.Fatalf("Temmuz + Ağustos: %+v %d", sel, freed)
	}
	sel, _ = OldestToFree(parts, 1<<40, now, hotOnly)
	for _, p := range sel {
		if p.ID == "202610" || p.ID == "202606" {
			t.Fatalf("içinde bulunulan ay ve yer açmayan ay seçilmemeli: %s", p.ID)
		}
	}
	// On the first day after the month ends that month is still protected.
	if sel, _ := OldestToFree([]Partition{part("t", "202609", 10, 0)}, 5, time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC), hotOnly); len(sel) != 0 {
		t.Fatal("bitişinden bir gün geçmemiş ay silinmemeli")
	}
	if sel, _ := OldestToFree(parts, 0, now, hotOnly); sel != nil {
		t.Fatal("ihtiyaç yoksa hiçbir şey seçilmez")
	}
}

func TestPressuresGroupFileSystemsCountPendingAndRejectInconsistentMeasurements(t *testing.T) {
	ps, err := Pressures([]Disk{
		{Name: "default", Total: 1000, Free: 100, Inactive: 50},
		{Name: "cold_local", Total: 1000, Free: 100, Inactive: 30}, // same file system
		{Name: "big", Total: 10000, Free: 9000},
	})
	if err != nil || len(ps) != 2 {
		t.Fatalf("%+v %v", ps, err)
	}
	if p := ps[0]; len(p.Disks) != 2 || p.Used != 900 || p.Pending != 80 || p.UsedPercent != 90 || p.EffectivePercent != 82 {
		t.Fatalf("en dolu grup ilk sırada, bekleyen silinmiş parçalar düşülmeli: %+v", p)
	}
	for _, bad := range [][]Disk{{{Name: "d", Total: 0, Free: 0}}, {{Name: "d", Total: 100, Free: 200}}, nil} {
		if _, err := Pressures(bad); err == nil {
			t.Errorf("tutarsız ölçüm hata olmalı: %+v", bad)
		}
	}
}
