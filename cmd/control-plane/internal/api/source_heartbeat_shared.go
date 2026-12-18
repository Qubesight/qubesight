// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/qubesight/control-plane/internal/auditheartbeat"
	"github.com/qubesight/control-plane/internal/humantime"
	"github.com/qubesight/control-plane/internal/notify"
)

// "Audit record stopped" (2.0.115). For audit sources on the own server (server + built-in parser) EVERY record of the source, an event written or a server record
// not written (Percona 8.0 Ping, open/close, implicit rows), is processed by the worker as the "last audit record"
// (internal/auditheartbeat, PostgreSQL system_settings). The alarm is not a separate subsystem: the existing "Log source silent" (source-silence) rule and the
// source health screen use this information; when the source has been observed for at least 24 hours (its rhythm is known)
//
//	expected longest silence = max(15 min, 6 x the source's largest record interval in the last 24 hours)
//
// A server with a regular heartbeat alarms at ~15 min, a server that works in office hours (with a night gap) alarms at 6 times the night gap (limit:
// it catches only an outage of a few days). In the first 24 hours only the hourly rule applies. A worker restart, a node switchover or a pipeline
// outage does not count as the source's silence (Pipeline.Since); if no worker is running no source is judged. When records come back the alarm
// resolves by itself (a stateful rule).

// loadAuditHeartbeats: the heartbeat records in PostgreSQL and the pipeline marker. If it cannot be read it returns empty (the hourly rule works alone).
func loadAuditHeartbeats(ctx context.Context, db *sql.DB) (map[string]auditheartbeat.Record, auditheartbeat.Pipeline, bool) {
	out := map[string]auditheartbeat.Record{}
	var pl auditheartbeat.Pipeline
	if db == nil {
		return out, pl, false
	}
	rows, err := db.QueryContext(ctx, `SELECT key, value FROM system_settings WHERE key LIKE 'audit_heartbeat/%' OR key = $1`, auditheartbeat.PipelineKey)
	if err != nil {
		return out, pl, false
	}
	defer rows.Close()
	havePl := false
	for rows.Next() {
		var k string
		var v []byte
		if rows.Scan(&k, &v) != nil {
			continue
		}
		if k == auditheartbeat.PipelineKey {
			havePl = json.Unmarshal(v, &pl) == nil
			continue
		}
		var r auditheartbeat.Record
		if json.Unmarshal(v, &r) == nil && r.Asset != "" {
			out[r.Asset] = r
		}
	}
	return out, pl, havePl
}

func (e *AlertEngine) applyAuditHeartbeats(ctx context.Context, rep *AssetHealthReport, p map[string]any) {
	if rep.Mode != "live" || e.gm == nil {
		return
	}
	db := e.gm.getDB()
	recs, pl, ok := loadAuditHeartbeats(ctx, db)
	if !ok || len(recs) == 0 {
		return
	}
	hp := auditheartbeat.Params{MinMinutes: pInt(p, "heartbeat_min_minutes", 15), Multiplier: pInt(p, "heartbeat_multiplier", 6), ArmHours: pInt(p, "heartbeat_arm_hours", 24)}
	applyHeartbeatToAssets(rep.Assets, recs, pl, time.Now().UTC(), hp)
}

// applyHeartbeatToAssets: re-determines the state of an asset that has a heartbeat record and a known rhythm according to the "last audit record" (pure function).
func applyHeartbeatToAssets(assets []AssetHealth, recs map[string]auditheartbeat.Record, pl auditheartbeat.Pipeline, now time.Time, hp auditheartbeat.Params) {
	for i := range assets {
		a := &assets[i]
		if a.Status == "historical" || a.Status == "inactive" {
			continue
		}
		rec, ok := recs[a.Asset]
		if !ok || !rec.Armed(now, hp) {
			continue
		}
		silence, ok := auditheartbeat.Silence(rec, pl, now)
		if !ok {
			continue
		}
		exp := rec.Expected(now, hp)
		last := rec.Last.UTC()
		a.Heartbeat, a.LastRecord, a.Sparse = true, &last, false
		a.TypicalGapSeconds = int64(rec.TypicalGap(now).Seconds())
		a.SilentMinutes, a.ExpectedMax = int64(silence.Minutes()), int64(exp.Minutes())
		if silence > exp {
			a.Status, a.AuditOffSuspect = "silent", true
		} else {
			// The source's audit stream (event or heartbeat) continues: a calm hourly event chart is not silence.
			a.Status, a.AuditOffSuspect = "ok", false
		}
	}
}

// auditStoppedMatch: the "audit record stopped" alarm of a source whose heartbeat is monitored (a kind of the source-silence rule; the same fingerprint).
func auditStoppedMatch(a AssetHealth, who, whoLong string, silent, expected spanText, mode string) Match {
	lastTR, lastEN, last := "-", "-", ""
	if a.LastRecord != nil {
		last = a.LastRecord.UTC().Format(time.RFC3339)
		lastTR, lastEN = humantime.DateTime(a.LastRecord.UTC(), "tr")+" UTC", humantime.DateTime(a.LastRecord.UTC(), "en")+" UTC"
	}
	return Match{
		Fingerprint: "silence|" + a.Asset,
		Title:       "Denetim kaydı durdu: " + who,
		Summary: fmt.Sprintf("%s sunucusundan %s hiç denetim kaydı (olay ya da sunucunun kendi kayıtları) gelmiyor. Son kayıt: %s (beklenen en uzun sessizlik %s). Denetim kapatılmış, günlük dosyası ya da toplayıcı durmuş olabilir.",
			whoLong, silent.trSince(), lastTR, expected.TR),
		TitleEN: "Audit log stopped: " + who,
		SummaryEN: fmt.Sprintf("No audit record at all (events or the server's own records) has arrived from %s for %s. Last record: %s (longest expected silence %s). Auditing may have been switched off, or the log file or shipper has stopped.",
			whoLong, silent.EN, lastEN, expected.EN),
		Count: 1,
		Evidence: map[string]any{"asset": a.Asset, "engine": a.Engine, "heartbeat": true, "last_record": last, "silent_minutes": a.SilentMinutes,
			"expected_max_minutes": a.ExpectedMax, "typical_gap_seconds": a.TypicalGapSeconds, "mode": mode},
		Fields: []notify.Field{{Name: "Varlık", Value: whoLong}, {Name: "Sessizlik", Value: fmt.Sprintf("%s (beklenen ≤ %s)", silent.TR, expected.TR), ValueEN: fmt.Sprintf("%s (expected ≤ %s)", silent.EN, expected.EN)},
			{Name: "Son kayıt", Value: lastTR, ValueEN: lastEN}},
	}
}
