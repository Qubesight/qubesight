// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/qubesight/control-plane/internal/license"
	"github.com/qubesight/control-plane/internal/notify"
)

// Licence coverage overrun (license/entitlement.go): when the number of monitored databases exceeds the limit in the licence, ingest continues and the warning is persistent:
//   - a CRITICAL item in the Assurance Center summary ("license_coverage", while the overrun lasts);
//   - a licence banner on every page that cannot be dismissed (UI, /api/v1/license over_entitlement);
//   - one notification per day when the overrun starts and while it lasts (category platform; in a cluster a single sender: the one that updates the system_settings row).
// The warning clears when a new licence is loaded or the count drops below the limit; the status row is then deleted.

// overNoticeEvery is the repeat interval of the notification while the overrun lasts (23.5 hours so that small drifts in the hourly loop do not skip a day).
const overNoticeEvery = "23 hours 30 minutes"

// SetLicenseOver supplies the function that reads the licence coverage overrun (control-plane main: licMgr.OverEntitlement).
func (a *Assurance) SetLicenseOver(f func(context.Context) *license.OverEntitlement) {
	a.licenseOver = f
}

func (a *Assurance) currentLicenseOver(ctx context.Context) *license.OverEntitlement {
	if a.licenseOver == nil {
		return nil
	}
	return a.licenseOver(ctx)
}

// licenseCoverageItem is the critical item added to the Assurance Center while there is an overrun.
func licenseCoverageItem(o *license.OverEntitlement) ScoreItem {
	it := ScoreItem{ID: "license_coverage", Group: "continuity", Status: "fail",
		Question:    L("Lisans izlenen tüm veritabanlarını kapsıyor mu?", "Does the licence cover all monitored databases?"),
		Regulations: []string{"ISO 27001 A.5.9", "PCI DSS 12.5.1"},
		Links:       []ScoreLink{link("Lisans", "License", "/settings?tab=license")}}
	hintTR, hintEN := overUpgradeHint(o.Provider)
	it.Answer = L(fmt.Sprintf("Lisans kapsamı aşıldı: %d/%d izlenen veritabanı. Log alımı sürüyor, veri kaybı yok; uyarı yeni lisans yüklenene kadar kalır. Yükseltme lisansı için: support@fklabs.co%s.", o.Current, o.Max, hintTR),
		fmt.Sprintf("Licence coverage exceeded: %d/%d monitored databases. Log ingestion continues with no data loss; this warning stays until a new licence is installed. For an upgrade licence: support@fklabs.co%s.", o.Current, o.Max, hintEN))
	srcTR, srcEN := overProviderLabel(o.Provider)
	it.Facts = []ScoreFact{fact("İzlenen veritabanı", "Monitored databases", fmt.Sprint(o.Current)), fact("Lisans sınırı", "Licence limit", fmt.Sprint(o.Max)), factL("Kaynak", "Source", srcTR, srcEN)}
	if o.PlanID != "" {
		it.Facts = append(it.Facts, fact("Plan", "Plan", o.PlanID))
	}
	if o.Since != nil {
		it.Facts = append(it.Facts, factAt("Başlangıç", "Since", *o.Since))
	}
	if o.Simulated {
		it.Facts = append(it.Facts, factL("Sınır", "Limit", "test ayarı (benzetim)", "test setting (simulated)"))
	}
	it.Gaps = []Loc{L(fmt.Sprintf("%d veritabanı lisans kapsamı dışında", o.Current-o.Max), enCount(o.Current-o.Max, "database", "databases")+" outside the licence coverage")}
	return it
}

