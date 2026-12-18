// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

var testSP = silenceParams{MinSilence: 60, SparseHours: 24, Mult: 3, MinActive: 6}

// clusterFixture: the hour series relative to the ref moment (how many hours ago) and the last event.
func clusterAsset(ref time.Time, asset string, hoursAgo []int, sp silenceParams) (AssetHealth, []uint32) {
	var hours []uint32
	for i := len(hoursAgo) - 1; i >= 0; i-- {
		hours = append(hours, uint32(ref.Truncate(time.Hour).Add(-time.Duration(hoursAgo[i])*time.Hour).Unix()))
	}
	a := AssetHealth{Asset: asset, Engine: "MSSQL"}
	if len(hours) > 0 {
		lt := time.Unix(int64(hours[len(hours)-1]), 0).UTC().Add(5 * time.Minute)
		a.LastEvent = &lt
		a.SilentMinutes = int64(ref.Sub(lt).Minutes())
	}
	a.ExpectedMax, a.P95GapMinutes, a.Sparse = expectedSilence(hours, sp)
	switch {
	case a.SilentMinutes > 30*24*60:
		a.Status = "inactive"
	case a.SilentMinutes > a.ExpectedMax:
		a.Status = "silent"
	case a.Sparse:
		a.Status = "sparse_ok"
	default:
		a.Status = "ok"
	}
	a.AuditOffSuspect = a.Status == "silent" && !a.Sparse
	return a, hours
}

func span(from, to int) []int { // from..to hours ago (descending order irrelevant)
	var out []int
	for h := from; h <= to; h++ {
		out = append(out, h)
	}
	return out
}

func byAsset(as []AssetHealth) map[string]AssetHealth {
	m := map[string]AssetHealth{}
	for _, a := range as {
		m[a.Asset] = a
	}
	return m
}

