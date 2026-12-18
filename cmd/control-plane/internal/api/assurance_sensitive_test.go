// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/qubesight/control-plane/internal/sensitive"
	"github.com/qubesight/control-plane/internal/testutil"
)

func sensitiveEnv(t *testing.T) (*SensitiveService, *GuardiumManager, clickhouse.Conn, *sql.DB) {
	t.Helper()
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	return NewSensitiveService(gm), gm, conn, pg
}

func seedSensitiveEvents(t *testing.T, gm *GuardiumManager, conn clickhouse.Conn) {
	t.Helper()
	base := testEvent{db: "crm", serverType: "MSSQL", serverIP: "10.0.0.1"}
	mk := func(ts, user, verb, objects string, n int) testEvent {
		e := base
		e.ts, e.user, e.verb, e.objects, e.eventCount = ts, user, verb, objects, n
		e.sql = verb + " ... " + objects
		return e
	}
	insertEvents(t, conn, []testEvent{
		mk("2026-10-01 10:00:00", "ali", "DELETE", "customers", 3),
		mk("2026-10-01 10:10:00", "ali", "SELECT", "customers, payments", 10),
		mk("2026-10-02 09:00:00", "veli", "INSERT", "payments", 4),
		mk("2026-10-02 09:30:00", "veli", "UPDATE", "salary", 2),
		mk("2026-10-03 22:00:00", "ayse", "SELECT", "hasta_kayit", 7),
		mk("2026-10-03 22:05:00", "ayse", "SELECT", "user_passwords", 1),
		mk("2026-10-03 22:10:00", "ayse", "SELECT", "orders", 20),
		mk("2026-10-03 22:15:00", "ayse", "SELECT", "sys.objects", 5),
		mk("2026-10-03 22:20:00", "ayse", "SELECT", "user_name", 5),
		mk("2026-10-04 08:00:00", "admin", "GRANT", "payments", 1),
	})
	if err := gm.dashRefresh(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func catalogMap(t *testing.T, s *SensitiveService) map[string]CatalogEntry {
	t.Helper()
	list, _, err := s.List(context.Background(), CatalogFilter{Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]CatalogEntry{}
	for _, e := range list {
		m[e.Object] = e
	}
	return m
}

func chRank(t *testing.T, conn clickhouse.Conn, obj string) uint8 {
	t.Helper()
	var r uint8
	if err := conn.QueryRow(context.Background(), `SELECT coalesce(max(rank), 255) FROM qs_sensitive_objects FINAL WHERE obj = ?`, obj).Scan(&r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestReclassifyBuildsCatalogWithEvidence(t *testing.T) {
	svc, gm, conn, _ := sensitiveEnv(t)
	ctx := context.Background()
	seedSensitiveEvents(t, gm, conn)
	res, err := svc.Reclassify(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Inventory != 8 || res.Classified != 5 {
		t.Fatalf("tur sonucu: %+v", res)
	}
	m := catalogMap(t, svc)
	for obj, want := range map[string]string{"customers": sensitive.LevelHigh, "payments": sensitive.LevelHigh, "salary": sensitive.LevelHigh, "hasta_kayit": sensitive.LevelCritical, "user_passwords": sensitive.LevelCritical} {
		e, ok := m[obj]
		if !ok || e.Level != want {
			t.Errorf("%s: %+v (beklenen %s)", obj, e, want)
			continue
		}
		if e.Source != "auto" || len(e.Basis) == 0 || len(e.Labels) == 0 || len(e.Regulations) == 0 || e.Basis[0].Matched == "" {
			t.Errorf("%s: kanıt eksik: %+v", obj, e)
		}
	}
	for _, obj := range []string{"orders", "sys.objects", "user_name"} {
		if _, ok := m[obj]; ok {
			t.Errorf("%s hassas sayılmamalı", obj)
		}
	}
	// Usage statistics come from the inventory.
	if m["customers"].Events != 13 || m["customers"].FirstSeen == nil || m["customers"].LastSeen == nil {
		t.Errorf("istatistik: %+v", m["customers"])
	}
	// ClickHouse mirror: the sensitivity rank for the alarm rules.
	if chRank(t, conn, "hasta_kayit") != 4 || chRank(t, conn, "customers") != 3 || chRank(t, conn, "orders") != 0 {
		t.Fatalf("CH yansıması hatalı: %d %d %d", chRank(t, conn, "hasta_kayit"), chRank(t, conn, "customers"), chRank(t, conn, "orders"))
	}
}

func TestManualLabelsOverrideAndSurviveReclassify(t *testing.T) {
	svc, gm, conn, _ := sensitiveEnv(t)
	ctx := context.Background()
	seedSensitiveEvents(t, gm, conn)
	_, _ = svc.Reclassify(ctx)

	// Raise manually (orders -> critical) and reject (customers -> none).
	if err := svc.SetManual(ctx, "crm", "orders", sensitive.LevelCritical, []string{"FIN"}, "veri sahibi tanımı", "ayse.yilmaz"); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetManual(ctx, "crm", "customers", sensitive.LevelNone, nil, "test verisi", "ayse.yilmaz"); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetManual(ctx, "crm", "x", "ultra", nil, "", "a"); err == nil {
		t.Fatal("geçersiz seviye kabul edildi")
	}
	res, _ := svc.Reclassify(ctx)
	if res.Manual != 2 {
		t.Fatalf("elle etiket sayısı: %+v", res)
	}
	m := catalogMap(t, svc)
	if o := m["orders"]; o.Level != sensitive.LevelCritical || o.Source != "manual" || o.SetBy != "ayse.yilmaz" || o.Basis[0].Source != "manual" || o.Events != 20 {
		t.Fatalf("elle yükseltme: %+v", o)
	}
	if c := m["customers"]; c.Level != sensitive.LevelNone || c.Source != "manual" {
		t.Fatalf("elle reddetme: %+v", c)
	}
	if chRank(t, conn, "orders") != 4 || chRank(t, conn, "customers") != 0 {
		t.Fatalf("CH: orders=%d customers=%d", chRank(t, conn, "orders"), chRank(t, conn, "customers"))
	}
	// When the manual label is removed it returns to automatic classification.
	if err := svc.ClearManual(ctx, "crm", "customers"); err != nil {
		t.Fatal(err)
	}
	if err := svc.ClearManual(ctx, "crm", "orders"); err != nil {
		t.Fatal(err)
	}
	m = catalogMap(t, svc)
	if m["customers"].Level != sensitive.LevelHigh || m["customers"].Source != "auto" {
		t.Fatalf("customers otomatiğe dönmeli: %+v", m["customers"])
	}
	if _, ok := m["orders"]; ok {
		t.Fatal("orders yeniden otomatik olarak hassas olmamalı")
	}
	if chRank(t, conn, "orders") != 0 || chRank(t, conn, "customers") != 3 {
		t.Fatalf("CH temizliği: orders=%d customers=%d", chRank(t, conn, "orders"), chRank(t, conn, "customers"))
	}
}

func TestCustomAndDisabledRulesChangeClassification(t *testing.T) {
	svc, gm, conn, _ := sensitiveEnv(t)
	ctx := context.Background()
	seedSensitiveEvents(t, gm, conn)
	_, _ = svc.Reclassify(ctx)
	// Custom rule: "orders" -> FIN, weight 80 -> high
	if _, err := svc.SaveRule(ctx, sensitive.Rule{Name: "Sipariş verisi", Label: sensitive.LabelFIN, Weight: 80, Tokens: []string{"Orders"}, Regulations: []string{"SOX"}}, true, "admin"); err != nil {
		t.Fatal(err)
	}
	// A rule with no prefix and regulation given: nil slices are written as [] not JSON null (for restore from backup).
	var nulls int
	if err := gm.getDB().QueryRow(`SELECT count(*) FROM sensitivity_rules WHERE tokens = 'null'::jsonb OR prefixes = 'null'::jsonb OR regulations = 'null'::jsonb`).Scan(&nulls); err != nil || nulls != 0 {
		t.Fatalf("sensitivity_rules içinde JSON null var: %d %v", nulls, err)
	}
	if err := gm.getDB().QueryRow(`SELECT count(*) FROM sensitive_catalog WHERE labels = 'null'::jsonb OR regulations = 'null'::jsonb OR basis = 'null'::jsonb`).Scan(&nulls); err != nil || nulls != 0 {
		t.Fatalf("sensitive_catalog içinde JSON null var: %d %v", nulls, err)
	}
	if _, err := svc.SaveRule(ctx, sensitive.Rule{Name: "kötü", Label: "ZZZ", Weight: 50, Tokens: []string{"a"}}, true, "admin"); err == nil {
		t.Fatal("geçersiz etiket kabul edildi")
	}
	if _, err := svc.SaveRule(ctx, sensitive.Rule{Name: "boş", Label: sensitive.LabelPII, Weight: 50}, true, "admin"); err == nil {
		t.Fatal("sözcüksüz kural kabul edildi")
	}
	_, _ = svc.Reclassify(ctx)
	m := catalogMap(t, svc)
	if o := m["orders"]; o.Level != sensitive.LevelHigh || o.Basis[0].Rule != "Sipariş verisi" || o.Basis[0].Matched != "orders" {
		t.Fatalf("özel kural: %+v", o)
	}
	// Turn off the built-in rule: customers is no longer sensitive (pii_person).
	if err := svc.SetBuiltinRuleEnabled(ctx, "pii_person", false); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetBuiltinRuleEnabled(ctx, "yok", false); err == nil {
		t.Fatal("olmayan yerleşik kural kabul edildi")
	}
	res, _ := svc.Reclassify(ctx)
	m = catalogMap(t, svc)
	if _, ok := m["customers"]; ok || res.Removed < 1 {
		t.Fatalf("kapatılan kural sonucu: removed=%d customers=%+v", res.Removed, m["customers"])
	}
	infos, _ := svc.RuleList(ctx)
	var disabled, custom int
	for _, r := range infos {
		if r.ID == "pii_person" && !r.Enabled {
			disabled++
		}
		if !r.BuiltIn {
			custom++
		}
	}
	if disabled != 1 || custom != 1 {
		t.Fatalf("kural listesi: disabled=%d custom=%d", disabled, custom)
	}
	// Delete the custom rule: orders comes back.
	var customID string
	for _, r := range infos {
		if !r.BuiltIn {
			customID = r.ID
		}
	}
	if err := svc.DeleteRule(ctx, customID); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteRule(ctx, "pii_person"); err == nil {
		t.Fatal("yerleşik kural silinebildi")
	}
	_, _ = svc.Reclassify(ctx)
	if _, ok := catalogMap(t, svc)["orders"]; ok {
		t.Fatal("silinen özel kural hâlâ etkili")
	}
}

func TestObjectTypeFromGuardiumMirrorExcludesNonTables(t *testing.T) {
	svc, gm, conn, _ := sensitiveEnv(t)
	ctx := context.Background()
	seedSensitiveEvents(t, gm, conn)
	if err := conn.Exec(ctx, `CREATE TABLE ga_gdm_object (OBJECT_ID String, OBJECT_SCHEMA String, OBJECT_NAME String, OBJECT_TYPE String) ENGINE = MergeTree ORDER BY OBJECT_ID`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `INSERT INTO ga_gdm_object VALUES ('1','dbo','payments','PROCEDURE'), ('2','dbo','customers','TABLE'), ('3','dbo','customers','PROCEDURE'), ('4','dbo','salary','USER')`); err != nil {
		t.Fatal(err)
	}
	_, _ = svc.Reclassify(ctx)
	m := catalogMap(t, svc)
	if _, ok := m["payments"]; ok {
		t.Fatal("prosedür olan payments hassas veri deposu sayılmamalı")
	}
	if _, ok := m["salary"]; ok {
		t.Fatal("USER türü salary sayılmamalı")
	}
	if e, ok := m["customers"]; !ok || e.ObjectType != "TABLE" {
		t.Fatalf("hem tablo hem prosedür olan ad tablo sayılmalı: %+v", e)
	}
	if m["hasta_kayit"].ObjectType != "" {
		t.Fatalf("türü bilinmeyen nesne yine de sınıflanmalı: %+v", m["hasta_kayit"])
	}
}

func TestOverviewAndAccessMatrix(t *testing.T) {
	svc, gm, conn, _ := sensitiveEnv(t)
	ctx := context.Background()
	seedSensitiveEvents(t, gm, conn)
	_, _ = svc.Reclassify(ctx)
	ov, err := svc.Overview(ctx, 30, "medium")
	if err != nil {
		t.Fatal(err)
	}
	if ov.Total != 5 || ov.ByLevel[sensitive.LevelCritical] != 2 || ov.ByLevel[sensitive.LevelHigh] != 3 || ov.Monitored30d != 5 || ov.Silent30d != 0 {
		t.Fatalf("özet: %+v", ov)
	}
	if ov.ByLabel[sensitive.LabelPII] < 1 || ov.ByLabel[sensitive.LabelPHI] != 1 || ov.ByLabel[sensitive.LabelCRED] != 1 || ov.DataHorizon == nil {
		t.Fatalf("etiketler/ufuk: %+v", ov)
	}
	users := map[string]UserAccess{}
	for _, u := range ov.TopUsers {
		users[u.User] = u
	}
	if users["ali"].Ops["DELETE"] != 3 || users["ali"].Ops["SELECT"] != 20 || users["veli"].Ops["INSERT"] != 4 || users["veli"].Ops["UPDATE"] != 2 || users["admin"].Ops["DCL"] != 1 {
		t.Fatalf("kullanıcı erişimi: %+v", users)
	}
	var sawDelete bool
	for _, e := range ov.RecentCritical {
		if e.User == "ali" && e.Object == "customers" && e.Op == "DELETE" && e.Events == 3 {
			sawDelete = true
		}
		if e.Op == "SELECT" {
			t.Fatalf("yazma hareketleri listesinde SELECT olmamalı: %+v", e)
		}
	}
	if !sawDelete {
		t.Fatalf("customers DELETE hareketi görünmüyor: %+v", ov.RecentCritical)
	}
	objs := map[string]ObjectAccess{}
	for _, o := range ov.TopObjects {
		objs[o.Object] = o
	}
	if objs["payments"].Users != 3 || objs["payments"].Ops["DCL"] != 1 {
		t.Fatalf("nesne erişimi: %+v", objs["payments"])
	}
	// A narrower window: only the last day(s).
	narrow, _ := svc.Overview(ctx, 1, "medium")
	if narrow.Monitored30d >= ov.Monitored30d || narrow.Silent30d == 0 {
		t.Fatalf("dar pencerede bazı hassas nesneler hareketsiz görünmeli: %+v", narrow)
	}
	mx, err := svc.ObjectAccessMatrix(ctx, "crm", "payments", 0)
	if err != nil || len(mx) != 3 {
		t.Fatalf("matris: %v %+v", err, mx)
	}
	joined := ""
	for _, e := range mx {
		joined += e.User + ":" + e.Op + ","
	}
	for _, want := range []string{"ali:SELECT", "veli:INSERT", "admin:DCL"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("%s eksik: %s", want, joined)
		}
	}
}
