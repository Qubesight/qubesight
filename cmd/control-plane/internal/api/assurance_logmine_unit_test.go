// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/sensitive"
)

func logTestScanners(t *testing.T) (full, strict *sensitive.Scanner) {
	t.Helper()
	full, strict, bad := logScanners(sensitive.AllBuiltinRules())
	if len(bad) != 0 {
		t.Fatalf("yerleşik kurallar derlenmeli: %v", bad)
	}
	return full, strict
}

func mineObj(db, obj, engine string, stmts ...string) *objAcc {
	o := &objAcc{db: db, obj: obj, engine: engine, asset: "10.0.0.1", seen: map[uint64]bool{}}
	o.add(stmts, 1000)
	return o
}

func findingsBy(fs []logFinding, column string) []logFinding {
	var out []logFinding
	for _, f := range fs {
		if strings.EqualFold(f.Column, column) {
			out = append(out, f)
		}
	}
	return out
}

func hasRule(fs []logFinding, column, rule string) *logFinding {
	for i := range fs {
		if strings.EqualFold(fs[i].Column, column) && fs[i].RuleID == rule {
			return &fs[i]
		}
	}
	return nil
}

func TestAnalyzeObjectAttributesColumnsAndValuesToTheRightTable(t *testing.T) {
	full, strict := logTestScanners(t)
	stmts := []string{
		`SELECT ref, national_no FROM public.zz_registry WHERE national_no = '10000000146'`,
		`SELECT ref FROM public.zz_registry WHERE national_no IN ('12345678950', '11111111110')`,
		`UPDATE public.zz_registry SET contact = 'ali@example.com' WHERE ref = 7`,
		`INSERT INTO public.zz_registry (ref, national_no, contact) VALUES (9, '10000000146', 'ayse.kaya@firma.com.tr')`,
		// Join: a qualified column is bound to the record table by alias; the other table's column is not bound.
		`SELECT r.card_no, o.total FROM public.zz_registry r JOIN public.orders_x o ON o.rid = r.ref WHERE o.total > 10 AND r.national_no = '12345678950'`,
	}
	reg := analyzeObject(full, strict, mineObj("crm", "public.zz_registry", "POSTGRESQL", stmts...))
	if f := hasRule(reg, "national_no", "val_tckn"); f == nil || f.How != "value" || f.Matches != 3 || f.Sampled != 3 || f.Ratio != 100 || f.Matched != "NNNNNNNNNNN" {
		t.Fatalf("national_no için T.C. kimlik değer kanıtı beklenir: %+v", reg)
	}
	if f := hasRule(reg, "contact", "val_email"); f == nil || f.Matches != 2 || f.Sampled != 2 {
		t.Fatalf("contact için e-posta değer kanıtı beklenir: %+v", reg)
	}
	// r.card_no qualified with an alias belongs to the record table (name evidence); o.total belongs to orders.
	if f := hasRule(reg, "card_no", "col_card"); f == nil || f.How != "name" || f.Matches != 1 || f.Sampled != len(stmts) {
		t.Fatalf("r.card_no kayıt tablosuna bağlanmalı (ad kanıtı, 1/%d): %+v", len(stmts), reg)
	}
	if len(findingsBy(reg, "total")) != 0 {
		t.Fatalf("o.total başka tabloya aittir: %+v", findingsBy(reg, "total"))
	}
	// No sensitive column must come out for the other object (orders_x) from the same statements.
	ord := analyzeObject(full, strict, mineObj("crm", "public.orders_x", "POSTGRESQL", stmts[4]))
	if len(ord) != 0 {
		t.Fatalf("orders_x hassas görünmemeli: %+v", ord)
	}
	// Raw values are not found in any finding field.
	raw, _ := json.Marshal(reg)
	for _, secret := range []string{"10000000146", "12345678950", "11111111110", "ali@example.com", "ayse.kaya"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("bulgu ham değer içeriyor (%s): %s", secret, raw)
		}
	}
}

