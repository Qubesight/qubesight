// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qubesight/control-plane/internal/capabilities"
)

// Disaster recovery is an Enterprise capability (disaster_recovery): while the capability is off the DR endpoints (readiness, topology, drills) return
// 501 capability_disabled on the server side (merely hiding the menu is not enough); backup (backup, Community) and self-audit (audit_logs) are not affected.
func TestDisasterRecoveryRoutesAreGatedByTheirOwnCapability(t *testing.T) {
	reg := capabilities.DefaultRegistry()
	if err := reg.SetEnabled(capabilities.CapDisasterRecovery, false); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	(&Assurance{}).RegisterRoutes(mux, reg)
	for _, p := range []string{"/api/v1/assurance/dr/readiness", "/api/v1/assurance/dr/topology", "/api/v1/assurance/dr/drills"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusNotImplemented {
			t.Errorf("%s: %d (beklenen 501)", p, rec.Code)
		}
	}
	// audit_logs and backup on: the gate is specific to the DR capability, the self-audit and backup endpoints must not be closed (it reaches the handler; it does not return 501).
	for _, p := range []string{"/api/v1/assurance/audit/public-key", "/api/v1/assurance/backup/overview", "/api/v1/assurance/backup/config"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code == http.StatusNotImplemented {
			t.Fatalf("%s DR yeteneğine bağlı olmamalı: %d", p, rec.Code)
		}
	}
}

// The scope of automatic drills is written in Turkish; the English is produced from the detail in the record: also in old records (in a ClickHouse record, if the file name is not in
// the detail it is read from the scope). A manually entered exercise is not touched.
func TestAutoDrillScopeIsBilingualForOldRecords(t *testing.T) {
	detail := func(s string) map[string]any {
		var m map[string]any
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	pgScope := "PostgreSQL üst verisi — qubesight-pg-20261101.qsb (71 tablo, 1.242 satır) geçici şemaya geri yüklendi, doğrulandı ve silindi"
	pg := autoDrillScope(Drill{Source: "auto", Result: "pass", Scope: pgScope,
		Detail: detail(`{"schema":"qs_drill","rows":1242,"tables":71,"file":"qubesight-pg-20261101.qsb","problems":[]}`)})
	if pg == nil || pg.TR != pgScope || pg.EN != "PostgreSQL metadata — qubesight-pg-20261101.qsb (71 tables, 1,242 rows) restored to a temporary schema, verified and dropped" {
		t.Fatalf("PostgreSQL provası: %+v", pg)
	}
	if got := drillScopePG("qubesight-pg-20261101.qsb", 71, 1242, true).TR; got != pgScope {
		t.Fatalf("Türkçe metin değişmemeli: %q", got)
	}
	chScope := "ClickHouse log verisi — ch-20261101 (2 tablo, 10 satır) geçici veritabanına tam geri yüklendi, sayıldı ve silindi"
	ch := autoDrillScope(Drill{Source: "auto", Result: "pass", Scope: chScope,
		Detail: detail(`{"kind":"clickhouse_full","activity_included":true,"summary":{"rows":10,"per_table":{"a":{},"b":{}}}}`)})
	if ch == nil || ch.EN != "ClickHouse log data — ch-20261101 (2 tables, 10 rows) fully restored to a temporary database, counted and dropped" {
		t.Fatalf("ClickHouse provası: %+v", ch)
	}
	if m := autoDrillScope(Drill{Source: "manual", Scope: "DR sunucusuna geri dönüş", Detail: map[string]any{}}); m != nil {
		t.Fatalf("elle girilen tatbikat: %+v", m)
	}
}