func TestApplySourceClustersMemberStates(t *testing.T) {
	ref := time.Date(2026, 12, 5, 12, 30, 0, 0, time.UTC)
	cl := []SourceCluster{{ID: 7, Name: "AO", Members: []string{"sql01", "sql02"}}}

	t.Run("one active, the other passive", func(t *testing.T) {
		a, ha := clusterAsset(ref, "sql01", span(0, 40), testSP)  // talking
		b, hb := clusterAsset(ref, "sql02", span(20, 60), testSP) // silent for 20 hours, regular history
		other, _ := clusterAsset(ref, "lonely", span(20, 60), testSP)
		if a.Status != "ok" || b.Status != "silent" || !b.AuditOffSuspect {
			t.Fatalf("ön koşul: %s %s", a.Status, b.Status)
		}
		assets := []AssetHealth{a, b, other}
		chs := applySourceClusters(assets, cl, map[string][]uint32{"sql01": ha, "sql02": hb}, ref, testSP)
		m := byAsset(assets)
		if len(chs) != 1 || chs[0].State != "ok" || chs[0].ActiveAsset != "sql01" {
			t.Fatalf("küme: %+v", chs)
		}
		if m["sql01"].MemberState != "active" || m["sql01"].Status != "ok" {
			t.Fatalf("etkin üye: %+v", m["sql01"])
		}
		if m["sql02"].Status != "passive" || m["sql02"].MemberState != "passive" || m["sql02"].AuditOffSuspect {
			t.Fatalf("pasif üye: %+v", m["sql02"])
		}
		if m["sql02"].Cluster == nil || m["sql02"].Cluster.ID != 7 || m["sql02"].Cluster.ActiveAsset != "sql01" || m["sql02"].Cluster.State != "ok" {
			t.Fatalf("üye küme özeti: %+v", m["sql02"].Cluster)
		}
		// An asset outside the cluster does not change.
		if m["lonely"].Status != "silent" || m["lonely"].Cluster != nil || m["lonely"].MemberState != "" {
			t.Fatalf("küme dışı: %+v", m["lonely"])
		}
	})

	t.Run("both active (readable secondary)", func(t *testing.T) {
		a, ha := clusterAsset(ref, "sql01", span(1, 40), testSP)
		b, hb := clusterAsset(ref, "sql02", span(0, 40), testSP)
		assets := []AssetHealth{a, b}
		chs := applySourceClusters(assets, cl, map[string][]uint32{"sql01": ha, "sql02": hb}, ref, testSP)
		m := byAsset(assets)
		if chs[0].State != "ok" || chs[0].ActiveAsset != "sql02" {
			t.Fatalf("etkin üye en yeni olmalı: %+v", chs[0])
		}
		if m["sql01"].MemberState != "active" || m["sql02"].MemberState != "active" || m["sql01"].Status != "ok" {
			t.Fatalf("iki üye de etkin: %+v %+v", m["sql01"], m["sql02"])
		}
	})

	t.Run("all silent", func(t *testing.T) {
		a, ha := clusterAsset(ref, "sql01", span(10, 50), testSP)
		b, hb := clusterAsset(ref, "sql02", span(12, 60), testSP)
		assets := []AssetHealth{a, b}
		chs := applySourceClusters(assets, cl, map[string][]uint32{"sql01": ha, "sql02": hb}, ref, testSP)
		m := byAsset(assets)
		c := chs[0]
		if c.State != "silent" || c.ActiveAsset != "" || c.LastEvent == nil || !c.LastEvent.Equal(*a.LastEvent) || c.SilentMinutes != a.SilentMinutes {
			t.Fatalf("sessiz küme: %+v", c)
		}
		for _, x := range []string{"sql01", "sql02"} {
			if m[x].Status != "silent" || m[x].MemberState != "silent" || !m[x].AuditOffSuspect {
				t.Fatalf("sessiz üye %s: %+v", x, m[x])
			}
		}
		// The single alarm belongs to the cluster; fingerprint and title.
		mt := clusterSilenceMatch(c, "live")
		if mt.Fingerprint != "silence|cluster:7" || !strings.Contains(mt.TitleEN, "AO") {
			t.Fatalf("küme alarmı: %+v", mt)
		}
	})

	t.Run("inactive member does not keep the cluster alive", func(t *testing.T) {
		a, ha := clusterAsset(ref, "sql01", span(0, 40), testSP)
		old, ho := clusterAsset(ref, "sql02", span(40*24, 40*24+30), testSP)
		if old.Status != "inactive" {
			t.Fatalf("ön koşul: %s", old.Status)
		}
		assets := []AssetHealth{a, old}
		chs := applySourceClusters(assets, cl, map[string][]uint32{"sql01": ha, "sql02": ho}, ref, testSP)
		m := byAsset(assets)
		if chs[0].State != "ok" || m["sql02"].Status != "inactive" || m["sql02"].MemberState != "inactive" {
			t.Fatalf("etkin olmayan üye anlamını korur: %+v / %+v", chs[0], m["sql02"])
		}
		// Only inactive members: the cluster is "inactive".
		only := []AssetHealth{old}
		chs = applySourceClusters(only, cl, map[string][]uint32{"sql02": ho}, ref, testSP)
		if chs[0].State != "inactive" {
			t.Fatalf("yalnız etkin olmayan üyeli küme: %+v", chs[0])
		}
	})

	t.Run("union cadence keeps a cluster alive when each member alone looks silent", func(t *testing.T) {
		// sql02 talked regularly 3 days ago, then a 2-day gap, then sql01 talked regularly and has been silent for 8 hours. On their own both are silent
		// (their own expected longest silence is 3 hours); in the combined rhythm there is a 2-day failover gap -> the cluster is alive.
		a, ha := clusterAsset(ref, "sql01", span(8, 13), testSP)
		b, hb := clusterAsset(ref, "sql02", span(68, 73), testSP)
		if a.Status != "silent" || b.Status != "silent" {
			t.Fatalf("ön koşul: %s %s", a.Status, b.Status)
		}
		union := unionHours(ha, hb)
		exp, _, sparse := expectedSilence(union, testSP)
		if exp <= a.SilentMinutes {
			t.Fatalf("ön koşul: birleşik beklenen %d ≤ sessizlik %d", exp, a.SilentMinutes)
		}
		assets := []AssetHealth{a, b}
		chs := applySourceClusters(assets, cl, map[string][]uint32{"sql01": ha, "sql02": hb}, ref, testSP)
		m := byAsset(assets)
		c := chs[0]
		if c.State != "ok" || c.ExpectedMax != exp || c.Sparse != sparse || c.ActiveAsset != "sql01" {
			t.Fatalf("birleşik ritim: %+v (beklenen %d)", c, exp)
		}
		if m["sql01"].MemberState != "active" || m["sql01"].Status != "ok" || m["sql01"].AuditOffSuspect || m["sql02"].Status != "passive" {
			t.Fatalf("üyeler: %+v %+v", m["sql01"], m["sql02"])
		}
		// If two members are sparse on their own the combined series may not be sparse.
		s1, h1 := clusterAsset(ref, "sql01", []int{0, 2, 4, 6}, testSP)
		s2, h2 := clusterAsset(ref, "sql02", []int{1, 3, 5, 7}, testSP)
		if !s1.Sparse || !s2.Sparse {
			t.Fatal("ön koşul: tek başına seyrek")
		}
		chs = applySourceClusters([]AssetHealth{s1, s2}, cl, map[string][]uint32{"sql01": h1, "sql02": h2}, ref, testSP)
		if chs[0].Sparse || chs[0].ExpectedMax != 360 {
			t.Fatalf("birleşik seri seyrek olmamalı (8 saat, saatlik): %+v", chs[0])
		}
	})
}

