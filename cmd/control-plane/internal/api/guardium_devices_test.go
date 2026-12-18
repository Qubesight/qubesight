// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLinkArchiveEnvsKeepsEveryEnvironmentVisible(t *testing.T) {
	mk := func(id, name, cm string) GuardiumRestoreEnvFull {
		return GuardiumRestoreEnvFull{GuardiumRestoreEnv: GuardiumRestoreEnv{EnvID: id, Name: name, LinkedCM: cm}}
	}
	envs := []GuardiumRestoreEnvFull{
		mk("e-free", "serbest", ""),
		mk("e-linked", "bağlı", "10.0.0.1"),
		mk("e-orphan", "silinmiş CM'e bağlı", "10.0.0.9"),
		mk("e-second", "aynı CM'e ikinci", " 10.0.0.1 "),
	}
	byCM, unlinked := linkArchiveEnvs(envs, []string{"10.0.0.1", "10.0.0.2"})
	if got := byCM["10.0.0.1"].EnvID; got != "e-linked" {
		t.Fatalf("CM'e bağlanan ortam e-linked olmalı, %q geldi", got)
	}
	if len(byCM) != 1 {
		t.Fatalf("yalnızca bir CM bağlantısı beklenirdi: %v", byCM)
	}
	want := map[string]bool{"e-free": true, "e-orphan": true, "e-second": true}
	if len(unlinked) != len(want) {
		t.Fatalf("bağlantısız ortam sayısı %d, beklenen %d: %+v", len(unlinked), len(want), unlinked)
	}
	for _, u := range unlinked {
		if !want[u.EnvID] {
			t.Fatalf("beklenmeyen bağlantısız ortam %q", u.EnvID)
		}
	}
	if total := len(byCM) + len(unlinked); total != len(envs) {
		t.Fatalf("toplam %d ortam görünmeli, %d görünüyor", len(envs), total)
	}
}

// Integration map (/api/v1/guardium/devices): an S-TAP Guardium no longer reports (deleted) drops out of the list when it falls behind the collector's newest record;
// if the collector cannot be reached at all its S-TAPs age together and stay visible. The databases the S-TAP monitors come from the health round.
func TestDevicesDropsDeletedSTAPsAndCarriesEngines(t *testing.T) {
	gm, _ := healthIntegrationEnv(t)
	ctx := context.Background()
	gm.collectGuardiumHealthReports(ctx, true) // example: 192.0.2.128 (mongodb + pgsql), couchbase UC
	// In production the table is created with init.sql (pipeline/clickhouse/init.sql).
	if err := gm.Repo.Conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS guardium_stap_health (timestamp DateTime, cm_ip String DEFAULT '', stap_host String,
		collector_host String, status String, version String, os_type String, ktap_status String, raw_json String)
		ENGINE = MergeTree() PARTITION BY toYYYYMM(timestamp) ORDER BY (timestamp, stap_host)`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	ins := func(stap, collector, status string, at time.Time) {
		t.Helper()
		if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_stap_health (timestamp, cm_ip, stap_host, collector_host, status, version, os_type, ktap_status, raw_json)
			VALUES (?, '192.0.2.7', ?, ?, ?, 'Unknown', 'Unknown', 'Unknown', '{}')`, at, stap, collector, status); err != nil {
			t.Fatal(err)
		}
	}
	ins("192.0.2.128", "collector5.corp.example", "Active", now)
	ins("couchbase:3:dbowner.corp.example:0:UC1", "collector5.corp.example", "Inactive", now.Add(-20*time.Minute)) // deleted
	ins("db-a", "kopuk-kolektor", "Active", now.Add(-2*time.Hour))                                                 // the collector cannot be reached
	ins("db-b", "kopuk-kolektor", "Inactive", now.Add(-2*time.Hour-5*time.Minute))
	rec := httptest.NewRecorder()
	gm.DevicesHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/guardium/devices", nil))
	var body DevicesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.CMs) != 1 {
		t.Fatalf("yanıt: %d %s", rec.Code, rec.Body.String())
	}
	staps := map[string]DevicesSTAP{}
	cm := body.CMs[0]
	for _, c := range cm.Collectors {
		for _, s := range c.STAPs {
			staps[s.Host] = s
		}
	}
	for _, s := range cm.UnassignedSTAPs {
		staps[s.Host] = s
	}
	if _, ok := staps["couchbase:3:dbowner.corp.example:0:UC1"]; ok {
		t.Fatalf("Guardium'un artık bildirmediği S-TAP listede: %+v", staps)
	}
	if _, ok := staps["db-a"]; !ok {
		t.Fatalf("ulaşılamayan kolektörün S-TAP'ı görünmeli: %+v", staps)
	}
	if _, ok := staps["db-b"]; !ok {
		t.Fatalf("ulaşılamayan kolektörün S-TAP'ları birlikte eskir, görünür kalmalı: %+v", staps)
	}
	s := staps["192.0.2.128"]
	types := map[string]bool{}
	for _, e := range s.Engines {
		types[e.DBType] = e.Active
	}
	if len(s.Engines) != 2 || !types["mongodb"] || !types["pgsql"] {
		t.Fatalf("192.0.2.128 veritabanları: %+v", s.Engines)
	}
	if s.State != guardiumStateUp || staps["db-b"].State != guardiumStateDown {
		t.Fatalf("S-TAP state codes: %q / %q", s.State, staps["db-b"].State)
	}
	for _, e := range s.Engines {
		if e.State != guardiumStateUp {
			t.Fatalf("active engine state code: %+v", e)
		}
	}
	for _, c := range cm.Collectors {
		if c.State == "" {
			t.Fatalf("collector without a state code: %+v", c)
		}
	}
}
