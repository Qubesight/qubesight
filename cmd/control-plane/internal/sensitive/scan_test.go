// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sensitive

import (
	"fmt"
	"strings"
	"testing"
)

func defaultScanner(t *testing.T) *Scanner {
	t.Helper()
	rules := append(BuiltinRules(), BuiltinScanRules()...)
	s, errs := NewScanner(rules)
	if len(errs) != 0 {
		t.Fatalf("yerleşik kurallar derlenemedi: %v", errs)
	}
	return s
}

func col(name, typ string) ColumnMeta {
	return ColumnMeta{Name: name, Type: typ, Kind: KindOfType(typ)}
}

func TestBuiltinScanRulesAreValidAndUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range BuiltinScanRules() {
		if seen[r.ID] {
			t.Fatalf("yinelenen kural kimliği %s", r.ID)
		}
		seen[r.ID] = true
		if err := ValidateRule(r); err != nil {
			t.Errorf("%s: %v", r.ID, err)
		}
		if r.Weight < 1 || r.Weight > 100 || r.Name == "" || r.Label == "" || len(r.Regulations) == 0 {
			t.Errorf("%s: eksik alan %+v", r.ID, r)
		}
	}
	for _, r := range BuiltinRules() { // the old table rules must not collide
		if seen[r.ID] {
			t.Fatalf("tablo kuralı kimliği çakışıyor: %s", r.ID)
		}
		if !r.IsTableRule() {
			t.Fatalf("yerleşik tablo kuralı table/tokens olmalı: %s", r.ID)
		}
	}
	if len(seen) < 30 {
		t.Fatalf("beklenenden az varsayılan tarama kuralı: %d", len(seen))
	}
}

func TestKindOfType(t *testing.T) {
	cases := map[string]ColumnKind{
		"varchar(255)": ColText, "character varying": ColText, "nvarchar(max)": ColText, "text": ColText, "VARCHAR2": ColText, "CLOB": ColText, "longtext": ColText, "jsonb": ColText,
		"integer": ColNumber, "bigint": ColNumber, "numeric(10,2)": ColNumber, "NUMBER": ColNumber, "decimal(18,0)": ColNumber, "double precision": ColNumber, "float8": ColNumber, "int unsigned": ColNumber,
		"timestamp without time zone": ColDate, "datetime2": ColDate, "date": ColDate, "interval": ColDate,
		"bytea": ColBinary, "varbinary(max)": ColBinary, "BLOB": ColBinary, "image": ColBinary, "geometry": ColBinary,
		"binary_double": ColNumber, "BINARY_FLOAT": ColNumber, "xmltype": ColOther, "string": ColText, "long": ColOther, "uuid": ColOther, "boolean": ColOther, "point": ColOther, "bit": ColOther, "": ColOther,
	}
	for in, want := range cases {
		if got := KindOfType(in); got != want {
			t.Errorf("KindOfType(%q) = %s, beklenen %s", in, got, want)
		}
	}
}

func TestNameEvidenceVariants(t *testing.T) {
	s := defaultScanner(t)
	cases := map[string]string{ // column name -> expected rule ID (empty: no match)
		"card_number": "col_card", "CardNumber": "col_card", "cardnumber": "col_card", "KART_NO": "col_card", "pan": "col_card", "CVV2": "col_card", "panel": "",
		"tckn": "col_national_id", "TC_KIMLIK_NO": "col_national_id", "KimlikNo": "col_national_id", "ssn": "col_national_id",
		"iban": "col_bank_account", "HESAP_NO": "col_bank_account",
		"password": "col_credential", "user_password_hash": "col_credential", "SIFRE": "col_credential", "api_key": "col_credential",
		"customer_email": "col_email", "E_POSTA": "col_email", "EmailAddress": "col_email",
		"telefon": "col_phone", "GSM_NO": "col_phone", "phoneNumber": "col_phone",
		"adres": "col_address", "postcode": "col_address",
		"first_name": "col_person_name", "AD_SOYAD": "col_person_name", "surname": "col_person_name",
		"dogum_tarihi": "col_birth", "DateOfBirth": "col_birth",
		"diagnosis_code": "col_health", "KAN_GRUBU": "col_health",
		"salary": "col_finance", "MAAS": "col_finance",
		"order_total": "", "created_at": "", "product_name": "", "id": "",
	}
	for name, want := range cases {
		ev := s.NameEvidence(col(name, "varchar(100)"))
		got := ""
		for _, e := range ev {
			if e.RuleID == want {
				got = want
			}
		}
		if want == "" && len(ev) != 0 {
			t.Errorf("%s: eşleşme olmamalı, %+v", name, ev)
		}
		if want != "" && got != want {
			t.Errorf("%s: %s bekleniyordu, %+v", name, want, ev)
		}
	}
}