func TestAnalyzeObjectNeedsTwoMatchesForWeakStructuresButNotForStrongOnes(t *testing.T) {
	full, strict := logTestScanners(t)
	// A single 11-digit value can pass the T.C. identity algorithm by chance: a single value is not a finding.
	one := analyzeObject(full, strict, mineObj("d", "public.t1", "POSTGRESQL", `SELECT * FROM public.t1 WHERE ref_no = '10000000146'`))
	if hasRule(one, "ref_no", "val_tckn") != nil {
		t.Fatalf("tek T.C. kimlik değeri bulgu olmamalı: %+v", one)
	}
	// Two different values are enough.
	two := analyzeObject(full, strict, mineObj("d", "public.t1", "POSTGRESQL",
		`SELECT * FROM public.t1 WHERE ref_no = '10000000146'`, `SELECT * FROM public.t1 WHERE ref_no = '12345678950'`))
	if f := hasRule(two, "ref_no", "val_tckn"); f == nil || f.Matches != 2 {
		t.Fatalf("iki T.C. kimlik değeri bulgu olmalı: %+v", two)
	}
	// A rule whose structure is strong on its own (e-mail) gives a finding with a single value too.
	mail := analyzeObject(full, strict, mineObj("d", "public.t2", "POSTGRESQL", `SELECT * FROM public.t2 WHERE who = 'ali@example.com'`))
	if hasRule(mail, "who", "val_email") == nil {
		t.Fatalf("tek e-posta değeri bulgu olmalı: %+v", mail)
	}
	// Ordinary values produce nothing.
	plain := analyzeObject(full, strict, mineObj("d", "public.products", "POSTGRESQL",
		`SELECT label, qty FROM public.products WHERE qty > 3`, `SELECT label FROM public.products WHERE label = 'kalem'`, `UPDATE public.products SET qty = 4 WHERE label = 'defter'`))
	if len(plain) != 0 {
		t.Fatalf("sıradan tablo bulgu üretmemeli: %+v", plain)
	}
}

func TestAnalyzeObjectUnqualifiedColumnsOnlyInSingleTableStatements(t *testing.T) {
	full, strict := logTestScanners(t)
	// In a join an unqualified column cannot be known to belong to which table: not bound.
	multi := analyzeObject(full, strict, mineObj("d", "public.zz_a", "POSTGRESQL",
		`SELECT card_no FROM public.zz_a a JOIN public.zz_b b ON a.id = b.aid`))
	if len(multi) != 0 {
		t.Fatalf("niteliksiz kolon çok tablolu ifadede bağlanmamalı: %+v", multi)
	}
	single := analyzeObject(full, strict, mineObj("d", "public.zz_a", "POSTGRESQL", `SELECT card_no FROM public.zz_a WHERE id = 1`))
	if hasRule(single, "card_no", "col_card") == nil {
		t.Fatalf("tek tablolu ifadede niteliksiz kolon bağlanmalı: %+v", single)
	}
	// SQL with no table found (a procedure call) is not bound to a column.
	call := analyzeObject(full, strict, mineObj("d", "dbo.sp_card_lookup", "SQLSERVER", `EXEC dbo.sp_card_lookup @n = 5`))
	if len(call) != 0 {
		t.Fatalf("yordam çağrısı kolon üretmemeli: %+v", call)
	}
}

func TestAnalyzeObjectFreeLiteralsOnlyWithChecksumRules(t *testing.T) {
	full, strict := logTestScanners(t)
	// INSERT without a column list: values cannot be bound to a column; only the rules with checksum algorithms (card, T.C., IBAN) are evaluated.
	got := analyzeObject(full, strict, mineObj("d", "public.zz_pay", "POSTGRESQL",
		`INSERT INTO public.zz_pay VALUES (1, 'ali@example.com', '4111111111111111')`,
		`INSERT INTO public.zz_pay VALUES (2, 'x@example.org', '5500005555555559')`,
		`INSERT INTO public.zz_pay VALUES (3, 'y@example.net', '378282246310005')`))
	f := hasRule(got, "*", "val_card")
	if f == nil || f.Matches != 3 || f.Sampled != 6 || f.How != "value" {
		t.Fatalf("kolona bağlanamayan kart değerleri '*' olarak bulgu vermeli: %+v", got)
	}
	if hasRule(got, "*", "val_email") != nil {
		t.Fatalf("kolona bağlanamayan e-posta (ad ipucu yok) bulgu olmamalı: %+v", got)
	}
	// An unbound constant in a multi-table statement is not attributed to an object.
	multi := analyzeObject(full, strict, mineObj("d", "public.zz_pay", "POSTGRESQL",
		`SELECT * FROM public.zz_pay p JOIN public.zz_other o ON o.id = p.id WHERE p.x = 1 AND o.y > '4111111111111111'`,
		`SELECT * FROM public.zz_pay p JOIN public.zz_other o ON o.id = p.id WHERE p.x = 2 AND o.y > '5500005555555559'`,
		`SELECT * FROM public.zz_pay p JOIN public.zz_other o ON o.id = p.id WHERE p.x = 3 AND o.y > '378282246310005'`))
	if hasRule(multi, "*", "val_card") != nil {
		t.Fatalf("çok tablolu ifadedeki serbest sabit atfedilmemeli: %+v", multi)
	}
}

