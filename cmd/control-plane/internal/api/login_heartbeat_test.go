// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"

	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/dbscan"
)

func TestLoginHeartbeatMatches(t *testing.T) {
	now := time.Now().UTC()
	ts := []HeartbeatTarget{
		{ID: 1, Asset: "10.0.0.1", Engine: "postgresql", Host: "10.0.0.1", Port: 5432, IntervalMinutes: 20, State: "missing", LastAnsweredAt: &now},
		{ID: 2, Asset: "10.0.0.2", Engine: "mysql", Host: "10.0.0.2", Port: 3306, IntervalMinutes: 20, State: "unreachable", ConsecutiveUnreachable: 3, LastError: "dial tcp: i/o timeout"},
		{ID: 3, Asset: "10.0.0.3", Engine: "mssql", Host: "10.0.0.3", Port: 1433, State: "account"},
		{ID: 4, Asset: "10.0.0.4", State: "ok"},
		{ID: 5, Asset: "10.0.0.5", State: "pending"},
		{ID: 6, Asset: "10.0.0.6", State: "off"},
	}
	ms := loginHeartbeatMatches(ts, map[string][]string{"10.0.0.1": {"filebeat:pg01"}})
	if len(ms) != 3 {
		t.Fatalf("alarm sayısı %d: %+v", len(ms), ms)
	}
	if ms[0].Fingerprint != "login_heartbeat|missing|1" || !strings.Contains(ms[0].TitleEN, "Audit path broken: 10.0.0.1") || !strings.Contains(ms[0].SummaryEN, "Filebeat") || ms[0].Evidence["hop"] == "" {
		t.Fatalf("kayıt gelmedi alarmı: %+v", ms[0])
	}
	if ms[1].Fingerprint != "login_heartbeat|unreachable|2" || ms[1].Severity != "medium" || !strings.Contains(ms[1].SummaryEN, "3 heartbeat attempts") {
		t.Fatalf("ulaşılamıyor alarmı: %+v", ms[1])
	}
	if ms[2].Fingerprint != "login_heartbeat|account|3" || ms[2].Severity != "high" {
		t.Fatalf("hesap alarmı: %+v", ms[2])
	}
}