func repeatVals(vals []string, n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, vals[i%len(vals)])
	}
	return out
}

func TestEvaluateValueRules(t *testing.T) {
	s := defaultScanner(t)
	cards := repeatVals([]string{"4111 1111 1111 1111", "5500005555555559", "378282246310005", "4012888888881881"}, 100)

	// Name + content together: critical, a higher score than the name evidence
	r := s.Evaluate(col("CARD_NO", "varchar(32)"), cards)
	if r.Level != LevelCritical || len(r.Evidence) < 2 || r.Evidence[0].How == "" {
		t.Fatalf("kart kolonu: %+v", r)
	}
	var hasName, hasValue bool
	for _, e := range r.Evidence {
		hasName = hasName || e.How == "name"
		hasValue = hasValue || (e.How == "value" && e.RuleID == "val_card" && e.Matches == 100 && e.Sampled == 100 && e.Ratio == 100)
		if strings.Contains(e.Matched, "4111") || strings.Contains(e.Matched, "5500") {
			t.Fatalf("kanıt ham değer içermemeli (yalnızca şekil): %q", e.Matched)
		}
	}
	if !hasName || !hasValue {
		t.Fatalf("ad ve değer kanıtı beklenir: %+v", r.Evidence)
	}
	if shape := r.Evidence[0].Matched; r.Evidence[0].How == "value" && shape != "NNNN NNNN NNNN NNNN" && shape != "NNNNNNNNNNNNNNNN" && !strings.Contains(shape, "N") {
		t.Fatalf("şekil: %q", shape)
	}

	// A column with an innocent name whose content is cards: value evidence only
	r = s.Evaluate(col("notes", "text"), cards)
	if r.Level == LevelNone || len(r.Evidence) != 1 || r.Evidence[0].How != "value" || r.Evidence[0].Label != LabelPCI {
		t.Fatalf("masum adlı kart kolonu: %+v", r)
	}

	// Ratio threshold: below 20% is not reported, above is reported
	mixed := append(repeatVals([]string{"hello", "world", "foo", "bar"}, 90), repeatVals([]string{"4111111111111111"}, 10)...)
	if r = s.Evaluate(col("notes", "text"), mixed); r.Level != LevelNone {
		t.Fatalf("%%10 kart oranı eşiğin altında kalmalı: %+v", r)
	}
	mixed = append(repeatVals([]string{"hello", "world", "foo", "bar"}, 70), repeatVals([]string{"4111111111111111", "5500005555555559", "4012888888881881"}, 30)...)
	if r = s.Evaluate(col("notes", "text"), mixed); r.Level == LevelNone || r.Evidence[0].Ratio != 30 {
		t.Fatalf("%%30 kart oranı raporlanmalı: %+v", r)
	}

	// T.C. ID: also found in a numeric column; 11-digit numbers that do not pass the checksum are not found
	tc := repeatVals([]string{"10000000146", "12345678950", "11111111110"}, 30)
	if r = s.Evaluate(col("kimlik", "bigint"), tc); r.Level != LevelCritical && r.Level != LevelHigh {
		t.Fatalf("TCKN kolonu: %+v", r)
	}
	nums := []string{}
	for i := 0; i < 50; i++ {
		nums = append(nums, fmt.Sprintf("%d", 10000000000+int64(i)*7919))
	}
	for _, e := range s.Evaluate(col("order_ref", "bigint"), nums).Evidence {
		if e.RuleID == "val_tckn" && e.Ratio > 25 {
			t.Fatalf("rastgele 11 haneli sayılar T.C. kimlik sayılmamalı: %+v", e)
		}
	}

	// Name hint: the VKN rule is searched only in columns with a tax name
	vkn := []string{}
	for _, p := range []string{"123456789", "480123456", "106521398", "755000212", "999999999"} {
		for c := 0; c < 10; c++ {
			if VKN(p + string(rune('0'+c))) {
				vkn = append(vkn, p+string(rune('0'+c)))
			}
		}
	}
	vkn = repeatVals(vkn, 20)
	if r = s.Evaluate(col("amount", "bigint"), vkn); r.Level != LevelNone {
		t.Fatalf("adı vergi çağrıştırmayan kolonda VKN aranmamalı: %+v", r)
	}
	if r = s.Evaluate(col("vergi_no", "varchar(10)"), vkn); r.Level == LevelNone {
		t.Fatalf("vergi_no kolonunda VKN bulunmalı: %+v", r)
	}

	// E-mail, IBAN, list rules, secret rules
	emails := repeatVals([]string{"ali@example.com", "ayse.kaya@firma.com.tr", "x_y+z@sub.domain.org"}, 30)
	if r = s.Evaluate(col("contact", "varchar(100)"), emails); len(r.Evidence) == 0 || r.Evidence[0].RuleID != "val_email" {
		t.Fatalf("e-posta: %+v", r)
	}
	ibans := repeatVals([]string{"TR33 0006 1005 1978 6457 8413 26", "DE89370400440532013000", "GB82WEST12345698765432"}, 30)
	if r = s.Evaluate(col("acct", "varchar(40)"), ibans); r.Level == LevelNone || r.Evidence[0].RuleID != "val_iban" {
		t.Fatalf("IBAN: %+v", r)
	}
	blood := repeatVals([]string{"A Rh+", "0 Rh-", "AB+", "B-"}, 40)
	if r = s.Evaluate(col("grp", "varchar(10)"), blood); r.Level == LevelNone || r.Labels[0] != LabelPHI {
		t.Fatalf("kan grubu listesi: %+v", r)
	}
	names := repeatVals([]string{"Ali Yılmaz", "ayşe KAYA", "Mehmet Demir", "Zeynep Çelik", "John Smith", "lorem ipsum"}, 60)
	if r = s.Evaluate(col("kisi", "varchar(80)"), names); r.Level == LevelNone || r.Evidence[0].RuleID != "val_person_name" {
		t.Fatalf("kişi adı listesi (büyük/küçük harf ve Türkçe karakter duyarsız, sözcük eşleşmesi): %+v", r)
	}
	// Free text: even if "metin" (text) is a name it does not match unless all words are in the list (false positive regression)
	free := repeatVals([]string{"serbest metin", "metin analizi", "deniz kıyısı", "can sıkıcı"}, 40)
	for _, e := range s.Evaluate(col("notes", "text"), free).Evidence {
		if e.RuleID == "val_person_name" {
			t.Fatalf("serbest metin kişi adı sayılmamalı: %+v", e)
		}
	}
	secrets := repeatVals([]string{"postgres://app:S3cretPass@db.internal:5432/x", "https://h/x", "plain"}, 30)
	if r = s.Evaluate(col("cfg_value", "text"), secrets); r.Level == LevelNone || r.Labels[0] != LabelCRED {
		t.Fatalf("bağlantı adresindeki parola: %+v", r)
	}
	hashes := repeatVals([]string{"$2a$10$abcdefghijklmnopqrstuuABCDEFGHIJKLMNOPQRSTUVWXYZ0123456", "5f4dcc3b5aa765d61d8327deb882cf99"}, 20)
	if r = s.Evaluate(col("pass_hash", "varchar(100)"), hashes); r.Level == LevelNone {
		t.Fatalf("parola özeti: %+v", r)
	}

	// Date columns are sampled for the birth date distribution; a binary column only if its name suggests a photo; if values are empty only name evidence
	if !s.NeedsSampling(col("created_at", "timestamp")) || !s.NeedsSampling(col("photo", "bytea")) || s.NeedsSampling(col("payload", "bytea")) || !s.NeedsSampling(col("notes", "text")) {
		t.Fatal("NeedsSampling")
	}
	if r = s.Evaluate(col("password", "varchar(64)"), nil); r.Level == LevelNone || r.Evidence[0].How != "name" {
		t.Fatalf("örneksiz değerlendirme yalnızca ad kanıtı verir: %+v", r)
	}
	// Few samples: min_matches is capped by the sample count (a 2-row table)
	if r = s.Evaluate(col("notes", "text"), []string{"4111111111111111", "5500005555555559"}); r.Level == LevelNone {
		t.Fatalf("küçük tablo: %+v", r)
	}
}

