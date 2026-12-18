// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/license"
	"github.com/qubesight/control-plane/internal/testutil"
)

// Licence coverage overrun: a CRITICAL item in the Assurance Center while the overrun lasts (no item when there is none); notification once at the start, then once a day
// (single sender in a cluster); when the overrun ends the status row is deleted and a new overrun reopens with a fresh "started" notification.
func TestLicenseOverCriticalItemAndDailyNotice(t *testing.T) {
	now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	o := &license.OverEntitlement{Current: 30, Max: 25, Provider: "azure_marketplace", PlanID: "enterprise-25", Since: &now}

	a := &Assurance{}
	sc := a.buildScorecard(scoreInputs{license: o}, map[string]string{})
	it := scoreItem(sc, "license_coverage")
	if it.Status != "fail" || it.Group != "continuity" || !strings.Contains(it.Answer.TR, "30/25") || !strings.Contains(it.Answer.EN, "support@fklabs.co") {
		t.Fatalf("kritik madde: %+v", it)
	}
	if sc.Fail < 1 || len(it.Links) == 0 || it.Links[0].Path != "/settings?tab=license" {
		t.Fatalf("madde özeti/bağlantı: fail=%d %+v", sc.Fail, it.Links)
	}
	assertEnglishClean(t, Scorecard{Items: []ScoreItem{it}})
	if got := scoreItem(a.buildScorecard(scoreInputs{}, map[string]string{}), "license_coverage"); got.ID != "" {
		t.Fatal("aşım yokken madde olmamalı")
	}

	first := overNoticeMessage(o, true, now)
	if first.Severity != "critical" || !strings.Contains(first.Title, "30/25") || !strings.Contains(first.SummaryEN, "continues") || !strings.Contains(first.Summary, "support@fklabs.co") {
		t.Fatalf("ilk bildirim: %+v", first)
	}
	if again := overNoticeMessage(o, false, now); !strings.Contains(again.TitleEN, "still") {
		t.Fatalf("tekrar bildirimi: %+v", again)
	}
	// The Azure upgrade path is written only for an Azure plan; in an offline licence file the Azure sentence and the internal code do not appear.
	if !strings.Contains(it.Answer.EN, "Azure VM") || !strings.Contains(first.SummaryEN, "Azure VM") {
		t.Fatalf("Azure planında yükseltme yolu eksik: %q", it.Answer.EN)
	}
	off := &license.OverEntitlement{Current: 13, Max: 5, Provider: "offline_file", Simulated: true}
	offIt := scoreItem(a.buildScorecard(scoreInputs{license: off}, map[string]string{}), "license_coverage")
	offMsg := overNoticeMessage(off, true, now)
	if strings.Contains(offIt.Answer.TR+offIt.Answer.EN+offMsg.Summary+offMsg.SummaryEN, "Azure") {
		t.Fatalf("çevrimdışı lisansta Azure cümlesi olmamalı: %q / %q", offIt.Answer.EN, offMsg.SummaryEN)
	}
	for _, f := range offMsg.Fields {
		if f.NameEN == "Source" && (f.Value != "Çevrimdışı lisans dosyası" || f.ValueEN != "Offline licence file") {
			t.Fatalf("bildirimde kaynak okunur adla yazılmalı: %+v", f)
		}
	}
	for _, f := range offIt.Facts {
		if f.Value == "offline_file" {
			t.Fatalf("kaynak okunur adla yazılmalı: %+v", f)
		}
	}

	db := testutil.Postgres(t)
	ctx := context.Background()
	send, isFirst, err := claimOverNotice(ctx, db)
	if err != nil || !send || !isFirst {
		t.Fatalf("ilk bildirim alınmalı: %v %v %v", send, isFirst, err)
	}
	if send, _, _ := claimOverNotice(ctx, db); send {
		t.Fatal("aynı gün ikinci bildirim gitmemeli")
	}
	// As if a day had passed: the last notification was 24 hours ago.
	if _, err := db.Exec(`UPDATE system_settings SET value = value || jsonb_build_object('last_sent', NOW() - INTERVAL '24 hours') WHERE key = $1`, license.SettingOverEntitlement); err != nil {
		t.Fatal(err)
	}
	send, isFirst, err = claimOverNotice(ctx, db)
	if err != nil || !send || isFirst {
		t.Fatalf("günlük tekrar (ilk değil) gitmeli: %v %v %v", send, isFirst, err)
	}
	var since time.Time
	if err := db.QueryRow(`SELECT (value->>'since')::timestamptz FROM system_settings WHERE key = $1`, license.SettingOverEntitlement).Scan(&since); err != nil || since.IsZero() {
		t.Fatalf("başlangıç korunmalı: %v", err)
	}

	// Loop: while the overrun exists the row stays; when it ends it is deleted.
	gm := &GuardiumManager{}
	gm.SetDB(db)
	var cur *license.OverEntitlement = o
	b := &Assurance{GM: gm}
	b.SetLicenseOver(func(context.Context) *license.OverEntitlement { return cur })
	b.licenseOverTick(ctx, now)
	var n int
	_ = db.QueryRow(`SELECT count(*) FROM system_settings WHERE key = $1`, license.SettingOverEntitlement).Scan(&n)
	if n != 1 {
		t.Fatalf("aşım sürerken durum satırı kalmalı: %d", n)
	}
	cur = nil
	b.licenseOverTick(ctx, now)
	_ = db.QueryRow(`SELECT count(*) FROM system_settings WHERE key = $1`, license.SettingOverEntitlement).Scan(&n)
	if n != 0 {
		t.Fatalf("aşım bitince durum satırı silinmeli: %d", n)
	}
	if send, isFirst, _ := claimOverNotice(ctx, db); !send || !isFirst {
		t.Fatal("yeni aşım yeniden başlangıç bildirimiyle açılmalı")
	}
}
