// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/qubesight/control-plane/internal/humantime"
	"github.com/qubesight/control-plane/internal/license"
	"github.com/qubesight/control-plane/internal/notify"
)

// Marketplace trial end notices: one notification (category platform; it goes to the notification channels) at 7, 3 and 1 days left and when the trial ends (if there is no licence). Each threshold
// is sent once, through the system_settings 'license_trial_notice/<threshold>' row (in a cluster only one: whoever inserts the row sends it).
// The banner in the UI comes from the licence status (trial.days_left, paused_ingest).

var trialNoticeThresholds = []int{1, 3, 7}

// trialNoticeKey is the threshold of the notice that should be sent for the trial ("" = none). When a real licence exists (Enterprise, not a trial) there is no notice.
func trialNoticeKey(t *license.Trial, onTrial, enterprise bool, now time.Time) string {
	if t == nil {
		return ""
	}
	if t.Active(now) {
		if !onTrial {
			return "" // a real licence exists
		}
		left := t.DaysLeft(now)
		for _, th := range trialNoticeThresholds {
			if left <= th {
				return fmt.Sprintf("%d", th)
			}
		}
		return ""
	}
	if !enterprise {
		return "ended"
	}
	return ""
}

func trialNoticeMessage(key string, t *license.Trial, now time.Time) notify.Notification {
	n := notify.Notification{Kind: "alert", Severity: notify.SeverityHigh, MsgID: "LICENSE_TRIAL", DedupKey: "license-trial:" + key, Time: now.UTC(),
		Fields: []notify.Field{{Name: "Deneme bitişi", NameEN: "Trial ends", Value: humantime.DateTime(t.EndsAt.UTC(), "tr") + " UTC", ValueEN: humantime.DateTime(t.EndsAt.UTC(), "en") + " UTC"},
			{Name: "Lisans", NameEN: "Licence", Value: "support@fklabs.co"}}}
	if key == "ended" {
		n.Title, n.TitleEN = "Enterprise denemesi bitti", "Enterprise trial ended"
		n.Summary = "Enterprise denemesi bitti. Event Hub, Kinesis ve CloudWatch Logs alımı kayıpsız olarak duraklatıldı: olaylar kaynakta bekliyor ve lisans yüklenince kaldığı yerden okunacak. Syslog, Filebeat ve Guardium alımı sürüyor. Lisans için: support@fklabs.co"
		n.SummaryEN = "The Enterprise trial has ended. Event Hub, Kinesis and CloudWatch Logs ingestion is paused without data loss: events wait in the source and are read from where they stopped once a licence is installed. Syslog, Filebeat and Guardium ingestion continue. Licences: support@fklabs.co"
		return n
	}
	if key == "7" {
		n.Severity = notify.SeverityMedium
	}
	days := t.DaysLeft(now)
	n.Title, n.TitleEN = fmt.Sprintf("Enterprise denemesi %d gün içinde bitiyor", days), fmt.Sprintf("Enterprise trial ends in %d days", days)
	n.Summary = fmt.Sprintf("Enterprise denemesi %d gün içinde bitiyor. Bittiğinde Event Hub, Kinesis ve CloudWatch Logs alımı duraklayacak (veri kaybolmaz, olaylar kaynakta bekler); diğer alımlar sürer. Lisans için: support@fklabs.co", days)
	n.SummaryEN = fmt.Sprintf("The Enterprise trial ends in %d days. Then Event Hub, Kinesis and CloudWatch Logs ingestion pauses (no data loss; events wait in the source); other ingestion continues. Licences: support@fklabs.co", days)
	return n
}

// claimTrialNotice reserves the threshold's notification for this process (whoever inserts the row sends it). Farther thresholds are marked too (e.g. a server installed with 3 days left
// will not later get the 7-day notice).
func claimTrialNotice(ctx context.Context, db *sql.DB, key string) (bool, error) {
	res, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, to_jsonb(NOW()::text), NOW()) ON CONFLICT (key) DO NOTHING`,
		"license_trial_notice/"+key)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if k, perr := strconv.Atoi(key); n == 1 && perr == nil {
		for _, th := range trialNoticeThresholds {
			if th > k {
				_, _ = db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, to_jsonb(NOW()::text), NOW()) ON CONFLICT (key) DO NOTHING`,
					"license_trial_notice/"+fmt.Sprint(th))
			}
		}
	}
	return n == 1, nil
}

// StartTrialNotices checks the trial notices and licence scope overrun (license_over.go) once an hour.
func (a *Assurance) StartTrialNotices(ctx context.Context, trial func() *license.Trial, onTrial, enterprise func() bool) {
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			a.trialNoticeTick(ctx, trial(), onTrial(), enterprise(), time.Now())
			a.licenseOverTick(ctx, time.Now())
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

func (a *Assurance) trialNoticeTick(ctx context.Context, t *license.Trial, onTrial, enterprise bool, now time.Time) {
	key := trialNoticeKey(t, onTrial, enterprise, now)
	if key == "" || a.Notify == nil || a.GM == nil {
		return
	}
	db := a.GM.getDB()
	if db == nil {
		return
	}
	ok, err := claimTrialNotice(ctx, db, key)
	if err != nil || !ok {
		return
	}
	if _, err := a.Notify.Dispatch(ctx, trialNoticeMessage(key, t, now), DispatchOptions{Category: AlertCatPlatform}); err != nil {
		log.Printf("[license] could not send the trial notice (%s): %v", key, err)
	}
}