func TestValidateRuleRejectsBadRules(t *testing.T) {
	bad := []Rule{
		{Target: TargetValue, Kind: KindRegex, Pattern: "([a-z"},
		{Target: TargetValue, Kind: KindRegex, Pattern: ""},
		{Target: TargetValue, Kind: KindList},
		{Target: TargetValue, Kind: KindTokens, Tokens: []string{"x"}},
		{Target: TargetValue, Kind: KindRegex, Pattern: "a", Validator: "nope"},
		{Target: TargetValue, Kind: KindRegex, Pattern: "a", MinRatio: 101},
		{Target: "bogus", Kind: KindTokens, Tokens: []string{"x"}},
		{Target: TargetColumn, Kind: KindRegex, Pattern: "x"},
		{Target: TargetColumn, Kind: KindTokens},
		{Target: TargetValue, Kind: KindRegex, Pattern: strings.Repeat("a", 700)},
	}
	for i, r := range bad {
		if err := ValidateRule(r); err == nil {
			t.Errorf("kural %d reddedilmeli: %+v", i, r)
		}
	}
	good := []Rule{
		{Target: TargetValue, Kind: KindRegex, Pattern: `^\d{3}$`},
		{Target: TargetValue, Kind: KindList, Values: []string{"a", "b"}},
		{Target: TargetColumn, Kind: KindTokens, Tokens: []string{"x"}},
		{Kind: KindTokens, Tokens: []string{"x"}}, // default target: table
	}
	for i, r := range good {
		if err := ValidateRule(r); err != nil {
			t.Errorf("kural %d kabul edilmeli: %v", i, err)
		}
	}
}

