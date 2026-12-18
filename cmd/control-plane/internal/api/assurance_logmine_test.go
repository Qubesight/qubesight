// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/sensitive"
)

type mineEnv struct {
	scanEnv
	m *LogMiner
}

func newMineEnv(t *testing.T) mineEnv {
	t.Helper()
	env := newScanEnv(t)
	m := NewLogMiner(env.a)
	env.a.LogMine = m
	env.sens.logmine = m
	t.Cleanup(func() { waitMineIdle(t, m) }) // let the background analysis finish before the database is dropped
	return mineEnv{scanEnv: env, m: m}
}

func waitMineIdle(t *testing.T, m *LogMiner) {
	t.Helper()
	for i := 0; i < 600; i++ {
		if !m.Running() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("log analizi bitmedi")
}

func sqlEv(db, obj, engine, sqlText string, ago time.Duration) testEvent {
	verb := strings.ToUpper(strings.Fields(sqlText)[0])
	return testEvent{user: "app", verb: verb, objects: obj, sql: sqlText, db: db, serverType: engine, serverIP: "10.8.0.1", tsAgo: ago, source: "mine-test"}
}

const (
	tc1, tc2, tc3 = "10000000146", "12345678950", "11111111110" // fake T.C. identity numbers that pass the algorithm
	card1, card2  = "4111111111111111", "5500005555555559"      // test cards that pass Luhn
	card3         = "378282246310005"
	mailA, mailB  = "ali@example.com", "ayse.kaya@firma.com.tr"
)

// mineFixture produces the log events of the whole scenario.
func mineFixture() []testEvent {
	const ago = 2 * time.Hour
	pg := "POSTGRESQL"
	var evs []testEvent
	// 1) A table the name rule would not find: it is understood to be sensitive only from the values in the SQL texts.
	evs = append(evs,
		sqlEv("crm", "public.zz_registry", pg, fmt.Sprintf(`SELECT ref, national_no FROM public.zz_registry WHERE national_no = '%s'`, tc1), ago),
		sqlEv("crm", "public.zz_registry", pg, fmt.Sprintf(`SELECT ref FROM public.zz_registry WHERE national_no IN ('%s', '%s')`, tc2, tc3), ago),
		sqlEv("crm", "public.zz_registry", pg, fmt.Sprintf(`UPDATE public.zz_registry SET contact = '%s' WHERE ref = 7`, mailA), ago),
		sqlEv("crm", "public.zz_registry", pg, fmt.Sprintf(`INSERT INTO public.zz_registry (ref, national_no, contact) VALUES (9, '%s', '%s')`, tc1, mailB), ago),
		// join: an event refers to two objects
		sqlEv("crm", "public.zz_registry,public.orders_x", pg, fmt.Sprintf(`SELECT r.card_no, o.total FROM public.zz_registry r JOIN public.orders_x o ON o.rid = r.ref WHERE o.total > 10 AND r.national_no = '%s'`, tc2), ago),
	)
	// 2) A table the name rule already found: the log evidence is added in addition, the source stays "auto".
	for _, c := range []string{card1, card2, card3} {
		evs = append(evs, sqlEv("crm", "public.customers", pg, fmt.Sprintf(`SELECT card_no, full_name FROM public.customers WHERE card_no = '%s'`, c), ago))
	}
	// 3) An ordinary table: the same statement runs 200 times (counted as a single unique statement) -> no finding.
	for i := 0; i < 200; i++ {
		evs = append(evs, sqlEv("crm", "public.products", pg, `SELECT label, qty FROM public.products WHERE qty > 3`, ago))
	}
	evs = append(evs, sqlEv("crm", "public.products", pg, `UPDATE public.products SET qty = 4 WHERE label = 'defter'`, ago))
	// 4) Engine dictionary: skipped.
	evs = append(evs, sqlEv("crm", "pg_catalog.pg_class", pg, `SELECT relname FROM pg_catalog.pg_class WHERE relname = 'x1'`, ago))
	// 5) MongoDB commands: the fields belong to the command's target collection.
	mg := "MONGODB"
	evs = append(evs,
		sqlEv("crm", "crm.zz_docs", mg, fmt.Sprintf(`insert crm.zz_docs { "national_no": "%s", "contact": "%s", "note": "x" }`, tc1, mailA), ago),
		sqlEv("crm", "crm.zz_docs", mg, fmt.Sprintf(`insert crm.zz_docs { "national_no": "%s", "contact": "%s" }`, tc2, mailB), ago),
		sqlEv("crm", "crm.zz_docs", mg, fmt.Sprintf(`find crm.zz_docs { "national_no": "%s" }`, tc3), ago),
	)
	// 6) An access record carrying no SQL (DB_ACCESS): the analysis reads only DB_SQL.
	acc := sqlEv("crm", "public.zz_access_only", pg, fmt.Sprintf(`SELECT * FROM public.zz_access_only WHERE n = '%s'`, tc1), ago)
	acc.reqType = "DB_ACCESS"
	evs = append(evs, acc)
	return evs
}

const mineFixtureRows = 4 + 1 + 3 + 201 + 1 + 3 // DB_SQL events (those with an object list): record 4 + join 1 + customer 3 + product 201 + dictionary 1 + mongo 3

func catalogEntry(t *testing.T, env mineEnv, db, obj string) (CatalogEntry, bool) {
	t.Helper()
	// PostgreSQL fixtures name tables "public.x"; the catalog keys them canonically as "x" (2.0.111 F6).
	e, ok := catalogOf(t, env.scanEnv, "")[db+"."+sensitive.StripPGDefaultSchema(obj)]
	return e, ok
}

func hasLogEvidence(e CatalogEntry, rule string) bool {
	for _, b := range e.Basis {
		if b.Source == "log" && b.RuleID == "log:"+rule {
			return true
		}
	}
	return false
}

func TestLogMineDiscoversSensitiveTablesFromSQLText(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	insertEvents(t, env.conn, mineFixture())
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	// Precondition: the name rule does not find zz_registry, it finds customers.
	rules, err := env.sens.Rules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r := sensitive.ClassifyTyped("public.zz_registry", "TABLE", rules, nil); r.Level != sensitive.LevelNone {
		t.Fatalf("ön koşul: zz_registry ad kuralıyla hassas görünmemeli: %+v", r)
	}
	if r := sensitive.ClassifyTyped("public.customers", "TABLE", rules, nil); r.Level == sensitive.LevelNone {
		t.Fatalf("ön koşul: customers ad kuralıyla hassas görünmeli")
	}
	if _, err := env.sens.Reclassify(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := catalogEntry(t, env, "crm", "public.zz_registry"); ok {
		t.Fatal("log analizinden önce zz_registry katalogda olmamalı")
	}
	before, _ := catalogEntry(t, env, "crm", "public.customers")
	if before.Source != "auto" || hasLogEvidence(before, "val_card") {
		t.Fatalf("log analizinden önce yalnızca ad kuralı: %+v", before)
	}

	run, err := env.m.RunNow(ctx, "manual", "tester", false)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "ok" || run.Error != "" || run.FinishedAt == nil || run.WindowFrom == nil || run.WindowTo == nil {
		t.Fatalf("koşu: %+v", run)
	}
	// 5 objects are examined (the dictionary is skipped, DB_ACCESS is not read); 200 repeats of the same statement count as a single statement.
	if run.RowsScanned != mineFixtureRows || run.Objects != 5 || run.Statements != 5+1+3+2+3 || run.SensitiveObjects != 3 || run.Findings < 6 {
		t.Fatalf("koşu sayaçları: %+v", run)
	}

	// Bulgular
	list, total, err := env.m.ListFindings(ctx, LogFindingFilter{Limit: 200})
	if err != nil || total == 0 || int(total) != run.Findings {
		t.Fatalf("bulgular: %d %v (koşu %d)", total, err, run.Findings)
	}
	find := func(obj, col, rule string) *LogFinding {
		for i := range list {
			if list[i].Obj == sensitive.StripPGDefaultSchema(obj) && list[i].Column == col && list[i].RuleID == rule {
				return &list[i]
			}
		}
		return nil
	}
	if f := find("public.zz_registry", "national_no", "val_tckn"); f == nil || f.How != "value" || f.Matches != 3 || f.Sampled != 3 || f.Ratio != 100 || f.Matched != "NNNNNNNNNNN" || f.Label != "PII" || f.DB != "crm" || f.Engine != "POSTGRESQL" || f.Asset != "10.8.0.1" {
		t.Fatalf("zz_registry.national_no T.C. kimlik kanıtı: %+v", f)
	}
	if f := find("public.zz_registry", "contact", "val_email"); f == nil || f.Matches != 2 || f.Sampled != 2 {
		t.Fatalf("zz_registry.contact e-posta kanıtı: %+v", f)
	}
	if f := find("public.zz_registry", "card_no", "col_card"); f == nil || f.How != "name" || f.Matches != 1 || f.Sampled != 5 {
		t.Fatalf("takma adla nitelenmiş r.card_no kayıt tablosuna bağlanmalı: %+v", f)
	}
	if f := find("public.customers", "card_no", "val_card"); f == nil || f.Matches != 3 || f.Sampled != 3 || f.Level != sensitive.LevelCritical {
		t.Fatalf("customers.card_no kart kanıtı: %+v", f)
	}
	if f := find("crm.zz_docs", "national_no", "val_tckn"); f == nil || f.Matches != 3 || f.Engine != "MONGODB" {
		t.Fatalf("mongo alanı kanıtı: %+v", f)
	}
	for _, f := range list {
		switch f.Obj {
		case "orders_x", "products", "pg_catalog.pg_class", "zz_access_only", "public.orders_x", "public.products", "public.zz_access_only":
			t.Fatalf("%s için bulgu olmamalı: %+v", f.Obj, f)
		}
	}
	// Filtering by label and word
	if _, n, _ := env.m.ListFindings(ctx, LogFindingFilter{Label: "PCI"}); n == 0 {
		t.Fatal("PCI etiketi süzmesi")
	}
	if rows, n, _ := env.m.ListFindings(ctx, LogFindingFilter{Q: "zz_docs"}); n == 0 || rows[0].Obj != "crm.zz_docs" {
		t.Fatalf("metin süzmesi: %v", rows)
	}
	if _, n, _ := env.m.ListFindings(ctx, LogFindingFilter{How: "name"}); n == 0 || n >= total {
		t.Fatalf("how süzmesi: %d/%d", n, total)
	}

	// Data minimisation: raw values are stored neither in the findings nor in the catalogue evidence.
	var dump string
	if err := env.pg.QueryRow(`SELECT coalesce(string_agg(row_to_json(f)::text, ' '), '') || ' ' || (SELECT coalesce(string_agg(basis::text, ' '), '') FROM sensitive_catalog) FROM log_findings f`).Scan(&dump); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{tc1, tc2, tc3, card1, card2, card3, mailA, mailB, "ayse.kaya", "defter", "SELECT ", "WHERE "} {
		if strings.Contains(dump, secret) {
			t.Fatalf("saklanan veri ham içerik taşıyor (%q): %.400s", secret, dump)
		}
	}

	// Catalogue: tables the name rule did not find enter with the "log" source; a table found by the name rule keeps its source and the log evidence wins.
	reg, ok := catalogEntry(t, env, "crm", "public.zz_registry")
	if !ok || reg.Source != "log" || reg.Level == sensitive.LevelNone || !hasLogEvidence(reg, "val_tckn") || !hasLogEvidence(reg, "val_email") {
		t.Fatalf("zz_registry katalog satırı: %+v", reg)
	}
	if reg.Events == 0 || reg.LastSeen == nil {
		t.Fatalf("envanterdeki nesnenin kullanım istatistiği korunmalı: %+v", reg)
	}
	var matched string
	for _, b := range reg.Basis {
		if b.RuleID == "log:val_tckn" {
			matched = b.Matched
		}
	}
	if matched != "national_no · 100% (3/3)" {
		t.Fatalf("log kanıtının gösterimi: %q", matched)
	}
	cust, _ := catalogEntry(t, env, "crm", "public.customers")
	if cust.Source != "auto" || !hasLogEvidence(cust, "val_card") || cust.Score < before.Score {
		t.Fatalf("customers kaynağını korumalı ve log kanıtı eklenmeli: önce=%+v sonra=%+v", before, cust)
	}
	if docs, ok := catalogEntry(t, env, "crm", "crm.zz_docs"); !ok || docs.Source != "log" {
		t.Fatalf("mongo koleksiyonu katalogda olmalı: %+v", docs)
	}
	for _, obj := range []string{"public.orders_x", "public.products", "pg_catalog.pg_class", "public.zz_access_only"} {
		if e, ok := catalogEntry(t, env, "crm", obj); ok {
			t.Fatalf("%s katalogda olmamalı: %+v", obj, e)
		}
	}
	// The ClickHouse mirror (alarm rules use it) includes the log-sourced row too.
	if mk := mirrorKeys(t, env.scanEnv); !mk["crm.zz_registry"] || !mk["crm.crm.zz_docs"] {
		t.Fatalf("yansıma: %v", mk)
	}

	// Summary
	sum, err := env.m.Summary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Objects != 3 || sum.Findings != total || sum.CatalogObjects != 3 || sum.LogOnly != 2 || sum.LastRun == nil || sum.LastRun.ID != run.ID || sum.ByLabel["PII"] == 0 || sum.ByLabel["PCI"] == 0 || sum.NextRunAt == nil {
		t.Fatalf("özet: %+v", sum)
	}
	ov, err := env.sens.Overview(ctx, 30, "")
	if err != nil || ov.BySource["log"] != 2 || ov.BySource["auto"] == 0 {
		t.Fatalf("katalog özeti kaynak dağılımı: %+v %v", ov.BySource, err)
	}
}

func TestLogMineIsIdempotentAndReplacesStaleEvidence(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	const ago = 2 * time.Hour
	var evs []testEvent
	for _, tc := range []string{tc1, tc2, tc3} {
		evs = append(evs, sqlEv("crm", "public.zz_stale", "POSTGRESQL", fmt.Sprintf(`SELECT * FROM public.zz_stale WHERE qq_val = '%s'`, tc), ago))
	}
	insertEvents(t, env.conn, evs)
	rules, _ := env.sens.Rules(ctx)
	if sc, _ := sensitive.NewScanner(rules); len(sc.NameEvidence(sensitive.ColumnMeta{Name: "qq_val"})) != 0 {
		t.Fatal("ön koşul: qq_val adı hiçbir kolon kuralına uymamalı")
	}

	r1, err := env.m.RunNow(ctx, "manual", "tester", false)
	if err != nil || r1.Status != "ok" || r1.Findings != 1 || r1.SensitiveObjects != 1 {
		t.Fatalf("ilk koşu: %+v %v", r1, err)
	}
	if e, ok := catalogEntry(t, env, "crm", "public.zz_stale"); !ok || e.Source != "log" {
		t.Fatalf("katalogda olmalı: %+v", e)
	}
	// The data did not change: the run says "no change" and rewrites nothing.
	var firstSeen time.Time
	_ = env.pg.QueryRow(`SELECT first_seen FROM log_findings LIMIT 1`).Scan(&firstSeen)
	r2, err := env.m.RunNow(ctx, "schedule", "system", false)
	if err != nil || r2.Status != "unchanged" || r2.ID == r1.ID {
		t.Fatalf("değişiklik yokken: %+v %v", r2, err)
	}
	// Forced: recomputed, the same finding (does not multiply, the first seen is kept).
	r3, err := env.m.RunNow(ctx, "manual", "tester", true)
	if err != nil || r3.Status != "ok" || r3.Findings != 1 {
		t.Fatalf("zorla koşu: %+v %v", r3, err)
	}
	var n int
	var firstSeen2 time.Time
	_ = env.pg.QueryRow(`SELECT count(*), min(first_seen) FROM log_findings`).Scan(&n, &firstSeen2)
	if n != 1 || !firstSeen2.Equal(firstSeen) {
		t.Fatalf("bulgu çoğalmamalı ve first_seen korunmalı: n=%d %v → %v", n, firstSeen, firstSeen2)
	}

	// When the rule is turned off (the rule fingerprint changes) the evidence goes away by itself; the catalogue row goes too.
	if err := env.sens.SetBuiltinRuleEnabled(ctx, "val_tckn", false); err != nil {
		t.Fatal(err)
	}
	r4, err := env.m.RunNow(ctx, "schedule", "system", false)
	if err != nil || r4.Status != "ok" || r4.Findings != 0 {
		t.Fatalf("kural devre dışıyken: %+v %v", r4, err)
	}
	_ = env.pg.QueryRow(`SELECT count(*) FROM log_findings`).Scan(&n)
	if n != 0 {
		t.Fatalf("geçersiz kalan kanıt silinmeli: %d", n)
	}
	if e, ok := catalogEntry(t, env, "crm", "public.zz_stale"); ok {
		t.Fatalf("kanıtı kalmayan nesne katalogdan çıkmalı: %+v", e)
	}
	// It comes back when the rule is turned on.
	if err := env.sens.SetBuiltinRuleEnabled(ctx, "val_tckn", true); err != nil {
		t.Fatal(err)
	}
	if r5, err := env.m.RunNow(ctx, "schedule", "system", false); err != nil || r5.Status != "ok" || r5.Findings != 1 {
		t.Fatalf("kural açılınca: %+v %v", r5, err)
	}
	if _, ok := catalogEntry(t, env, "crm", "public.zz_stale"); !ok {
		t.Fatal("kural açılınca katalog satırı geri gelmeli")
	}

	// Reset: the findings are deleted, the next run (since the signature was cleared) runs without the change check.
	if err := env.m.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := env.sens.Reclassify(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := catalogEntry(t, env, "crm", "public.zz_stale"); ok {
		t.Fatal("sıfırlamadan sonra log kaynaklı katalog satırı kalmamalı")
	}
	if r6, err := env.m.RunNow(ctx, "manual", "tester", false); err != nil || r6.Status != "ok" || r6.Findings != 1 {
		t.Fatalf("sıfırlamadan sonra: %+v %v", r6, err)
	}
}

func TestLogMineWindowRowBudgetAndRetention(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	mk := func(obj string, ago time.Duration) []testEvent {
		var evs []testEvent
		for _, tc := range []string{tc1, tc2, tc3} {
			evs = append(evs, sqlEv("crm", obj, "POSTGRESQL", fmt.Sprintf(`SELECT * FROM %s WHERE qq_val = '%s'`, obj, tc), ago))
		}
		return evs
	}
	var evs []testEvent
	evs = append(evs, mk("public.zz_new", 2*time.Hour)...)
	evs = append(evs, mk("public.zz_mid", 26*time.Hour)...)
	evs = append(evs, mk("public.zz_old", 40*24*time.Hour)...)
	insertEvents(t, env.conn, evs)

	// Planning: the window and the row budget are applied from the newest days backwards.
	cfg := DefaultLogMineSettings()
	p, err := env.m.plan(ctx, cfg)
	if err != nil || p.rows != 9 || len(p.slices) == 0 {
		t.Fatalf("tam pencere: %+v %v", p, err)
	}
	cfg.WindowDays = 10
	if p, err = env.m.plan(ctx, cfg); err != nil || p.rows != 6 {
		t.Fatalf("10 günlük pencere: %+v %v", p, err)
	}
	cfg = DefaultLogMineSettings()
	cfg.MaxRows = 4 // without validation, only to the planner: the newest day (3 rows) fits, the next day exceeds the budget
	if p, err = env.m.plan(ctx, cfg); err != nil || p.rows != 3 {
		t.Fatalf("satır bütçesi 4: %+v %v", p, err)
	}
	cfg.MaxRows = 6
	if p, err = env.m.plan(ctx, cfg); err != nil || p.rows != 6 {
		t.Fatalf("satır bütçesi 6: %+v %v", p, err)
	}

	// The default 400-day window sees all of it.
	r1, err := env.m.RunNow(ctx, "manual", "tester", false)
	if err != nil || r1.Status != "ok" || r1.Objects != 3 || r1.SensitiveObjects != 3 || r1.RowsScanned != 9 {
		t.Fatalf("tam pencere koşusu: %+v %v", r1, err)
	}
	// When the window narrows the old object is not examined but its evidence is not deleted (only the evidence of examined objects is refreshed).
	if err := env.m.SaveSettings(ctx, LogMineSettings{Enabled: true, IntervalHours: 6, WindowDays: 10, MaxRows: 30_000_000, SamplesPerObject: 48, MaxObjects: 20000}); err != nil {
		t.Fatal(err)
	}
	r2, err := env.m.RunNow(ctx, "schedule", "system", false)
	if err != nil || r2.Status != "ok" || r2.Objects != 2 || r2.RowsScanned != 6 {
		t.Fatalf("dar pencere koşusu: %+v %v", r2, err)
	}
	var n int
	_ = env.pg.QueryRow(`SELECT count(DISTINCT obj) FROM log_findings`).Scan(&n)
	if n != 3 {
		t.Fatalf("incelenmeyen nesnenin kanıtı korunmalı: %d nesne", n)
	}
	if _, ok := catalogEntry(t, env, "crm", "public.zz_old"); !ok {
		t.Fatal("eski nesne katalogda kalmalı")
	}
	// Evidence not re-evaluated for a long time (120+ days) is removed.
	if _, err := env.pg.Exec(`UPDATE log_findings SET last_seen = NOW() - interval '130 days' WHERE obj = 'zz_old'`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.m.RunNow(ctx, "manual", "tester", true); err != nil {
		t.Fatal(err)
	}
	_ = env.pg.QueryRow(`SELECT count(DISTINCT obj) FROM log_findings`).Scan(&n)
	if n != 2 {
		t.Fatalf("120 günden eski kanıt silinmeli: %d nesne", n)
	}
	if _, ok := catalogEntry(t, env, "crm", "public.zz_old"); ok {
		t.Fatal("kanıtı kalmayan eski nesne katalogdan çıkmalı")
	}
}

func TestLogMineManualLabelOutranksLogEvidence(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	var evs []testEvent
	for _, tc := range []string{tc1, tc2, tc3} {
		evs = append(evs, sqlEv("crm", "public.zz_manual", "POSTGRESQL", fmt.Sprintf(`SELECT * FROM public.zz_manual WHERE qq_val = '%s'`, tc), 2*time.Hour))
	}
	insertEvents(t, env.conn, evs)
	if err := env.gm.dashRefresh(ctx); err != nil { // let the summary tables (and the catalogue mirror) be ready
		t.Fatal(err)
	}
	if err := env.sens.SetManual(ctx, "crm", "public.zz_manual", sensitive.LevelLow, []string{"PII"}, "elle", "tester"); err != nil {
		t.Fatal(err)
	}
	if run, err := env.m.RunNow(ctx, "manual", "tester", false); err != nil || run.Status != "ok" || run.Findings != 1 {
		t.Fatalf("koşu: %+v %v", run, err)
	}
	e, ok := catalogEntry(t, env, "crm", "public.zz_manual")
	if !ok || e.Source != "manual" || e.Level != sensitive.LevelLow {
		t.Fatalf("elle etiket log kanıtının üstündedir: %+v", e)
	}
	// When the manual label is removed the log evidence takes effect.
	if err := env.sens.ClearManual(ctx, "crm", "public.zz_manual"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.sens.Reclassify(ctx); err != nil {
		t.Fatal(err)
	}
	if e, ok := catalogEntry(t, env, "crm", "public.zz_manual"); !ok || e.Source != "log" || e.Level == sensitive.LevelLow {
		t.Fatalf("elle etiket kalkınca log kanıtı: %+v", e)
	}
}

func TestLogMineSchedulerHonoursEnabledIntervalAndFailureBackoff(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	insertEvents(t, env.conn, []testEvent{sqlEv("crm", "public.products", "POSTGRESQL", `SELECT label FROM public.products WHERE qty > 3`, 2*time.Hour)})
	var offset time.Duration
	env.m.now = func() time.Time { return time.Now().Add(offset) }
	runs := func() int {
		rs, err := env.m.ListRuns(ctx, 50)
		if err != nil {
			t.Fatal(err)
		}
		return len(rs)
	}

	cfg := DefaultLogMineSettings()
	cfg.Enabled = false
	if err := env.m.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	env.m.tick(ctx)
	if runs() != 0 {
		t.Fatal("kapalıyken zamanlanmış analiz çalışmamalı")
	}
	cfg.Enabled = true
	if err := env.m.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	env.m.tick(ctx)
	if runs() != 1 {
		t.Fatalf("ilk zamanlanmış analiz: %d", runs())
	}
	env.m.tick(ctx)
	if runs() != 1 {
		t.Fatal("aralık dolmadan yeniden çalışmamalı")
	}
	offset = 7 * time.Hour
	env.m.tick(ctx)
	if runs() != 2 {
		t.Fatalf("aralık dolunca çalışmalı: %d", runs())
	}
	// After a failed last run 30 minutes are waited (the interval is not waited).
	if _, err := env.pg.Exec(`INSERT INTO log_mining_runs (trigger, started_by, status, finished_at, error) VALUES ('schedule', 'system', 'failed', NOW() + interval '7 hours', 'deneme')`); err != nil {
		t.Fatal(err)
	}
	offset = 7*time.Hour + 10*time.Minute
	env.m.tick(ctx)
	if runs() != 3 {
		t.Fatalf("başarısızlık sonrası 30 dakika dolmadan çalışmamalı: %d", runs())
	}
	offset = 7*time.Hour + 31*time.Minute
	env.m.tick(ctx)
	if runs() != 4 {
		t.Fatalf("başarısızlık sonrası 30 dakika dolunca çalışmalı: %d", runs())
	}
	// "Running" runs left over from the previous process are closed.
	if _, err := env.pg.Exec(`INSERT INTO log_mining_runs (trigger, started_by, status) VALUES ('schedule', 'system', 'running')`); err != nil {
		t.Fatal(err)
	}
	env.m.recoverStale(ctx)
	var left int
	_ = env.pg.QueryRow(`SELECT count(*) FROM log_mining_runs WHERE status = 'running'`).Scan(&left)
	if left != 0 {
		t.Fatalf("takılı koşular kapatılmalı: %d", left)
	}
}

func TestLogMineHTTPEndpointsRBACAndAudit(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	h := newHTTPHarness(t, env.a)
	insertEvents(t, env.conn, mineFixture())
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	const base = "/api/v1/assurance/sensitive/log"

	// Permission: analyst/DBA/auditor read, cannot write; access_manager and unauthenticated cannot access.
	for _, role := range []auth.Role{auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor} {
		for _, p := range []string{"/overview", "/findings", "/runs", "/settings"} {
			if code, _ := h.do(role, "u", "GET", base+p, nil); code != 200 {
				t.Fatalf("%s %s okuyabilmeli: %d", role, p, code)
			}
		}
		for _, w := range []struct{ m, p string }{{"POST", "/run"}, {"PUT", "/settings"}} {
			if code, _ := h.do(role, "u", w.m, base+w.p, map[string]any{"enabled": false}); code != 403 {
				t.Fatalf("%s %s %s yasak olmalı: %d", role, w.m, w.p, code)
			}
		}
	}
	if code, _ := h.do(auth.RoleAccessManager, "am", "GET", base+"/overview", nil); code != 403 {
		t.Fatalf("access_manager veriye erişemez: %d", code)
	}
	if code, _ := h.do("", "", "GET", base+"/overview", nil); code != 401 {
		t.Fatalf("kimliksiz: %d", code)
	}

	// Settings: validation and keeping the fields not given
	if code, _ := h.do(auth.RoleAdmin, "root", "PUT", base+"/settings", map[string]any{"interval_hours": 0}); code != 400 {
		t.Fatalf("geçersiz ayar: %d", code)
	}
	code, body := h.do(auth.RoleAdmin, "root", "PUT", base+"/settings", map[string]any{"interval_hours": 12, "window_days": 90})
	if code != 200 || body["interval_hours"].(float64) != 12 || body["window_days"].(float64) != 90 || body["samples_per_object"].(float64) != 48 || body["enabled"] != true {
		t.Fatalf("ayar kaydı: %d %v", code, body)
	}
	if code, body = h.do(auth.RoleAuditor, "aud", "GET", base+"/settings", nil); code != 200 || body["window_days"].(float64) != 90 {
		t.Fatalf("ayar okuma: %d %v", code, body)
	}

	// Manual run (in the background), summary and findings when it finishes
	code, body = h.do(auth.RoleAdmin, "root", "POST", base+"/run", nil)
	if code != 202 || body["run_id"] == nil {
		t.Fatalf("çalıştırma: %d %v", code, body)
	}
	runID := int64(body["run_id"].(float64))
	var last *LogMineRun
	for i := 0; i < 300; i++ {
		if r, err := env.m.LastRun(ctx); err == nil && r != nil && r.ID == runID && r.Status != "running" {
			last = r
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if last == nil || last.Status != "ok" || last.StartedBy != "root" || last.Trigger != "manual" {
		t.Fatalf("koşu: %+v", last)
	}
	waitMineIdle(t, env.m)
	code, body = h.do(auth.RoleAuditor, "aud", "GET", base+"/overview", nil)
	sum, _ := body["summary"].(map[string]any)
	runs, _ := body["runs"].([]any)
	if code != 200 || sum == nil || sum["objects"].(float64) != 3 || sum["last_run"] == nil || len(runs) != 1 {
		t.Fatalf("özet: %d %v", code, body)
	}
	code, body = h.do(auth.RoleAuditor, "aud", "GET", base+"/findings?label=PCI&limit=10", nil)
	if fl, _ := body["findings"].([]any); code != 200 || len(fl) == 0 || body["total"].(float64) == 0 {
		t.Fatalf("bulgular: %d %v", code, body)
	}
	raw, _ := json.Marshal(body)
	for _, secret := range []string{card1, card2, card3} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("yanıt ham değer içermemeli: %s", raw)
		}
	}
	// When there is no change the second run leaves a "no change" record; a forced run recomputes.
	for _, force := range []bool{false, true} {
		code, body = h.do(auth.RoleAdmin, "root", "POST", base+"/run", map[string]any{"force": force})
		if code != 202 {
			t.Fatalf("yeniden çalıştırma: %d %v", code, body)
		}
		id := int64(body["run_id"].(float64))
		var r *LogMineRun
		for i := 0; i < 300; i++ {
			if x, _ := env.m.LastRun(ctx); x != nil && x.ID == id && x.Status != "running" {
				r = x
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		want := "unchanged"
		if force {
			want = "ok"
		}
		if r == nil || r.Status != want {
			t.Fatalf("force=%v: %+v (beklenen %s)", force, r, want)
		}
		waitMineIdle(t, env.m)
	}

	// There is no manual reset endpoint (2.0.81): when rules/settings change the analysis recomputes from scratch itself; a wrong finding goes away with a false alarm mark.
	if code, _ := h.do(auth.RoleAdmin, "root", "POST", base+"/reset", nil); code != 404 && code != 405 {
		t.Fatalf("sıfırlama ucu kaldırılmış olmalı: %d", code)
	}
	// Self-audit
	_ = env.audit.Flush(ctx)
	evs, _, err := env.audit.List(ctx, AuditFilter{Categories: []string{AuditCatSensitive}, Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, e := range evs {
		seen[e.Action] = true
	}
	for _, a := range []string{"log_discovery_settings_changed", "log_discovery_started", "log_discovery_completed"} {
		if !seen[a] {
			t.Errorf("%s denetim kaydı yok: %v", a, seen)
		}
	}
}

func TestLogMineRefusesConcurrentRunsAndDegradesWithoutDatabases(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	insertEvents(t, env.conn, mineFixture())
	// A second run at the same time is rejected.
	if !env.m.acquire() {
		t.Fatal("ilk edinme başarılı olmalı")
	}
	if _, err := env.m.RunNow(ctx, "manual", "x", false); err == nil || err != errLogMineBusy {
		t.Fatalf("eşzamanlı koşu: %v", err)
	}
	if _, err := env.m.StartAsync(ctx, "manual", "x", false); err != errLogMineBusy {
		t.Fatalf("eşzamanlı başlatma: %v", err)
	}
	env.m.release()

	// If PostgreSQL/ClickHouse is absent the service returns an error safely.
	bare := NewLogMiner(&Assurance{GM: &GuardiumManager{}})
	if _, err := bare.RunNow(ctx, "manual", "x", false); err != errLogMineNoDB {
		t.Fatalf("veritabanı yokken: %v", err)
	}
	if err := bare.SaveSettings(ctx, DefaultLogMineSettings()); err != errLogMineNoDB {
		t.Fatalf("veritabanı yokken ayar kaydı: %v", err)
	}
	if got := bare.Settings(ctx); got != DefaultLogMineSettings() {
		t.Fatalf("veritabanı yokken varsayılan ayar: %+v", got)
	}
}

func TestLogMineResponsesHaveNoNilCollections(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	check := func(stage string) {
		t.Helper()
		sum, err := env.m.Summary(ctx)
		if err != nil {
			t.Fatal(err)
		}
		runs, err := env.m.ListRuns(ctx, 10)
		if err != nil {
			t.Fatal(err)
		}
		list, _, err := env.m.ListFindings(ctx, LogFindingFilter{})
		if err != nil {
			t.Fatal(err)
		}
		ov, err := env.sens.Overview(ctx, 30, "")
		if err != nil {
			t.Fatal(err)
		}
		for name, v := range map[string]any{"summary": sum, "runs": runs, "findings": list, "settings": env.m.Settings(ctx), "catalog overview": ov} {
			if paths := nilCollections(v); len(paths) > 0 {
				t.Errorf("%s/%s: nil koleksiyon JSON null üretir: %v", stage, name, paths)
			}
		}
		raw, _ := json.Marshal(map[string]any{"runs": runs, "findings": list})
		if strings.Contains(string(raw), ":null") && stage == "boş" {
			t.Errorf("%s: null alan: %s", stage, raw)
		}
	}
	check("boş")
	insertEvents(t, env.conn, mineFixture())
	if run, err := env.m.RunNow(ctx, "manual", "tester", false); err != nil || run.Status != "ok" {
		t.Fatalf("koşu: %+v %v", run, err)
	}
	check("dolu")
}

func TestScorecardSensitivityBasisReflectsLogDiscovery(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	insertEvents(t, env.conn, mineFixture())
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := env.sens.Reclassify(ctx); err != nil {
		t.Fatal(err)
	}
	card := func() ScoreItem {
		t.Helper()
		sens, err := env.sens.Overview(ctx, 30, "")
		if err != nil {
			t.Fatal(err)
		}
		sum, err := env.m.Summary(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sc := env.a.buildScorecard(scoreInputs{sens: &sens, logmine: &sum}, map[string]string{})
		assertEnglishClean(t, sc)
		return scoreItem(sc, "sensitivity_basis")
	}
	// If no analysis has ever run the item stays as before (log discovery is not described).
	if it := card(); it.Status != "pass" || strings.Contains(it.Answer.TR, "loglardan keşif") {
		t.Fatalf("analizden önce: %s %q", it.Status, it.Answer.TR)
	}
	if run, err := env.m.RunNow(ctx, "manual", "tester", false); err != nil || run.Status != "ok" {
		t.Fatalf("koşu: %+v %v", run, err)
	}
	it := card()
	facts := map[string]string{}
	for _, f := range it.Facts {
		facts[f.Label.EN] = f.Value
	}
	if it.Status != "pass" || len(it.Gaps) != 0 || facts["Log discovery: objects"] != "3" || facts["Found only via logs"] != "2" || facts["Last log analysis"] == "" {
		t.Fatalf("analizden sonra: %s gaps=%+v facts=%v", it.Status, it.Gaps, facts)
	}
	if !strings.Contains(it.Answer.TR, "loglardan keşif") || !strings.Contains(it.Answer.EN, "discovered from the logs") {
		t.Fatalf("cevap log keşfini anlatmalı: %q / %q", it.Answer.TR, it.Answer.EN)
	}
	var hasLink bool
	for _, l := range it.Links {
		hasLink = hasLink || l.Path == "/assurance/sensitive?tab=discovery&sec=log"
	}
	if !hasLink {
		t.Fatalf("log keşfi sekmesine bağlantı yok: %+v", it.Links)
	}
	// A warning if the last analysis failed.
	if _, err := env.pg.Exec(`INSERT INTO log_mining_runs (trigger, started_by, status, finished_at, error) VALUES ('schedule', 'system', 'failed', NOW() + interval '1 minute', 'ClickHouse yok')`); err != nil {
		t.Fatal(err)
	}
	if it = card(); it.Status != "warn" || len(it.Gaps) != 1 || !strings.Contains(it.Gaps[0].EN, "last log analysis failed") {
		t.Fatalf("başarısız analizde: %s %+v", it.Status, it.Gaps)
	}
}

func TestLogMineFailureHealthRuleAlertsAndResolves(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	eng := &AlertEngine{assurance: env.a}
	rule := evalContext{Rule: AlertRule{Params: map[string]any{"consecutive_failures": 3}}}
	eval := func() []Match {
		t.Helper()
		ev, err := evalHealthLogMineFailed(ctx, eng, rule)
		if err != nil || !ev.Stateful {
			t.Fatalf("değerlendirme: %+v %v", ev, err)
		}
		return ev.Matches
	}
	add := func(status, errText string) {
		t.Helper()
		if _, err := env.pg.Exec(`INSERT INTO log_mining_runs (trigger, started_by, status, finished_at, error) VALUES ('schedule', 'system', $1, NOW(), $2)`, status, errText); err != nil {
			t.Fatal(err)
		}
	}
	if ms := eval(); len(ms) != 0 {
		t.Fatalf("hiç koşu yokken alarm olmamalı: %+v", ms)
	}
	add("failed", "ClickHouse yok 1")
	add("failed", "ClickHouse yok 2")
	if ms := eval(); len(ms) != 0 {
		t.Fatalf("eşik (3) altında alarm olmamalı: %+v", ms)
	}
	add("running", "") // a run in progress does not break the counter
	add("failed", "dial tcp 10.0.0.9:9000: i/o timeout")
	ms := eval()
	if len(ms) != 1 || ms[0].Fingerprint != "logmine|failed" || !strings.Contains(ms[0].Summary, "3 kez") || !strings.Contains(ms[0].Summary, "i/o timeout") {
		t.Fatalf("üçüncü başarısızlıkta tek alarm beklenir: %+v", ms)
	}
	// A successful (or "no change") run resolves the alarm.
	add("unchanged", "")
	if ms := eval(); len(ms) != 0 {
		t.Fatalf("başarılı koşudan sonra alarm çözülmeli: %+v", ms)
	}
	add("failed", "x")
	if ms := eval(); len(ms) != 0 {
		t.Fatalf("sayaç yeniden başlamalı: %+v", ms)
	}
	var found bool
	for _, r := range builtinRules() {
		if r.ID == "health-logmine-failed" && r.Kind == "health_logmine_failed" {
			found = true
		}
	}
	if _, ok := alertKinds()["health_logmine_failed"]; !ok || !found {
		t.Fatalf("health_logmine_failed kaydı eksik (tür=%v kural=%v)", ok, found)
	}
}

func TestLogMineClusterLockSerialisesInstancesAndProtectsRunningRows(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	insertEvents(t, env.conn, []testEvent{sqlEv("crm", "public.products", "POSTGRESQL", `SELECT label FROM public.products WHERE qty > 3`, 2*time.Hour)})
	// While a second control-plane instance (the same databases, separate in-process state) is running the analysis this instance cannot run.
	other := NewLogMiner(env.a)
	lock, ok, err := other.lockCluster(ctx)
	if err != nil || !ok {
		t.Fatalf("küme kilidi alınmalı: %v %v", ok, err)
	}
	if _, err := env.pg.Exec(`INSERT INTO log_findings (db_name, obj, column_name, rule_id, rule_name, label, level, score, how) VALUES ('crm', 'public.x', 'c', 'val_tckn', 'r', 'PII', 'high', 90, 'value')`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.m.RunNow(ctx, "schedule", "system", false); err != errLogMineBusy {
		t.Fatalf("başka örnek çalışırken: %v", err)
	}
	if _, err := env.m.StartAsync(ctx, "manual", "x", false); err != errLogMineBusy {
		t.Fatalf("başka örnek çalışırken (arka plan): %v", err)
	}
	if env.m.Running() {
		t.Fatal("reddedilen koşu süreç içi kilidi sızdırmamalı")
	}
	var n int
	_ = env.pg.QueryRow(`SELECT count(*) FROM log_mining_runs`).Scan(&n)
	if n != 0 {
		t.Fatalf("reddedilen koşu kayıt bırakmamalı: %d", n)
	}
	// The "running" run of another running instance is not disturbed by this instance's startup cleanup.
	if _, err := env.pg.Exec(`INSERT INTO log_mining_runs (trigger, started_by, status) VALUES ('schedule', 'system', 'running')`); err != nil {
		t.Fatal(err)
	}
	env.m.recoverStale(ctx)
	_ = env.pg.QueryRow(`SELECT count(*) FROM log_mining_runs WHERE status = 'running'`).Scan(&n)
	if n != 1 {
		t.Fatalf("başka örneğin süren koşusu kapatılmamalı: %d", n)
	}
	// While another instance is running the analysis the findings cannot be reset (the findings and the signatures stay in place).
	if err := env.m.Reset(ctx); err != errLogMineBusy {
		t.Fatalf("başka örnek çalışırken sıfırlama: %v", err)
	}
	_ = env.pg.QueryRow(`SELECT count(*) FROM log_findings`).Scan(&n)
	if n != 1 {
		t.Fatalf("reddedilen sıfırlama bulguları silmemeli: %d", n)
	}
	// When the lock is released (the instance finished or crashed) it can run and the stuck run is closed.
	lock.Release()
	env.m.recoverStale(ctx)
	_ = env.pg.QueryRow(`SELECT count(*) FROM log_mining_runs WHERE status = 'running'`).Scan(&n)
	if n != 0 {
		t.Fatalf("kilit boşken takılı koşu kapatılmalı: %d", n)
	}
	if run, err := env.m.RunNow(ctx, "manual", "tester", false); err != nil || run.Status != "ok" {
		t.Fatalf("kilit bırakılınca: %+v %v", run, err)
	}
}

func countLogFindings(t *testing.T, env mineEnv) int {
	t.Helper()
	var n int
	if err := env.pg.QueryRow(`SELECT count(*) FROM log_findings`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func tcEvents(db, obj, engine string, ago time.Duration, tcs ...string) []testEvent {
	var evs []testEvent
	for _, tc := range tcs {
		evs = append(evs, sqlEv(db, obj, engine, fmt.Sprintf(`SELECT * FROM %s WHERE qq_val = '%s'`, obj, tc), ago))
	}
	return evs
}

func TestLogMineEvidenceIsStickyUntilRetentionOrRecompute(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	const obj = "public.zz_sticky"
	harmless := func() []testEvent {
		return []testEvent{sqlEv("crm", obj, "POSTGRESQL", fmt.Sprintf(`SELECT qq_val FROM %s WHERE ref = 7`, obj), 2*time.Hour)}
	}
	dropEvents := func() {
		t.Helper()
		if err := env.conn.Exec(ctx, `ALTER TABLE global_db_activity_logs DELETE WHERE objects = ? SETTINGS mutations_sync = 2`, obj); err != nil {
			t.Fatal(err)
		}
	}
	insertEvents(t, env.conn, tcEvents("crm", obj, "POSTGRESQL", 2*time.Hour, tc1, tc2, tc3))
	if r, err := env.m.RunNow(ctx, "manual", "t", false); err != nil || r.Status != "ok" || r.Findings != 1 {
		t.Fatalf("ilk koşu: %+v %v", r, err)
	}
	// Sensitive statements are no longer visible in the sample (the object is still examined with a harmless statement): this run sees nothing but the evidence is sticky.
	dropEvents()
	insertEvents(t, env.conn, harmless())
	r2, err := env.m.RunNow(ctx, "schedule", "system", false)
	if err != nil || r2.Status != "ok" || r2.Objects != 1 || r2.Findings != 0 {
		t.Fatalf("örnekte kanıt yokken: %+v %v", r2, err)
	}
	if n := countLogFindings(t, env); n != 1 {
		t.Fatalf("görülmeyen kanıt hemen silinmemeli (katalogda titreşim): %d", n)
	}
	if e, ok := catalogEntry(t, env, "crm", obj); !ok || e.Source != "log" {
		t.Fatalf("katalog satırı korunmalı: %+v", e)
	}
	// Re-analysis from scratch: the evidence of the examined object is recomputed.
	if r, err := env.m.RunNow(ctx, "manual", "t", true); err != nil || r.Status != "ok" || r.Findings != 0 {
		t.Fatalf("baştan analiz: %+v %v", r, err)
	}
	if n := countLogFindings(t, env); n != 0 {
		t.Fatalf("baştan analiz görülmeyen kanıtı silmeli: %d", n)
	}
	if _, ok := catalogEntry(t, env, "crm", obj); ok {
		t.Fatal("kanıtı kalmayan nesne katalogdan çıkmalı")
	}
	// Retention period: evidence not seen for more than 60 days is removed even without recomputation from scratch.
	insertEvents(t, env.conn, tcEvents("crm", obj, "POSTGRESQL", 2*time.Hour, tc1, tc2, tc3))
	if r, err := env.m.RunNow(ctx, "manual", "t", true); err != nil || r.Findings != 1 {
		t.Fatalf("kanıt geri gelmeli: %+v %v", r, err)
	}
	dropEvents()
	insertEvents(t, env.conn, harmless())
	if _, err := env.pg.Exec(`UPDATE log_findings SET last_seen = NOW() - interval '61 days'`); err != nil {
		t.Fatal(err)
	}
	if r, err := env.m.RunNow(ctx, "schedule", "system", false); err != nil || r.Status != "ok" {
		t.Fatalf("saklama koşusu: %+v %v", r, err)
	}
	if n := countLogFindings(t, env); n != 0 {
		t.Fatalf("saklama süresini aşan kanıt silinmeli: %d", n)
	}
}

func TestLogMineSkipsMultiCollectionMongoEvents(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	var evs []testEvent
	for _, tc := range []string{tc1, tc2, tc3} {
		// $lookup: the command refers to two collections; which one the fields belong to cannot be known.
		evs = append(evs, sqlEv("crm", "orders_m,customers_m", "MONGODB",
			fmt.Sprintf(`crm.$cmd.aggregate({'aggregate':'orders_m','pipeline':[{'$lookup':{'from':'customers_m','as':'c'}},{'$match':{'national_no':'%s'}}],'$db':'crm'})`, tc), 2*time.Hour))
		evs = append(evs, sqlEv("crm", "people_m", "MONGODB", fmt.Sprintf(`crm.$cmd.find({'find':'people_m','filter':{'national_no':'%s'},'$db':'crm'})`, tc), 2*time.Hour))
	}
	insertEvents(t, env.conn, evs)
	if r, err := env.m.RunNow(ctx, "manual", "t", false); err != nil || r.Status != "ok" || r.Objects != 1 {
		t.Fatalf("yalnızca tek koleksiyonlu olaylar incelenmeli: %+v %v", r, err)
	}
	list, _, err := env.m.ListFindings(ctx, LogFindingFilter{Limit: 50})
	if err != nil || len(list) != 1 || list[0].Obj != "people_m" || list[0].Column != "national_no" || list[0].RuleID != "val_tckn" || list[0].Matches != 3 {
		t.Fatalf("bulgular: %+v %v", list, err)
	}
}

func TestLogMinePartialRunWhenTimeBudgetEndsAndNextRunCompletes(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	oldBudget, oldTarget := logRunBudget, sliceTargetRows
	t.Cleanup(func() { logRunBudget, sliceTargetRows = oldBudget, oldTarget })
	var evs []testEvent
	for i, ago := range []time.Duration{2 * time.Hour, 26 * time.Hour, 50 * time.Hour} { // three consecutive days
		evs = append(evs, tcEvents("crm", fmt.Sprintf("public.zz_day%d", i+1), "POSTGRESQL", ago, tc1, tc2, tc3)...)
	}
	insertEvents(t, env.conn, evs)
	logRunBudget, sliceTargetRows = 6*time.Second, 1 // each day a separate slice
	env.m.hookAfterSlice = func(i int) {
		if i == 0 {
			time.Sleep(7 * time.Second) // the time budget runs out after the first slice
		}
	}
	r1, err := env.m.RunNow(ctx, "manual", "t", false)
	if err != nil || r1.Status != "partial" || r1.Details["note"] != "time_budget" || r1.Details["stopped_at_slice"] != float64(1) || r1.Objects != 1 {
		t.Fatalf("kısmi koşu: %+v %v", r1, err)
	}
	var sig string
	_ = env.pg.QueryRow(`SELECT signature FROM log_mining_runs WHERE id = $1`, r1.ID).Scan(&sig)
	if sig != "" {
		t.Fatalf("kısmi koşunun imzası saklanmamalı (sonraki koşu atlanmasın): %q", sig)
	}
	var objs int
	_ = env.pg.QueryRow(`SELECT count(DISTINCT obj) FROM log_findings`).Scan(&objs)
	if objs != 1 {
		t.Fatalf("yalnızca en yeni günün nesnesi incelenmiş olmalı: %d", objs)
	}
	// The next run examines the whole window (does not say "no change").
	logRunBudget, env.m.hookAfterSlice = oldBudget, nil
	r2, err := env.m.RunNow(ctx, "schedule", "system", false)
	if err != nil || r2.Status != "ok" || r2.Objects != 3 {
		t.Fatalf("tamamlayan koşu: %+v %v", r2, err)
	}
	_ = env.pg.QueryRow(`SELECT count(DISTINCT obj) FROM log_findings`).Scan(&objs)
	if objs != 3 {
		t.Fatalf("üç nesne de kanıtlanmış olmalı: %d", objs)
	}
}

func TestLogMineHourlySlicingCoversEveryRowOnceAndRespectsTheRowBudget(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	oldHour := hourSliceDayRows
	t.Cleanup(func() { hourSliceDayRows = oldHour })
	const obj = "public.zz_hour"
	var evs []testEvent
	k := 0
	for _, hour := range []string{"03", "04", "05"} { // the same day, 4 events per hour
		for j := 0; j < 4; j++ {
			e := sqlEv("crm", obj, "POSTGRESQL", fmt.Sprintf(`SELECT * FROM %s WHERE qq_val = '%s' AND n = %d`, obj, []string{tc1, tc2, tc3}[k%3], k), 0)
			e.ts = fmt.Sprintf("2026-10-10 %s:%02d:00", hour, 10+j*10)
			evs = append(evs, e)
			k++
		}
	}
	insertEvents(t, env.conn, evs)
	snapshot := func() []LogFinding {
		t.Helper()
		list, _, err := env.m.ListFindings(ctx, LogFindingFilter{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		for i := range list {
			list[i].FirstSeen, list[i].LastSeen = time.Time{}, time.Time{}
		}
		return list
	}
	// When the day threshold is small the day is split into hourly slices: every event is counted once, the result is the same as the run without slices.
	hourSliceDayRows = 5
	p, err := env.m.plan(ctx, DefaultLogMineSettings())
	if err != nil || p.rows != 12 || len(p.slices) != 24 {
		t.Fatalf("saatlik dilimleme planı: rows=%d slices=%d %v", p.rows, len(p.slices), err)
	}
	r1, err := env.m.RunNow(ctx, "manual", "t", false)
	if err != nil || r1.Status != "ok" || r1.RowsScanned != 12 || r1.Statements != 12 || r1.Findings != 1 {
		t.Fatalf("dilimli koşu: %+v %v", r1, err)
	}
	sliced := snapshot()
	hourSliceDayRows = oldHour
	if err := env.m.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	r2, err := env.m.RunNow(ctx, "manual", "t", false)
	if err != nil || r2.Status != "ok" || r2.RowsScanned != 12 || r2.Statements != 12 {
		t.Fatalf("dilimsiz koşu: %+v %v", r2, err)
	}
	if plain := snapshot(); fmt.Sprint(plain) != fmt.Sprint(sliced) || len(plain) != 1 || plain[0].Matches != 3 {
		t.Fatalf("dilimleme sonucu değiştirmemeli:\n%+v\n%+v", sliced, plain)
	}
	// If the row budget exceeds the newest day itself the day is split into hours and taken from the newest hours until the budget is full.
	cfg := DefaultLogMineSettings()
	cfg.MaxRows = 5
	p, err = env.m.plan(ctx, cfg)
	h05 := time.Date(2026, 10, 10, 5, 0, 0, 0, time.UTC).UnixMilli()
	if err != nil || p.rows != 4 || len(p.slices) != 1 || p.slices[0] != [2]int64{h05, p.toMS} || p.toMS != h05+40*60*1000+1 || p.fromMS != h05 { // the slice is clipped to the window end (the newest event)
		t.Fatalf("satır bütçesi tek günü aşınca: %+v %v", p, err)
	}
	cfg.MaxRows = 8
	if p, err = env.m.plan(ctx, cfg); err != nil || p.rows != 8 || len(p.slices) != 2 {
		t.Fatalf("iki saat sığmalı: %+v %v", p, err)
	}
}

func TestLogMineLongStatementsAreTruncatedNotDropped(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	const obj = "public.zz_long"
	pad := strings.Repeat("x", 40000) // bulk INSERT exceeding 30 thousand bytes: its beginning is used
	var evs []testEvent
	for _, tc := range []string{tc1, tc2, tc3} {
		evs = append(evs, sqlEv("crm", obj, "POSTGRESQL", fmt.Sprintf(`INSERT INTO %s (qq_val, pad) VALUES ('%s', '%s')`, obj, tc, pad), 2*time.Hour))
	}
	insertEvents(t, env.conn, evs)
	if r, err := env.m.RunNow(ctx, "manual", "t", false); err != nil || r.Status != "ok" || r.Statements != 3 || r.Findings != 1 {
		t.Fatalf("uzun ifadeler: %+v %v", r, err)
	}
	list, _, _ := env.m.ListFindings(ctx, LogFindingFilter{})
	if len(list) != 1 || list[0].Column != "qq_val" || list[0].RuleID != "val_tckn" || list[0].Matches != 3 {
		t.Fatalf("uzun ifadelerden T.C. kimlik kanıtı: %+v", list)
	}
}

func TestLogMineAbortsWhenTheClusterLockIsLost(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	oldBeat := lockHeartbeat
	lockHeartbeat = 200 * time.Millisecond
	t.Cleanup(func() { lockHeartbeat = oldBeat })
	insertEvents(t, env.conn, tcEvents("crm", "public.zz_lock", "POSTGRESQL", 2*time.Hour, tc1, tc2, tc3))
	entered, proceed := make(chan struct{}), make(chan struct{})
	env.m.hookAfterSlice = func(int) {
		close(entered)
		<-proceed
	}
	id, err := env.m.StartAsync(ctx, "manual", "tester", false)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(60 * time.Second):
		close(proceed)
		t.Fatal("analiz ilk dilime ulaşmadı")
	}
	// Kill the PostgreSQL session holding the lock: the lock drops, the run must notice this and release.
	var pid int
	if err := env.pg.QueryRow(`SELECT pid FROM pg_locks WHERE locktype = 'advisory' AND granted AND objsubid = 1 AND classid::bigint = ($1::bigint >> 32) AND objid::bigint = ($1::bigint & 4294967295) LIMIT 1`, logMineLockKey).Scan(&pid); err != nil {
		close(proceed)
		t.Fatalf("kilidi tutan oturum bulunamadı: %v", err)
	}
	if _, err := env.pg.Exec(`SELECT pg_terminate_backend($1)`, pid); err != nil {
		close(proceed)
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second) // the probe notices the drop
	close(proceed)
	waitMineIdle(t, env.m)
	r, err := logRunFrom(env.pg.QueryRow(`SELECT `+logRunCols+` FROM log_mining_runs WHERE id = $1`, id))
	if err != nil || r.Status != "failed" || !strings.Contains(r.Error, "küme kilidi kayboldu") {
		t.Fatalf("kilit kaybolunca koşu başarısız olmalı: %+v %v", r, err)
	}
	if n := countLogFindings(t, env); n != 0 {
		t.Fatalf("kilidini yitiren koşu bulgu yazmamalı: %d", n)
	}
}

func TestLogMineSettingsFallbackKeepsTheDisabledChoice(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	set := func(raw string) {
		t.Helper()
		if _, err := env.pg.Exec(`INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW()) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, settingLogMine, raw); err != nil {
			t.Fatal(err)
		}
	}
	want := DefaultLogMineSettings()
	want.Enabled = false
	set(`{"enabled": false, "interval_hours": 0, "window_days": 0}`) // invalid limits: returns to the default but the "off" preference is kept
	if got, err := env.m.storedSettings(ctx); err != nil || got != want {
		t.Fatalf("geçersiz kayıt: %+v %v", got, err)
	}
	set(`"bozuk"`) // a record that cannot be converted to the structure
	if got, err := env.m.storedSettings(ctx); err != nil || got != DefaultLogMineSettings() {
		t.Fatalf("bozuk kayıt: %+v %v", got, err)
	}
	custom := LogMineSettings{Enabled: true, IntervalHours: 12, WindowDays: 30, MaxRows: 5_000_000, SamplesPerObject: 24, MaxObjects: 1000}
	if err := env.m.SaveSettings(ctx, custom); err != nil {
		t.Fatal(err)
	}
	if got, err := env.m.storedSettings(ctx); err != nil || got != custom {
		t.Fatalf("geçerli kayıt: %+v %v", got, err)
	}
	// Validation errors are client errors, a separate kind.
	var ve logMineValidationError
	if err := env.m.SaveSettings(ctx, LogMineSettings{}); !errors.As(err, &ve) {
		t.Fatalf("doğrulama hatası türü: %v", err)
	}
}

func TestLogMineHTTPValidationAndPagingEdgeCases(t *testing.T) {
	env := newMineEnv(t)
	h := newHTTPHarness(t, env.a)
	const base = "/api/v1/assurance/sensitive/log"
	if code, body := h.do(auth.RoleAdmin, "root", "PUT", base+"/settings", map[string]any{"interval_hours": 0}); code != 400 || fmt.Sprint(body["error"]) == "" {
		t.Fatalf("geçersiz ayar: %d %v", code, body)
	}
	for _, q := range []string{"?offset=-5", "?limit=-1", "?limit=100000&offset=999999"} {
		if code, body := h.do(auth.RoleAuditor, "aud", "GET", base+"/findings"+q, nil); code != 200 || body["findings"] == nil {
			t.Fatalf("sayfalama uç değeri %s: %d %v", q, code, body)
		}
	}
}

func TestLogMineKeepsNonDataObjectTypesOutOfTheCatalog(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	// Guardium object kind table: a procedure is not a sensitive data store (its evidence is stored but there is no catalogue row).
	if err := env.conn.Exec(ctx, `CREATE TABLE ga_gdm_object (OBJECT_NAME String, OBJECT_TYPE String) ENGINE = Memory`); err != nil {
		t.Fatal(err)
	}
	if err := env.conn.Exec(ctx, `INSERT INTO ga_gdm_object (OBJECT_NAME, OBJECT_TYPE) VALUES ('zz_proc', 'PROCEDURE'), ('zz_tbl', 'TABLE')`); err != nil {
		t.Fatal(err)
	}
	insertEvents(t, env.conn, append(tcEvents("crm", "public.zz_proc", "POSTGRESQL", 2*time.Hour, tc1, tc2, tc3), tcEvents("crm", "public.zz_tbl", "POSTGRESQL", 2*time.Hour, tc1, tc2, tc3)...))
	if r, err := env.m.RunNow(ctx, "manual", "t", false); err != nil || r.Status != "ok" || r.SensitiveObjects != 2 {
		t.Fatalf("koşu: %+v %v", r, err)
	}
	if e, ok := catalogEntry(t, env, "crm", "public.zz_tbl"); !ok || e.Source != "log" {
		t.Fatalf("tablo katalogda olmalı: %+v", e)
	}
	if e, ok := catalogEntry(t, env, "crm", "public.zz_proc"); ok {
		t.Fatalf("yordam katalogda olmamalı: %+v", e)
	}
}

func TestLogMineAnalysisVersionChangePurgesEvidenceOfOlderLogic(t *testing.T) {
	env := newMineEnv(t)
	ctx := context.Background()
	insertEvents(t, env.conn, tcEvents("crm", "public.zz_ver", "POSTGRESQL", 2*time.Hour, tc1, tc2, tc3))
	if r, err := env.m.RunNow(ctx, "manual", "t", false); err != nil || r.Status != "ok" || r.Findings != 1 {
		t.Fatalf("ilk koşu: %+v %v", r, err)
	}
	// The evidence of an object no longer seen in the window (not examined).
	if _, err := env.pg.Exec(`INSERT INTO log_findings (db_name, obj, column_name, rule_id, rule_name, label, level, score, how, run_id) VALUES ('crm', 'public.zz_gone', 'c', 'val_tckn', 'r', 'PII', 'high', 90, 'value', 1)`); err != nil {
		t.Fatal(err)
	}
	touch := func(name string) {
		t.Helper()
		insertEvents(t, env.conn, []testEvent{sqlEv("crm", name, "POSTGRESQL", `SELECT label FROM `+name+` WHERE qty > 3`, 90*time.Minute)})
	}
	// In the same logic version only the data changed: the evidence of the object not examined stays sticky.
	touch("public.zz_other1")
	if r, err := env.m.RunNow(ctx, "schedule", "system", false); err != nil || r.Status != "ok" {
		t.Fatalf("veri değişikliği koşusu: %+v %v", r, err)
	}
	var n int
	_ = env.pg.QueryRow(`SELECT count(*) FROM log_findings WHERE obj = 'public.zz_gone'`).Scan(&n)
	if n != 1 {
		t.Fatalf("aynı sürümde incelenmeyen nesnenin kanıtı kalmalı: %d", n)
	}
	// A signature produced by the old logic (no version prefix): the next run deletes ALL the evidence not produced in this run and refreshes the produced ones.
	if _, err := env.pg.Exec(`UPDATE log_mining_runs SET signature = regexp_replace(signature, '^([0-9]+:[0-9]+:)v[0-9]+:', '\1') WHERE status = 'ok'`); err != nil {
		t.Fatal(err)
	}
	touch("public.zz_other2")
	if r, err := env.m.RunNow(ctx, "schedule", "system", false); err != nil || r.Status != "ok" || r.Findings != 1 {
		t.Fatalf("sürüm değişikliği koşusu: %+v %v", r, err)
	}
	_ = env.pg.QueryRow(`SELECT count(*) FROM log_findings WHERE obj = 'public.zz_gone'`).Scan(&n)
	if n != 0 {
		t.Fatalf("eski mantığın ürettiği kanıt silinmeli: %d", n)
	}
	_ = env.pg.QueryRow(`SELECT count(*) FROM log_findings WHERE obj = 'zz_ver'`).Scan(&n)
	if n != 1 {
		t.Fatalf("yeniden üretilen kanıt kalmalı: %d", n)
	}
}
