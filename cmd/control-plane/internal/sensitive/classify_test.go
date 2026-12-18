// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sensitive

import (
	"reflect"
	"testing"
)

func TestTokenize(t *testing.T) {
	cases := map[string][]string{
		"customer_cards":          {"customer", "cards"},
		"CreditCardNumber":        {"credit", "card", "number"},
		"HR.EmployeeSalary":       {"hr", "employee", "salary"},
		"MÜŞTERİ_Bilgileri":       {"musteri", "bilgileri"},
		"tbl_PAN2024":             {"tbl", "pan", "2024"},
		"dbo.sp_helpdb":           {"dbo", "sp", "helpdb"},
		"PATIENTRecords":          {"patient", "records"},
		"[Orders].[Order Detail]": {"orders", "order", "detail"},
	}
	for in, want := range cases {
		if got := Tokenize(in); !reflect.DeepEqual(got, want) {
			t.Errorf("Tokenize(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestClassifyHighValue(t *testing.T) {
	rules := BuiltinRules()
	cases := []struct {
		obj   string
		level string
		label string
	}{
		{"payments.credit_card", LevelCritical, LabelPCI},
		{"CustomerCardData", LevelCritical, LabelPCI},
		{"hasta_kayitlari", LevelCritical, LabelPHI},
		{"employee_salary", LevelHigh, LabelFIN},
		{"user_passwords", LevelCritical, LabelCRED},
		{"musteri", LevelHigh, LabelPII},
		{"tc_kimlik_no", LevelCritical, LabelPII},
		{"customer_email", LevelHigh, LabelPII},
		{"users", LevelMedium, LabelCRED},
	}
	for _, c := range cases {
		r := Classify(c.obj, rules, nil)
		if r.Level != c.level {
			t.Errorf("%s: seviye %s (skor %d), beklenen %s; kanıt=%+v", c.obj, r.Level, r.Score, c.level, r.Basis)
		}
		found := false
		for _, l := range r.Labels {
			if l == c.label {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: etiket %v içinde %s yok", c.obj, r.Labels, c.label)
		}
		if len(r.Basis) == 0 {
			t.Errorf("%s: kanıt yok", c.obj)
		}
	}
}

func TestClassifyNoFalsePositives(t *testing.T) {
	rules := BuiltinRules()
	// With substring matching this would be a false positive: pan->panel/company, tel->hotel/intel, tc->etc, card->discard.
	for _, obj := range []string{"MusteriTestDB.sys.identity_columns", "MusteriTestDB.sys.all_columns", "user_users", "all_users", "DBA_USERS", "v$session", "dbms_transaction",
		"IS_MEMBER", "client_min_messages", "user_name", "USER_ID", "SESSION_STARTED", "nls_session_parameters", "DBMS_SESSION.SET_IDENTIFIER", "g_CDED698C6EA63C7F21DFE5ECB67F964C",
		"panel_settings", "company_budget", "hotel_rooms", "intel_metrics", "discard_queue", "etc_config", "telemetry_xevents", "sales", "testTable", "feriye", "product_catalog", "audit_events", "SERVERPROPERTY", "guardium_flood_test"} {
		r := Classify(obj, rules, nil)
		if r.Level != LevelNone {
			t.Errorf("%s hassas sayıldı (%s): %+v", obj, r.Level, r.Basis)
		}
	}
}

func TestSystemObjectsExcluded(t *testing.T) {
	for _, obj := range []string{"sys.databases", "information_schema.columns", "pg_catalog.pg_user", "#temp_cards", "master.dbo.sysobjects", "sp_server_info", "mysql.user", ""} {
		r := Classify(obj, BuiltinRules(), nil)
		if !r.System || r.Level != LevelNone {
			t.Errorf("%q sistem nesnesi olarak işaretlenmeli: %+v", obj, r)
		}
	}
}

func TestOverrideWinsAndIsAttributed(t *testing.T) {
	r := Classify("sales", BuiltinRules(), &Override{Level: LevelCritical, Labels: []string{LabelFIN}, By: "ayse", Note: "veri sahibi tanımı"})
	if r.Level != LevelCritical || len(r.Basis) != 1 || r.Basis[0].Source != "manual" || r.Basis[0].Matched != "ayse" {
		t.Fatalf("elle etiket: %+v", r)
	}
	// Even a system object is classified if it is labeled manually (deliberately).
	r2 := Classify("sys.secrets", BuiltinRules(), &Override{Level: LevelHigh, By: "x"})
	if r2.Level != LevelHigh {
		t.Fatalf("elle etiket sistem nesnesinde yok sayıldı: %+v", r2)
	}
}

func TestMultiLabelRaisesScore(t *testing.T) {
	single := Classify("customer", BuiltinRules(), nil)
	multi := Classify("customer_card", BuiltinRules(), nil)
	if multi.Score <= single.Score {
		t.Fatalf("çoklu etiket skoru yükseltmeli: %d vs %d", multi.Score, single.Score)
	}
	if len(multi.Regulations) == 0 {
		t.Fatal("düzenleme listesi boş")
	}
}

func TestSplitObjects(t *testing.T) {
	got := SplitObjects("DATABASEPROPERTYEX, DB_NAME,  cards ,")
	if !reflect.DeepEqual(got, []string{"DATABASEPROPERTYEX", "DB_NAME", "cards"}) {
		t.Fatalf("%v", got)
	}
}

func TestQualifiedNamesUseOnlyTableName(t *testing.T) {
	// Even if the database name contains "Musteri", the table "Orders" is not sensitive; if the table is "Musteri" it is sensitive.
	if r := Classify("MusteriTestDB.dbo.Orders", BuiltinRules(), nil); r.Level != LevelNone {
		t.Fatalf("veritabanı adı tabloyu hassas yapmamalı: %+v", r)
	}
	if r := Classify("MusteriTestDB.dbo.Musteri", BuiltinRules(), nil); r.Level != LevelHigh {
		t.Fatalf("tablo adı hassas olmalı: %+v", r)
	}
	if got := SplitQualified(`[db].[dbo]."Müşteri Bilgi"`); len(got) != 3 || got[2] != "Müşteri Bilgi" {
		t.Fatalf("SplitQualified: %v", got)
	}
}

func TestObjectTypeFiltersNonDataObjects(t *testing.T) {
	rules := BuiltinRules()
	if r := ClassifyTyped("customer_payments", "PROCEDURE", rules, nil); r.Level != LevelNone || !r.System {
		t.Fatalf("prosedür hassas veri deposu değil: %+v", r)
	}
	for _, typ := range []string{"TABLE", "view", "COLLECTION", ""} {
		if r := ClassifyTyped("customer_payments", typ, rules, nil); r.Level == LevelNone {
			t.Fatalf("%s türü sınıflanmalı: %+v", typ, r)
		}
	}
	if r := ClassifyTyped("USER_ROLES", "USER", rules, nil); r.Level != LevelNone {
		t.Fatalf("USER türü sınıflanmamalı: %+v", r)
	}
}

// Classify is the ClassifyTyped shortcut in tests for an object of unknown type.
func Classify(object string, rules []Rule, override *Override) Result {
	return ClassifyTyped(object, "", rules, override)
}