// RE2 runs in linear time even on malicious patterns (no catastrophic backtracking).
func TestUserRegexIsLinearTime(t *testing.T) {
	r := Rule{ID: "evil", Name: "evil", Label: LabelPII, Weight: 50, Target: TargetValue, Kind: KindRegex, Pattern: `^(a+)+$`}
	s, errs := NewScanner([]Rule{r})
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	val := strings.Repeat("a", 200) + "!"
	_ = s.Evaluate(ColumnMeta{Name: "x", Type: "text", Kind: ColText}, []string{val, val, val})
}

func TestClassifyTypedIgnoresScanRules(t *testing.T) {
	rules := append(BuiltinRules(), BuiltinScanRules()...)
	res := ClassifyTyped("customers", "TABLE", rules, nil)
	if res.Level == LevelNone {
		t.Fatalf("tablo adı hâlâ sınıflanmalı: %+v", res)
	}
	for _, e := range res.Basis {
		if strings.HasPrefix(e.RuleID, "col_") || strings.HasPrefix(e.RuleID, "val_") {
			t.Fatalf("tablo sınıflandırması kolon/değer kuralı kullanmamalı: %+v", e)
		}
	}
	// "card_number" as a table name is affected by the table rule (pci_card), not by the column rule
	if res := ClassifyTyped("password_reset_tokens", "TABLE", rules, nil); res.Level == LevelNone {
		t.Fatal("tablo kuralı çalışmalı")
	}
}

func TestShapeMasksValues(t *testing.T) {
	for in, want := range map[string]string{"4111 1111 1111 1111": "NNNN NNNN NNNN NNNN", "ali@x.com": "AAA@A.AAA", "TR33-0006": "AANN-NNNN", "": ""} {
		if got := Shape(in); got != want {
			t.Errorf("Shape(%q) = %q, beklenen %q", in, got, want)
		}
	}
	if got := Shape(strings.Repeat("1", 40)); len([]rune(got)) != 25 || !strings.HasSuffix(got, "…") {
		t.Fatalf("uzun değer kısaltılmalı: %q", got)
	}
}

func evidenceOf(res ColumnResult, ruleID string) *ColumnEvidence {
	for i := range res.Evidence {
		if res.Evidence[i].RuleID == ruleID {
			return &res.Evidence[i]
		}
	}
	return nil
}

