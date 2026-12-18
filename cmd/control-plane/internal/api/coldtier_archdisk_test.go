// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/coldtier"
)

func TestArchiveDiskLevels(t *testing.T) {
	r, f := archiveDiskLevels(1000*gib, false)
	if r != 100*gib || f != 20*gib {
		t.Fatalf("normal 1000 GiB: rezerv %d dolu %d", r/gib, f/gib)
	}
	r, _ = archiveDiskLevels(50*gib, false)
	if r != 10*gib {
		t.Fatalf("küçük disk: rezerv taban 10 GiB, %d", r/gib)
	}
	r, _ = archiveDiskLevels(1000*gib, true)
	if r != 150*gib {
		t.Fatalf("oylarla paylaşan: %%15, %d", r/gib)
	}
	r, _ = archiveDiskLevels(40*gib, true)
	if r != 20*gib {
		t.Fatalf("paylaşan küçük disk: taban 20 GiB, %d", r/gib)
	}
}

func TestArchiveDiskAlarmsAndClockSkew(t *testing.T) {
	now := time.Now().UTC()
	d := ColdArchiveDisk{Known: true, Node: "tanik-1", TotalBytes: 100 * gib, FreeBytes: 5 * gib, ReserveBytes: 20 * gib, Level: "low", Paused: true, CheckedAt: now}
	ms := archiveDiskMatches(d, now)
	if len(ms) != 1 || ms[0].Fingerprint != "cold_store|disk_low" || ms[0].Severity != "high" || !strings.Contains(ms[0].SummaryEN, "no gap") {
		t.Fatalf("disk_low: %+v", ms)
	}
	d.Level, d.FreeBytes = "full", gib
	if ms = archiveDiskMatches(d, now); len(ms) != 1 || ms[0].Fingerprint != "cold_store|disk_full" || ms[0].Severity != "critical" {
		t.Fatalf("disk_full: %+v", ms)
	}
	d.Level = "ok"
	if len(archiveDiskMatches(d, now)) != 0 {
		t.Fatal("ok: alarm yok (alarm kapanır)")
	}
	d.Level, d.CheckedAt = "low", now.Add(-time.Hour)
	if len(archiveDiskMatches(d, now)) != 0 {
		t.Fatal("bayat ölçüm alarm üretmemeli")
	}
	reach := []coldReach{
		{Node: "n1", Reachable: true, CheckedAt: now, ClockSkewSec: 20},
		{Node: "n2", Reachable: true, CheckedAt: now, ClockSkewSec: 45},
		{Node: "n3", Reachable: true, CheckedAt: now, ClockSkewSec: 400},
		{Node: "n4", Reachable: false, CheckedAt: now, ClockSkewSec: 900},
	}
	cm := clockSkewMatches(reach, now)
	if len(cm) != 2 || cm[0].Severity != "medium" || cm[1].Severity != "high" || cm[1].Fingerprint != "cold_store|clock_skew|n3" {
		t.Fatalf("saat farkı: %+v", cm)
	}
}

// Under the reserve the export pauses; when space is freed the transfer continues from the transfer boundary and no gap is left (the same rows, the same blocks).
func TestArchiveDiskReservePausesExportsAndResumesWithoutGap(t *testing.T) {
	month := time.Now().UTC().AddDate(0, -3, 0)
	old := time.Date(month.Year(), month.Month(), 10, 8, 0, 0, 0, time.UTC)
	e := newColdEnv(t, old.Add(72*time.Hour))
	t.Cleanup(func() { archiveDiskHook = nil })
	b1, b3 := coldtier.BlockStart(old), coldtier.BlockStart(old.Add(25*time.Minute))
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "A", "SELECT * FROM B", old, old.Add(time.Minute))
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "A", "SELECT * FROM C", old.Add(time.Second), old.Add(2*time.Minute))
	e.insert(t, uuid.NewString(), "filebeat", "MongoDB", "M", "db.x.find({})", old.Add(20*time.Minute), old.Add(25*time.Minute))
	count := func() int {
		var n int
		_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_blocks WHERE rows > 0`).Scan(&n)
		return n
	}
	// The disk is under the reserve (5 GiB free on a 100 GiB disk; reserve 10 GiB): the round runs but nothing is transferred.
	archiveDiskHook = func(context.Context) (uint64, uint64, bool, bool) { return 100 * gib, 5 * gib, false, true }
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 0 {
		t.Fatalf("duraklamada %d blok aktarıldı", n)
	}
	d := e.s.loadArchiveDisk(e.ctx)
	if !d.Paused || d.Level != "low" || d.PausedSince == nil {
		t.Fatalf("durum: %+v", d)
	}
	st, _ := e.s.Status(e.ctx)
	if st.ArchiveDisk == nil || !st.ArchiveDisk.Paused {
		t.Fatalf("durumda arşiv diski: %+v", st.ArchiveDisk)
	}
	// Reserve 10 GiB, hysteresis +2 GiB: still paused at 11 GiB.
	archiveDiskHook = func(context.Context) (uint64, uint64, bool, bool) { return 100 * gib, 11 * gib, false, true }
	_ = e.s.tick(e.ctx, e.cfg)
	if n := count(); n != 0 || !e.s.loadArchiveDisk(e.ctx).Paused {
		t.Fatalf("histerezis: %d blok, %+v", n, e.s.loadArchiveDisk(e.ctx))
	}
	// Space freed: the transfer continues, the blocks are complete.
	archiveDiskHook = func(context.Context) (uint64, uint64, bool, bool) { return 100 * gib, 40 * gib, false, true }
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	if n, _ := e.blockRows(t, coldtier.KindBlock, b1); n != 2 {
		t.Fatalf("b1 = %d satır", n)
	}
	if n, _ := e.blockRows(t, coldtier.KindBlock, b3); n != 1 {
		t.Fatalf("b3 = %d satır", n)
	}
	if d := e.s.loadArchiveDisk(e.ctx); d.Paused || d.Level != "ok" {
		t.Fatalf("duraklama kalkmalı: %+v", d)
	}
}
