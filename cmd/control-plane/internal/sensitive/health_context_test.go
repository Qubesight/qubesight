// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sensitive

import "testing"

func evalAll(s *Scanner, cols map[string]string, samples map[string][]string) ([]ColumnMeta, map[string]ColumnResult) {
	var metas []ColumnMeta
	res := map[string]ColumnResult{}
	for n, typ := range cols {
		m := meta(n, typ)
		metas = append(metas, m)
		if r := s.Evaluate(m, samples[n]); r.Level != LevelNone {
			res[n] = r
		}
	}
	return metas, res
}

func TestHealthContextHIPAA(t *testing.T) {
	s := extraScanner(t)
	cols := map[string]string{"patient": "text", "diagnosis_desc": "text", "start": "timestamp", "last_update": "timestamp", "total_cost": "numeric", "city": "text",
		"state": "text", "code": "bigint", "system": "text", "units": "text", "device_udi": "text", "member_id": "text", "visit_count": "integer"}
	metas, res := evalAll(s, cols, nil)
	res = HealthContext("encounters", metas, res, Result{})
	for _, want := range []string{"start", "total_cost", "city", "code", "device_udi", "member_id"} {
		if r, ok := res[want]; !ok || !hasEvidenceLabel(r, LabelPHI) {
			t.Errorf("%s sağlık kaydında PHI olmalı: %+v", want, res[want])
		}
	}
	for _, not := range []string{"last_update", "state", "system", "units"} {
		if r, ok := res[not]; ok {
			t.Errorf("%s bağlamla PHI sayılmamalı: %+v", not, r.Evidence)
		}
	}
	// A table not tied to a person (insurance company statistics): context is not applied
	cols2 := map[string]string{"covered_medications": "bigint", "member_months": "bigint", "city": "text", "start": "date"}
	metas2, res2 := evalAll(s, cols2, nil)
	res2 = HealthContext("payers", metas2, res2, Result{})
	if _, ok := res2["city"]; ok {
		t.Fatalf("kişiye bağlı olmayan tablo sağlık kaydı sayılmamalı: %+v", res2)
	}
	if _, ok := res2["start"]; ok {
		t.Fatalf("kişiye bağlı olmayan tablo sağlık kaydı sayılmamalı: %+v", res2)
	}
	// Product table: date and amount are not sensitive
	cols3 := map[string]string{"sku": "text", "price": "numeric", "created": "date"}
	metas3, res3 := evalAll(s, cols3, nil)
	if res3 = HealthContext("products", metas3, res3, Result{}); len(res3) != 0 {
		t.Fatalf("ürün tablosunda bağlam kanıtı olmamalı: %+v", res3)
	}
	// Hasta ana tablosunun kimlik kolonu (H8)
	cols4 := map[string]string{"id": "text", "first": "text", "birthdate": "date"}
	metas4, res4 := evalAll(s, cols4, nil)
	if res4 = HealthContext("patients", metas4, res4, Result{Labels: []string{LabelPHI}}); !hasRule(res4["id"], "ctx_hipaa_mrn") {
		t.Fatalf("hasta tablosunun id kolonu hasta kayıt numarasıdır: %+v", res4["id"])
	}
}

func TestOrganizationContextGDPR(t *testing.T) {
	s := extraScanner(t)
	cols := map[string]string{"name": "text", "address": "text", "phone": "text", "zip": "text"}
	_, res := evalAll(s, cols, nil)
	if len(res) == 0 {
		t.Fatal("ön koşul: adres/telefon ad kanıtı olmalı")
	}
	if out := OrganizationContext("organizations", res); len(out) != 0 {
		t.Fatalf("kurum tablosunun iletişim bilgisi kişisel veri değil: %+v", out)
	}
	cols2 := map[string]string{"first_name": "text", "phone": "text"}
	_, res2 := evalAll(s, cols2, nil)
	if out := OrganizationContext("suppliers", res2); len(out["phone"].Evidence) == 0 {
		t.Fatal("tabloda kişi adı varsa (yetkili kişi) telefon kalmalı")
	}
	_, res3 := evalAll(s, map[string]string{"phone": "text"}, nil)
	if out := OrganizationContext("customers", res3); len(out["phone"].Evidence) == 0 {
		t.Fatal("kişi tablosunda telefon kalmalı")
	}
}

