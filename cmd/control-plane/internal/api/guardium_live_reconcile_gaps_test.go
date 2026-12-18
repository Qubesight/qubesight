// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"
	"time"
)

// A live record left after the archive arrives and an archive that never arrives are two separate alarms; the live rows of another unit (or a test send) are not compared with this device's archive
// and produce no alarm: the sender <-> device mapping is learned from matching.
func TestArchiveGapAlarmsFollowTheLearnedSenderMapping(t *testing.T) {
	env := newAlertEnv(t, "guardium-live-not-in-archive", "guardium-archive-missing")
	ensureRestoreColumnsForTest(t, env.conn)
	ctx := context.Background()
	gm := env.gm
	now := time.Now().UTC().Truncate(time.Second)
	day := now.Add(-72 * time.Hour)   // day whose archive arrived
	gone := now.Add(-120 * time.Hour) // day whose archive never arrived
	const A, B = "192.0.2.8", "10.89.0.1"
	live := func(id string, ts time.Time, sender, sql string) reconRow {
		return reconRow{id: id, source: "kafka:raw-db-logs", product: "Guardium", reqType: "DB_SQL", client: "10.0.0.1", cport: "5000", server: "10.0.0.9", sport: "5432", user: "U",
			sql: sql, raw: "LEEF:1.0|IBM|Guardium|12.2|x", ts: ts, recv: ts.Add(time.Second), sender: sender}
	}
	arch := func(id string, ts time.Time, sql string) reconRow {
		return reconRow{id: id, source: "restore:colA", reqType: "DB_SQL", file: "FA", client: "10.0.0.1", cport: "5000", server: "10.0.0.9", sport: "5432", user: "U", sql: sql, ts: ts, recv: now}
	}
	insertReconRows(t, gm, []reconRow{
		live("00000000-0000-0000-0000-00000000f001", day.Add(10*time.Second), A, "SELECT 1 FROM a"),
		live("00000000-0000-0000-0000-00000000f002", day.Add(20*time.Second), A, "SELECT 2 FROM a"),
		live("00000000-0000-0000-0000-00000000f003", day.Add(30*time.Second), A, "SELECT 3 NOT IN ARCHIVE"), // record of A not in the archive
		live("00000000-0000-0000-0000-00000000f004", day.Add(25*time.Second), B, "SELECT test"),             // another sender: no alarm
		live("00000000-0000-0000-0000-00000000f005", gone, A, "SELECT old"),                                 // day whose archive did not arrive
		live("00000000-0000-0000-0000-00000000f006", gone, B, "SELECT old test"),                            // sender without a mapping: no alarm
		arch("00000000-0000-0000-0000-00000000e001", day.Add(10*time.Second), "SELECT 1 FROM a"),
		arch("00000000-0000-0000-0000-00000000e002", day.Add(20*time.Second), "SELECT 2 FROM a"),
		arch("00000000-0000-0000-0000-00000000e003", day.Add(40*time.Second), "SELECT only archive"),
	})
	res, err := gm.reconcileLive(ctx, ReconcileOptions{Trigger: "restore", Device: "colA", SourceFile: "FA"})
	if err != nil || res.Deleted != 2 {
		t.Fatalf("tur: %+v %v", res, err)
	}
	if len(res.Senders) != 1 || res.Senders[0].SenderIP != A || res.Senders[0].Matched != 2 || res.Senders[0].Unmatched != 1 ||
		len(res.Senders[0].UnmatchedIDs) != 1 || res.Senders[0].UnmatchedIDs[0] != "00000000-0000-0000-0000-00000000f003" {
		t.Fatalf("gönderen sonuçları: %+v", res.Senders)
	}
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	gap := env.alertsBy(t, "guardium-live-not-in-archive")
	if len(gap) != 1 || gap[0].Evidence["sender_ip"] != A || gap[0].Evidence["device"] != "colA" {
		t.Fatalf("canlı-arşiv boşluğu alarmı: %+v", gap)
	}
	miss := env.alertsBy(t, "guardium-archive-missing")
	if len(miss) != 1 || miss[0].Evidence["sender_ip"] != A || miss[0].Evidence["day"] != gone.Format("2006-01-02") {
		t.Fatalf("arşiv gelmedi alarmı: %+v", miss)
	}

	// the gap was fixed (here: the archive counterpart of the remaining record arrived) and the round ran again: the gap alarm resolves
	insertReconRows(t, gm, []reconRow{arch("00000000-0000-0000-0000-00000000e004", day.Add(30*time.Second), "SELECT 3 NOT IN ARCHIVE")})
	res, err = gm.reconcileLive(ctx, ReconcileOptions{Trigger: "manual", Device: "colA", SourceFile: "FA"})
	if err != nil || res.Deleted != 1 || len(res.Senders) != 1 || res.Senders[0].Unmatched != 0 {
		t.Fatalf("ikinci tur: %+v %v", res, err)
	}
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	for _, a := range env.alertsBy(t, "guardium-live-not-in-archive") {
		if a.Status == "open" {
			t.Fatalf("boşluk giderildiği halde alarm açık: %+v", a)
		}
	}
	if !liveIDs(t, gm)["00000000-0000-0000-0000-00000000f004"] {
		t.Fatal("başka gönderenin canlı satırı silindi")
	}
}