func TestNextFailoverStateDebounce(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	ch := func(active string) ClusterHealth {
		return ClusterHealth{ID: 3, Name: "AO", State: "ok", ActiveAsset: active}
	}
	st := clusterStateRow{}
	// First sight: the trace is established, not a failover.
	st, fo, changed := nextFailoverState(st, ch("a"), map[string]string{"a": "active", "b": "passive"}, t0)
	if fo || !changed || st.Active != "a" || !st.Since.Equal(t0) {
		t.Fatalf("ilk iz: %+v fo=%v", st, fo)
	}
	// Active/active: if the previous active member is still talking, a change of the newest is not a failover.
	if n, fo, ch2 := nextFailoverState(st, ch("b"), map[string]string{"a": "active", "b": "active"}, t0.Add(time.Minute)); fo || ch2 || n.Active != "a" {
		t.Fatalf("etkin/etkin: %+v fo=%v", n, fo)
	}
	// 1st evaluation: pending
	st, fo, changed = nextFailoverState(st, ch("b"), map[string]string{"a": "passive", "b": "active"}, t0.Add(5*time.Minute))
	if fo || !changed || st.Active != "a" || st.Pending != "b" || st.PendingCount != 1 {
		t.Fatalf("bekleyen: %+v", st)
	}
	// Oscillation: a came back -> the pending resets.
	back, fo, changed := nextFailoverState(st, ch("a"), map[string]string{"a": "active", "b": "passive"}, t0.Add(6*time.Minute))
	if fo || !changed || back.Pending != "" || back.PendingCount != 0 || back.Active != "a" {
		t.Fatalf("salınım: %+v", back)
	}
	// Two consecutive evaluations -> failover.
	st, _, _ = nextFailoverState(back, ch("b"), map[string]string{"a": "passive", "b": "active"}, t0.Add(10*time.Minute))
	at := t0.Add(15 * time.Minute)
	st, fo, changed = nextFailoverState(st, ch("b"), map[string]string{"a": "passive", "b": "active"}, at)
	if !fo || !changed || st.Active != "b" || st.Previous != "a" || !st.Since.Equal(at) || st.Pending != "" {
		t.Fatalf("yük devri: %+v fo=%v", st, fo)
	}
	m := failoverMatch(ch("b"), st)
	if m.Fingerprint != "failover|3|"+strconv.FormatInt(at.Unix(), 10) || m.Severity != "low" || m.Evidence["from"] != "a" || m.Evidence["to"] != "b" {
		t.Fatalf("yük devri olayı: %+v", m)
	}
	// A silent cluster does not change the trace.
	if n, fo, changed := nextFailoverState(st, ClusterHealth{ID: 3, State: "silent"}, nil, at.Add(time.Hour)); fo || changed || n.Active != "b" {
		t.Fatalf("sessiz küme: %+v", n)
	}
}

func TestRuleNotifiesFailoverParam(t *testing.T) {
	if ruleNotifies(AlertRule{Kind: "source_cluster_failover"}) {
		t.Fatal("yük devri kuralı varsayılan olarak bildirim göndermemeli")
	}
	if !ruleNotifies(AlertRule{Kind: "source_cluster_failover", Params: map[string]any{"notify": true}}) {
		t.Fatal("notify=true iken bildirim gitmeli")
	}
	if !ruleNotifies(AlertRule{Kind: "source_silence"}) || !ruleNotifies(AlertRule{Kind: "health_login_heartbeat", ChannelIDs: nil}) {
		t.Fatal("öteki kurallarda boş kanal listesi bütün kanallar demektir")
	}
}