func TestApplyLoginHeartbeatsSuppression(t *testing.T) {
	now := time.Now().UTC()
	rep := &AssetHealthReport{Assets: []AssetHealth{
		{Asset: "quiet-ok", Status: "silent", AuditOffSuspect: true, LastEvent: tp(now.Add(-9 * time.Hour))},
		{Asset: "quiet-missing", Status: "silent", AuditOffSuspect: true, LastEvent: tp(now.Add(-9 * time.Hour))},
		{Asset: "p-hb", Status: "passive", MemberState: memberPassive, Cluster: &AssetCluster{ID: 1, Name: "A", State: "ok"}},
		{Asset: "p-guardium", Status: "passive", MemberState: memberPassive, Cluster: &AssetCluster{ID: 1, Name: "A", State: "ok"}},
		{Asset: "p-none", Status: "passive", MemberState: memberPassive, Cluster: &AssetCluster{ID: 1, Name: "A", State: "ok"}},
		{Asset: "c1", Status: "silent", MemberState: memberSilent, AuditOffSuspect: true, LastEvent: tp(now.Add(-8 * time.Hour)), Cluster: &AssetCluster{ID: 2, Name: "B", State: "silent"}},
		{Asset: "c2", Status: "silent", MemberState: memberSilent, AuditOffSuspect: true, LastEvent: tp(now.Add(-9 * time.Hour)), Cluster: &AssetCluster{ID: 2, Name: "B", State: "silent"}},
		{Asset: "d1", Status: "silent", MemberState: memberSilent, LastEvent: tp(now.Add(-8 * time.Hour)), Cluster: &AssetCluster{ID: 3, Name: "C", State: "silent"}},
		{Asset: "d2", Status: "silent", MemberState: memberSilent, LastEvent: tp(now.Add(-9 * time.Hour)), Cluster: &AssetCluster{ID: 3, Name: "C", State: "silent"}},
	}, Clusters: []ClusterHealth{
		{ID: 2, Name: "B", State: "silent", Members: []ClusterMemberHealth{{Asset: "c1", MemberState: memberSilent, LastEvent: tp(now.Add(-8 * time.Hour))}, {Asset: "c2", MemberState: memberSilent, LastEvent: tp(now.Add(-9 * time.Hour))}}},
		{ID: 3, Name: "C", State: "silent", Members: []ClusterMemberHealth{{Asset: "d1", MemberState: memberSilent, LastEvent: tp(now.Add(-8 * time.Hour))}, {Asset: "d2", MemberState: memberSilent, LastEvent: tp(now.Add(-9 * time.Hour))}}},
	}}
	ts := []HeartbeatTarget{
		{ID: 1, Asset: "quiet-ok", Host: "q1", State: "ok", LastSeenAt: tp(now)},
		{ID: 2, Asset: "quiet-missing", State: "missing"},
		{ID: 3, Asset: "p-hb", State: "ok"},
		{ID: 4, Asset: "p-guardium", Host: "sqlnode2.corp.local", State: "pending"},
		{ID: 5, Asset: "c1", State: "ok"}, {ID: 6, Asset: "c2", State: "ok"},
		{ID: 7, Asset: "d1", State: "ok"}, {ID: 8, Asset: "d2", State: "missing"},
		{ID: 9, Asset: "d2", State: "ok"}, // second target of the same asset: the worst state is visible
	}
	applyLoginHeartbeats(rep, ts, map[string]bool{"sqlnode2": true})
	m := byAsset(rep.Assets)
	if a := m["quiet-ok"]; a.Status != "ok" || !a.QuietProven || a.AuditOffSuspect || a.LoginHeartbeat == nil || a.LoginHeartbeat.State != "ok" {
		t.Fatalf("kalp atışı sağlıklı sessiz kaynak sakin olmalı: %+v", a)
	}
	if a := m["quiet-missing"]; a.Status != "silent" || a.QuietProven || a.LoginHeartbeat.State != "missing" {
		t.Fatalf("kalp atışı gelmeyen sessiz kaynak sessiz kalmalı: %+v", a)
	}
	if m["p-hb"].PassiveProof != "heartbeat" || m["p-guardium"].PassiveProof != "guardium" || m["p-none"].PassiveProof != "" {
		t.Fatalf("pasif kanıtı: %q %q %q", m["p-hb"].PassiveProof, m["p-guardium"].PassiveProof, m["p-none"].PassiveProof)
	}
	if c := rep.Clusters[0]; c.State != "ok" || !c.QuietProven || c.ActiveAsset != "c1" {
		t.Fatalf("her üyesi kanıtlı sessiz küme sakin olmalı: %+v", c)
	}
	if m["c1"].Status != "ok" || m["c1"].MemberState != memberActive || m["c2"].Status != "passive" || m["c2"].PassiveProof != "heartbeat" || m["c2"].AuditOffSuspect {
		t.Fatalf("sakin küme üyeleri: %+v %+v", m["c1"], m["c2"])
	}
	if c := rep.Clusters[1]; c.State != "silent" || c.QuietProven || m["d1"].Status != "silent" {
		t.Fatalf("bir üyesinin kalp atışı eksik küme sessiz kalmalı: %+v", c)
	}
	if m["d2"].LoginHeartbeat.State != "missing" {
		t.Fatalf("aynı varlığın en kötü hedef durumu görünmeli: %+v", m["d2"].LoginHeartbeat)
	}
	// Guardium host match (agent_down suppression uses it too).
	if !guardiumHostActive(map[string]bool{"sqlnode2": true}, []string{"SQLNODE2.corp.local"}) || guardiumHostActive(map[string]bool{"sqlnode2": true}, []string{"sqlnode3"}) {
		t.Fatal("guardiumHostActive")
	}
}

// fakeHB replaces heartbeatOpen: captures the parameters and the password.
type fakeHB struct {
	mu     sync.Mutex
	params []dbscan.Params
	result string // auth | success | unreachable
}

type hbFakeSession struct{ closed *bool }

func (hbFakeSession) Version(context.Context) (string, error)                { return "", nil }
func (hbFakeSession) Databases(context.Context) ([]string, error)            { return nil, nil }
func (hbFakeSession) Tables(context.Context, string) ([]dbscan.Table, error) { return nil, nil }
func (hbFakeSession) Sample(context.Context, string, dbscan.Table, []dbscan.Column, int) (dbscan.Sample, error) {
	return dbscan.Sample{}, nil
}
func (hbFakeSession) Schemaless() bool { return false }
func (s hbFakeSession) Close() error   { *s.closed = true; return nil }

func (f *fakeHB) open(closed *bool) func(context.Context, dbscan.Params) (dbscan.Session, error) {
	return func(_ context.Context, p dbscan.Params) (dbscan.Session, error) {
		f.mu.Lock()
		f.params = append(f.params, p)
		f.mu.Unlock()
		switch f.result {
		case "success":
			return hbFakeSession{closed: closed}, nil
		case "unreachable":
			return nil, &dbscan.Error{Kind: dbscan.KindNetwork, Msg: "dial tcp " + p.Host + ": connect: connection refused (password " + p.Password + ")"}
		}
		return nil, &dbscan.Error{Kind: dbscan.KindAuth, Msg: `pq: password authentication failed for user "qubesightheartbeat" password=` + p.Password}
	}
}

func insertHBTarget(t *testing.T, db *sql.DB, asset, host string) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(`INSERT INTO heartbeat_targets (asset, engine, host, port, service, tls, enabled, interval_minutes, enabled_at, created_by)
		VALUES ($1, 'postgresql', $2, 5432, 'postgres', 'disable', TRUE, 20, NOW() - interval '2 hours', 'admin') RETURNING id`, asset, host).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
