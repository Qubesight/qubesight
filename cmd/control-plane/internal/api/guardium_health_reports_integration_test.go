// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"

	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// These tests need a real ClickHouse and PostgreSQL (testutil): the report responses are imitated instead of a Guardium device; the tables, queries, transitions,
// summary and alarm rules are verified end to end with real databases.

type fakeGuardium struct {
	mu          sync.Mutex
	unreachable bool
	units       string
	stap        map[string]string // address -> S-TAP Status Monitor response
	stapEvents  string
	gim         string
	gimModules  string
	calls       []string
	eventAt     string // the event timestamp stays fixed through the round (it is fixed in a real report too; identity de-duplication relies on this)
}

// fresh converts the near-"now" times in the fixed-date sample responses to the real now (otherwise the ping would be counted as stale).
func (f *fakeGuardium) fresh(data string) []byte {
	loc, err := time.LoadLocation("Europe/Istanbul")
	if err != nil {
		loc = time.UTC
	}
	ping := time.Now().In(loc).Add(-90 * time.Second).Format("2006-01-02 15:04:05")
	if f.eventAt == "" {
		f.eventAt = time.Now().In(loc).Add(-10 * time.Minute).Format("2006-01-02 15:04:05")
	}
	return []byte(strings.NewReplacer("2026-10-18 23:14:30", ping, "2026-10-18 23:19:29", ping, "2026-10-18 23:19:25", ping, "2026-10-18 23:10:00", f.eventAt).Replace(data))
}

func newFakeGuardium() *fakeGuardium {
	return &fakeGuardium{
		units: fixtureManagedUnits,
		stap:  map[string]string{"192.0.2.8": fixtureStapStatus},
		gim:   fixtureGIMStatus, gimModules: fixtureGIMModules,
	}
}

func (f *fakeGuardium) call(_ context.Context, address, _, _, _ string, body []byte) ([]byte, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unreachable {
		return nil, 0, context.DeadlineExceeded
	}
	var request struct {
		ReportName string `json:"reportName"`
	}
	_ = json.Unmarshal(body, &request)
	f.calls = append(f.calls, address+"|"+request.ReportName)
	none := []byte(`{"Message":"The Query did not retrieve any records"}`)
	switch request.ReportName {
	case "Managed Units":
		return f.fresh(f.units), http.StatusOK, nil
	case "S-TAP Status Monitor":
		if data, ok := f.stap[address]; ok {
			return f.fresh(data), http.StatusOK, nil
		}
		return f.fresh(fixtureStapPlaceholder), http.StatusOK, nil
	case "S-TAP Events":
		if f.stapEvents != "" && address == "192.0.2.8" {
			return f.fresh(f.stapEvents), http.StatusOK, nil
		}
	case "GIM Clients Status":
		return f.fresh(f.gim), http.StatusOK, nil
	case "GIM Installed Modules":
		return f.fresh(f.gimModules), http.StatusOK, nil
	}
	return none, http.StatusOK, nil
}

func healthIntegrationEnv(t *testing.T) (*GuardiumManager, *fakeGuardium) {
	t.Helper()
	gm, _ := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	token, err := encryptPassword("health-test-token")
	if err != nil {
		t.Fatal(err)
	}
	if err := gm.saveFullSettings(context.Background(), GuardiumFullSettings{CmIP: "192.0.2.7", Name: "central", Status: GuardiumStatusConnected, APITokenEnc: token}); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGuardium()
	gm.healthRESTCall = fake.call
	healthOverviewCache.clear()
	return gm, fake
}

func stateOf(t *testing.T, gm *GuardiumManager, kind, key string) healthStateView {
	t.Helper()
	states, err := gm.latestHealthStates(context.Background(), map[string]bool{"192.0.2.7": true})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range states {
		if v.Kind == kind && v.Key == key {
			return v
		}
	}
	t.Fatalf("%s %s için durum yok: %+v", kind, key, states)
	return healthStateView{}
}

func TestGuardiumHealthResourceRule(t *testing.T) {
	env := newAlertEnv(t, "guardium-resource")
	ctx := context.Background()
	gm := env.gm
	token, _ := encryptPassword("health-test-token")
	if err := gm.saveFullSettings(ctx, GuardiumFullSettings{CmIP: "192.0.2.7", Name: "central", Status: GuardiumStatusConnected, APITokenEnc: token}); err != nil {
		t.Fatal(err)
	}
	if err := gm.ensureHealthReportTables(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := gm.storeHealthState(ctx, []healthStateRow{{
		healthEntity: healthEntity{CMIP: "192.0.2.7", Kind: healthKindUnit, Key: "192.0.2.8", Name: "collector", Role: healthRoleCollector, State: healthStateUp, Reason: reasonOK, Attrs: map[string]any{"ip": "192.0.2.8", "host": "collector"}},
		TS:           now, Since: now, FirstSeen: now, LastUp: now, LastDown: time.Unix(0, 0),
	}}); err != nil {
		t.Fatal(err)
	}
	if err := gm.ensureGuardiumSNMPHistoryTable(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.ensureBufferUsageV2Tables(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.persistGuardiumSNMPSamples(ctx, []GuardiumSNMPSample{{CollectedAt: now, CMIP: "192.0.2.7", Host: "collector", IP: "192.0.2.8", UnitType: "Managed Collector", Status: "up",
		Metrics: map[string]float64{"cpu_used_percent": 3, "root_disk_used_percent": 97, "var_disk_used_percent": 40}}}); err != nil {
		t.Fatalf("SNMP örneği yazılamadı: %v", err)
	}
	fields, _ := json.Marshal(map[string]string{"Free Buffer Space": "3", "Analyzer Queue Length": "7"})
	if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_buffer_usage_samples_tz (report_time, ingested_at, report_at, cm_ip, collector_host, fields_json) VALUES (?, ?, ?, '192.0.2.7', 'collector', ?)`,
		now, now, now.Format("2006-01-02 15:04:05"), string(fields)); err != nil {
		t.Fatal(err)
	}
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	alerts := env.alertsBy(t, "guardium-resource")
	if len(alerts) != 2 {
		t.Fatalf("kök disk ve boş tampon için iki alarm beklenirdi: %+v", alerts)
	}
	severity := map[string]string{}
	for _, a := range alerts {
		severity[a.Fingerprint] = a.Severity
	}
	if severity[healthAlertFingerprint("resource", "192.0.2.7", "resource", "192.0.2.8|root_disk")] != "critical" || severity[healthAlertFingerprint("resource", "192.0.2.7", "resource", "192.0.2.8|free_buffer")] != "critical" {
		t.Fatalf("%%97 disk ve %%3 boş tampon kritik olmalı: %+v", severity)
	}
}
