// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sensitive

import (
	"fmt"
	"math/rand"
	"testing"
	"time"
)

func extraScanner(t *testing.T) *Scanner {
	t.Helper()
	s, errs := NewScanner(BuiltinScanRules())
	if len(errs) > 0 {
		t.Fatalf("kurallar derlenemedi: %v", errs)
	}
	return s
}

func meta(name, typ string) ColumnMeta {
	return ColumnMeta{Name: name, Type: typ, Kind: KindOfType(typ)}
}

func hasRule(r ColumnResult, id string) bool {
	for _, e := range r.Evidence {
		if e.RuleID == id {
			return true
		}
	}
	return false
}

func TestExactNameEntries(t *testing.T) {
	s := extraScanner(t)
	for _, c := range []struct {
		name string
		want bool
	}{{"ad", true}, {"AD", true}, {"first", true}, {"maiden", true}, {"urun_adi", false}, {"first_seen", false}, {"last_update", false}, {"kullanici", true}, {"kullanici_sayisi", false}} {
		got := false
		for _, e := range s.NameEvidence(meta(c.name, "varchar")) {
			if e.Label == LabelPII {
				got = true
			}
		}
		if got != c.want {
			t.Errorf("%s: PII ad kanıtı %v, beklenen %v", c.name, got, c.want)
		}
	}
}

func TestForeignKeyIDIsNotPersonalData(t *testing.T) {
	s := extraScanner(t)
	if ev := s.NameEvidence(meta("address_id", "integer")); len(ev) != 0 {
		t.Fatalf("address_id (sayısal yabancı anahtar) kişisel veri sayılmamalı: %+v", ev)
	}
	if ev := s.NameEvidence(meta("address_id", "varchar")); len(ev) == 0 {
		t.Fatal("metin türündeki address_id ad kuralından muaf değildir")
	}
	if !s.hasNameRule(meta("national_id", "bigint"), "col_national_id") {
		t.Fatal("national_id: eşleşen sözcük 'id'yi içerir, kural kalmalı")
	}
	if !s.hasNameRule(meta("patient_id", "integer"), "col_health") {
		t.Fatal("patient_id: sağlık kuralı sayısal anahtarda da kalır")
	}
}

func TestConstantTestValueIsNotEvidence(t *testing.T) {
	s := extraScanner(t)
	same := make([]string, 50)
	for i := range same {
		same[i] = "4111111111111111"
	}
	if r := s.Evaluate(meta("test_kart", "text"), same); hasRule(r, "val_card") {
		t.Fatalf("tek bir test kartının tekrarı kart kanıtı sayılmamalı: %+v", r.Evidence)
	}
	varied := []string{"4111111111111111", "5500005555555559", "4012888888881881"}
	var vals []string
	for i := 0; i < 30; i++ {
		vals = append(vals, varied[i%3])
	}
	if r := s.Evaluate(meta("krt", "text"), vals); !hasRule(r, "val_card") {
		t.Fatalf("farklı kart numaraları kanıttır: %+v", r.Evidence)
	}
	secret := make([]string, 20)
	for i := range secret {
		secret[i] = "postgres://app:S3cretPass@db.internal:5432/x"
	}
	if r := s.Evaluate(meta("cfg", "text"), secret); r.Level == LevelNone {
		t.Fatal("tekrarlanan gizli bilgi yine de gizlidir")
	}
}

func TestFreeTextEvidence(t *testing.T) {
	s := extraScanner(t)
	notes := []string{
		"Hasta göğüs ağrısı ile başvurdu. Hasta yakını T.C. 10000000146 ile iletişime geçildi.",
		"Kontrol muayenesi, tansiyon 150/95, tedavi düzenlendi ve hasta bilgilendirildi.",
		"Sonuçlar için 0532 123 45 67 numaralı telefondan arandı, randevu verildi.",
		"Hasta yakını T.C. 12345678950 aradı, rapor bilgisi istendi ve verildi.",
		"Ateş ve boğaz ağrısı, antibiyotik başlandı, üç gün sonra kontrol önerildi.",
	}
	r := s.Evaluate(meta("epikriz", "text"), notes)
	if !hasRule(r, "val_tckn") {
		t.Fatalf("metin içindeki T.C. kimlik bulunmalı: %+v", r.Evidence)
	}
	for _, e := range r.Evidence {
		if e.How == "value" && e.Matched != "" && e.Matched[0] != 'm' {
			t.Fatalf("metin içi kanıt ham değer değil şekil taşımalı: %q", e.Matched)
		}
	}
	plain := []string{"Kargo gecikti, müşteri bilgilendirildi ve özür dilendi.", "Paket hasarlı geldi, değişim süreci başlatıldı hemen.",
		"Fatura yeniden gönderildi, müşteri onay verdi teşekkürler.", "Sipariş 12345678901 numarasıyla kayda alındı bugün."}
	if r := s.Evaluate(meta("aciklama", "text"), plain); r.Level != LevelNone {
		t.Fatalf("hassas veri içermeyen metin bulgu vermemeli: %+v", r.Evidence)
	}
}