func TestAnalyzeObjectJSONCommandsAttributeFieldsToTheTarget(t *testing.T) {
	full, strict := logTestScanners(t)
	got := analyzeObject(full, strict, mineObj("crm", "crm.zz_docs", "MONGODB",
		`insert crm.zz_docs { "national_no": "10000000146", "contact": "ali@example.com", "note": "x" }`,
		`insert crm.zz_docs { "national_no": "12345678950", "contact": "ayse.kaya@firma.com.tr" }`,
		`find crm.zz_docs { "national_no": "11111111110" }`))
	if f := hasRule(got, "national_no", "val_tckn"); f == nil || f.Matches != 3 {
		t.Fatalf("mongo alanı için T.C. kimlik kanıtı beklenir: %+v", got)
	}
	if hasRule(got, "contact", "val_email") == nil {
		t.Fatalf("mongo alanı için e-posta kanıtı beklenir: %+v", got)
	}
	if len(findingsBy(got, "note")) != 0 {
		t.Fatalf("sıradan alan bulgu olmamalı: %+v", got)
	}
}

func TestBuildSlicesCoversTheWindowNewestFirst(t *testing.T) {
	const day = msPerDay
	d := func(n, rows int64) dayBucket { return dayBucket{n, rows} }
	from, to := int64(100)*day, int64(131)*day
	// 30 calm days fit in a single slice (~2M rows)
	var calm []dayBucket
	for i := int64(130); i >= 101; i-- {
		calm = append(calm, d(i, 1000))
	}
	sl := buildSlices(calm, from, to)
	if len(sl) != 1 || sl[0][0] != 101*day || sl[0][1] != 131*day {
		t.Fatalf("sakin günler tek dilim olmalı: %v", sl)
	}
	// A very busy day is split into 24 hourly slices; the ones before/after are separate slices and all are ordered from newest to oldest.
	busy := []dayBucket{d(130, 500), d(129, hourSliceDayRows+1), d(128, 500)}
	sl = buildSlices(busy, from, to)
	if len(sl) != 1+24+1 {
		t.Fatalf("beklenen 26 dilim: %d (%v)", len(sl), sl)
	}
	for i := 1; i < len(sl); i++ {
		if sl[i][1] > sl[i-1][0] {
			t.Fatalf("dilimler en yeniden eskiye ve çakışmadan sıralanmalı: %v", sl)
		}
	}
	if sl[0] != [2]int64{130 * day, 131 * day} || sl[25] != [2]int64{128 * day, 129 * day} {
		t.Fatalf("uç dilimler: %v ... %v", sl[0], sl[25])
	}
	// Days spilling outside the window boundaries are clipped.
	sl = buildSlices([]dayBucket{d(131, 10), d(99, 10)}, from, to)
	for _, s := range sl {
		if s[0] < from || s[1] > to || s[0] >= s[1] {
			t.Fatalf("dilim pencere dışına taştı: %v", sl)
		}
	}
	// Row budget: consecutive days exceeding ~2M rows are split into separate slices.
	var heavy []dayBucket
	for i := int64(130); i >= 125; i-- {
		heavy = append(heavy, d(i, 1_500_000))
	}
	if sl = buildSlices(heavy, from, to); len(sl) != 6 {
		t.Fatalf("her yoğun gün kendi diliminde olmalı: %v", sl)
	}
}

