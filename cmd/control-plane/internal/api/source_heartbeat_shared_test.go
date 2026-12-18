// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auditheartbeat"
)

var hbNow0 = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func hbRec(asset string, first, last time.Time, gap time.Duration) auditheartbeat.Record {
	return auditheartbeat.Record{Asset: asset, First: first, Last: last, Gaps: map[int64]int64{hbNow0.Truncate(time.Hour).Unix(): int64(gap.Seconds())}}
}

func runHB(a AssetHealth, r auditheartbeat.Record, pl auditheartbeat.Pipeline, now time.Time) AssetHealth {
	as := []AssetHealth{a}
	applyHeartbeatToAssets(as, map[string]auditheartbeat.Record{a.Asset: r}, pl, now, auditheartbeat.Params{})
	return as[0]
}

func TestHeartbeatStoppedAfterFifteenMinutes(t *testing.T) {
	now := hbNow0
	pl := auditheartbeat.Pipeline{AliveAt: now, Since: now.Add(-72 * time.Hour)}
	r := hbRec("db1", now.Add(-48*time.Hour), now.Add(-20*time.Minute), 12*time.Second)
	got := runHB(AssetHealth{Asset: "db1", Engine: "PERCONA", Status: "ok"}, r, pl, now)
	if got.Status != "silent" || !got.AuditOffSuspect || !got.Heartbeat || got.ExpectedMax != 15 || got.SilentMinutes != 20 {
		t.Fatalf("20 min of silence with a 12 s heartbeat must alert: %+v", got)
	}
	// 10 minutes: still fine
	r.Last = now.Add(-10 * time.Minute)
	if got := runHB(AssetHealth{Asset: "db1", Status: "ok"}, r, pl, now); got.Status != "ok" {
		t.Fatalf("10 min: %+v", got)
	}
	// records returned: resolved (status ok again; the stateful rule resolves the alert)
	r.Last = now.Add(-5 * time.Second)
	if got := runHB(AssetHealth{Asset: "db1", Status: "silent", AuditOffSuspect: true}, r, pl, now); got.Status != "ok" || got.AuditOffSuspect {
		t.Fatalf("resume: %+v", got)
	}
}

func TestHeartbeatNoFalseAlarms(t *testing.T) {
	now := hbNow0
	pl := auditheartbeat.Pipeline{AliveAt: now, Since: now.Add(-72 * time.Hour)}
	// worker restart / hand-over / pipeline outage: the pipeline restarted 3 minutes ago, the source's last record is 40 minutes old
	r := hbRec("db1", now.Add(-48*time.Hour), now.Add(-40*time.Minute), 12*time.Second)
	if got := runHB(AssetHealth{Asset: "db1", Status: "ok"}, r, auditheartbeat.Pipeline{AliveAt: now, Since: now.Add(-3 * time.Minute)}, now); got.Status != "ok" {
		t.Fatalf("pipeline restart counted as silence: %+v", got)
	}
	// nothing consuming at all (stale marker): no source is judged, the hourly result stays
	stale := auditheartbeat.Pipeline{AliveAt: now.Add(-30 * time.Minute), Since: now.Add(-72 * time.Hour)}
	if got := runHB(AssetHealth{Asset: "db1", Status: "ok"}, r, stale, now); got.Heartbeat || got.Status != "ok" {
		t.Fatalf("stale pipeline: %+v", got)
	}
	// a business-hours-only source (14 h overnight gap in its window): 8 h of silence is normal
	bh := hbRec("bh", now.Add(-72*time.Hour), now.Add(-8*time.Hour), 14*time.Hour)
	if got := runHB(AssetHealth{Asset: "bh", Status: "ok"}, bh, pl, now); got.Status != "ok" || got.ExpectedMax != 84*60 {
		t.Fatalf("business hours: %+v", got)
	}
	// its first day (not armed): the hourly rule alone decides
	young := hbRec("young", now.Add(-10*time.Hour), now.Add(-40*time.Minute), 10*time.Second)
	if got := runHB(AssetHealth{Asset: "young", Status: "ok"}, young, pl, now); got.Heartbeat {
		t.Fatalf("not armed: %+v", got)
	}
	// a quiet server with a regular heartbeat but no events for hours: hourly rule says silent, the heartbeat proves it is alive
	alive := hbRec("quiet", now.Add(-48*time.Hour), now.Add(-8*time.Second), 10*time.Second)
	if got := runHB(AssetHealth{Asset: "quiet", Status: "silent", AuditOffSuspect: true}, alive, pl, now); got.Status != "ok" {
		t.Fatalf("heartbeat must clear the hourly silence: %+v", got)
	}
	// historical / inactive untouched; unknown assets untouched
	if got := runHB(AssetHealth{Asset: "db1", Status: "historical"}, r, pl, now); got.Heartbeat || got.Status != "historical" {
		t.Fatalf("historical: %+v", got)
	}
}

func TestAuditStoppedMatchTexts(t *testing.T) {
	now := hbNow0
	last := now.Add(-20 * time.Minute)
	a := AssetHealth{Asset: "db1", Engine: "PERCONA", Heartbeat: true, LastRecord: &last, SilentMinutes: 20, ExpectedMax: 15, TypicalGapSeconds: 12}
	m := auditStoppedMatch(a, "PERCONA db1", "db1 (PERCONA)", humanSpan(20), humanSpan(15), "live")
	if m.Fingerprint != "silence|db1" || !strings.HasPrefix(m.Title, "Denetim kaydı durdu: ") || !strings.HasPrefix(m.TitleEN, "Audit log stopped: ") ||
		!strings.Contains(m.Summary, "20 dakikadır") || !strings.Contains(m.SummaryEN, "20 minutes") || len(m.Fields) != 3 {
		t.Fatalf("%+v", m)
	}
}