func TestHealthContextPropagatesPersonKeyAcrossDatabase(t *testing.T) {
	s := extraScanner(t)
	mk := func(name string, cols map[string]string) *TableContext {
		metas, res := evalAll(s, cols, nil)
		return &TableContext{Name: name, Metas: metas, Results: res}
	}
	patients := mk("patients", map[string]string{"subject_id": "bigint", "gender": "text", "dod": "date"})
	lab := mk("labevents", map[string]string{"subject_id": "bigint", "hadm_id": "bigint", "itemid": "bigint", "value": "text", "valueuom": "text", "charttime": "text", "storetime": "text"})
	inputs := mk("inputevents", map[string]string{"subject_id": "bigint", "amount": "text", "rate": "text", "starttime": "text", "orderid": "bigint",
		"value_as_number": "numeric", "unique_device_id": "text", "unit_concept_id": "bigint", "drug_concept_id": "bigint"})
	dict := mk("d_icd_diagnoses", map[string]string{"icd_code": "text", "long_title": "text"})
	ApplyHealthContext([]*TableContext{patients, lab, inputs, dict})
	for _, c := range []struct {
		t   *TableContext
		col string
	}{{patients, "subject_id"}, {lab, "subject_id"}, {lab, "itemid"}, {lab, "value"}, {lab, "charttime"}, {inputs, "amount"}, {inputs, "rate"}, {inputs, "starttime"}, {inputs, "value_as_number"}, {inputs, "unique_device_id"}, {inputs, "drug_concept_id"}} {
		if !hasEvidenceLabel(c.t.Results[c.col], LabelPHI) {
			t.Errorf("%s.%s sağlık kaydı alanı (PHI) olmalı", c.t.Name, c.col)
		}
	}
	for _, c := range []struct {
		t   *TableContext
		col string
	}{{lab, "hadm_id"}, {lab, "valueuom"}, {lab, "storetime"}, {inputs, "orderid"}, {inputs, "unit_concept_id"}} {
		if _, ok := c.t.Results[c.col]; ok {
			t.Errorf("%s.%s teknik alan: PHI sayılmamalı", c.t.Name, c.col)
		}
	}
	for c, r := range dict.Results {
		if hasEvidenceLabel(r, LabelPHI) {
			t.Errorf("kişiye bağlı olmayan kod sözlüğü PHI değildir: %s %+v", c, r.Evidence)
		}
	}
}

func TestPersonContextCity(t *testing.T) {
	s := extraScanner(t)
	metas, res := evalAll(s, map[string]string{"first_name": "text", "email": "text", "city": "text", "country": "text"}, nil)
	if res = PersonContext("customer", metas, res); !hasRule(res["city"], "ctx_person_city") {
		t.Fatalf("kişi tablosunda şehir konum verisidir: %+v", res["city"])
	}
	if _, ok := res["country"]; ok {
		t.Fatal("ülke tek başına konum kanıtı sayılmaz")
	}
	metas2, res2 := evalAll(s, map[string]string{"city": "text", "country_id": "integer"}, nil)
	if res2 = PersonContext("city", metas2, res2); len(res2) != 0 {
		t.Fatalf("şehir sözlüğü kişisel veri değil: %+v", res2)
	}
	metas3, res3 := evalAll(s, map[string]string{"icd_version": "bigint", "icd_code": "text"}, nil)
	if res3 = PersonContext("diagnoses_icd", metas3, res3); len(res3["icd_version"].Evidence) != 0 {
		t.Fatalf("sürüm kolonu sağlık verisi değil: %+v", res3["icd_version"])
	}
}