// Array fields (MongoDB/Couchbase "array", PostgreSQL "_text" / "text[]") are evaluated by expanding them into their elements.
func TestArrayColumnsAreEvaluatedPerElement(t *testing.T) {
	s := defaultScanner(t)
	for _, typ := range []string{"array", "_text", "text[]", "_varchar", "character varying[]"} {
		if KindOfType(typ) != ColText || !IsArrayType(typ) {
			t.Fatalf("%s metin elemanlı dizi sayılmalı", typ)
		}
	}
	if KindOfType("_int4") != ColOther || KindOfType("integer[]") != ColOther || !IsArrayType("_int4") {
		t.Fatal("sayısal diziler değer kurallarına girmez")
	}
	// schemaless engine form: elements joined with commas
	res := s.Evaluate(col("contact_list", "array"), []string{"ali@example.com,ayse.kaya@firma.com.tr", "x_y@sub.domain.org", "veli@example.com,can@example.org"})
	if e := evidenceOf(res, "val_email"); e == nil || e.Sampled != 5 || e.Matches != 5 || e.Ratio != 100 {
		t.Fatalf("dizi elemanları tek tek değerlendirilmeli: %+v", res.Evidence)
	}
	// PostgreSQL form: {a,"b,c",NULL}
	res = s.Evaluate(col("mails", "_text"), []string{`{ali@example.com,"ayse@firma.com.tr",NULL}`, `{x@y.org}`, `{"a@b.co",c@d.io}`})
	if e := evidenceOf(res, "val_email"); e == nil || e.Matches != 5 || e.Sampled != 5 {
		t.Fatalf("PostgreSQL dizi gösterimi: %+v", res.Evidence)
	}
	if got := expandArray(`{"a,b","c\"d",e}`); len(got) != 3 || got[0] != "a,b" || got[1] != `c"d` || got[2] != "e" {
		t.Fatalf("tırnaklı eleman ayrıştırma: %q", got)
	}
	// in a column that is not an array a comma-containing value is not split
	res = s.Evaluate(col("addr", "text"), []string{"ali@example.com,ayse@firma.com.tr", "a@b.co,c@d.io", "x@y.org,z@w.com"})
	if evidenceOf(res, "val_email") != nil {
		t.Fatalf("dizi olmayan kolon bölünmemeli: %+v", res.Evidence)
	}
}

// The person name list is searched only in columns whose name suggests a person: ordinary values such as color/material collide with the surname list.
func TestPersonNameRuleRequiresAPersonLikeColumnName(t *testing.T) {
	s := defaultScanner(t)
	colours := []string{"White", "Green", "Brown", "Black", "White", "Green", "Brown", "White"}
	materials := []string{"Demir", "Çelik", "Demir", "Çelik", "Demir", "Demir"}
	for _, c := range []struct {
		name string
		vals []string
	}{{"colour", colours}, {"material", materials}, {"col1", colours}} {
		if e := evidenceOf(s.Evaluate(col(c.name, "text"), c.vals), "val_person_name"); e != nil {
			t.Errorf("%s: sıradan değerler kişi adı sayılmamalı: %+v", c.name, e)
		}
	}
	people := []string{"Ali Yılmaz", "Ayşe Kaya", "John Smith", "Mehmet Demir", "Zeynep Şahin", "Mary Brown"}
	for _, name := range []string{"customer_name", "full_name", "ad_soyad", "FirstName", "musteri", "owner"} {
		if e := evidenceOf(s.Evaluate(col(name, "text"), people), "val_person_name"); e == nil || e.Ratio != 100 {
			t.Errorf("%s: kişi adları bulunmalı: %+v", name, e)
		}
	}
}

// In a connection address finding the length/punctuation of the embedded password is not stored as shape.
func TestConnectionStringShapeHidesPasswordStructure(t *testing.T) {
	s := defaultScanner(t)
	vals := []string{"postgres://app:S3cr3t!x@db1:5432/main", "mysql://root:P@ss#w0rd$@10.0.0.5/crm", "mongodb://u:pw12345@h:27017/x"}
	res := s.Evaluate(col("settings", "text"), vals)
	e := evidenceOf(res, "val_conn_string")
	if e == nil {
		t.Fatalf("bağlantı adresi bulunmalı: %+v", res.Evidence)
	}
	if e.Matched != connStringShape {
		t.Fatalf("şekil sabit olmalı: %q", e.Matched)
	}
}

// Absolute lower bound: in small samples a single coincidental match is not value evidence (for constants in logs); rules with a strong structure can be excluded.
func TestAbsoluteMinMatchesFloorsTinySamples(t *testing.T) {
	s := defaultScanner(t)
	card := []string{"4111111111111111"}
	if e := evidenceOf(s.Evaluate(col("pan", "text"), card), "val_card"); e == nil {
		t.Fatal("varsayılan: tek değerlik örnekte eşleşme yeterlidir")
	}
	strict := defaultScanner(t).WithAbsoluteMinMatches(2, "val_email")
	if e := evidenceOf(strict.Evaluate(col("pan", "text"), card), "val_card"); e != nil {
		t.Fatalf("mutlak alt sınır 2: tek eşleşme yetmemeli: %+v", e)
	}
	if e := evidenceOf(strict.Evaluate(col("pan", "text"), []string{"4111111111111111", "5500005555555559"}), "val_card"); e == nil {
		t.Fatal("iki eşleşme yeterli olmalı")
	}
	if e := evidenceOf(strict.Evaluate(col("contact", "text"), []string{"ali@example.com"}), "val_email"); e == nil {
		t.Fatal("hariç tutulan (yapısı güçlü) kural tek değerle de bulunmalı")
	}
}