func TestLogMineSettingsValidate(t *testing.T) {
	ok := DefaultLogMineSettings()
	if err := ok.Validate(); err != nil {
		t.Fatalf("varsayılan ayarlar geçerli olmalı: %v", err)
	}
	for name, mut := range map[string]func(*LogMineSettings){
		"interval 0":      func(c *LogMineSettings) { c.IntervalHours = 0 },
		"interval çok":    func(c *LogMineSettings) { c.IntervalHours = 24*7 + 1 },
		"window 0":        func(c *LogMineSettings) { c.WindowDays = 0 },
		"window çok":      func(c *LogMineSettings) { c.WindowDays = 4000 },
		"rows az":         func(c *LogMineSettings) { c.MaxRows = 10 },
		"rows çok":        func(c *LogMineSettings) { c.MaxRows = 600_000_000 },
		"samples az":      func(c *LogMineSettings) { c.SamplesPerObject = 1 },
		"samples çok":     func(c *LogMineSettings) { c.SamplesPerObject = 1000 },
		"max objects az":  func(c *LogMineSettings) { c.MaxObjects = 1 },
		"max objects çok": func(c *LogMineSettings) { c.MaxObjects = 1_000_000 },
	} {
		c := ok
		mut(&c)
		if c.Validate() == nil {
			t.Errorf("%s reddedilmeli", name)
		}
	}
}

func TestAnalyzeObjectGuardiumMongoCommandFormat(t *testing.T) {
	full, strict := logTestScanners(t)
	// Guardium MongoDB records write the command in the form of a JS call, with single-quoted keys/values.
	got := analyzeObject(full, strict, mineObj("crm", "zz_docs", "MONGODB",
		`crm.$cmd.insert({'insert':'zz_docs','ordered':true,'$db':'crm','lsid':{'id':binary('25`+"`"+`\nB0  f')},'documents':[{'national_no':'10000000146','contact':'ali@example.com','note':'x'}]})`,
		`crm.$cmd.find({'find':'zz_docs','filter':{'national_no':'12345678950'},'$db':'crm'})`,
		`crm.$cmd.find({'find':'zz_docs','filter':{'national_no':{'$in':['11111111110','10000000146']}},'$db':'crm'})`,
		`crm.$cmd.listCollections({'listCollections':1,'cursor':{},'$db':'crm'})`))
	if f := hasRule(got, "national_no", "val_tckn"); f == nil || f.Matches != 3 {
		t.Fatalf("Guardium Mongo biçiminde T.C. kimlik kanıtı beklenir: %+v", got)
	}
	if hasRule(got, "contact", "val_email") == nil {
		t.Fatalf("Guardium Mongo biçiminde e-posta kanıtı beklenir: %+v", got)
	}
	if len(findingsBy(got, "note")) != 0 || len(findingsBy(got, "lsid.id")) != 0 {
		t.Fatalf("komut alanları (lsid, note) bulgu olmamalı: %+v", got)
	}
}

func TestAnalyzeObjectMySQLDoubleQuotedLiteralsNeverBecomeColumns(t *testing.T) {
	full, strict := logTestScanners(t)
	stmts := []string{
		`UPDATE zz_people SET addr = "Bahçelievler Mahallesi 12. Sokak No 5" WHERE id = 3`,
		`UPDATE zz_people SET note = "password reset" WHERE id = 4`,
		`INSERT INTO zz_people (tckn, note) VALUES ("10000000146", "x")`,
		`INSERT INTO zz_people (tckn, note) VALUES ("12345678950", "y")`,
		`SELECT * FROM zz_people WHERE tckn = "11111111110"`,
	}
	got := analyzeObject(full, strict, mineObj("hr", "zz_people", "MYSQL", stmts...))
	if f := hasRule(got, "tckn", "val_tckn"); f == nil || f.Matches != 3 || f.Sampled != 3 {
		t.Fatalf("MySQL'de çift tırnaklı değerler de değer kanıtı vermeli: %+v", got)
	}
	raw, _ := json.Marshal(got)
	for _, leak := range []string{"bahçelievler", "mahallesi", "sokak", "password reset", "10000000146"} {
		if strings.Contains(strings.ToLower(string(raw)), leak) {
			t.Fatalf("ham metin saklanan alanlara sızdı (%q): %s", leak, raw)
		}
	}
	// Even in a dialect where double quotes count as an identifier (the wrong dialect) a long text is not stored as a column name.
	wrong := analyzeObject(full, strict, mineObj("hr", "zz_people", "POSTGRESQL", stmts[0], stmts[1]))
	raw, _ = json.Marshal(wrong)
	for _, leak := range []string{"bahçelievler", "mahallesi", "sokak"} {
		if strings.Contains(strings.ToLower(string(raw)), leak) {
			t.Fatalf("tanımlayıcı sanılan metin saklanan alanlara sızdı (%q): %s", leak, raw)
		}
	}
}

