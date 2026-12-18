// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strconv"
	"testing"
	"time"
)

// End to end with real PostgreSQL + ClickHouse: cluster silence, failover event (without notification), login heartbeat alarm and self-resolution,
// silence and Guardium agent_down suppression (docs/ALARMS_CLUSTER_SILENCE_AND_HOST.md "Tests").
func TestClusterSilenceFailoverAndLoginHeartbeatAlarmsE2E(t *testing.T) {
	env := newAlertEnv(t, "source-silence", "source-cluster-failover", "health-login-heartbeat")
	ctx := context.Background()
	for _, id := range []string{"source-silence", "source-cluster-failover", "health-login-heartbeat"} {
		if _, err := env.eng.SaveRule(ctx, id, RuleInput{ChannelIDs: []string{env.chID}}, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	hourly := func(asset string, from, to int) []testEvent {
		var out []testEvent
		for h := from; h <= to; h++ {
			out = append(out, testEvent{user: "u", verb: "SELECT", objects: "t", db: "d", serverType: "MSSQL", serverIP: asset,
				tsAgo: time.Duration(h)*time.Hour + 5*time.Minute})
		}
		return out
	}
	var evs []testEvent
	evs = append(evs, hourly("10.3.0.1", 0, 30)...) // the cluster's active member
	evs = append(evs, hourly("10.3.0.2", 8, 30)...) // the cluster's passive member (silent for 8 hours)
	evs = append(evs, hourly("10.3.0.3", 8, 30)...) // outside a cluster, silent, no heartbeat record arriving
	evs = append(evs, hourly("10.3.0.4", 8, 30)...) // outside a cluster, silent, heartbeat healthy -> calm
	insertEvents(t, env.conn, evs)
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	// The cluster is seeded with plain SQL (the management code that creates clusters is Enterprise: source_clusters_manage_ee.go); the evaluation under test is Community.
	var cid int64
	if err := env.pg.QueryRow(`INSERT INTO source_clusters (name, note, created_by) VALUES ('AO', '', 'admin') RETURNING id`).Scan(&cid); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"10.3.0.1", "10.3.0.2"} {
		if _, err := env.pg.Exec(`INSERT INTO source_cluster_members (cluster_id, asset) VALUES ($1, $2)`, cid, m); err != nil {
			t.Fatal(err)
		}
	}
	// The previous active member was 10.3.0.2 (failover trace).
	if err := saveClusterState(ctx, env.pg, clusterStateRow{ClusterID: cid, Active: "10.3.0.2", Since: time.Now().UTC().Add(-2 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	var missingID, okID int64
	if err := env.pg.QueryRow(`INSERT INTO heartbeat_targets (asset, engine, host, port, tls, enabled, interval_minutes, enabled_at, last_answered_at, last_attempt_result, created_by)
		VALUES ('10.3.0.3', 'mssql', '10.3.0.3', 1433, 'disable', TRUE, 20, NOW() - interval '2 hours', NOW(), 'auth_failed', 'admin') RETURNING id`).Scan(&missingID); err != nil {
		t.Fatal(err)
	}
	if err := env.pg.QueryRow(`INSERT INTO heartbeat_targets (asset, engine, host, port, tls, enabled, interval_minutes, enabled_at, last_answered_at, last_seen_at, last_attempt_result, created_by)
		VALUES ('10.3.0.4', 'mssql', 'sqlquiet.corp.local', 1433, 'disable', TRUE, 20, NOW() - interval '2 hours', NOW(), NOW() - interval '5 minutes', 'auth_failed', 'admin') RETURNING id`).Scan(&okID); err != nil {
		t.Fatal(err)
	}

	rep, err := env.eng.ComputeAssetHealth(ctx, map[string]any{"mode": "live"})
	if err != nil {
		t.Fatal(err)
	}
	st := byAsset(rep.Assets)
	if st["10.3.0.2"].Status != "passive" || st["10.3.0.2"].Cluster == nil || st["10.3.0.2"].Cluster.ActiveAsset != "10.3.0.1" || st["10.3.0.1"].MemberState != "active" {
		t.Fatalf("küme üyeleri: %+v / %+v", st["10.3.0.1"], st["10.3.0.2"])
	}
	if st["10.3.0.3"].Status != "silent" || st["10.3.0.4"].Status != "ok" || !st["10.3.0.4"].QuietProven || st["10.3.0.4"].LoginHeartbeat == nil {
		t.Fatalf("küme dışı: %+v / %+v", st["10.3.0.3"], st["10.3.0.4"])
	}
	if len(rep.Clusters) != 1 || rep.Clusters[0].State != "ok" {
		t.Fatalf("küme sağlığı: %+v", rep.Clusters)
	}

	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	sil := env.alertsBy(t, "source-silence")
	if len(sil) != 1 || sil[0].Fingerprint != "silence|10.3.0.3" {
		t.Fatalf("yalnız küme dışı ve kanıtsız sessiz kaynak alarm vermeli: %+v", sil)
	}
	hb := env.alertsBy(t, "health-login-heartbeat")
	if len(hb) != 1 || hb[0].Fingerprint != "login_heartbeat|missing|"+strconv.FormatInt(missingID, 10) || hb[0].Status != "open" {
		t.Fatalf("kalp atışı alarmı: %+v", hb)
	}
	if fo := env.alertsBy(t, "source-cluster-failover"); len(fo) != 0 {
		t.Fatalf("ilk değerlendirmede yük devri olmamalı (debounce): %+v", fo)
	}
	before := env.outboxCount(t, "")
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	fo := env.alertsBy(t, "source-cluster-failover")
	if len(fo) != 1 || fo[0].Severity != "low" || fo[0].Evidence["from"] != "10.3.0.2" || fo[0].Evidence["to"] != "10.3.0.1" {
		t.Fatalf("yük devri olayı: %+v", fo)
	}
	if after := env.outboxCount(t, ""); after != before {
		t.Fatalf("yük devri bildirim göndermemeli (notify=false): %d → %d", before, after)
	}
	var active, prev string
	if err := env.pg.QueryRow(`SELECT active_asset, previous_asset FROM source_cluster_state WHERE cluster_id = $1`, cid).Scan(&active, &prev); err != nil || active != "10.3.0.1" || prev != "10.3.0.2" {
		t.Fatalf("yük devri izi: %s %s %v", active, prev, err)
	}
	// Third round: the failover is not repeated.
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if fo := env.alertsBy(t, "source-cluster-failover"); len(fo) != 1 {
		t.Fatalf("yük devri bir kez: %d", len(fo))
	}

	// Guardium agent_down suppression: a passive member and a server with a healthy heartbeat (by its alias) count as calm; a silent server with no proof does not.
	quiet := env.eng.agentDownQuietHosts(ctx)
	if !quiet["10.3.0.2"] || !quiet["10.3.0.4"] || !quiet["sqlquiet"] || quiet["10.3.0.3"] || quiet["10.3.0.1"] {
		t.Fatalf("agent_down sakin sunucuları: %v", quiet)
	}

	// The heartbeat record arrives -> the heartbeat alarm and (since the path is proven) the silence alarm resolve by themselves.
	if _, err := env.pg.Exec(`UPDATE heartbeat_targets SET last_seen_at = NOW(), heartbeat_seen = heartbeat_seen + 1 WHERE id = $1`, missingID); err != nil {
		t.Fatal(err)
	}
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"health-login-heartbeat", "source-silence"} {
		a := env.alertsBy(t, id)[0]
		if a.Status != "resolved" || a.Resolution != "auto" {
			t.Fatalf("%s kendiliğinden çözülmeli: %+v", id, a)
		}
	}
	// An unreachable target raises an alarm with a separate fingerprint (medium severity).
	if _, err := env.pg.Exec(`UPDATE heartbeat_targets SET consecutive_unreachable = 3, last_attempt_result = 'unreachable', last_error = 'dial tcp: i/o timeout' WHERE id = $1`, okID); err != nil {
		t.Fatal(err)
	}
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var unreach *Alert
	for _, a := range env.alertsBy(t, "health-login-heartbeat") {
		if a.Fingerprint == "login_heartbeat|unreachable|"+strconv.FormatInt(okID, 10) {
			a := a
			unreach = &a
		}
	}
	if unreach == nil || unreach.Severity != "medium" || unreach.Status != "open" {
		t.Fatalf("ulaşılamıyor alarmı: %+v", unreach)
	}
}
