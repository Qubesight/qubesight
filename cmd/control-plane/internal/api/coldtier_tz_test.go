// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// Fourth review (lab audit 7): when the server time zone is not UTC, one UTC day spreads over two local-time month partitions (end of the UTC day -> next local month). On this quarantined day the first month is dropped:
// the violation is not reopened, the quarantine stays, the known rows in the second month partition are not a violation. In CI ClickHouse is UTC: this test needs a second ClickHouse (TZ=Europe/Istanbul);
// if QUBESIGHT_TEST_CLICKHOUSE_ADDR_TZ is missing it FAILS (is not skipped) when QUBESIGHT_REQUIRE_WORM_TESTS=1.
func TestColdTierQuarantineDayStraddlingTwoLocalMonthPartitionsDropsTheFirstWithoutReopeningTheViolation(t *testing.T) {
	addr := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR_TZ")
	if addr == "" {
		if os.Getenv("QUBESIGHT_REQUIRE_WORM_TESTS") == "1" {
			t.Fatal("QUBESIGHT_TEST_CLICKHOUSE_ADDR_TZ (ClickHouse with TZ=Europe/Istanbul) is required: see docs/testing/2.0.138/cold-tier-ci.md")
		}
		t.Skip("non-UTC ClickHouse (QUBESIGHT_TEST_CLICKHOUSE_ADDR_TZ) not configured")
	}
	t.Setenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR", addr)
	// Last month... the last day of the month 3 months ago: 08:00 UTC (in its own month) and 22:30 UTC (Istanbul UTC+3: the next day 01:30 = the next month partition).
	m := time.Now().UTC().AddDate(0, -3, 0)
	last := time.Date(m.Year(), m.Month()+1, 0, 0, 0, 0, 0, time.UTC)
	old := time.Date(last.Year(), last.Month(), last.Day(), 8, 0, 0, 0, time.UTC)
	e0 := newColdEnv(t, old.Add(72*time.Hour))
	e := lateEnv{coldEnv: e0, old: old, day: old.Format("20060102"), b: coldtier.BlockStart(old.Add(time.Minute))}
	e.stopMerges(t)
	var tz string
	if err := e.gm.Repo.Conn.QueryRow(e.ctx, `SELECT timezone()`).Scan(&tz); err != nil || tz == "UTC" || tz == "Etc/UTC" {
		t.Fatalf("bu test UTC olmayan bir ClickHouse ister: %q %v", tz, err)
	}
	e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.setNow(e.old.Add(72 * time.Hour))
	e.setExportedAt(t, "blk", e.b, e.s.now().Add(-5*time.Hour))
	late := e.old.Add(14*time.Hour + 30*time.Minute) // 22:30 UTC = next day 01:30 local
	e.lateTestRows(t, 2, late, e.old.Add(2*time.Minute), "FORGED")
	time.Sleep(1100 * time.Millisecond)
	e.tick(t)
	e.verifyAround(t, e.b)
	v := e.dayViolation(t)
	if rec := e.accept(auth.RoleAdmin, e.acceptBody(v, "tz")); rec.Code != http.StatusCreated {
		t.Fatalf("karar: %d %s", rec.Code, rec.Body.String())
	}
	e.resetBackoff(t)
	e.tick(t)
	if got := e.exceptionState(t, 1); got != exStateSealed {
		t.Fatalf("karar mühürlenmeli: %s", got)
	}
	time.Sleep(1100 * time.Millisecond)
	e.verifyAround(t, e.b)
	// Two local month partitions: the day really spreads.
	var parts []string
	rows, err := e.gm.Repo.Conn.Query(e.ctx, `SELECT DISTINCT partition_id FROM system.parts WHERE active AND database = currentDatabase() AND table = 'global_db_activity_logs' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var p string
		_ = rows.Scan(&p)
		parts = append(parts, p)
	}
	rows.Close()
	if len(parts) != 2 {
		t.Fatalf("UTC günü iki yerel ay bölümüne yayılmalıydı (%s): %v", tz, parts)
	}
	t.Logf("sunucu saat dilimi %s; UTC günü %s iki yerel ay bölümüne yayıldı: %v", tz, e.day, parts)
	first := parts[0]
	// First month: the pre-DROP check passes and the partition really is dropped.
	if err := e.s.preDropCheck(e.ctx, e.cfg, first); err != nil {
		t.Fatalf("ilk ay düşürülebilmeli: %v", err)
	}
	if err := e.gm.Repo.Conn.Exec(e.ctx, "ALTER TABLE global_db_activity_logs DROP PARTITION ID '"+first+"'"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", e.b.Add(-time.Hour), e.b.Add(time.Hour))
	if err != nil || run.Error != "" {
		t.Fatalf("doğrulama: %+v %v", run, err)
	}
	if vs := e.openViolations(t); len(vs) != 0 {
		t.Fatalf("ilk ay düşünce ihlal yeniden açılmamalı: %+v", vs)
	}
	if got := e.checkStatus(t, e.day); got != "ok" && got != "cold_only" {
		t.Fatalf("gün durumu: %s", got)
	}
	t.Logf("ilk ay %s düşürüldü; doğrulama hatasız, açık ihlal yok, gün durumu %s", first, e.checkStatus(t, e.day))
	// The quarantine stays and dropping is allowed for the known rows (in quarantine) in the second partition.
	if got := e.quarantineIDs(t, 1); len(got) != 2 {
		t.Fatalf("karantina durmalı: %v", got)
	}
	if err := e.s.preDropCheck(e.ctx, e.cfg, parts[1]); err != nil && !strings.Contains(err.Error(), "henüz") {
		t.Fatalf("ikinci ay: %v", err)
	}
}