func TestPlausibleColumnName(t *testing.T) {
	for _, ok := range []string{"card_no", "Müşteri Adı", "address.city", "e-mail", "ssn", "a b c", "col$1", "filter.national_no"} {
		if !plausibleColumnName(ok) {
			t.Errorf("%q kolon adı sayılmalı", ok)
		}
	}
	for _, bad := range []string{"", strings.Repeat("a", 129), "ali@example.com", "4111111111111111", "x'y", "a;b", "Bahçelievler Mahallesi 12. Sokak No 5", "12345", "tckn 10000000146", "1.2.3", "a\tb", "http://x"} {
		if plausibleColumnName(bad) {
			t.Errorf("%q kolon adı sayılmamalı", bad)
		}
	}
}

func TestAnalyzeObjectParserArtifactsDoNotCreateEvidence(t *testing.T) {
	full, strict := logTestScanners(t)
	for _, c := range []struct {
		name, engine, obj string
		stmts             []string
	}{
		{"SELECT INTO hedefi", "SQLSERVER", "dbo.zz_users", []string{`SELECT * INTO password_backup FROM dbo.zz_users`}},
		{"türetilmiş tablo takma adı", "POSTGRESQL", "public.zz_users", []string{`SELECT x FROM (SELECT x FROM public.zz_users) AS card_totals ORDER BY x`}},
		{"LIKE deseni", "POSTGRESQL", "public.zz_users", []string{`SELECT 1 FROM public.zz_users WHERE note LIKE '%@corp.com'`}},
		{"MySQL # yorumu", "MYSQL", "zz_users", []string{"SELECT id FROM zz_users # card_no password\nWHERE id = 1"}},
		{"AS takma adı", "POSTGRESQL", "public.zz_users", []string{`SELECT count(*) AS email_count FROM public.zz_users ORDER BY email_count`}},
	} {
		if got := analyzeObject(full, strict, mineObj("d", c.obj, c.engine, c.stmts...)); len(got) != 0 {
			t.Errorf("%s: ayrıştırıcı yapıntısı bulgu üretmemeli: %+v", c.name, got)
		}
	}
}

func TestSignatureConfigIgnoresEventStampAndRowCount(t *testing.T) {
	a := "1791610800001:12:v2:400:30000000:48:20000:abc"
	b := "1791619999999:99:v2:400:30000000:48:20000:abc"
	if signatureConfig(a) != signatureConfig(b) || signatureConfig(a) != "v2:400:30000000:48:20000:abc" {
		t.Fatalf("imzanın ayar bölümü olay damgasından ve satır sayısından bağımsız olmalı: %q %q", signatureConfig(a), signatureConfig(b))
	}
	if signatureConfig("") != "" || signatureConfig("x:y") != "" {
		t.Fatal("eksik imza boş ayar bölümü verir (baştan hesaplanır)")
	}
	// When the parsing version changes the settings part changes: the run recomputes from scratch.
	if signatureConfig("1:2:v1:400:1:2:3:abc") == signatureConfig("1:2:v2:400:1:2:3:abc") {
		t.Fatal("çözümleme sürümü imzayı değiştirmeli")
	}
}

func TestSignatureVersionParsing(t *testing.T) {
	for sig, want := range map[string]int{
		"1:2:v2:400:1:2:3:abc":  2,
		"1:2:v17:400:1:2:3:abc": 17,
		"1:2:400:1:2:3:abc":     1, // an old signature without a version prefix
		"":                      1,
		"x":                     1,
		"1:2:vX:400:1:2:3:abc":  1,
	} {
		if got := signatureVersion(sig); got != want {
			t.Errorf("%q: sürüm %d, beklenen %d", sig, got, want)
		}
	}
}