func overNoticeMessage(o *license.OverEntitlement, first bool, now time.Time) notify.Notification {
	srcTR, srcEN := overProviderLabel(o.Provider)
	n := notify.Notification{Kind: "alert", Severity: notify.SeverityCritical, MsgID: "LICENSE_OVER_ENTITLEMENT", Time: now.UTC(),
		DedupKey: fmt.Sprintf("license-over:%s", now.UTC().Format("2006-01-02")),
		Fields: []notify.Field{{Name: "İzlenen veritabanı", NameEN: "Monitored databases", Value: fmt.Sprint(o.Current)},
			{Name: "Lisans sınırı", NameEN: "Licence limit", Value: fmt.Sprint(o.Max)},
			{Name: "Kaynak", NameEN: "Source", Value: srcTR, ValueEN: srcEN},
			{Name: "Yükseltme", NameEN: "Upgrade", Value: "support@fklabs.co"}}}
	if o.Simulated {
		n.Fields = append(n.Fields, notify.Field{Name: "Not", NameEN: "Note", Value: "test (license_test_max_databases)"})
	}
	if first {
		n.Title, n.TitleEN = fmt.Sprintf("Lisans kapsamı aşıldı: %d/%d veritabanı", o.Current, o.Max), fmt.Sprintf("Licence coverage exceeded: %d/%d databases", o.Current, o.Max)
	} else {
		n.Title, n.TitleEN = fmt.Sprintf("Lisans kapsamı aşımı sürüyor: %d/%d veritabanı", o.Current, o.Max), fmt.Sprintf("Licence coverage still exceeded: %d/%d databases", o.Current, o.Max)
	}
	hintTR, hintEN := overUpgradeHint(o.Provider)
	n.Summary = fmt.Sprintf("İzlenen veritabanı sayısı (%d) lisanstaki sınırı (%d) aşıyor. Log alımı sürüyor, veri kaybı yok. Uyarı yeni lisans yüklenene kadar her gün tekrarlanır. Yükseltme lisansı için: support@fklabs.co%s.", o.Current, o.Max, hintTR)
	n.SummaryEN = fmt.Sprintf("The number of monitored databases (%d) exceeds the licence limit (%d). Log ingestion continues with no data loss. This notice repeats daily until a new licence is installed. For an upgrade licence: support@fklabs.co%s.", o.Current, o.Max, hintEN)
	return n
}

// overUpgradeHint adds the upgrade path according to the licence source: an Azure plan cannot be changed on the VM, an AWS contract is
// extended in the marketplace; an offline licence file needs no extra explanation (a new file is uploaded).
func overUpgradeHint(provider string) (tr, en string) {
	switch license.NormalizeProvider(provider) {
	case license.ProviderAzure:
		return " (mevcut Azure VM'inin planı değiştirilemez: lisans dosyası / özel teklif ya da büyük planla yeniden kurulum ve yedekten dönüş)",
			" (the plan of an existing Azure VM cannot be changed: licence file / private offer, or redeploy with a bigger plan and restore from backup)"
	case license.ProviderAWS:
		return " ya da AWS Marketplace'te sözleşmeyi genişletin", " or extend the contract in AWS Marketplace"
	}
	return "", ""
}

// overProviderLabel is the readable name of the licence source (instead of the internal code).
func overProviderLabel(provider string) (tr, en string) {
	switch license.NormalizeProvider(provider) {
	case license.ProviderAzure:
		return "Azure Marketplace planı", "Azure Marketplace plan"
	case license.ProviderAWS:
		return "AWS Marketplace", "AWS Marketplace"
	case license.ProviderGCP:
		return "Google Cloud Marketplace", "Google Cloud Marketplace"
	}
	return "Çevrimdışı lisans dosyası", "Offline licence file"
}

// claimOverNotice reserves the overrun notification for this process: inserts the status row if there is none (first notification), otherwise updates it if the last notification is
// older than 23.5 hours (daily repeat). If send=false nothing is sent this round (another node in the cluster has sent, or the day has not elapsed).
func claimOverNotice(ctx context.Context, db *sql.DB) (send, first bool, err error) {
	var inserted bool
	err = db.QueryRowContext(ctx, `INSERT INTO system_settings (key, value, updated_at)
		VALUES ($1, jsonb_build_object('since', NOW(), 'last_sent', NOW()), NOW())
		ON CONFLICT (key) DO UPDATE SET value = system_settings.value || jsonb_build_object('last_sent', NOW()), updated_at = NOW()
		WHERE COALESCE((system_settings.value->>'last_sent')::timestamptz, 'epoch'::timestamptz) < NOW() - INTERVAL '`+overNoticeEvery+`'
		RETURNING (xmax = 0)`, license.SettingOverEntitlement).Scan(&inserted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return true, inserted, nil
}

// licenseOverTick checks the overrun: if it continues it notifies (when needed), if it ended it deletes the status row.
func (a *Assurance) licenseOverTick(ctx context.Context, now time.Time) {
	if a.GM == nil || a.licenseOver == nil {
		return
	}
	db := a.GM.getDB()
	if db == nil {
		return
	}
	o := a.licenseOver(ctx)
	if o == nil {
		_, _ = db.ExecContext(ctx, `DELETE FROM system_settings WHERE key = $1`, license.SettingOverEntitlement)
		return
	}
	send, first, err := claimOverNotice(ctx, db)
	if err != nil || !send || a.Notify == nil {
		return
	}
	if _, err := a.Notify.Dispatch(ctx, overNoticeMessage(o, first, now), DispatchOptions{Category: AlertCatPlatform}); err != nil {
		log.Printf("[license] could not send the license scope overrun notice: %v", err)
	}
}