func dates(from, to int, n int, withTime bool) []string {
	rnd := rand.New(rand.NewSource(int64(from*31 + to)))
	a := time.Date(from, 1, 1, 0, 0, 0, 0, time.UTC)
	days := int(time.Date(to, 12, 31, 0, 0, 0, 0, time.UTC).Sub(a).Hours() / 24)
	out := make([]string, n)
	for i := range out {
		d := a.AddDate(0, 0, rnd.Intn(days))
		if withTime {
			out[i] = d.Add(time.Duration(rnd.Intn(86000)+60) * time.Second).Format("2006-01-02 15:04:05")
		} else {
			out[i] = d.Format("2006-01-02")
		}
	}
	return out
}

func TestBirthDateDistribution(t *testing.T) {
	s := extraScanner(t)
	if r := s.Evaluate(meta("dgm_trh", "date"), dates(1940, 2005, 100, false)); !hasRule(r, birthRuleID) || r.Labels[0] != LabelPII {
		t.Fatalf("şifreli adlı doğum tarihi bulunmalı: %+v", r)
	}
	for _, c := range []struct {
		name string
		vals []string
	}{
		{"kayit_tarihi", dates(2024, 2026, 100, false)}, // concentrated in recent years
		{"ise_giris", dates(2005, 2025, 100, false)},    // low median age
		{"islem_zamani", dates(1950, 2000, 100, true)},  // timestamp with a time of day
		{"az", dates(1950, 2000, 5, false)},             // very few samples
	} {
		if r := s.Evaluate(meta(c.name, "date"), c.vals); hasRule(r, birthRuleID) {
			t.Errorf("%s doğum tarihi sayılmamalı: %+v", c.name, r.Evidence)
		}
	}
	withPlaceholders := append(dates(1945, 2005, 80, false), "1900-01-01", "1900-01-01", "1900-01-01", "1900-01-01", "1900-01-01",
		"1900-01-01", "1900-01-01", "1900-01-01", "1900-01-01", "1900-01-01", "1900-01-01", "1900-01-01", "1900-01-01", "1900-01-01", "1900-01-01", "1900-01-01", "1900-01-01", "1900-01-01", "1900-01-01", "1900-01-01")
	if r := s.Evaluate(meta("dt1", "date"), withPlaceholders); !hasRule(r, birthRuleID) {
		t.Fatalf("1900-01-01 yer tutucuları doğum tarihi kanıtını bozmamalı: %+v", r.Evidence)
	}
	future := append(dates(1950, 2000, 30, false), time.Now().AddDate(1, 0, 0).Format("2006-01-02"))
	if r := s.Evaluate(meta("vade", "date"), future); hasRule(r, birthRuleID) {
		t.Fatal("gelecek tarih içeren kolon doğum tarihi sayılmamalı")
	}
}

func TestPhotoAndATC(t *testing.T) {
	s := extraScanner(t)
	png := []string{`\x89504e470d0a1a0a0000`, `\x89504e470d0a1a0affff`, `\xffd8ffe000104a464946`}
	if r := s.Evaluate(meta("picture", "bytea"), png); !hasRule(r, "val_image") {
		t.Fatalf("fotoğraf kolonu resim imzasıyla doğrulanmalı: %+v", r.Evidence)
	}
	if r := s.Evaluate(meta("payload", "bytea"), png); r.Level != LevelNone {
		t.Fatalf("adı fotoğraf olmayan ikili kolon bulgu vermemeli: %+v", r.Evidence)
	}
	atc := []string{"N02BE01", "A10BA02", "C09AA05", "J01CA04", "R03AC02"}
	var vals []string
	for i := 0; i < 20; i++ {
		vals = append(vals, atc[i%len(atc)])
	}
	if r := s.Evaluate(meta(fmt.Sprintf("kod%d", 7), "text"), vals); !hasRule(r, "val_atc") || r.Labels[0] != LabelPHI {
		t.Fatalf("ATC kodu sağlık verisi: %+v", r)
	}
}

func TestClinicalCodeValidators(t *testing.T) {
	for _, v := range []string{"444814009", "314529007", "160968000", "224299000", "38341003", "195662009", "10509002"} {
		if !SNOMED(v) {
			t.Errorf("gerçek SNOMED CT kimliği geçmeli: %s", v)
		}
	}
	for _, v := range []string{"444814008", "123456789", "100000", "0444814009", "12345678901234567890"} {
		if SNOMED(v) {
			t.Errorf("geçersiz SNOMED kabul edildi: %s", v)
		}
	}
	for _, v := range []string{"8302-2", "2345-7", "29463-7", "718-7", "4548-4"} {
		if !LOINC(v) {
			t.Errorf("gerçek LOINC kodu geçmeli: %s", v)
		}
	}
	for _, v := range []string{"8302-3", "2345", "123456-7", "ab-1", "-1"} {
		if LOINC(v) {
			t.Errorf("geçersiz LOINC kabul edildi: %s", v)
		}
	}
	// Very few random 9-digit numbers pass the SNOMED checksum (the rule wants a 60% ratio)
	pass := 0
	for i := 100000000; i < 100100000; i++ {
		if SNOMED(fmt.Sprint(i)) {
			pass++
		}
	}
	if pass > 1000 {
		t.Fatalf("rastgele sayıların SNOMED geçme oranı çok yüksek: %d/100000", pass)
	}
}
